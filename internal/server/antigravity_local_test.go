package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"switcher/internal/provider"
	"switcher/internal/provider/antigravity"
	"switcher/internal/proxy"
	"switcher/internal/settings"
	"switcher/internal/store"
)

type countingAGProvider struct {
	provider.Provider
	usageCalls int
}

func (c *countingAGProvider) Usage(_ context.Context, _ store.Account) (provider.Usage, error) {
	c.usageCalls++
	return provider.Usage{Available: true, Windows: []provider.UsageWindow{{Label: "Gemini 5-hour", UsedPercent: 10}}}, nil
}

func TestAntigravitySkipProviderUsageBlocksCloudPollingInLocalMode(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	set := settings.New(dir)
	if err := st.Save(store.Account{
		ID:       "ag-oauth-1",
		Provider: "antigravity",
		Email:    "legacy@example.com",
		Token:    store.Token{AccessToken: "tok", RefreshToken: "ref"},
	}); err != nil {
		t.Fatal(err)
	}
	prov := &countingAGProvider{Provider: antigravity.New()}
	pm, err := proxy.New(st, map[string]provider.Provider{"antigravity": prov}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pm.SetSkipProviderUsage(func(providerID string) bool {
		cur := set.Load()
		return providerID == "antigravity" && antigravity.NormalizeMode(cur.AntigravityMode) != antigravity.ModeOAuth
	})

	pm.RefreshUsageAll(context.Background())
	if prov.usageCalls != 0 {
		t.Fatalf("expected 0 cloud usage calls in local mode, got %d", prov.usageCalls)
	}

	if err := set.Update(func(s *settings.Settings) error { s.AntigravityMode = antigravity.ModeOAuth; return nil }); err != nil {
		t.Fatal(err)
	}
	pm.RefreshUsageAll(context.Background())
	if prov.usageCalls != 1 {
		t.Fatalf("expected 1 cloud usage call in oauth mode, got %d", prov.usageCalls)
	}
}

func newAntigravityLocalTestAPI(t *testing.T) (*API, http.Handler, *store.Store, string) {
	t.Helper()
	dir := t.TempDir()
	home := t.TempDir()
	st := store.New(dir)
	set := settings.New(dir)
	providers := map[string]provider.Provider{"antigravity": antigravity.New()}
	pm, err := proxy.New(st, providers, nil)
	if err != nil {
		t.Fatal(err)
	}
	pm.SetSkipProviderUsage(func(providerID string) bool {
		cur := set.Load()
		return providerID == "antigravity" && antigravity.NormalizeMode(cur.AntigravityMode) != antigravity.ModeOAuth
	})
	agLocal := antigravity.NewLocalManager(dir, home, "/usr/local/bin/switcher", func(context.Context) (string, error) {
		return "local-agy@example.com", nil
	})
	agLocal.SetSyncRunner(func(context.Context) (bool, error) {
		return false, nil
	})
	api := &API{
		Store:            st,
		Settings:         set,
		Providers:        providers,
		AntigravityLocal: agLocal,
		Proxy:            pm,
		Version:          "test",
	}
	mux := http.NewServeMux()
	api.Register(mux)
	return api, mux, st, dir
}

func TestAntigravitySafeLocalModeDefaultsAndRoutes(t *testing.T) {
	_, handler, st, dir := newAntigravityLocalTestAPI(t)

	// Seed a legacy OAuth antigravity account in the store.
	if err := st.Save(store.Account{
		ID:       "ag-oauth-1",
		Provider: "antigravity",
		Email:    "legacy-oauth@example.com",
		Token:    store.Token{AccessToken: "tok", RefreshToken: "ref"},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Default mode is Safe local: OAuth login/import/add-key AND activate/refresh/recheck are blocked with 409.
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/login", `{"provider":"antigravity"}`},
		{"/api/login/import", `{"provider":"antigravity"}`},
		{"/api/accounts", `{"provider":"antigravity","api_key":"secret"}`},
		{"/api/accounts/ag-oauth-1/activate", ""},
		{"/api/accounts/" + antigravity.LocalAccountID + "/activate", ""},
		{"/api/accounts/ag-oauth-1/refresh", ""},
		{"/api/accounts/ag-oauth-1/recheck", ""},
	} {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787"+tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusConflict {
			t.Fatalf("POST %s in local mode = %d, want 409 (body=%s)", tc.path, rec.Code, rec.Body.String())
		}
	}

	// Non-loopback, non-paired LAN callers must be denied on /api/antigravity/local*.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/antigravity/local", ""},
		{http.MethodPost, "/api/antigravity/local/enable", ""},
		{http.MethodPost, "/api/antigravity/local/sync", ""},
		{http.MethodPost, "/api/antigravity/local/mode", `{"mode":"oauth"}`},
	} {
		req := httptest.NewRequest(tc.method, "https://192.0.2.5:8787"+tc.path, strings.NewReader(tc.body))
		req.RemoteAddr = "192.0.2.99:54321"
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("LAN %s %s = %d, want 403", tc.method, tc.path, rec.Code)
		}
	}

	// 2. GET /api/state hides paused OAuth accounts and surfaces detected agy email.
	getState := func() map[string]any {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/api/state", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/state = %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	state1 := getState()
	if int(state1["antigravity_oauth_count"].(float64)) != 1 {
		t.Fatalf("antigravity_oauth_count = %v, want 1", state1["antigravity_oauth_count"])
	}
	if accounts := state1["accounts"].([]any); len(accounts) != 0 {
		t.Fatalf("expected paused OAuth account to be hidden in local mode, got %d accounts", len(accounts))
	}
	agLocal := state1["antigravity_local"].(map[string]any)
	if agLocal["mode"] != "local" || agLocal["enabled"] != false || agLocal["detected_email"] != "local-agy@example.com" {
		t.Fatalf("unexpected antigravity_local: %+v", agLocal)
	}

	// 3. Dismiss prompt stores dismissed email.
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/antigravity/local/dismiss", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d: %s", rec.Code, rec.Body.String())
	}
	if got := getState()["antigravity_local"].(map[string]any)["dismissed_email"]; got != "local-agy@example.com" {
		t.Fatalf("dismissed_email = %v, want local-agy@example.com", got)
	}

	// 4. Enable local mode installs hook, clears dismissal, and synthesizes local card.
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/antigravity/local/enable", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable = %d: %s", rec.Code, rec.Body.String())
	}
	// Simulate agy piping a statusLine snapshot.
	if _, err := antigravity.IngestStatusLine(strings.NewReader(`{
		"product":"antigravity",
		"email":"local-agy@example.com",
		"plan_tier":"Pro",
		"quota":{"gemini-5h":{"remaining_fraction":0.6,"reset_in_seconds":1200}}
	}`), dir, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	state2 := getState()
	accounts := state2["accounts"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("expected 1 synthesized local account, got %d", len(accounts))
	}
	acc := accounts[0].(map[string]any)
	if acc["id"] != antigravity.LocalAccountID || acc["source"] != "local_agy" || acc["email"] != "local-agy@example.com" || acc["plan"] != "google_ai_pro" {
		t.Fatalf("unexpected local account view: %+v", acc)
	}
	usage := acc["usage"].(map[string]any)
	if usage["available"] != true || len(usage["windows"].([]any)) != 1 {
		t.Fatalf("unexpected local usage: %+v", usage)
	}

	// 4b. Manual POST /api/antigravity/local/sync works when enabled.
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/antigravity/local/sync", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("sync = %d: %s", rec.Code, rec.Body.String())
	}

	// 5. Disable removes synthetic card and hook.
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/antigravity/local/disable", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable = %d: %s", rec.Code, rec.Body.String())
	}
	if len(getState()["accounts"].([]any)) != 0 {
		t.Fatal("expected synthetic local account to disappear after disable")
	}

	// 6. Invalid mode rejected with 400 on both /api/antigravity/local/mode and /api/settings.
	for _, tc := range []struct {
		method, path, body string
	}{
		{http.MethodPost, "/api/antigravity/local/mode", `{"mode":"bogus"}`},
		{http.MethodPatch, "/api/settings", `{"antigravity_mode":"bogus"}`},
	} {
		req := httptest.NewRequest(tc.method, "http://127.0.0.1:8787"+tc.path, bytes.NewBufferString(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s %s = %d, want 400 (body=%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 7. Switching to oauth mode reveals saved OAuth account again.
	req = httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/api/antigravity/local/mode", strings.NewReader(`{"mode":"oauth"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:12345"
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mode oauth = %d: %s", rec.Code, rec.Body.String())
	}
	state3 := getState()
	accounts = state3["accounts"].([]any)
	if len(accounts) != 1 || accounts[0].(map[string]any)["id"] != "ag-oauth-1" {
		t.Fatalf("expected legacy OAuth account visible in oauth mode, got %+v", accounts)
	}
}
