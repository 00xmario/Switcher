package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"switcher/internal/store"
)

// An end date is set, shown and removed through the account; what is not a
// day from today on is refused with nothing saved.
func TestAccountEndDateRoundTrip(t *testing.T) {
	h := newAutoResetHarness(t)
	if err := h.store.Save(store.Account{ID: "fake-aaaa", Provider: "fake", Email: "a@example.com"}); err != nil {
		t.Fatal(err)
	}
	day := time.Now().AddDate(0, 0, 7).Format(time.DateOnly)
	read := func(body string) accountView {
		t.Helper()
		rec := h.patch(t, "fake-aaaa", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s: %d %s", body, rec.Code, rec.Body.String())
		}
		var answer struct {
			Account accountView `json:"account"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return answer.Account
	}
	if got := read(`{"end_date":"` + day + `"}`); got.EndDate != day || !got.Ending {
		t.Fatalf("set: %+v", got)
	}
	if got := read(`{"usage_limit":10}`); got.EndDate != day || got.UsageLimit != 10 {
		t.Fatalf("a limit change dropped the end date: %+v", got)
	}
	yesterday := time.Now().AddDate(0, 0, -1).Format(time.DateOnly)
	for _, body := range []string{`{"end_date":"` + yesterday + `"}`, `{"end_date":"11/29/2026"}`, `{"end_date":29}`,
		`{"end_date":"` + day + `","usage_limit":96}`, `{"end_date":"","usage_limit":-1}`} {
		if rec := h.patch(t, "fake-aaaa", body); rec.Code != http.StatusBadRequest {
			t.Fatalf("PATCH %s: %d, want 400", body, rec.Code)
		}
	}
	if got := h.api.Proxy.EndDate("fake-aaaa"); got != day {
		t.Fatalf("a refused request changed the date to %q", got)
	}
	if got := read(`{"end_date":""}`); got.EndDate != "" || got.Ending {
		t.Fatalf("removed: %+v", got)
	}
	if rec := h.patch(t, "missing-account", `{"end_date":"`+day+`"}`); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown account: %d, want 404", rec.Code)
	}
}

// Auto-use Fable reset is a Claude account's setting: off, fable, weekly or
// both; anything else, or another provider's account, is refused.
func TestAccountAutoFableResetRoundTrip(t *testing.T) {
	h := newAutoResetHarness(t)
	for _, a := range []store.Account{{ID: "claude-aaaa", Provider: "claude", Email: "c@example.com"}, {ID: "fake-aaaa", Provider: "fake", Email: "a@example.com"}} {
		if err := h.store.Save(a); err != nil {
			t.Fatal(err)
		}
	}
	saved := func() string {
		t.Helper()
		a, err := h.store.Get("claude-aaaa")
		if err != nil {
			t.Fatal(err)
		}
		return a.AutoFableReset
	}
	for _, setting := range []string{"fable", "weekly", "both"} {
		if rec := h.patch(t, "claude-aaaa", `{"auto_fable_reset":"`+setting+`"}`); rec.Code != http.StatusOK || saved() != setting {
			t.Fatalf("set %s: %d %s, saved %q", setting, rec.Code, rec.Body.String(), saved())
		}
	}
	for _, body := range []string{`{"auto_fable_reset":"always"}`, `{"auto_fable_reset":1}`} {
		if rec := h.patch(t, "claude-aaaa", body); rec.Code != http.StatusBadRequest || saved() != "both" {
			t.Fatalf("PATCH %s: %d, saved %q", body, rec.Code, saved())
		}
	}
	if rec := h.patch(t, "fake-aaaa", `{"auto_fable_reset":"fable"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("another provider's account: %d, want 400", rec.Code)
	}
	if rec := h.patch(t, "claude-aaaa", `{"auto_fable_reset":"off"}`); rec.Code != http.StatusOK || saved() != "" {
		t.Fatalf("off: %d, saved %q", rec.Code, saved())
	}
}

// An account is made inactive and active again through the API; inactive it
// shows no usage, and using it is refused.
func TestAccountInactiveRoundTrip(t *testing.T) {
	h := newAutoResetHarness(t)
	// Made active again, the account is checked at once: let that check run.
	fake := h.api.Providers["fake"].(*resetCreditTestProvider).recheckProvider
	fake.entered, fake.release = make(chan struct{}), make(chan struct{})
	close(fake.release)
	if err := h.store.Save(store.Account{ID: "fake-aaaa", Provider: "fake", Email: "a@example.com", Token: store.Token{AccessToken: "x"}}); err != nil {
		t.Fatal(err)
	}
	read := func(body string) accountView {
		t.Helper()
		rec := h.patch(t, "fake-aaaa", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s: %d %s", body, rec.Code, rec.Body.String())
		}
		var answer struct {
			Account accountView `json:"account"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return answer.Account
	}
	if got := read(`{"inactive":true}`); !got.Inactive || got.Usage != nil || got.Health.Condition != "inactive" {
		t.Fatalf("inactive view: %+v", got)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/accounts/fake-aaaa/activate", nil)
	req.RemoteAddr, req.Host = "127.0.0.1:1234", "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("using an inactive account: %d %s", rec.Code, rec.Body.String())
	}
	if got := read(`{"inactive":false}`); got.Inactive {
		t.Fatalf("active again: %+v", got)
	}
}

// The phone's narrow route changes whether an account is inactive and
// nothing else, and refuses a body that does not say which.
func TestAccountInactiveRoute(t *testing.T) {
	h := newAutoResetHarness(t)
	fake := h.api.Providers["fake"].(*resetCreditTestProvider).recheckProvider
	fake.entered, fake.release = make(chan struct{}), make(chan struct{})
	close(fake.release)
	if err := h.store.Save(store.Account{ID: "fake-aaaa", Provider: "fake", Email: "a@example.com", Token: store.Token{AccessToken: "x"}}); err != nil {
		t.Fatal(err)
	}
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/accounts/fake-aaaa/inactive", strings.NewReader(body))
		req.RemoteAddr, req.Host = "127.0.0.1:1234", "127.0.0.1:8787"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.mux.ServeHTTP(rec, req)
		return rec
	}
	for _, body := range []string{``, `{}`, `{"inactive":"yes"}`} {
		if rec := post(body); rec.Code != http.StatusBadRequest {
			t.Errorf("body %q: %d, want 400", body, rec.Code)
		}
	}
	for _, on := range []bool{true, false} {
		body := `{"inactive":false,"usage_limit":50}`
		if on {
			body = `{"inactive":true}`
		}
		rec := post(body)
		var answer struct {
			Account accountView `json:"account"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &answer) != nil || answer.Account.Inactive != on {
			t.Fatalf("inactive %v: %d %s", on, rec.Code, rec.Body.String())
		}
		if answer.Account.UsageLimit != 0 {
			t.Fatalf("the route changed more than inactive: %+v", answer.Account)
		}
	}
}
