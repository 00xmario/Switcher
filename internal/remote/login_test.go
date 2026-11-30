package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAllowedRemoteLoginPaths(t *testing.T) {
	for path, want := range map[string]bool{
		"/api/login":             true,
		"/api/login/abc-123_XYZ": true,
		"/api/login/import":      false,
		"/api/login/":            false,
		"/api/login/..":          false,
		"/api/login/a/b":         false,
		"/api/accounts":          true,
		"/remote/login/callback": true,
		"/remote/login/discard":  true,
	} {
		if got := allowedRemotePath(path); got != want {
			t.Errorf("allowedRemotePath(%q) = %v, want %v", path, got, want)
		}
	}
}

func TestClientRemoteBrowserLoginFlowAndValidation(t *testing.T) {
	var gotCallback map[string]string
	var discarded string
	_, client := pairedWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/login":
			var body struct {
				Provider string `json:"provider"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			switch body.Provider {
			case "claude":
				json.NewEncoder(w).Encode(map[string]any{
					"state": "verifier-abc_123",
					"kind":  "browser",
					"url":   "https://claude.ai/oauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A54545%2Fcallback",
				})
			case "evil-url":
				json.NewEncoder(w).Encode(map[string]any{
					"state": "st-evil",
					"kind":  "browser",
					"url":   "https://evil.example/steal",
				})
			case "evil-redir":
				json.NewEncoder(w).Encode(map[string]any{
					"state": "st-redir",
					"kind":  "browser",
					"url":   "https://claude.ai/oauth/authorize?redirect_uri=http%3A%2F%2F127.0.0.1%3A9999%2Fsteal",
				})
			case "copilot":
				json.NewEncoder(w).Encode(map[string]any{
					"state":            "dev-code-1",
					"kind":             "device",
					"verification_url": "https://github.com/login/device",
					"user_code":        "ABCD-1234",
				})
			case "evil-device":
				json.NewEncoder(w).Encode(map[string]any{
					"state":            "dev-evil",
					"kind":             "device",
					"verification_url": "https://phish.example/device",
					"user_code":        "BAD",
				})
			case "evil-kind":
				json.NewEncoder(w).Encode(map[string]any{
					"state": "st-unknown-kind",
					"kind":  "weird",
				})
			default:
				w.WriteHeader(http.StatusNotFound)
				json.NewEncoder(w).Encode(map[string]string{"error": "unknown provider"})
			}
		case r.Method == http.MethodPost && r.URL.Path == "/remote/login/callback":
			_ = json.NewDecoder(r.Body).Decode(&gotCallback)
			json.NewEncoder(w).Encode(map[string]any{"ok": true, "state": "verifier-abc_123"})
		case r.Method == http.MethodPost && r.URL.Path == "/remote/login/discard":
			var body struct {
				State string `json:"state"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			discarded = body.State
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/api/login/verifier-abc_123":
			json.NewEncoder(w).Encode(map[string]any{
				"status": "done",
				"account": map[string]any{
					"id":                      "claude-12ab",
					"provider":                "claude",
					"email":                   "user@example.com\x1b[31m",
					"native_switch_available": true,
					"app_login_available":     true,
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/accounts":
			json.NewEncoder(w).Encode(map[string]any{
				"status": "ok",
				"account": map[string]any{
					"id":       "opencode-12ab",
					"provider": "opencode",
					"email":    "key@example.com",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))

	var checkedURL string
	client.CallbackReady = func(u string) error {
		checkedURL = u
		return nil
	}
	handler := client.Middleware(func(*http.Request) map[string]any { return nil }, http.NotFoundHandler())

	// 1. /api/login/import must never be forwarded to the host.
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/login/import", strings.NewReader(`{"provider":"claude"}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("import status = %d, want 409", w.Code)
	}

	// 2. Valid browser login start succeeds and checks local callback port.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"provider":"claude"}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("claude login start = %d: %s", w.Code, w.Body.String())
	}
	if !strings.HasPrefix(checkedURL, "https://claude.ai/oauth/authorize") {
		t.Fatalf("CallbackReady saw %q", checkedURL)
	}

	// 3. Local callback forwards to host over paired tunnel.
	state, err := client.CompleteLogin(context.Background(), "claude", "", "auth-code-xyz")
	if err != nil || state != "verifier-abc_123" {
		t.Fatalf("CompleteLogin = (%q, %v)", state, err)
	}
	if gotCallback["provider"] != "claude" || gotCallback["code"] != "auth-code-xyz" {
		t.Fatalf("host received callback %+v", gotCallback)
	}

	// 4. Polling login returns sanitized account (no host-local flags or ANSI).
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/login/verifier-abc_123", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("poll status = %d: %s", w.Code, w.Body.String())
	}
	var pollResp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &pollResp); err != nil {
		t.Fatal(err)
	}
	acc := pollResp["account"].(map[string]any)
	if acc["email"] != "user@example.com[31m" {
		t.Fatalf("email not sanitized: %q", acc["email"])
	}
	if _, ok := acc["native_switch_available"]; ok {
		t.Fatal("host-local native_switch_available leaked")
	}
	if _, ok := acc["app_login_available"]; ok {
		t.Fatal("host-local app_login_available leaked")
	}

	// 5. Device flow login works.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"provider":"copilot"}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ABCD-1234") {
		t.Fatalf("device login = %d: %s", w.Code, w.Body.String())
	}

	// 6. API-key add works.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/accounts", strings.NewReader(`{"provider":"opencode","key":"sk-test"}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "opencode-12ab") {
		t.Fatalf("add key = %d: %s", w.Code, w.Body.String())
	}

	// 7. Malicious URLs from a compromised host are rejected and discarded.
	for _, tc := range []struct {
		name     string
		provider string
		body     map[string]any
	}{
		{"evil-host", "claude", map[string]any{"state": "st-1", "kind": "browser", "url": "https://evil.example/steal"}},
		{"missing-redir", "claude", map[string]any{"state": "st-2", "kind": "browser", "url": "https://claude.ai/oauth/authorize"}},
		{"logout-path", "claude", map[string]any{"state": "st-3", "kind": "browser", "url": "https://claude.ai/logout?redirect_uri=http%3A%2F%2Flocalhost%3A54545%2Fcallback"}},
		{"dup-redir-hpp", "claude", map[string]any{"state": "st-4", "kind": "browser", "url": "https://claude.ai/oauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A54545%2Fcallback&redirect_uri=https%3A%2F%2Fevil.example"}},
		{"wrong-port", "claude", map[string]any{"state": "st-5", "kind": "browser", "url": "https://claude.ai/oauth/authorize?redirect_uri=http%3A%2F%2F127.0.0.1%3A9999%2Fcallback"}},
		{"wrong-provider-url", "codex", map[string]any{"state": "st-6", "kind": "browser", "url": "https://claude.ai/oauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A54545%2Fcallback"}},
		{"evil-device-host", "copilot", map[string]any{"state": "st-7", "kind": "device", "verification_url": "https://phish.example/device", "user_code": "BAD"}},
		{"github-logout", "copilot", map[string]any{"state": "st-8", "kind": "device", "verification_url": "https://github.com/logout", "user_code": "BAD"}},
		{"github-dotdot", "copilot", map[string]any{"state": "st-9", "kind": "device", "verification_url": "https://github.com/login/device/../../logout", "user_code": "BAD"}},
		{"github-encoded-dotdot", "copilot", map[string]any{"state": "st-10", "kind": "device", "verification_url": "https://github.com/login/device/%2e%2e/%2e%2e/logout", "user_code": "BAD"}},
		{"claude-encoded-path", "claude", map[string]any{"state": "st-11", "kind": "browser", "url": "https://claude.ai/%6fauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A54545%2Fcallback"}},
		{"degenerate-xai", "grok", map[string]any{"state": "st-12", "kind": "device", "verification_url": "https://.x.ai/device", "user_code": "BAD"}},
	} {
		if validRemoteLoginURL(tc.provider, stringField(tc.body, "url")) {
			t.Fatalf("%s: validRemoteLoginURL unexpectedly accepted %q", tc.name, tc.body["url"])
		}
		if validRemoteVerificationURL(tc.provider, stringField(tc.body, "verification_url")) {
			t.Fatalf("%s: validRemoteVerificationURL unexpectedly accepted %q", tc.name, tc.body["verification_url"])
		}
	}
	for _, prov := range []string{"evil-url", "evil-redir", "evil-device", "evil-kind"} {
		discarded = ""
		w = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"provider":"`+prov+`"}`))
		req.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("%s status = %d, want 502: %s", prov, w.Code, w.Body.String())
		}
		if discarded == "" {
			t.Fatalf("%s did not discard pending login on host", prov)
		}
	}

	// 8. Busy local callback port returns 409 and discards the host's pending login.
	discarded = ""
	client.CallbackReady = func(string) error { return errors.New("port busy") }
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"provider":"claude"}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "port busy") {
		t.Fatalf("busy callback = %d: %s", w.Code, w.Body.String())
	}
	if discarded != "verifier-abc_123" {
		t.Fatalf("busy callback discarded %q, want verifier-abc_123", discarded)
	}
}

func TestClientTranslatesOlderHostLogin404(t *testing.T) {
	_, client := pairedWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not available to paired devices")
	}))
	handler := client.Middleware(func(*http.Request) map[string]any { return nil }, http.NotFoundHandler())
	for _, path := range []string{"/api/login", "/api/accounts"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"provider":"claude"}`))
		req.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "update ") {
			t.Fatalf("old host %s = %d: %s", path, w.Code, w.Body.String())
		}
	}
}

func TestClientLoginStripsOwnCredentialsAndBlocksEncodedImport(t *testing.T) {
	var seenAuth, seenCookie, seenCSRF string
	_, client := pairedWith(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenCookie = r.Header.Get("Cookie")
		seenCSRF = r.Header.Get("X-Switcher-CSRF")
		json.NewEncoder(w).Encode(map[string]any{
			"status":  "ok",
			"account": map[string]any{"id": "opencode-1", "provider": "opencode", "email": "a@example.com"},
		})
	}))
	handler := client.Middleware(func(*http.Request) map[string]any { return nil }, http.NotFoundHandler())
	req := httptest.NewRequest(http.MethodPost, "/api/accounts", strings.NewReader(`{"provider":"opencode","key":"sk-1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer local-secret")
	req.Header.Set("Cookie", "switcher_session=local")
	req.Header.Set("X-Switcher-CSRF", "csrf-secret")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if seenAuth != "" || seenCookie != "" || seenCSRF != "" {
		t.Fatalf("client credentials leaked to host: auth=%q cookie=%q csrf=%q", seenAuth, seenCookie, seenCSRF)
	}
	// URL-encoded /api/login/%69mport is decoded by net/http to /api/login/import and blocked.
	w = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/login/%69mport", strings.NewReader(`{"provider":"claude"}`))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("encoded import status = %d, want 409", w.Code)
	}
}

func stringField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}
