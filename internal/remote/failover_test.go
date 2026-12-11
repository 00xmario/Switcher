package remote

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// gate stands between a client and its host and can stop answering, as a
// host does when it sleeps or leaves the network.
type gate struct {
	ln    net.Listener
	down  atomic.Bool
	mu    sync.Mutex
	conns []net.Conn
}

func newGate(t *testing.T, hostPort int) *gate {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &gate{ln: ln}
	t.Cleanup(func() { ln.Close(); g.cut() })
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			if g.down.Load() {
				in.Close()
				continue
			}
			out, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(hostPort)))
			if err != nil {
				in.Close()
				continue
			}
			g.mu.Lock()
			g.conns = append(g.conns, in, out)
			g.mu.Unlock()
			go func() { io.Copy(out, in); out.Close() }()
			go func() { io.Copy(in, out); in.Close() }()
		}
	}()
	return g
}

func (g *gate) port() int { return g.ln.Addr().(*net.TCPAddr).Port }

// cut drops every connection through the gate.
func (g *gate) cut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.conns {
		c.Close()
	}
	g.conns = nil
}

func shortFailover(t *testing.T) {
	t.Helper()
	after, every := failoverAfter, hostProbeEvery
	failoverAfter, hostProbeEvery = 60*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { failoverAfter, hostProbeEvery = after, every })
}

// watch runs the client's watch until the test ends, and waits for it to
// stop before the test's timings are put back.
func watch(t *testing.T, client *Client) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); client.Watch(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A host that stops answering is left for this computer's own accounts by
// itself, and used again by itself once it answers: nothing to click either
// way, and the pairing stays.
func TestAHostThatStopsAnsweringIsLeftAndFoundAgain(t *testing.T) {
	shortFailover(t)
	host, err := NewHost(t.TempDir(), 0, hostMux(t))
	if err != nil {
		t.Fatal(err)
	}
	host.Quiet = true
	t.Cleanup(host.Close)
	if err := host.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	g := newGate(t, host.Status().Port)
	code, err := host.NewPairingCode()
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(t.TempDir(), "client-key")
	if _, err := client.Connect(context.Background(), "127.0.0.1", g.port(), strings.ToLower(code.Code), "Laptop"); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var changes []bool
	client.OnChange(func(connected bool) { mu.Lock(); changes = append(changes, connected); mu.Unlock() })
	local := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "local "+r.URL.Path) })
	handler := client.Middleware(func(*http.Request) map[string]any { return nil }, local)
	serve := func(path string) string {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(`{}`)))
		return w.Body.String()
	}
	watch(t, client)

	if got := serve("/api/accounts/x/activate"); strings.HasPrefix(got, "local") {
		t.Fatalf("with the host up, the request stayed here: %q", got)
	}

	g.down.Store(true)
	g.cut()
	waitFor(t, "failover", func() bool { return client.Status().Away })
	if client.Connected() || !client.Paired() || client.Status().LocalOnly || !client.UsesHostByChoice() {
		t.Fatalf("away: connected=%v paired=%v status=%+v", client.Connected(), client.Paired(), client.Status())
	}
	if got := serve("/api/accounts/x/activate"); got != "local /api/accounts/x/activate" {
		t.Fatalf("away from the host, a request went elsewhere: %q", got)
	}

	g.down.Store(false)
	waitFor(t, "the host again", func() bool { return client.Connected() })
	if s := client.Status(); s.Away || !s.Reachable {
		t.Fatalf("back: %+v", s)
	}
	if got := serve("/api/accounts/x/activate"); strings.HasPrefix(got, "local") {
		t.Fatalf("back on the host, the request stayed here: %q", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(changes) != 3 || !changes[0] || changes[1] || !changes[2] {
		t.Fatalf("changes = %v, want [true false true]", changes)
	}
}

// Working without the host by choice is not touched by the watch: it stays
// local while the host answers, and a host that went away does not turn it
// back on.
func TestWorkingWithoutTheHostIsLeftAlone(t *testing.T) {
	shortFailover(t)
	_, client := pairedPair(t)
	if _, err := client.SetLocalOnly(true); err != nil {
		t.Fatal(err)
	}
	watch(t, client)
	time.Sleep(150 * time.Millisecond)
	if s := client.Status(); client.Connected() || s.Away || !s.LocalOnly {
		t.Fatalf("local only after watching: connected=%v %+v", client.Connected(), s)
	}
}

// A request its caller cancels says nothing about the host.
func TestACanceledRequestDoesNotCountAgainstTheHost(t *testing.T) {
	shortFailover(t)
	_, client := pairedPair(t)
	for i := 0; i < 5; i++ {
		client.note(context.Canceled)
		time.Sleep(20 * time.Millisecond)
	}
	if s := client.Status(); s.Away || !client.Connected() {
		t.Fatalf("canceled requests failed the host over: %+v", s)
	}
}

// A host that answers but no longer accepts this device is not "away":
// working alone would hide that the cure is pairing again.
func TestARefusingHostIsNotTakenForAway(t *testing.T) {
	shortFailover(t)
	host, client := pairedPair(t)
	if err := host.Revoke(host.Status().Devices[0].ID); err != nil {
		t.Fatal(err)
	}
	watch(t, client)
	time.Sleep(300 * time.Millisecond)
	if s := client.Status(); s.Away || !strings.Contains(s.Error, "pair again") {
		t.Fatalf("refused: %+v", s)
	}
}

// A host that answers its check stays in use, even when other requests to
// it fail: one check decides both ways, so the client never flaps.
func TestFailingRequestsAloneDoNotLeaveAnAnsweringHost(t *testing.T) {
	shortFailover(t)
	_, client := pairedPair(t)
	watch(t, client)
	for i := 0; i < 15; i++ {
		client.note(errors.New("the host answered 500"))
		time.Sleep(20 * time.Millisecond)
	}
	if s := client.Status(); s.Away || !client.Connected() {
		t.Fatalf("left an answering host: %+v", s)
	}
}
