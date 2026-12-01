package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"switcher/internal/provider"
	"switcher/internal/quota"
	"switcher/internal/remote"
	"switcher/internal/store"
	"switcher/internal/usage"
)

type ratesRoundTrip func(*http.Request) (*http.Response, error)

func (f ratesRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// usageComputer is one Switcher with Claude Code logs of its own: a number
// of tokens, at a dollar per token.
func usageComputer(t *testing.T, name string, tokens int) (*API, *usage.Service) {
	t.Helper()
	config := t.TempDir()
	logs := filepath.Join(config, "projects")
	if err := os.Mkdir(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"sessionId":"%s-session","message":{"id":"%s-1","model":"fixture-model","usage":{"input_tokens":0,"output_tokens":%d}}}`+"\n",
		time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), name, name, tokens)
	if err := os.WriteFile(filepath.Join(logs, "session.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	// This computer's logs only; never the user's own.
	t.Setenv("CLAUDE_CONFIG_DIR", config)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("GROK_HOME", t.TempDir())
	rates := &http.Client{Transport: ratesRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"fixture-model":{"input_cost_per_token":1,"output_cost_per_token":1}}`))}, nil
	})}
	svc := usage.NewService(t.TempDir(), rates)
	if svc.Scan(30) == nil {
		t.Fatal("no scan")
	}
	api := &API{Usage: svc, MachineName: name}
	svc.SetIdentity(api.UsageIdentity)
	svc.SetOthers(api.UsageLedgers)
	return api, svc
}

// A host and the computers that use it all show the same usage: every
// computer's, added up. The host keeps a computer's usage while it is away,
// and a client shows the host's last numbers while the host is away.
func TestUsageIsCombinedAcrossHostAndClients(t *testing.T) {
	hostAPI, hostUsage := usageComputer(t, "k12", 100)
	hostAPI.UsageDevices = usage.OpenDeviceStore(filepath.Join(t.TempDir(), "usage-devices"))
	hostAPI.RemoteClient = remote.NewClient(t.TempDir(), "")
	mux := http.NewServeMux()
	hostAPI.Register(mux)
	host, err := remote.NewHost(t.TempDir(), 0, mux)
	if err != nil {
		t.Fatal(err)
	}
	host.Quiet = true
	t.Cleanup(host.Close)
	hostAPI.RemoteHost = host
	if err := host.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	pair := func(name string, tokens int) (*API, *usage.Service) {
		api, svc := usageComputer(t, name, tokens)
		code, err := host.NewPairingCode()
		if err != nil {
			t.Fatal(err)
		}
		api.RemoteClient = remote.NewClient(t.TempDir(), "")
		if _, err := api.RemoteClient.Connect(context.Background(), "127.0.0.1", host.Status().Port, code.Code, name); err != nil {
			t.Fatal(err)
		}
		return api, svc
	}
	laptopAPI, laptopUsage := pair("MacBook", 20)
	miniAPI, miniUsage := pair("Mini", 3)
	laptopAPI.syncUsage(context.Background())
	miniAPI.syncUsage(context.Background())
	laptopAPI.syncUsage(context.Background()) // now with Mini's too

	for name, svc := range map[string]*usage.Service{"k12": hostUsage, "MacBook": laptopUsage, "Mini": miniUsage} {
		s := svc.Get(30)
		if s.TotalTokens != 123 || s.TotalCost != 123 || s.Sessions != 3 || len(s.Devices) != 3 {
			t.Fatalf("%s sees tokens %d cost %v sessions %d devices %+v", name, s.TotalTokens, s.TotalCost, s.Sessions, s.Devices)
		}
		var this []string
		hosts := 0
		for _, d := range s.Devices {
			if d.This {
				this = append(this, d.Name)
			}
			if d.Host {
				hosts++
			}
		}
		if len(this) != 1 || this[0] != name || hosts != 1 {
			t.Fatalf("%s marks itself as %v, %d hosts: %+v", name, this, hosts, s.Devices)
		}
	}

	// The Usage page on a client says whose usage it adds up.
	w := httptest.NewRecorder()
	laptopAPI.handleUsage(w, httptest.NewRequest(http.MethodGet, "/api/tokens?days=30", nil))
	var answer struct {
		Summary usage.Summary  `json:"summary"`
		Sharing map[string]any `json:"sharing"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Summary.TotalTokens != 123 || answer.Sharing["host"] == nil || answer.Sharing["updated_ms"] == nil {
		t.Fatalf("the client's Usage answer: %v %s", err, w.Body.String())
	}

	// The host holds the Codex accounts: their day totals from OpenAI fill
	// every computer's Insights, the clients' through the host.
	hostAPI.CodexHistory = usage.OpenCodexHistory(filepath.Join(t.TempDir(), "codex-history.json"))
	hostAPI.CodexHistory.Merge("codex-a", map[string]int64{time.Now().AddDate(0, 0, -40).Format("2006-01-02"): 1000})
	if err := hostAPI.CodexHistory.Fetched(time.Now()); err != nil {
		t.Fatal(err)
	}
	// So does Insights, on every computer.
	for name, api := range map[string]*API{"k12": hostAPI, "MacBook": laptopAPI, "Mini": miniAPI} {
		w := httptest.NewRecorder()
		api.handleInsights(w, httptest.NewRequest(http.MethodGet, "/api/insights?range=all", nil))
		var answer struct {
			Insights usage.Insights `json:"insights"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil || answer.Insights.Totals.Tokens != 1123 || answer.Insights.ProfileTokens != 1000 || len(answer.Insights.Devices) != 3 || answer.Insights.Range != "all" {
			t.Fatalf("%s's Insights answer: %v %s", name, err, w.Body.String())
		}
	}

	// A paired computer may send only its own usage.
	stranger := httptest.NewRecorder()
	hostAPI.handleUsageDevice(stranger, httptest.NewRequest(http.MethodPut, "/api/tokens/device", strings.NewReader(`{}`)))
	if stranger.Code != http.StatusNotFound {
		t.Fatalf("this computer's own request was taken as a paired computer's: %d", stranger.Code)
	}

	// The Mini is away (its Switcher is not running): its usage still
	// counts on the host, and the MacBook keeps counting it.
	laptopAPI.syncUsage(context.Background())
	if s := laptopUsage.Get(30); s.TotalTokens != 123 {
		t.Fatalf("with the Mini away: %d tokens", s.TotalTokens)
	}
	// The Mini pairs again while its old pairing is still on the host, as
	// after an unpairing that never reached it: it keeps sending its usage,
	// counted once.
	oldMini := deviceNamed(t, host, "Mini")
	code, err := host.NewPairingCode()
	if err != nil {
		t.Fatal(err)
	}
	// The same Switcher: its secret carries over.
	secret, err := os.ReadFile(filepath.Join(miniAPI.RemoteClient.Dir(), "usage-secret.json"))
	if err != nil {
		t.Fatal(err)
	}
	againAPI, _ := usageComputer(t, "Mini", 3)
	againAPI.RemoteClient = remote.NewClient(t.TempDir(), "")
	if err := os.WriteFile(filepath.Join(againAPI.RemoteClient.Dir(), "usage-secret.json"), secret, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := againAPI.RemoteClient.Connect(context.Background(), "127.0.0.1", host.Status().Port, code.Code, "Mini"); err != nil {
		t.Fatal(err)
	}
	againAPI.syncUsage(context.Background())
	if sharing := againAPI.usageSharing(); sharing["error"] != nil {
		t.Fatalf("pairing again: %v", sharing)
	}
	if s := hostUsage.Get(30); s.TotalTokens != 123 || len(s.Devices) != 3 {
		t.Fatalf("after the Mini paired again: %d tokens, %+v", s.TotalTokens, s.Devices)
	}
	// The owner removes the Mini's pairings: its usage no longer counts.
	var minis []string
	for _, d := range host.Status().Devices {
		if d.Name == "Mini" {
			minis = append(minis, d.ID)
		}
	}
	if len(minis) != 2 || !slices.Contains(minis, oldMini) {
		t.Fatalf("the Mini's pairings: %v", minis)
	}
	for _, id := range minis {
		if err := host.Revoke(id); err != nil {
			t.Fatal(err)
		}
	}
	laptopAPI.syncUsage(context.Background())
	if s := laptopUsage.Get(30); s.TotalTokens != 120 || len(s.Devices) != 2 {
		t.Fatalf("after the Mini was removed: %d tokens", s.TotalTokens)
	}
	if s := hostUsage.Get(30); s.TotalTokens != 120 {
		t.Fatalf("the host still counts the removed Mini: %d tokens", s.TotalTokens)
	}
	// The removed Mini learns it at its next exchange: it counts only its
	// own usage, and says why.
	miniAPI.syncUsage(context.Background())
	if s := miniUsage.Get(30); s.TotalTokens != 3 || s.Devices != nil {
		t.Fatalf("the removed Mini: %d tokens, %+v", s.TotalTokens, s.Devices)
	}
	if sharing := miniAPI.usageSharing(); sharing["reason"] != "rejected" {
		t.Fatalf("the removed Mini does not say why: %v", sharing)
	}
	// The host goes away: the MacBook shows the host's last numbers.
	host.Close()
	laptopAPI.syncUsage(context.Background())
	if s := laptopUsage.Get(30); s.TotalTokens != 120 {
		t.Fatalf("with the host away: %d tokens", s.TotalTokens)
	}
	if sharing := laptopAPI.usageSharing(); sharing["error"] == nil {
		t.Fatalf("the failed exchange is not reported: %v", sharing)
	}
	// Kept on disk: after a restart of the MacBook's Switcher too.
	reopened := remote.NewClient(laptopAPI.RemoteClient.Dir(), "")
	if ledgers, at := reopened.UsageLedgers(); len(ledgers) != 2 || at.IsZero() {
		t.Fatalf("after a restart: %d ledgers, at %v", len(ledgers), at)
	}
	// A computer that stops sharing counts no computers paired with it.
	if err := host.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	if s := hostUsage.Get(30); s.TotalTokens != 100 || s.Devices != nil {
		t.Fatalf("a computer that stopped sharing: %d tokens, %+v", s.TotalTokens, s.Devices)
	}
}

func deviceNamed(t *testing.T, host *remote.Host, name string) string {
	t.Helper()
	for _, d := range host.Status().Devices {
		if d.Name == name {
			return d.ID
		}
	}
	t.Fatalf("no device %s", name)
	return ""
}

// A host from before usage was combined answers with not found: the client
// shows its own usage and says why.
func TestOlderHostLeavesUsageAlone(t *testing.T) {
	api, svc := usageComputer(t, "MacBook", 7)
	old := http.NewServeMux() // no usage routes
	host, err := remote.NewHost(t.TempDir(), 0, old)
	if err != nil {
		t.Fatal(err)
	}
	host.Quiet = true
	t.Cleanup(host.Close)
	_ = host.SetEnabled(true)
	code, _ := host.NewPairingCode()
	api.RemoteClient = remote.NewClient(t.TempDir(), "")
	if _, err := api.RemoteClient.Connect(context.Background(), "127.0.0.1", host.Status().Port, code.Code, "MacBook"); err != nil {
		t.Fatal(err)
	}
	api.syncUsage(context.Background())
	if s := svc.Get(30); s.TotalTokens != 7 || s.Devices != nil {
		t.Fatalf("own usage: %d tokens, devices %+v", s.TotalTokens, s.Devices)
	}
	if sharing := api.usageSharing(); sharing["error"] == nil || !strings.Contains(sharing["error"].(string), "update") {
		t.Fatalf("why is not said: %v", sharing)
	}
}

// A computer that pairs again exchanges at once, not at the next round: the
// host counts it only from its new pairing on.
func TestPairingAgainExchangesAtOnce(t *testing.T) {
	was := usageTick
	usageTick = 20 * time.Millisecond
	t.Cleanup(func() { usageTick = was })
	hostAPI, hostUsage := usageComputer(t, "k12", 100)
	hostAPI.UsageDevices = usage.OpenDeviceStore(filepath.Join(t.TempDir(), "usage-devices"))
	mux := http.NewServeMux()
	hostAPI.Register(mux)
	host, err := remote.NewHost(t.TempDir(), 0, mux)
	if err != nil {
		t.Fatal(err)
	}
	host.Quiet = true
	t.Cleanup(host.Close)
	hostAPI.RemoteHost = host
	if err := host.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	laptopAPI, _ := usageComputer(t, "MacBook", 20)
	laptopAPI.RemoteClient = remote.NewClient(t.TempDir(), "")
	connect := func() {
		code, err := host.NewPairingCode()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := laptopAPI.RemoteClient.Connect(context.Background(), "127.0.0.1", host.Status().Port, code.Code, "MacBook"); err != nil {
			t.Fatal(err)
		}
	}
	counts := func(tokens int64) bool {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if hostUsage.Get(30).TotalTokens == tokens {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	connect()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { laptopAPI.RunUsageSharing(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	if !counts(120) {
		t.Fatalf("the first pairing did not exchange: %d tokens", hostUsage.Get(30).TotalTokens)
	}
	old := deviceNamed(t, host, "MacBook")
	connect()
	if host.Paired(old) {
		if err := host.Revoke(old); err != nil {
			t.Fatal(err)
		}
	}
	if !counts(120) {
		t.Fatalf("pairing again did not exchange at once: %d tokens", hostUsage.Get(30).TotalTokens)
	}
}

// A pairing sends its usage one upload at a time; after the host kept one,
// not again within the minute, and that is told apart from an upload under
// way or tried a moment ago without being kept.
func TestUsageUploadsArePerPairing(t *testing.T) {
	var u usageUploaders
	now := time.Now()
	if u.begin("a", now) != uploadTaken || u.begin("a", now) != uploadBusy {
		t.Fatal("one pairing sent twice at once")
	}
	if u.begin("b", now) != uploadTaken {
		t.Fatal("one pairing's upload held another's up")
	}
	// Not kept: tried again shortly, never answered "recent".
	u.end("b", uploadFailed, now)
	if got := u.begin("b", now.Add(time.Second)); got != uploadBusy {
		t.Fatalf("a failed upload tried again at once: %v", got)
	}
	if got := u.begin("b", now.Add(usageTryEvery)); got != uploadTaken {
		t.Fatalf("a failed upload could not be tried again: %v", got)
	}
	// Refused for what it was: no sooner again than a kept one, and never
	// "recent".
	if u.begin("c", now) != uploadTaken {
		t.Fatal("a third pairing could not send")
	}
	u.end("c", uploadRefused, now)
	if got := u.begin("c", now.Add(usageTryEvery+time.Second)); got != uploadBusy {
		t.Fatalf("a refused upload tried again within the minute: %v", got)
	}
	if got := u.begin("c", now.Add(usageUploadEvery)); got != uploadTaken {
		t.Fatalf("a refused upload could not be tried again after the wait: %v", got)
	}
	// Kept: "recent" for the minute, then taken again.
	u.end("a", uploadKept, now)
	if got := u.begin("a", now.Add(time.Second)); got != uploadRecent {
		t.Fatalf("a kept upload sent again at once: %v", got)
	}
	if got := u.begin("a", now.Add(usageUploadEvery)); got != uploadTaken {
		t.Fatalf("a pairing could not send again after the wait: %v", got)
	}
}

// The host's answer is made once while nothing in it changes, and a large
// ledger is the one left out when not every one fits.
func TestTheUsageAnswerIsSharedAndFair(t *testing.T) {
	hostAPI, _ := usageComputer(t, "k12", 100)
	hostAPI.UsageDevices = usage.OpenDeviceStore(filepath.Join(t.TempDir(), "usage-devices"))
	mux := http.NewServeMux()
	hostAPI.Register(mux)
	host, err := remote.NewHost(t.TempDir(), 0, mux)
	if err != nil {
		t.Fatal(err)
	}
	host.Quiet = true
	t.Cleanup(host.Close)
	hostAPI.RemoteHost = host
	if err := host.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Small", "Big"} {
		code, err := host.NewPairingCode()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := remote.NewClient(t.TempDir(), "").Connect(context.Background(), "127.0.0.1", host.Status().Port, code.Code, name); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	ledger := func(entries int) *usage.Ledger {
		l := &usage.Ledger{}
		for i := 0; i < entries; i++ {
			l.Entries = append(l.Entries, usage.LedgerEntry{Quarter: now.Unix()/900 - int64(i), Provider: "claude", Model: "fixture-model", Records: 1})
		}
		return l
	}
	smallKey, bigKey := usage.DeviceKey(strings.Repeat("1", 32)), usage.DeviceKey(strings.Repeat("2", 32))
	// The big one sent last: the most recent, and still left out.
	if err := hostAPI.UsageDevices.Put(smallKey, deviceNamed(t, host, "Small"), "Small", ledger(5), host.Paired, now); err != nil {
		t.Fatal(err)
	}
	if err := hostAPI.UsageDevices.Put(bigKey, deviceNamed(t, host, "Big"), "Big", ledger(5000), host.Paired, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	was := usageAnswerLimit
	usageAnswerLimit = 64 << 10
	t.Cleanup(func() { usageAnswerLimit = was })
	answerNow := func() []byte {
		body, err := hostAPI.usageLedgersAnswer(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	first := answerNow()
	second := answerNow()
	if &first[0] != &second[0] {
		t.Fatal("the same answer was made twice")
	}
	var answer struct {
		Devices usage.DeviceLedgers `json:"devices"`
	}
	if err := json.Unmarshal(first, &answer); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, d := range answer.Devices {
		keys = append(keys, d.Key)
	}
	if len(keys) != 2 || !answer.Devices[0].Host || keys[1] != smallKey {
		t.Fatalf("the answer holds %v", keys)
	}
	// A change makes a new one.
	if err := hostAPI.UsageDevices.Put(smallKey, deviceNamed(t, host, "Small"), "Small", ledger(6), host.Paired, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if third := answerNow(); &third[0] == &first[0] {
		t.Fatal("a changed answer was not made again")
	}
}

// Usage sent again within the minute is kept from the last time: the
// exchange still brings everyone's, says nothing went wrong, and comes back
// in a minute rather than five.
func TestUsageSentAgainSoonIsNoFailure(t *testing.T) {
	hostAPI, _ := usageComputer(t, "k12", 100)
	hostAPI.UsageDevices = usage.OpenDeviceStore(filepath.Join(t.TempDir(), "usage-devices"))
	mux := http.NewServeMux()
	hostAPI.Register(mux)
	host, err := remote.NewHost(t.TempDir(), 0, mux)
	if err != nil {
		t.Fatal(err)
	}
	host.Quiet = true
	t.Cleanup(host.Close)
	hostAPI.RemoteHost = host
	if err := host.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	laptopAPI, laptopUsage := usageComputer(t, "MacBook", 20)
	code, err := host.NewPairingCode()
	if err != nil {
		t.Fatal(err)
	}
	laptopAPI.RemoteClient = remote.NewClient(t.TempDir(), "")
	if _, err := laptopAPI.RemoteClient.Connect(context.Background(), "127.0.0.1", host.Status().Port, code.Code, "MacBook"); err != nil {
		t.Fatal(err)
	}
	laptopAPI.syncUsage(context.Background())
	laptopAPI.syncUsage(context.Background())
	laptopAPI.usageShare.mu.Lock()
	err, wait := laptopAPI.usageShare.err, laptopAPI.usageWaitLocked(usageSyncEvery)
	laptopAPI.usageShare.mu.Unlock()
	if !errors.Is(err, remote.ErrUsageSentRecently) || wait != usageRetry {
		t.Fatalf("sent again at once: %v, next in %v", err, wait)
	}
	if sharing := laptopAPI.usageSharing(); sharing["error"] != nil {
		t.Fatalf("shown as a failure: %v", sharing)
	}
	if s := laptopUsage.Get(30); s.TotalTokens != 120 {
		t.Fatalf("the others' usage did not come: %d", s.TotalTokens)
	}
}

// A request that stops waiting for the answer being made makes none.
func TestAnAnswerIsNotMadeForWhoeverLeft(t *testing.T) {
	a := &API{}
	a.usageAnswer.init()
	a.usageAnswer.lock <- struct{}{}
	defer func() { <-a.usageAnswer.lock }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := a.usageLedgersAnswer(ctx); err == nil {
		t.Fatal("an answer was made after the request left")
	}
}

// A ledger replaced under the same key, in the same millisecond, by a
// computer that pairs twice with one name, is encoded again and measured as
// it is: every answer stays whole JSON and nothing panics. (Found by a review;
// only a hostile pair of pairings could bring it about.)
func TestAnAnswerMeasuresWhatItHolds(t *testing.T) {
	hostAPI, _ := usageComputer(t, "k12", 100)
	hostAPI.UsageDevices = usage.OpenDeviceStore(filepath.Join(t.TempDir(), "usage-devices"))
	hostAPI.RemoteClient = remote.NewClient(t.TempDir(), "")
	host, err := remote.NewHost(t.TempDir(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	host.Quiet = true
	t.Cleanup(host.Close)
	hostAPI.RemoteHost = host
	if err := host.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	pair := func(name string) string {
		code, err := host.NewPairingCode()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := remote.NewClient(t.TempDir(), "").Connect(context.Background(), "127.0.0.1", host.Status().Port, code.Code, name); err != nil {
			t.Fatal(err)
		}
		ds := host.Status().Devices
		return ds[len(ds)-1].ID
	}
	devA, devB, devS, devZ := pair("X"), pair("X"), pair("S"), pair("Z")
	base := time.Now().Add(-time.Hour)
	q := base.Unix() / 900
	ledger := func(n int) *usage.Ledger {
		entries := ""
		for i := 0; i < n; i++ {
			if i > 0 {
				entries += ","
			}
			entries += fmt.Sprintf(`[%d,"claude","m",[%d,0,0,0,0],0,0,1,0]`, q-int64(i), 1000+i)
		}
		var l usage.Ledger
		if err := json.Unmarshal([]byte(`{"entries":[`+entries+`],"sessions":[],"scanned_at_ms":0}`), &l); err != nil {
			t.Fatal(err)
		}
		return &l
	}
	ctx := context.Background()
	hostAPI.usageAnswer.init()
	body0, err := hostAPI.usageLedgersAnswer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	keyK := usage.DeviceKey("0123456789abcdef0123456789abcdef")
	keyS := usage.DeviceKey("fedcba9876543210fedcba9876543210")
	keyZ := usage.DeviceKey("00000000000000001111111111111111")
	T := time.Now()
	// S: small ledger, sorted before K.
	if err := hostAPI.UsageDevices.Put(keyS, devS, "S", ledger(1), host.Paired, T); err != nil {
		t.Fatal(err)
	}
	// K from A: a larger ledger (20 entries).
	if err := hostAPI.UsageDevices.Put(keyK, devA, "X", ledger(20), host.Paired, T); err != nil {
		t.Fatal(err)
	}
	devices, _ := hostAPI.UsageDevices.LedgersAt(host.Paired)
	size := map[string]int{}
	for _, d := range devices {
		raw, _ := json.Marshal(d)
		size[d.Key] = len(raw)
	}
	// The answer fits the host's own part and K, but not S as well.
	old := usageAnswerLimit
	usageAnswerLimit = len(body0) + size[keyK] + 1
	t.Cleanup(func() { usageAnswerLimit = old })
	body1, err := hostAPI.usageLedgersAnswer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(body1) {
		t.Fatalf("answer 1 is not JSON:\n%s", body1)
	}
	// The same key from pairing B, same millisecond, same name, a smaller
	// ledger (2 entries).
	if err := hostAPI.UsageDevices.Put(keyK, devB, "X", ledger(2), host.Paired, T); err != nil {
		t.Fatal(err)
	}
	// S's pairing goes: room for K now.
	if err := host.Revoke(devS); err != nil {
		t.Fatal(err)
	}
	var body2 []byte
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("answer 2 panicked: %v", r)
			}
		}()
		body2, err = hostAPI.usageLedgersAnswer(ctx)
	}()
	if body2 == nil {
		return
	}
	if !json.Valid(body2) {
		t.Fatalf("answer 2 is not JSON:\n%s", body2)
	}
	// Any other change: K's part is reused from the cache.
	if err := hostAPI.UsageDevices.Put(keyZ, devZ, "Z", ledger(1), host.Paired, T.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	usageAnswerLimit = old
	var body3 []byte
	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("answer 3 panicked: %v", r)
			}
		}()
		body3, err = hostAPI.usageLedgersAnswer(ctx)
	}()
	if body3 == nil || !json.Valid(body3) {
		t.Fatalf("answer 3 is not JSON:\n%s", body3)
	}
}

// The limits endpoint names the accounts there are and reports their pool.
func TestInsightLimitsReportsThePool(t *testing.T) {
	st := store.New(t.TempDir())
	for _, a := range []store.Account{
		{ID: "claude-a", Provider: "claude", Email: "work@example.com"},
		{ID: "claude-b", Provider: "claude", Email: "home@example.com"},
	} {
		if err := st.Save(a); err != nil {
			t.Fatal(err)
		}
	}
	log := quota.Open(filepath.Join(t.TempDir(), "quota-history.json"))
	log.Usage("claude-a", []quota.Window{{Label: "Weekly", Used: 30}})
	log.Usage("claude-b", []quota.Window{{Label: "Weekly", Used: 90}})
	api := &API{Store: st, Quota: log}
	w := httptest.NewRecorder()
	api.handleInsightLimits(w, httptest.NewRequest(http.MethodGet, "/api/insights/limits?days=30&burn=6", nil))
	var rep quota.Report
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &rep) != nil || rep.Days != 30 || rep.BurnHours != 6 {
		t.Fatalf("answer %d %s", w.Code, w.Body.String())
	}
	if len(rep.Pools) != 1 || rep.Pools[0].Remaining != 80 || rep.Pools[0].Capacity != 200 || len(rep.Accounts) != 2 || rep.Accounts[0].Name == "" {
		t.Fatalf("report: %s", w.Body.String())
	}
}

type fakeCodexProfile struct{ calls int }

func (f *fakeCodexProfile) ProfileDays(ctx context.Context, a store.Account) ([]provider.DayTokens, error) {
	f.calls++
	if a.ID == "codex-b" {
		return nil, errors.New("refused")
	}
	return []provider.DayTokens{{Day: "2026-06-01", Tokens: 9000}}, nil
}

// The Switcher that holds the accounts reads each Codex account's day
// totals, keeps them, and does not read again right away.
func TestCodexHistoryIsReadFromTheAccounts(t *testing.T) {
	st := store.New(t.TempDir())
	for _, a := range []store.Account{{ID: "codex-a", Provider: "codex"}, {ID: "codex-b", Provider: "codex"}, {ID: "claude-a", Provider: "claude"}} {
		if err := st.Save(a); err != nil {
			t.Fatal(err)
		}
	}
	fake := &fakeCodexProfile{}
	path := filepath.Join(t.TempDir(), "codex-history.json")
	api := &API{Store: st, CodexHistory: usage.OpenCodexHistory(path), codexProfileForTest: fake}
	read := func() map[string]int64 {
		w := httptest.NewRecorder()
		api.handleCodexDays(w, httptest.NewRequest(http.MethodGet, "/api/insights/codex-days", nil))
		var answer struct {
			Days map[string]int64 `json:"days"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		return answer.Days
	}
	read()
	deadline := time.Now().Add(5 * time.Second)
	for len(read()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if days := read(); days["2026-06-01"] != 9000 {
		t.Fatalf("days %+v", days)
	}
	// The days are in memory as each account is read; the file is written
	// once the whole read ends, so wait for it as well.
	var again map[string]int64
	for again, _ = usage.OpenCodexHistory(path).Days(); again["2026-06-01"] != 9000 && time.Now().Before(deadline); again, _ = usage.OpenCodexHistory(path).Days() {
		time.Sleep(20 * time.Millisecond)
	}
	if again["2026-06-01"] != 9000 {
		t.Fatalf("not kept: %+v", again)
	}
}
