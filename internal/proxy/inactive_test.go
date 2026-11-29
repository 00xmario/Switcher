package proxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"switcher/internal/provider"
	"switcher/internal/store"
)

// checkCounter counts usage checks.
type checkCounter struct {
	*fakeProvider
	checks atomic.Int32
}

func (p *checkCounter) Usage(context.Context, store.Account) (provider.Usage, error) {
	p.checks.Add(1)
	return provider.Usage{Available: true, Windows: []provider.UsageWindow{{Label: "Weekly", UsedPercent: 10}}}, nil
}

// An inactive account loses the selection, is never routed to, failed over
// to or checked, forgets its usage, and is so after a restart; made active,
// it is checked again.
func TestAnInactiveAccountIsKeptButNeverUsed(t *testing.T) {
	var served []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = append(served, r.Header.Get("X-Fake-Account"))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()
	dir := t.TempDir()
	st := store.New(dir)
	for _, a := range []store.Account{account("a"), account("b")} {
		if err := st.Save(a); err != nil {
			t.Fatal(err)
		}
	}
	prov := &checkCounter{fakeProvider: &fakeProvider{id: "fake", upstream: upstream}}
	m, err := New(st, map[string]provider.Provider{"fake": prov}, []string{"fake"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.setActive("fake", "a"); err != nil {
		t.Fatal(err)
	}
	m.RefreshUsageAll(context.Background())
	if _, ok := m.LastUsage("a"); !ok {
		t.Fatal("no usage before")
	}
	if err := m.SetInactive("a", true); err != nil {
		t.Fatal(err)
	}
	if !m.Inactive("a") || m.ActiveID("fake") != "b" {
		t.Fatalf("inactive %v, selection %q", m.Inactive("a"), m.ActiveID("fake"))
	}
	if _, ok := m.LastUsage("a"); ok {
		t.Fatal("old usage kept")
	}
	if err := m.setActive("fake", "a"); err != nil { // stale selection, as from an old state file
		t.Fatal(err)
	}
	if rec := doRequest(t, m, "/v1/responses"); rec.Code != 200 || strings.Join(served, ",") != "b" {
		t.Fatalf("status %d, served %v", rec.Code, served)
	}
	before := prov.checks.Load()
	m.RefreshUsageAll(context.Background())
	if got := prov.checks.Load() - before; got != 1 {
		t.Fatalf("%d checks, want only b's", got)
	}
	m.mu.Lock()
	next, _, _ := m.failoverLocked("b", "fake")
	m.mu.Unlock()
	if next == "a" {
		t.Fatal("failed over to the inactive account")
	}
	again, err := New(st, map[string]provider.Provider{"fake": prov}, []string{"fake"})
	if err != nil {
		t.Fatal(err)
	}
	if !again.Inactive("a") {
		t.Fatal("inactive lost on restart")
	}
	if err := again.SetInactive("a", false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for _, ok := again.LastUsage("a"); !ok && time.Now().Before(deadline); _, ok = again.LastUsage("a") {
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := again.LastUsage("a"); !ok || again.Inactive("a") {
		t.Fatal("made active, it was not checked")
	}
}

// Claude Code's login leaves an inactive account even with automatic
// switching off, and an inactive account never takes over.
func TestClaudeCodeLeavesAnInactiveAccount(t *testing.T) {
	m, native := autoManager(t, false, claudeAccount("a"), claudeAccount("b"), claudeAccount("c"))
	m.setUsage("a", windows(10, 10))
	m.setUsage("b", windows(20, 20))
	m.setUsage("c", windows(0, 0))
	if err := m.SetInactive("c", true); err != nil {
		t.Fatal(err)
	}
	m.setUsage("c", windows(0, 0))
	if err := m.SetInactive("a", true); err != nil {
		t.Fatal(err)
	}
	var switched []string
	for i := 0; i < 200 && len(switched) == 0; i++ {
		m.AutoSwitchNative()
		native.mu.Lock()
		switched = append([]string(nil), native.switched...)
		native.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if len(switched) == 0 || switched[0] != "b" {
		t.Fatalf("switched %v, want b (c is inactive)", switched)
	}
}

// Nothing uses an inactive account: no relay credential, no selection, no
// paired-Mac route of its own, no reset; a pick by hand does not hold Claude
// Code's login on it.
func TestNothingUsesAnInactiveAccount(t *testing.T) {
	m, native := autoManager(t, false, claudeAccount("a"), claudeAccount("b"))
	m.mu.Lock()
	m.manualHold["a"] = time.Now().Add(time.Hour)
	m.mu.Unlock()
	m.setUsage("b", windows(0, 0))
	if err := m.SetInactive("a", true); err != nil {
		t.Fatal(err)
	}
	src := &DesktopCredentialSource{manager: m}
	if _, err := src.Prepare(context.Background(), "a"); err == nil {
		t.Fatal("the relay got a credential for an inactive account")
	}
	if err := m.Activate("a"); !errors.Is(err, ErrInactive) {
		t.Fatalf("activate: %v", err)
	}
	if _, err := m.UseBankedReset(context.Background(), "a", "x"); !errors.Is(err, ErrInactive) {
		t.Fatalf("reset: %v", err)
	}
	var switched []string
	for i := 0; i < 200 && len(switched) == 0; i++ {
		m.AutoSwitchNative()
		native.mu.Lock()
		switched = append([]string(nil), native.switched...)
		native.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	if len(switched) == 0 || switched[0] != "b" {
		t.Fatalf("a hand pick held the login on the inactive account: %v", switched)
	}
	if err := m.SetInactive("b", true); err != nil {
		t.Fatal(err)
	}
	if got := m.ClaudeRoute("a"); got != "" {
		t.Fatalf("route %q with no account to stand in", got)
	}
}

// A refused subscription is still refused after a restart.
func TestARefusalOutlivesARestart(t *testing.T) {
	dir := t.TempDir()
	st := store.New(dir)
	if err := st.Save(claudeAccount("a")); err != nil {
		t.Fatal(err)
	}
	prov := &fakeProvider{id: "claude"}
	m, err := New(st, map[string]provider.Provider{"claude": prov}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.SubscriptionRefused("a")
	again, err := New(st, map[string]provider.Provider{"claude": prov}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Refused("a") {
		t.Fatal("refusal lost on restart")
	}
}
