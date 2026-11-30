// Package login orchestrates OAuth logins: browser (PKCE callback) flows
// and device-code flows, where the provider polls upstream itself and the
// outcome simply takes longer to land. Results are kept briefly so a
// completed login is never lost to a poll race, and every successful
// exchange is persisted through the configured hook the moment it
// completes.
package login

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"log"
	"switcher/internal/provider"
	"switcher/internal/store"
)

const (
	// pendingTTL bounds how long a started-but-unfinished login stays alive.
	pendingTTL = 10 * time.Minute
	// resultTTL bounds how long a finished outcome stays pollable.
	resultTTL = 15 * time.Minute
	// pollWait is how long a single UI poll may block.
	pollWait = time.Second
	// maxPendingHost bounds concurrent host-started logins.
	maxPendingHost = 16
	// maxPendingPerDevice bounds concurrent logins started by one paired device.
	maxPendingPerDevice = 4
	// maxPendingPaired bounds total concurrent logins across all paired devices
	// so paired devices can never starve the host or exhaust memory/goroutines.
	maxPendingPaired = 16
	// Result pool bounds partitioned by owner so a churning paired device
	// cannot evict the host's or another device's completed login outcome.
	maxResultsHost      = 64
	maxResultsPerDevice = 16
	maxResultsPaired    = 64
)

// Handle identifies one started login attempt.
type Handle struct {
	State           string `json:"state"`
	URL             string `json:"url,omitempty"`
	Kind            string `json:"kind"`
	VerificationURL string `json:"verification_url,omitempty"`
	UserCode        string `json:"user_code,omitempty"`
}

// ErrUnknown is returned for unknown or expired logins.
var ErrUnknown = errors.New("unknown or expired login attempt")

// ErrTooManyPending is returned when too many logins are already in flight.
var ErrTooManyPending = errors.New("too many sign-ins already in progress; finish or wait for one first")

type pending struct {
	owner         string // "" for the host itself, or the paired device ID
	provider      provider.Provider
	reloginTarget string
	kind          string
	pkce          bool // the code exchange proves this attempt, see LoginInfo.PKCE
	completing    bool
	persisting    bool               // true once a device flow enters persist; DiscardFor refuses
	finished      bool               // its outcome is recorded or discarded; done is closed
	cancel        context.CancelFunc // cancels a device-flow poller on Discard
	tries         chan struct{}      // turns for unnamed callbacks' exchanges
	// exchanging holds, per code, the exchange of that code under way:
	// the same code delivered twice is exchanged once, as a provider may
	// revoke what a code gave when it is used again.
	exchanging map[string]*exchange
	done       chan struct{}
	started    time.Time
}

// exchange is one code's exchange, and what came of it once done is closed.
type exchange struct {
	done chan struct{}
	err  error
}

// unnamedTries bounds how many exchanges for one sign-in run at once from
// callbacks that name no sign-in. More wait their turn.
const unnamedTries = 4

// result is the terminal outcome of one login flow, kept briefly so the UI
// can observe it even if it polls after the callback already landed.
type result struct {
	owner   string
	account store.Account
	err     error
	at      time.Time
}

// Manager tracks pending and recently-finished login flows across providers.
type Manager struct {
	persist func(*store.Account, string) error

	mu      sync.Mutex
	pending map[string]*pending
	results map[string]result
}

// New creates a login manager. persist is called exactly once per
// successful login, from the goroutine that completes it.
func New(persist func(*store.Account, string) error) *Manager {
	return &Manager{
		persist: persist,
		pending: map[string]*pending{},
		results: map[string]result{},
	}
}

// Start begins a browser (PKCE) login for the host itself.
func (m *Manager) Start(ctx context.Context, prov provider.Provider, reloginTarget string) (Handle, error) {
	return m.StartFor(ctx, "", prov, reloginTarget)
}

// StartFor begins a browser (PKCE) login scoped to owner ("" for the host,
// or a paired device's unique pairing ID). Each owner's sign-ins are isolated
// from every other device's.
func (m *Manager) StartFor(ctx context.Context, owner string, prov provider.Provider, reloginTarget string) (Handle, error) {
	if m.atCapacity(owner, prov.ID()) {
		return Handle{}, ErrTooManyPending
	}
	info, err := prov.LoginStart(ctx)
	if err != nil {
		return Handle{}, fmt.Errorf("start login: %w", err)
	}
	if _, err := m.track(owner, info.State, prov, reloginTarget, "browser", info.PKCE, nil); err != nil {
		return Handle{}, err
	}
	return Handle{State: info.State, URL: info.URL, Kind: info.Kind}, nil
}

// StartDevice begins a device-code login for the host itself.
func (m *Manager) StartDevice(ctx context.Context, prov provider.Provider, reloginTarget string) (Handle, error) {
	return m.StartDeviceFor(ctx, "", prov, reloginTarget)
}

// StartDeviceFor begins a device-code login scoped to owner and spawns the
// background poller. Discarding cancels the poller context so rejected or
// abandoned device flows do not keep polling upstream.
func (m *Manager) StartDeviceFor(ctx context.Context, owner string, prov provider.Provider, reloginTarget string) (Handle, error) {
	if m.atCapacity(owner, "") {
		return Handle{}, ErrTooManyPending
	}
	info, poll, err := prov.DeviceStart(ctx)
	if err != nil {
		return Handle{}, fmt.Errorf("start device login: %w", err)
	}
	pollCtx, cancel := context.WithCancel(ctx)
	p, err := m.track(owner, info.State, prov, reloginTarget, "device", false, cancel)
	if err != nil {
		cancel()
		return Handle{}, err
	}
	go func() {
		defer cancel()
		account, err := poll(pollCtx)
		m.mu.Lock()
		if p.finished {
			m.mu.Unlock()
			return
		}
		p.persisting = true
		m.mu.Unlock()
		if err == nil && m.persist != nil {
			err = m.persist(&account, reloginTarget)
		}
		if err != nil {
			log.Printf("login: device flow for %s failed: %v", prov.ID(), err)
		} else {
			log.Printf("login: device flow for %s completed for %s", prov.ID(), account.Email)
		}
		m.mu.Lock()
		m.finishLocked(info.State, p, account, err)
		m.mu.Unlock()
	}()
	return Handle{State: info.State, Kind: info.Kind, VerificationURL: info.VerificationURL, UserCode: info.UserCode}, nil
}

// Complete finishes a host-owned browser flow identified by state.
func (m *Manager) Complete(ctx context.Context, state, code string) error {
	return m.CompleteFor(ctx, "", state, code)
}

// CompleteFor finishes a browser flow identified by state and owned by owner.
// The exchanged account is persisted immediately so completion never depends
// on anyone polling.
func (m *Manager) CompleteFor(ctx context.Context, owner, state, code string) error {
	m.mu.Lock()
	m.gcLocked()
	if state == "" {
		state = m.singlePendingLocked(owner, "")
	}
	p, ok := m.pending[state]
	if !ok || p.owner != owner || p.kind != "browser" || p.completing {
		m.mu.Unlock()
		return ErrUnknown
	}
	// Claim the callback once, but leave the attempt pollable during exchange.
	p.completing = true
	m.mu.Unlock()
	log.Printf("login: completing flow for %s (state %.8s...)", p.provider.ID(), state)

	account, err := p.provider.LoginExchange(ctx, state, code)
	if err == nil && m.persist != nil {
		err = m.persist(&account, p.reloginTarget)
	}
	if err != nil {
		err = fmt.Errorf("login exchange: %w", err)
	}
	if err != nil {
		log.Printf("login: flow %.8s... failed: %v", state, err)
	} else {
		log.Printf("login: flow %.8s... completed for %s", state, account.Email)
	}
	m.mu.Lock()
	m.finishLocked(state, p, account, err)
	m.mu.Unlock()
	return err
}

// finishLocked records a sign-in's outcome, once, keeping result capacity
// partitioned by owner so a churning paired device cannot evict the host's
// or another device's completed login result.
func (m *Manager) finishLocked(state string, p *pending, account store.Account, err error) {
	if p.finished {
		return
	}
	p.finished = true
	m.gcResultsLocked()
	m.evictResultsLocked(p.owner)
	m.results[state] = result{owner: p.owner, account: account, err: err, at: time.Now()}
	if m.pending[state] == p {
		delete(m.pending, state)
	}
	close(p.done)
}

func (m *Manager) evictResultsLocked(owner string) {
	var ownerCount, pairedCount int
	pairedCounts := map[string]int{}
	for _, r := range m.results {
		if r.owner == owner {
			ownerCount++
		}
		if r.owner != "" {
			pairedCount++
			pairedCounts[r.owner]++
		}
	}
	evictOldest := func(matchOwner string) {
		var oldestKey string
		var oldestAt time.Time
		for k, r := range m.results {
			if r.owner != matchOwner {
				continue
			}
			if oldestKey == "" || r.at.Before(oldestAt) {
				oldestKey, oldestAt = k, r.at
			}
		}
		if oldestKey != "" {
			delete(m.results, oldestKey)
		}
	}
	if owner == "" {
		if ownerCount >= maxResultsHost {
			evictOldest("")
		}
		return
	}
	if ownerCount >= maxResultsPerDevice {
		evictOldest(owner)
		return
	}
	if pairedCount >= maxResultsPaired {
		// Evict from the paired device holding the most results (never the host).
		var victim string
		var maxCount int
		for dev, count := range pairedCounts {
			if count > maxCount {
				victim, maxCount = dev, count
			}
		}
		if victim != "" {
			evictOldest(victim)
		}
	}
}

// ErrNoCode refuses a callback that brings no sign-in code.
var ErrNoCode = errors.New("the sign-in came back without a code")

// CompleteUnnamed finishes, from a callback that names no sign-in, the only
// browser sign-in under way whose code exchange proves it (PKCE): OpenAI's
// redirect names none, and Anthropic's names it only where the browser
// does not send it. Any web page can send such a callback while a sign-in
// is under way, so one does not claim the sign-in: a code that fails its
// exchange fails that callback alone, and the sign-in waits for the real
// one. Several run side by side, a few at a time. It returns the sign-in's
// state.
func (m *Manager) CompleteUnnamed(ctx context.Context, code string) (string, error) {
	return m.CompleteUnnamedFor(ctx, "", code)
}

// CompleteUnnamedFor is CompleteUnnamed for a callback that comes back
// where one provider's sign-ins do (providerID; "" for any): among that
// provider's host-owned sign-ins only.
func (m *Manager) CompleteUnnamedFor(ctx context.Context, providerID, code string) (string, error) {
	return m.CompleteUnnamedForOwner(ctx, "", providerID, code)
}

// CompleteUnnamedForOwner finishes an unnamed PKCE callback scoped strictly
// to owner ("" for host, or a paired device ID) and providerID.
func (m *Manager) CompleteUnnamedForOwner(ctx context.Context, owner, providerID, code string) (string, error) {
	m.mu.Lock()
	m.gcLocked()
	state := m.singlePendingLocked(owner, providerID)
	p := m.pending[state]
	m.mu.Unlock()
	if p == nil {
		return "", ErrUnknown
	}
	if code == "" {
		return state, ErrNoCode
	}
	// The same code already being exchanged: its outcome answers this
	// callback too.
	m.mu.Lock()
	if x := p.exchanging[code]; x != nil {
		m.mu.Unlock()
		select {
		case <-x.done:
			return state, x.err
		case <-ctx.Done():
			return state, ctx.Err()
		}
	}
	x := &exchange{done: make(chan struct{})}
	if p.exchanging == nil {
		p.exchanging = map[string]*exchange{}
	}
	p.exchanging[code] = x
	m.mu.Unlock()
	x.err = m.exchangeUnnamed(ctx, state, p, code)
	close(x.done)
	m.mu.Lock()
	delete(p.exchanging, code)
	m.mu.Unlock()
	return state, x.err
}

func (m *Manager) exchangeUnnamed(ctx context.Context, state string, p *pending, code string) error {
	select {
	case p.tries <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-p.done:
		return m.recorded(state, p)
	}
	defer func() { <-p.tries }()
	m.mu.Lock()
	gone := p.finished || p.completing
	m.mu.Unlock()
	if gone {
		return m.recorded(state, p)
	}
	account, err := p.provider.LoginExchange(ctx, state, code)
	if err != nil {
		// This callback's code is not the sign-in's; the sign-in goes on.
		log.Printf("login: a callback for %s brought a code that did not exchange (state %.8s...): %v", p.provider.ID(), state, err)
		return fmt.Errorf("login exchange: %w", err)
	}
	m.mu.Lock()
	if p.finished || p.completing {
		// The sign-in ended, or another callback is saving, while this code
		// was exchanged: what is recorded is the answer, not this exchange.
		m.mu.Unlock()
		return m.recorded(state, p)
	}
	// Claimed now: one success is saved, once.
	p.completing = true
	m.mu.Unlock()
	if m.persist != nil {
		err = m.persist(&account, p.reloginTarget)
	}
	if err != nil {
		err = fmt.Errorf("login exchange: %w", err)
		log.Printf("login: flow %.8s... failed: %v", state, err)
	} else {
		log.Printf("login: flow %.8s... completed for %s", state, account.Email)
	}
	m.mu.Lock()
	m.finishLocked(state, p, account, err)
	m.mu.Unlock()
	return err
}

// recorded waits for a sign-in's outcome and answers with it: nil only for
// an account that was saved.
func (m *Manager) recorded(state string, p *pending) error {
	<-p.done
	m.mu.Lock()
	defer m.mu.Unlock()
	if res, ok := m.results[state]; ok {
		return res.err
	}
	return ErrUnknown
}

// Discard drops a host-owned sign-in that was started but will not be offered,
// such as one whose callback port another program holds.
func (m *Manager) Discard(state string) {
	m.DiscardFor("", state)
}

// DiscardFor drops a pending sign-in owned by owner. For device flows, it also
// cancels the background poller unless persistence has already begun.
func (m *Manager) DiscardFor(owner, state string) {
	m.mu.Lock()
	p, ok := m.pending[state]
	if !ok || p.owner != owner || p.finished || p.persisting || (p.kind != "device" && p.completing) {
		m.mu.Unlock()
		return
	}
	p.finished = true
	cancel := p.cancel
	delete(m.pending, state)
	close(p.done)
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Outcome reports the current status of a host-owned login flow.
func (m *Manager) Outcome(state string, wait time.Duration) (account store.Account, err error, finished bool) {
	return m.OutcomeFor("", state, wait)
}

// OutcomeFor reports the current status of a login flow owned by owner.
// finished=true means the outcome (success or failure) is being reported.
func (m *Manager) OutcomeFor(owner, state string, wait time.Duration) (account store.Account, err error, finished bool) {
	deadline := time.Now().Add(wait)
	for {
		m.mu.Lock()
		if res, ok := m.results[state]; ok && res.owner == owner {
			m.mu.Unlock()
			return res.account, res.err, true
		}
		p, ok := m.pending[state]
		if ok && p.owner != owner {
			ok = false
		}
		m.mu.Unlock()
		if !ok {
			return store.Account{}, ErrUnknown, true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return store.Account{}, nil, false
		}
		select {
		case <-p.done:
			// The result is now in m.results; loop picks it up.
			continue
		case <-time.After(remaining):
			return store.Account{}, nil, false
		}
	}
}

func (m *Manager) atCapacityLocked(owner, replacePKCEProvider string) bool {
	var ownerCount, pairedCount int
	for _, p := range m.pending {
		if replacePKCEProvider != "" && p.owner == owner && p.kind == "browser" && p.pkce && !p.completing && !p.finished && p.provider.ID() == replacePKCEProvider {
			continue
		}
		if p.owner == owner {
			ownerCount++
		}
		if p.owner != "" {
			pairedCount++
		}
	}
	if owner == "" {
		return ownerCount >= maxPendingHost
	}
	return ownerCount >= maxPendingPerDevice || pairedCount >= maxPendingPaired
}

func (m *Manager) atCapacity(owner, replacePKCEProvider string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gcLocked()
	return m.atCapacityLocked(owner, replacePKCEProvider)
}

// track atomically checks capacity, replaces any superseded PKCE login for the
// same (owner, provider), and records the new pending flow.
func (m *Manager) track(owner, state string, prov provider.Provider, reloginTarget, kind string, pkce bool, cancel context.CancelFunc) (*pending, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gcLocked()
	replaceProvider := ""
	if kind == "browser" && pkce {
		replaceProvider = prov.ID()
	}
	if m.atCapacityLocked(owner, replaceProvider) {
		return nil, ErrTooManyPending
	}
	if replaceProvider != "" {
		for oldState, p := range m.pending {
			if p.owner == owner && p.kind == "browser" && p.pkce && !p.completing && !p.finished && p.provider.ID() == replaceProvider {
				p.finished = true
				delete(m.pending, oldState)
				close(p.done)
			}
		}
	}
	p := &pending{owner: owner, provider: prov, reloginTarget: reloginTarget, kind: kind, pkce: pkce, completing: kind == "device",
		cancel: cancel, tries: make(chan struct{}, unnamedTries), done: make(chan struct{}), started: time.Now()}
	m.pending[state] = p
	return p, nil
}

// SinglePending returns the only tracked host-owned pending login state, or ""
// when none or more than one exist. OpenAI's redirect does not echo the state
// parameter back on the callback URL, so a single in-flight login resolves
// by being the only one (the Codex CLI works the same way). Only logins whose
// code PKCE binds to them count: for the others the state is the only proof,
// and any web page could otherwise deliver its own account's code here.
func (m *Manager) SinglePending() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gcLocked()
	return m.singlePendingLocked("", "")
}

func (m *Manager) singlePendingLocked(owner, providerID string) string {
	var found string
	for state, p := range m.pending {
		if p.owner == owner && p.kind == "browser" && p.pkce && !p.completing && (providerID == "" || p.provider.ID() == providerID) {
			if found != "" {
				return ""
			}
			found = state
		}
	}
	return found
}

// pendingStates lists the tracked pending login states.
func (m *Manager) pendingStates() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.pending))
	for state := range m.pending {
		out = append(out, state)
	}
	return out
}

// gcLocked drops pending logins older than the TTL.
func (m *Manager) gcLocked() {
	now := time.Now()
	for state, p := range m.pending {
		if !p.completing && now.Sub(p.started) > pendingTTL {
			delete(m.pending, state)
			if !p.finished {
				p.finished = true
				close(p.done)
			}
		}
	}
	m.gcResultsLocked()
}

// gcResultsLocked drops finished outcomes older than the TTL.
func (m *Manager) gcResultsLocked() {
	now := time.Now()
	for state, res := range m.results {
		if now.Sub(res.at) > resultTTL {
			delete(m.results, state)
		}
	}
}
