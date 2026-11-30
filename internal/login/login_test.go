package login

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"switcher/internal/provider"
	"switcher/internal/proxy"
	"switcher/internal/store"
)

type reloginProvider struct {
	account store.Account
}

func (*reloginProvider) ID() string          { return "fake" }
func (*reloginProvider) DisplayName() string { return "Fake" }
func (*reloginProvider) LoginStart(context.Context) (provider.LoginInfo, error) {
	return provider.LoginInfo{State: "browser-state", Kind: "browser"}, nil
}
func (p *reloginProvider) LoginExchange(context.Context, string, string) (store.Account, error) {
	return p.account, nil
}
func (p *reloginProvider) DeviceStart(context.Context) (provider.LoginInfo, func(context.Context) (store.Account, error), error) {
	return provider.LoginInfo{State: "device-state", Kind: "device"},
		func(context.Context) (store.Account, error) { return p.account, nil }, nil
}
func (*reloginProvider) AddByKey(context.Context, string) (store.Account, error) {
	return store.Account{}, provider.ErrUnsupported
}
func (*reloginProvider) Refresh(context.Context, *store.Account) error { return nil }
func (*reloginProvider) IsExpired(store.Account) bool                  { return false }
func (*reloginProvider) UpstreamURL(path string) string                { return path }
func (*reloginProvider) ApplyAuth(*http.Request, store.Account) error  { return nil }
func (*reloginProvider) Usage(context.Context, store.Account) (provider.Usage, error) {
	return provider.Usage{}, nil
}
func (*reloginProvider) ParseRateLimit(context.Context, store.Account, int, []byte) (time.Time, bool) {
	return time.Time{}, false
}

func TestReloginOnlyPersistsSelectedIdentity(t *testing.T) {
	for _, mode := range []string{"browser", "device"} {
		for _, tc := range []struct {
			name       string
			email      string
			lookupGone bool
			wantErr    error
		}{
			{name: "matching identity", email: "A@Example.com"},
			{name: "different identity", email: "b@example.com", wantErr: proxy.ErrReloginIdentityMismatch},
			{name: "deleted target", email: "a@example.com", lookupGone: true, wantErr: proxy.ErrReloginTargetUnavailable},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				p := &reloginProvider{account: store.Account{ID: "new-id", Provider: "fake", Email: tc.email}}
				st := store.New(t.TempDir())
				if !tc.lookupGone {
					if err := st.Save(store.Account{ID: "existing-id", Provider: "fake", Email: "a@example.com"}); err != nil {
						t.Fatal(err)
					}
				}
				proxyManager, err := proxy.New(st, map[string]provider.Provider{"fake": p}, []string{"fake"})
				if err != nil {
					t.Fatal(err)
				}
				m := New(func(a *store.Account, target string) error {
					return proxyManager.ReplaceReloginAccount(a, target)
				})
				var handle Handle
				if mode == "device" {
					handle, err = m.StartDevice(context.Background(), p, "existing-id")
				} else {
					handle, err = m.Start(context.Background(), p, "existing-id")
				}
				if err != nil {
					t.Fatal(err)
				}
				if mode == "browser" {
					if err := m.Complete(context.Background(), handle.State, "code"); (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) || (tc.wantErr == nil && err != nil) {
						t.Fatalf("callback error = %v, want %v", err, tc.wantErr)
					}
				}
				account, outcomeErr, finished := m.Outcome(handle.State, time.Second)
				if !finished || (tc.wantErr != nil && !errors.Is(outcomeErr, tc.wantErr)) || (tc.wantErr == nil && outcomeErr != nil) {
					t.Fatalf("outcome: finished=%v, error=%v, want %v", finished, outcomeErr, tc.wantErr)
				}
				if tc.wantErr != nil {
					if _, err := st.Get("new-id"); err == nil {
						t.Fatal("mismatched relogin persisted a new account")
					}
				} else if saved, err := st.Get("existing-id"); err != nil || saved.Email != tc.email || account.ID != "existing-id" {
					t.Fatalf("matching relogin failed to adopt existing ID: %+v, %+v, %v", saved, account, err)
				}
			})
		}
	}
}

// stateProvider proves an attempt with its state alone, like Google's flows,
// or, with pkce set, binds the code to the attempt's verifier.
type stateProvider struct {
	reloginProvider
	pkce      bool
	exchanged chan string
}

func (p *stateProvider) LoginStart(context.Context) (provider.LoginInfo, error) {
	return provider.LoginInfo{State: "browser-state", Kind: "browser", PKCE: p.pkce}, nil
}

func (p *stateProvider) LoginExchange(_ context.Context, _, code string) (store.Account, error) {
	p.exchanged <- code
	return store.Account{ID: "attacker", Provider: "fake", Email: "attacker@example.com"}, nil
}

// A callback without the state may complete only a login whose code PKCE
// binds to it. Otherwise any page could deliver its own account's code to
// the one pending login and have this Mac save that account.
func TestStatelessCallbackNeedsPKCE(t *testing.T) {
	for _, pkce := range []bool{false, true} {
		p := &stateProvider{pkce: pkce, exchanged: make(chan string, 1)}
		saved := 0
		m := New(func(*store.Account, string) error { saved++; return nil })
		handle, err := m.Start(context.Background(), p, "")
		if err != nil {
			t.Fatal(err)
		}
		err = m.Complete(context.Background(), "", "attacker-code")
		if !pkce {
			if !errors.Is(err, ErrUnknown) || saved != 0 || len(p.exchanged) != 0 {
				t.Fatalf("stateless callback completed a login without PKCE: err=%v saved=%d", err, saved)
			}
			if state := m.SinglePending(); state != "" {
				t.Fatalf("login without PKCE offered to stateless callbacks: %q", state)
			}
			// The provider's own redirect carries the state and still works.
			if err := m.Complete(context.Background(), handle.State, "real-code"); err != nil || <-p.exchanged != "real-code" {
				t.Fatalf("callback with state: %v", err)
			}
			continue
		}
		if err != nil || saved != 1 || <-p.exchanged != "attacker-code" {
			t.Fatalf("stateless PKCE callback: err=%v saved=%d", err, saved)
		}
	}
}

// pkceProvider takes only its one real code; any other fails the exchange,
// as a code from another sign-in fails PKCE. exchanges can hold each
// exchange until released.
type pkceProvider struct {
	reloginProvider
	state   string // "pkce-state" when empty
	real    string
	hold    chan struct{}
	started chan string
}

func (p *pkceProvider) LoginStart(context.Context) (provider.LoginInfo, error) {
	return provider.LoginInfo{State: p.stateName(), Kind: "browser", PKCE: true}, nil
}

func (p *pkceProvider) stateName() string {
	if p.state == "" {
		return "pkce-state"
	}
	return p.state
}

func (p *pkceProvider) LoginExchange(ctx context.Context, state, code string) (store.Account, error) {
	if p.started != nil {
		p.started <- code
	}
	if p.hold != nil {
		select {
		case <-p.hold:
		case <-ctx.Done():
			return store.Account{}, ctx.Err()
		}
	}
	if state != p.stateName() || code != p.real {
		return store.Account{}, errors.New("invalid_grant")
	}
	return store.Account{ID: "you", Provider: "fake", Email: "you@example.com"}, nil
}

// A callback that names no sign-in is no proof it is the provider's: any web
// page can send one while a sign-in is under way. A wrong code in it fails
// that callback alone; the real one, after it, still signs in.
func TestUnnamedCallbacksWithWrongCodesDoNotEndTheSignIn(t *testing.T) {
	p := &pkceProvider{real: "real-code"}
	saved := 0
	m := New(func(*store.Account, string) error { saved++; return nil })
	handle, err := m.Start(context.Background(), p, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"forged", "", "another-forgery"} {
		state, err := m.CompleteUnnamed(context.Background(), code)
		if err == nil || state != handle.State {
			t.Fatalf("a wrong code %q: state %q err %v", code, state, err)
		}
		if _, err, finished := m.Outcome(handle.State, 0); finished {
			t.Fatalf("a wrong code %q ended the sign-in: %v", code, err)
		}
	}
	if _, err := m.CompleteUnnamed(context.Background(), ""); !errors.Is(err, ErrNoCode) {
		t.Fatalf("no code: %v", err)
	}
	state, err := m.CompleteUnnamed(context.Background(), "real-code")
	if err != nil || state != handle.State || saved != 1 {
		t.Fatalf("the real callback: state %q err %v saved %d", state, err, saved)
	}
	account, err, finished := m.Outcome(handle.State, 0)
	if !finished || err != nil || account.Email != "you@example.com" {
		t.Fatalf("outcome: %+v %v %v", account, err, finished)
	}
	// Once signed in, later callbacks find nothing to complete.
	if _, err := m.CompleteUnnamed(context.Background(), "real-code"); !errors.Is(err, ErrUnknown) || saved != 1 {
		t.Fatalf("a callback after the sign-in: %v, saved %d", err, saved)
	}
}

// Forged callbacks running at the same time do not hold the sign-in: the
// real one runs beside them, or waits its turn, and signs in.
func TestUnnamedCallbacksRunSideBySide(t *testing.T) {
	p := &pkceProvider{real: "real-code", hold: make(chan struct{}), started: make(chan string, 16)}
	saved := 0
	var mu sync.Mutex
	m := New(func(*store.Account, string) error { mu.Lock(); saved++; mu.Unlock(); return nil })
	handle, err := m.Start(context.Background(), p, "")
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 16)
	for i := 0; i < unnamedTries; i++ {
		go func() { _, err := m.CompleteUnnamed(context.Background(), fmt.Sprintf("forged-%d", i)); results <- err }()
	}
	for i := 0; i < unnamedTries; i++ {
		<-p.started // every turn is taken by a forgery, held at the provider
	}
	real := make(chan error, 1)
	go func() { _, err := m.CompleteUnnamed(context.Background(), "real-code"); real <- err }()
	select {
	case code := <-p.started:
		t.Fatalf("an exchange ran beyond the turns: %q", code)
	case <-time.After(100 * time.Millisecond):
	}
	close(p.hold) // the forgeries fail, the real one gets its turn
	for i := 0; i < unnamedTries; i++ {
		if err := <-results; err == nil {
			t.Fatal("a forged code signed in")
		}
	}
	select {
	case err := <-real:
		if err != nil {
			t.Fatalf("the real callback: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the real callback never got its turn")
	}
	mu.Lock()
	defer mu.Unlock()
	if account, err, finished := m.Outcome(handle.State, 0); !finished || err != nil || account.ID != "you" || saved != 1 {
		t.Fatalf("outcome: %+v %v %v, saved %d", account, err, finished, saved)
	}
}

// The same code delivered twice, as by a browser retrying a redirect, is
// exchanged once; both callbacks get its outcome.
func TestTheSameCodeIsExchangedOnce(t *testing.T) {
	p := &pkceProvider{real: "real-code", hold: make(chan struct{}), started: make(chan string, 4)}
	saved := 0
	var mu sync.Mutex
	m := New(func(*store.Account, string) error { mu.Lock(); saved++; mu.Unlock(); return nil })
	if _, err := m.Start(context.Background(), p, ""); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, err := m.CompleteUnnamed(context.Background(), "real-code"); results <- err }()
	}
	<-p.started
	select {
	case <-p.started:
		t.Fatal("one code was exchanged twice")
	case <-time.After(100 * time.Millisecond):
	}
	close(p.hold)
	for i := 0; i < 2; i++ {
		if err := <-results; err != nil {
			t.Fatalf("a callback with the real code: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if saved != 1 {
		t.Fatalf("saved %d times", saved)
	}
}

// A sign-in that failed at the provider does not block the next: starting
// again replaces it, and the next callback finishes the new one.
func TestStartingAgainReplacesAWaitingSignIn(t *testing.T) {
	p := &pkceProvider{real: "real-code"}
	m := New(func(*store.Account, string) error { return nil })
	first, err := m.Start(context.Background(), p, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.CompleteUnnamed(context.Background(), "denied-at-the-provider"); err == nil {
		t.Fatal("a failed exchange signed in")
	}
	second, err := m.Start(context.Background(), &pkceProvider{state: "second-state", real: "real-code"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err, finished := m.Outcome(first.State, 0); !finished || !errors.Is(err, ErrUnknown) {
		t.Fatalf("the first sign-in still waits: %v %v", err, finished)
	}
	if state, err := m.CompleteUnnamed(context.Background(), "real-code"); err != nil || state != second.State {
		t.Fatalf("the retry: state %q err %v", state, err)
	}
}

// A callback whose code exchanged while the sign-in ended does not say the
// account was added.
func TestNoSuccessWithoutASavedAccount(t *testing.T) {
	p := &pkceProvider{real: "real-code", hold: make(chan struct{}), started: make(chan string, 1)}
	m := New(func(*store.Account, string) error { return nil })
	handle, err := m.Start(context.Background(), p, "")
	if err != nil {
		t.Fatal(err)
	}
	answer := make(chan error, 1)
	go func() { _, err := m.CompleteUnnamed(context.Background(), "real-code"); answer <- err }()
	<-p.started
	m.Discard(handle.State)
	close(p.hold)
	if err := <-answer; err == nil {
		t.Fatal("a sign-in that ended said the account was added")
	}
}

type otherPKCEProvider struct{ *pkceProvider }

func (*otherPKCEProvider) ID() string { return "other" }

// Starting a sign-in replaces only the same provider's waiting one: another
// provider's goes on, by its state or by an unnamed callback coming back
// where that provider's do, and such a callback never finishes another
// provider's sign-in.
func TestASignInLeavesAnotherProvidersAlone(t *testing.T) {
	m := New(func(*store.Account, string) error { return nil })
	first, err := m.Start(context.Background(), &pkceProvider{state: "fake-state", real: "fake-code"}, "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Start(context.Background(), &otherPKCEProvider{&pkceProvider{state: "other-state", real: "other-code"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err, finished := m.Outcome(first.State, 0); finished {
		t.Fatalf("another provider's sign-in ended the first: %v", err)
	}
	// With two under way, a callback that names none finishes the one of
	// the provider whose callbacks come back there, and only that one.
	if _, err := m.CompleteUnnamedFor(context.Background(), "other", "fake-code"); err == nil {
		t.Fatal("a code for one provider finished another's sign-in")
	}
	if state, err := m.CompleteUnnamedFor(context.Background(), "other", "other-code"); err != nil || state != second.State {
		t.Fatalf("the other provider's sign-in: %q %v", state, err)
	}
	if err := m.Complete(context.Background(), first.State, "fake-code"); err != nil {
		t.Fatalf("the first sign-in, by its state: %v", err)
	}
}

type ownerTestProvider struct {
	reloginProvider
	id         string
	pkce       bool
	next       int
	devicePoll func(context.Context) (store.Account, error)
}

func (p *ownerTestProvider) ID() string { return p.id }
func (p *ownerTestProvider) LoginStart(context.Context) (provider.LoginInfo, error) {
	p.next++
	return provider.LoginInfo{State: fmt.Sprintf("%s-state-%d", p.id, p.next), Kind: "browser", PKCE: p.pkce}, nil
}
func (p *ownerTestProvider) DeviceStart(context.Context) (provider.LoginInfo, func(context.Context) (store.Account, error), error) {
	p.next++
	return provider.LoginInfo{State: fmt.Sprintf("%s-dev-%d", p.id, p.next), Kind: "device"}, p.devicePoll, nil
}

func TestPendingLoginCapacityCap(t *testing.T) {
	m := New(nil)
	prov := &ownerTestProvider{id: "google"}
	// Paired device A hits per-device cap without starving the host or device B.
	for i := 0; i < maxPendingPerDevice; i++ {
		if _, err := m.StartFor(context.Background(), "dev-a", prov, ""); err != nil {
			t.Fatalf("dev-a start %d: %v", i, err)
		}
	}
	if _, err := m.StartFor(context.Background(), "dev-a", prov, ""); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("dev-a over capacity err = %v, want ErrTooManyPending", err)
	}
	// Host still has its full independent quota.
	for i := 0; i < maxPendingHost; i++ {
		if _, err := m.Start(context.Background(), prov, ""); err != nil {
			t.Fatalf("host start %d: %v", i, err)
		}
	}
	if _, err := m.Start(context.Background(), prov, ""); !errors.Is(err, ErrTooManyPending) {
		t.Fatalf("host over capacity err = %v, want ErrTooManyPending", err)
	}
}

func TestOwnerIsolationAndDeviceDiscardCancellation(t *testing.T) {
	m := New(nil)
	prov := &ownerTestProvider{id: "claude", pkce: true}
	hostH, err := m.StartFor(context.Background(), "", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	devAH, err := m.StartFor(context.Background(), "dev-a", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	// Starting dev-a's PKCE login must not evict the host's pending PKCE login.
	if _, _, done := m.OutcomeFor("", hostH.State, 0); done {
		t.Fatal("dev-a start evicted host PKCE login")
	}
	// dev-b cannot poll, discard, or complete host/dev-a's login.
	if _, err, done := m.OutcomeFor("dev-b", hostH.State, 0); !done || !errors.Is(err, ErrUnknown) {
		t.Fatalf("dev-b poll host = (%v, %v), want ErrUnknown", err, done)
	}
	if _, err := m.CompleteUnnamedForOwner(context.Background(), "dev-b", "claude", ""); !errors.Is(err, ErrUnknown) {
		t.Fatalf("dev-b unnamed callback = %v, want ErrUnknown", err)
	}
	m.DiscardFor("dev-b", devAH.State)
	if _, _, done := m.OutcomeFor("dev-a", devAH.State, 0); done {
		t.Fatal("dev-b discarded dev-a's login")
	}
	// dev-a completes its own unnamed PKCE callback; host's remains intact.
	if st, err := m.CompleteUnnamedForOwner(context.Background(), "dev-a", "claude", "code-a"); err != nil || st != devAH.State {
		t.Fatalf("dev-a complete = (%q, %v)", st, err)
	}
	if st, err := m.CompleteUnnamedForOwner(context.Background(), "", "claude", "code-host"); err != nil || st != hostH.State {
		t.Fatalf("host complete = (%q, %v)", st, err)
	}

	// Discarding a device flow cancels its background poller context.
	cancelled := make(chan struct{})
	devProv := &ownerTestProvider{
		id: "copilot",
		devicePoll: func(ctx context.Context) (store.Account, error) {
			<-ctx.Done()
			close(cancelled)
			return store.Account{}, ctx.Err()
		},
	}
	dh, err := m.StartDeviceFor(context.Background(), "dev-a", devProv, "")
	if err != nil {
		t.Fatal(err)
	}
	m.DiscardFor("dev-b", dh.State) // wrong owner: must not cancel
	select {
	case <-cancelled:
		t.Fatal("wrong owner cancelled device flow")
	default:
	}
	m.DiscardFor("dev-a", dh.State) // right owner: cancels poller
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("DiscardFor did not cancel device flow poller")
	}

	// Churning failed results on dev-b must never evict the host's completed result.
	googleProv := &ownerTestProvider{id: "google"}
	for i := 0; i < maxResultsPaired+maxResultsPerDevice+5; i++ {
		bh, err := m.StartFor(context.Background(), "dev-b", googleProv, "")
		if err != nil {
			t.Fatalf("churn start %d: %v", i, err)
		}
		_ = m.CompleteFor(context.Background(), "dev-b", bh.State, "code")
	}
	if _, err, done := m.OutcomeFor("", hostH.State, 0); !done || err != nil {
		t.Fatalf("dev-b result churn evicted host result: (%v, %v)", err, done)
	}

	// Retrying a PKCE login while at maxPendingPerDevice replaces its own slot cleanly.
	pkceProv := &ownerTestProvider{id: "codex", pkce: true}
	if _, err := m.StartFor(context.Background(), "dev-c", pkceProv, ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < maxPendingPerDevice-1; i++ {
		if _, err := m.StartFor(context.Background(), "dev-c", googleProv, ""); err != nil {
			t.Fatalf("fill dev-c %d: %v", i, err)
		}
	}
	if _, err := m.StartFor(context.Background(), "dev-c", pkceProv, ""); err != nil {
		t.Fatalf("retrying own PKCE login at capacity failed: %v", err)
	}
}

func TestDeviceDiscardRefusedOncePersisting(t *testing.T) {
	persistStarted := make(chan struct{})
	releasePersist := make(chan struct{})
	m := New(func(a *store.Account, _ string) error {
		close(persistStarted)
		<-releasePersist
		return nil
	})
	prov := &ownerTestProvider{
		id: "copilot",
		devicePoll: func(context.Context) (store.Account, error) {
			return store.Account{ID: "cop-1", Provider: "copilot", Email: "ok@example.com"}, nil
		},
	}
	h, err := m.StartDeviceFor(context.Background(), "dev-a", prov, "")
	if err != nil {
		t.Fatal(err)
	}
	<-persistStarted
	// Discard while persisting must not drop the account or result.
	m.DiscardFor("dev-a", h.State)
	close(releasePersist)
	acc, err, done := m.OutcomeFor("dev-a", h.State, 2*time.Second)
	if !done || err != nil || acc.Email != "ok@example.com" {
		t.Fatalf("outcome after persist-time discard = (%+v, %v, %v)", acc, err, done)
	}
}
