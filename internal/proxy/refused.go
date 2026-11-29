package proxy

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"time"

	"switcher/internal/provider"
)

// Refused subscriptions: once a Claude subscription lapses (canceled, or a
// payment past due), Anthropic refuses its sign-in with a 401 or 403
// (provider.SubscriptionRefused), and Claude Code tells the user to pay or
// renew. That is no usage limit and no reset clears it, so Switcher parks the
// account for refusedFor, moves Claude off it as from an account out of
// usage, never picks it, pulls onto it or spends a banked reset on it
// meanwhile, and a usage reading with room does not bring it back early.
// After refusedFor one request tries it again: a renewed subscription answers.

// refusedFor is how long an account whose subscription Anthropic refused
// stays out.
const refusedFor = 6 * time.Hour

// SubscriptionRefused parks an account whose subscription Anthropic refused
// and moves Claude off it. It reports whether the account is Switcher's.
func (m *Manager) SubscriptionRefused(id string) bool {
	m.mu.Lock()
	account, err := m.store.Get(id)
	if err != nil {
		m.mu.Unlock()
		return false
	}
	until := time.Now().Add(refusedFor)
	first := !time.Now().Before(m.refused[id])
	// Saved with the park, so a restart keeps both.
	if err := m.mutateStateLocked(func() {
		if m.refused == nil {
			m.refused = map[string]time.Time{}
		}
		m.refused[id] = until
		m.exhausted[id] = until
		m.quotaRevision[id]++
	}); err != nil {
		log.Printf("proxy: save routing state: %v", err)
		if m.refused == nil {
			m.refused = map[string]time.Time{}
		}
		m.refused[id] = until
	}
	m.mu.Unlock()
	if first {
		log.Printf("proxy: Anthropic refuses the subscription of %s (canceled or payment past due); not using it for %s", account.Email, refusedFor)
	}
	go m.AutoSwitchNative()
	return true
}

// Refused reports whether Anthropic refused the account's subscription
// lately.
func (m *Manager) Refused(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refusedLocked(id)
}

// validRefused keeps the saved refusals that have not run out.
func validRefused(stored map[string]int64) map[string]time.Time {
	refused := map[string]time.Time{}
	now := time.Now()
	for id, unix := range stored {
		if until := time.Unix(unix, 0); id != "" && until.After(now) {
			refused[id] = until
		}
	}
	return refused
}

// refusedUnix is the refusals to save, those that have not run out.
func refusedUnix(refused map[string]time.Time) map[string]int64 {
	out := map[string]int64{}
	now := time.Now()
	for id, until := range refused {
		if until.After(now) {
			out[id] = until.Unix()
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (m *Manager) refusedLocked(id string) bool {
	return time.Now().Before(m.refused[id])
}

// refusedResponse reports whether a 401 is a refused subscription, which a
// new token does not clear, keeping the body for whoever reads it next.
func refusedResponse(resp *http.Response) bool {
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		return false
	}
	const most = 64 << 10
	head, _ := io.ReadAll(io.LimitReader(resp.Body, most))
	rest := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), rest), rest}
	return provider.SubscriptionRefused(resp.StatusCode, head)
}
