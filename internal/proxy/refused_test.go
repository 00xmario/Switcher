package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"switcher/internal/provider"
)

const refusedBody = `{"type":"error","error":{"type":"permission_error","message":"OAuth authentication is currently not allowed for this organization."}}`

func TestSubscriptionRefusedReadsAnthropicsRefusal(t *testing.T) {
	for _, status := range []int{401, 403} {
		if !provider.SubscriptionRefused(status, []byte(refusedBody)) {
			t.Fatalf("%d not taken as a refused subscription", status)
		}
	}
	if provider.SubscriptionRefused(429, []byte(refusedBody)) || provider.SubscriptionRefused(403, []byte(`{"error":{"type":"permission_error"}}`)) {
		t.Fatal("another refusal taken as a refused subscription")
	}
}

// A refused subscription moves Claude Code off the account, is never taken
// over to or put first as ending, keeps its park through a usage reading
// with room, and gets no automatic Fable reset.
func TestARefusedSubscriptionIsLeftAndPassedOver(t *testing.T) {
	a, b := claudeAccount("a"), claudeAccount("b")
	a.AutoFableReset = "both"
	m, native := autoManager(t, true, a, b)
	m.setUsage("a", withModel(windows(10, 30), "Fable", 100))
	m.setUsage("b", windows(50, 50))
	day := time.Now().Format(time.DateOnly)
	if err := m.SetEndDate("a", day); err != nil {
		t.Fatal(err)
	}
	src := &DesktopCredentialSource{manager: m}
	if !src.OutOfUsage(context.Background(), "a", 403, []byte(refusedBody), time.Time{}) {
		t.Fatal("the relay's refusal was not taken")
	}
	if !m.Refused("a") {
		t.Fatal("not marked refused")
	}
	time.Sleep(50 * time.Millisecond) // the switch the refusal started
	m.setUsage("b", windows(50, 50))
	if got := m.ClaudeRoute("a"); got != "b" {
		t.Fatalf("paired Mac route %q, want b", got)
	}
	var switched []string
	for i := 0; i < 200 && len(switched) == 0; i++ {
		m.AutoSwitchNative()
		native.mu.Lock()
		switched = append([]string(nil), native.switched...)
		native.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if len(switched) == 0 || switched[len(switched)-1] != "b" {
		t.Fatalf("Claude Code switched %v, want b", switched)
	}
	m.mu.Lock()
	next, _ := m.takeoverLocked("claude", "b", false)
	pull, _ := m.pullLocked("claude", "b", false)
	m.mu.Unlock()
	if next == "a" || pull == "a" {
		t.Fatalf("takeover %q, pull %q onto the refused account", next, pull)
	}
	parked, _ := m.Exhausted("a")
	m.mu.Lock()
	gen := m.generation["a"]
	m.mu.Unlock()
	m.liftParkWithRoom("a", "a@example.com", gen, parked, windows(0, 0))
	if _, still := m.Exhausted("a"); !still {
		t.Fatal("a reading with room brought the refused account back")
	}
}

// Through the proxy a refused subscription is passed over at once, as a 403
// or a 401 (no token refresh first), and the account stays out.
func TestTheProxyPassesOverARefusedSubscription(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusUnauthorized} {
		var served []string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			served = append(served, r.Header.Get("X-Fake-Account"))
			if r.Header.Get("X-Fake-Account") == "a" {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(refusedBody))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		m := newManager(t, upstream, account("a"), account("b"))
		rec := doRequest(t, m, "/v1/messages")
		upstream.Close()
		if rec.Code != http.StatusOK || strings.Join(served, ",") != "a,b" {
			t.Fatalf("%d: status %d, served %v", status, rec.Code, served)
		}
		if !m.Refused("a") || m.ActiveID("fake") != "b" {
			t.Fatalf("%d: refused %v, active %q", status, m.Refused("a"), m.ActiveID("fake"))
		}
	}
}
