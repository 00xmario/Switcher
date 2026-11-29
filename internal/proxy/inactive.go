package proxy

import (
	"context"
	"errors"
	"log"
	"time"
)

// Inactive accounts: the user can make an account inactive instead of
// removing it, such as one whose subscription ended. Switcher keeps it but
// forgets its usage, never checks its usage or refreshes its token, never
// selects it, switches or fails over to it, puts it first as ending or spends
// its resets, and moves the proxy's selection and Claude Code's login off it.
// The menu bar leaves it out. Made active again, it is checked at once.

// ErrInactive refuses using an inactive account.
var ErrInactive = errors.New("this account is inactive; make it active first")

func validInactive(stored map[string]bool) map[string]bool {
	inactive := map[string]bool{}
	for id, on := range stored {
		if id != "" && on {
			inactive[id] = true
		}
	}
	return inactive
}

// Inactive reports whether the user made the account inactive.
func (m *Manager) Inactive(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inactiveLocked(id)
}

func (m *Manager) inactiveLocked(id string) bool { return m.inactive[id] }

// SetInactive makes an account inactive (on) or active again. Inactive, its
// usage is forgotten and the selection moves to another account of its
// provider; Claude Code's login moves off it right after. Active again, its
// usage is checked at once.
func (m *Manager) SetInactive(id string, on bool) error {
	m.mu.Lock()
	account, err := m.store.Get(id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if m.inactive[id] == on {
		m.mu.Unlock()
		return nil
	}
	next := map[string]string{}
	if on {
		for providerID, activeID := range m.active {
			if activeID == id {
				n, _, err := m.failoverLocked(id, providerID)
				if err != nil {
					m.mu.Unlock()
					return err
				}
				next[providerID] = n
			}
		}
	}
	err = m.mutateStateLocked(func() {
		if m.inactive == nil {
			m.inactive = map[string]bool{}
		}
		if !on {
			delete(m.inactive, id)
			return
		}
		m.inactive[id] = true
		for providerID, n := range next {
			if n != "" {
				m.active[providerID] = n
			} else {
				delete(m.active, providerID)
			}
			m.selectionRevision[providerID]++
		}
		for providerID, picked := range m.handPicked {
			if picked == id {
				delete(m.handPicked, providerID)
			}
		}
	})
	if err == nil {
		// Old usage is not shown for an account that is not checked.
		delete(m.lastUsage, id)
		delete(m.health, id)
		delete(m.fableSpent, id)
		if on {
			delete(m.manualHold, id)
		}
		m.quotaRevision[id]++
	}
	m.mu.Unlock()
	if err != nil {
		return err
	}
	if on {
		log.Printf("proxy: %s is inactive now", account.Email)
		go m.AutoSwitchNative()
	} else {
		log.Printf("proxy: %s is active again", account.Email)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			m.RefreshUsage(ctx, account)
		}()
	}
	return nil
}
