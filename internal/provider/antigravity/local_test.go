package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIngestStatusLineValidAndPreservesEmptyTicks(t *testing.T) {
	cfg := t.TempDir()
	now := time.Unix(1_760_000_000, 0).UTC()

	payload := `{
		"product": "antigravity",
		"email": " user@example.com\n\u0000 ",
		"plan_tier": "Ultra",
		"version": "1.2.3\t",
		"quota": {
			"gemini-weekly": {"remaining_fraction": 0.75, "reset_time": "2026-12-01T00:00:00Z"},
			"gemini-5h": {"remaining_fraction": 0.5, "reset_in_seconds": 3600},
			"3p-weekly": {"remaining_fraction": 0.004, "reset_in_seconds": 7200},
			"disabled-bucket": {"remaining_fraction": 0.9, "disabled": true},
			"bad-range": {"remaining_fraction": 1.5},
			"negative-range": {"remaining_fraction": -0.1}
		}
	}`
	snap, err := IngestStatusLine(strings.NewReader(payload), cfg, now)
	if err != nil {
		t.Fatalf("IngestStatusLine failed: %v", err)
	}
	if snap.Email != "user@example.com" {
		t.Fatalf("Email = %q, want sanitized email", snap.Email)
	}
	if snap.Plan != "google_ai_ultra" {
		t.Fatalf("Plan = %q, want google_ai_ultra", snap.Plan)
	}
	if snap.CLIVersion != "1.2.3" {
		t.Fatalf("CLIVersion = %q, want 1.2.3", snap.CLIVersion)
	}
	if len(snap.Windows) != 3 {
		t.Fatalf("len(Windows) = %d, want 3: %+v", len(snap.Windows), snap.Windows)
	}
	// Deterministic bucket order: gemini-5h, gemini-weekly, 3p-weekly.
	if snap.Windows[0].Label != "Gemini 5-hour" || snap.Windows[0].UsedPercent != 50 || snap.Windows[0].ResetsAt != now.Unix()+3600 {
		t.Fatalf("window[0] = %+v", snap.Windows[0])
	}
	if snap.Windows[1].Label != "Gemini weekly" || snap.Windows[1].UsedPercent != 25 {
		t.Fatalf("window[1] = %+v", snap.Windows[1])
	}
	// Non-zero remaining fraction clamps used_percent to at most 99%.
	if snap.Windows[2].Label != "Claude & GPT weekly" || snap.Windows[2].UsedPercent != 99 {
		t.Fatalf("window[2] = %+v", snap.Windows[2])
	}

	// Empty startup tick for the same account preserves cached windows and timestamp.
	later := now.Add(5 * time.Minute)
	emptyTick := `{"product":"antigravity","email":"user@example.com","quota":{}}`
	snap2, err := IngestStatusLine(strings.NewReader(emptyTick), cfg, later)
	if err != nil {
		t.Fatalf("empty tick failed: %v", err)
	}
	if len(snap2.Windows) != 3 || snap2.Plan != "google_ai_ultra" || snap2.UpdatedAt != now.Unix() {
		t.Fatalf("expected preserved windows/plan/timestamp on empty tick, got %+v", snap2)
	}

	// Empty tick for a DIFFERENT account must not inherit the old account's windows.
	otherTick := `{"product":"antigravity","email":"other@example.com","quota":{}}`
	snap3, err := IngestStatusLine(strings.NewReader(otherTick), cfg, later)
	if err != nil {
		t.Fatalf("other account tick failed: %v", err)
	}
	if len(snap3.Windows) != 0 || snap3.Email != "other@example.com" {
		t.Fatalf("expected clean slate for different account, got %+v", snap3)
	}
}

func TestIngestStatusLineRejectsInvalidInputs(t *testing.T) {
	cfg := t.TempDir()
	now := time.Now()

	if _, err := IngestStatusLine(strings.NewReader(""), cfg, now); err == nil {
		t.Fatal("expected error for empty payload")
	}
	if _, err := IngestStatusLine(bytes.NewReader(bytes.Repeat([]byte("a"), maxStatusLineBytes+10)), cfg, now); err == nil {
		t.Fatal("expected error for oversized payload")
	}
	if _, err := IngestStatusLine(strings.NewReader(`{"product":"other-cli","email":"a@b.c"}`), cfg, now); err == nil {
		t.Fatal("expected error for wrong product")
	}
	if _, err := IngestStatusLine(strings.NewReader(`not json`), cfg, now); err == nil {
		t.Fatal("expected error for invalid JSON")
	}

	// Symlink destination must be refused.
	target := filepath.Join(cfg, "real.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(cfg, snapshotFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := IngestStatusLine(strings.NewReader(`{"product":"antigravity","email":"a@b.c"}`), cfg, now); err == nil {
		t.Fatal("expected error when snapshot path is a symlink")
	}
}

func TestLocalManagerHookLifecycle(t *testing.T) {
	cfg := t.TempDir()
	home := t.TempDir()
	exe := "/opt/my path/switcher"
	m := NewLocalManager(cfg, home, exe, func(context.Context) (string, error) {
		return "signed-in@example.com", nil
	})
	m.lookPath = func(string) (string, error) { return "", errors.New("not found") }

	// Seed an existing settings.json with unrelated keys.
	settingsPath := m.SettingsPath()
	if err := os.MkdirAll(filepath.Dir(settingsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	initial := `{"theme":"dark","telemetry":false}`
	if err := os.WriteFile(settingsPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := m.InstallHook(); err != nil {
		t.Fatalf("InstallHook failed: %v", err)
	}
	installed, existingOther, err := m.HookStatus()
	if err != nil || !installed || existingOther {
		t.Fatalf("HookStatus = (%v, %v, %v), want (true, false, nil)", installed, existingOther, err)
	}

	// Verify original settings were backed up and unrelated keys preserved.
	if _, err := os.Stat(m.backupPath()); err != nil {
		t.Fatalf("expected backup file: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["theme"] != "dark" || doc["telemetry"] != false {
		t.Fatalf("unrelated keys lost: %+v", doc)
	}
	sl, _ := doc["statusLine"].(map[string]any)
	if sl["command"] != "'/opt/my path/switcher' antigravity-statusline" || sl["stack_with_default"] != true {
		t.Fatalf("unexpected statusLine config: %+v", sl)
	}

	// Uninstall removes Switcher's statusLine and keeps unrelated keys.
	if err := m.UninstallHook(); err != nil {
		t.Fatalf("UninstallHook failed: %v", err)
	}
	installed, existingOther, err = m.HookStatus()
	if err != nil || installed || existingOther {
		t.Fatalf("HookStatus after uninstall = (%v, %v, %v), want (false, false, nil)", installed, existingOther, err)
	}
	raw, _ = os.ReadFile(settingsPath)
	doc = nil
	_ = json.Unmarshal(raw, &doc)
	if _, has := doc["statusLine"]; has {
		t.Fatal("expected statusLine to be removed on uninstall")
	}
	if doc["theme"] != "dark" {
		t.Fatalf("unrelated keys lost on uninstall: %+v", doc)
	}

	// Custom user statusLine must never be overwritten or uninstalled.
	custom := `{"theme":"dark","statusLine":{"type":"command","command":"/usr/local/bin/my-statusline"}}`
	if err := os.WriteFile(settingsPath, []byte(custom), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.InstallHook(); !errors.Is(err, ErrExistingStatusLine) {
		t.Fatalf("expected ErrExistingStatusLine, got %v", err)
	}
	installed, existingOther, err = m.HookStatus()
	if err != nil || installed || !existingOther {
		t.Fatalf("HookStatus with custom = (%v, %v, %v), want (false, true, nil)", installed, existingOther, err)
	}
	if err := m.UninstallHook(); err != nil {
		t.Fatalf("UninstallHook with custom failed: %v", err)
	}
	after, _ := os.ReadFile(settingsPath)
	if !strings.Contains(string(after), "/usr/local/bin/my-statusline") {
		t.Fatal("UninstallHook must not remove user's custom statusLine")
	}

	// Non-object statusLine must also be preserved (ErrExistingStatusLine).
	if err := os.WriteFile(settingsPath, []byte(`{"statusLine":"custom-string"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.InstallHook(); !errors.Is(err, ErrExistingStatusLine) {
		t.Fatalf("expected ErrExistingStatusLine for non-object statusLine, got %v", err)
	}
	_, existingOther, _ = m.HookStatus()
	if !existingOther {
		t.Fatal("expected existingOther=true for non-object statusLine")
	}

	// Symlink settings.json must be rejected.
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "elsewhere.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, settingsPath); err != nil {
		t.Fatal(err)
	}
	if err := m.InstallHook(); err == nil {
		t.Fatal("expected symlink settings.json to be rejected")
	}

	// Relative intra-root symlink settings.json must also be rejected.
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../elsewhere.json", settingsPath); err != nil {
		t.Fatal(err)
	}
	if err := m.InstallHook(); err == nil {
		t.Fatal("expected relative intra-root symlink settings.json to be rejected")
	}

	// JSON null in settings.json must not panic.
	if err := os.Remove(settingsPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, []byte("null"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.InstallHook(); err != nil {
		t.Fatalf("InstallHook on JSON null failed: %v", err)
	}

	// Custom wrapper piping to switcher antigravity-statusline must NOT be matched as Switcher-owned.
	pipeCustom := `{"statusLine":{"type":"command","command":"tee >(switcher antigravity-statusline) | /usr/local/bin/my-sl.sh"}}`
	if err := os.WriteFile(settingsPath, []byte(pipeCustom), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.InstallHook(); !errors.Is(err, ErrExistingStatusLine) {
		t.Fatalf("expected ErrExistingStatusLine for piped custom script, got %v", err)
	}
	if err := m.UninstallHook(); err != nil {
		t.Fatalf("UninstallHook failed: %v", err)
	}
	afterPipe, _ := os.ReadFile(settingsPath)
	if !strings.Contains(string(afterPipe), "my-sl.sh") {
		t.Fatal("UninstallHook must preserve custom wrapper piping into switcher antigravity-statusline")
	}

	// Parent-directory symlink (~/.gemini -> elsewhere) must be rejected.
	if err := os.RemoveAll(filepath.Join(home, ".gemini")); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(home, ".gemini")); err != nil {
		t.Fatal(err)
	}
	if err := m.InstallHook(); err == nil {
		t.Fatal("expected symlink parent directory to be rejected")
	}
}

func TestIsSwitcherStatusLineCommandStrict(t *testing.T) {
	shouldMatch := []string{
		"'/usr/local/bin/switcher' antigravity-statusline",
		"'/opt/my path/switcher' antigravity-statusline",
		"/opt/homebrew/bin/switcher antigravity-statusline",
		"switcher antigravity-statusline",
		"'/usr/local/bin/switcher-tailnet-1.45.0' antigravity-statusline",
	}
	for _, cmd := range shouldMatch {
		if !isSwitcherStatusLineCommand(cmd) {
			t.Errorf("expected match for %q", cmd)
		}
	}
	shouldNotMatch := []string{
		"",
		"tee >(switcher antigravity-statusline) | my-statusline.sh",
		"switcher antigravity-statusline | cat",
		"switcher antigravity-statusline && echo hi",
		"switcher antigravity-statusline; rm -rf /",
		"/usr/local/bin/my-antigravity-statusline",
		"mytool antigravity-statusline",
		"switcher antigravity-statusline --extra",
	}
	for _, cmd := range shouldNotMatch {
		if isSwitcherStatusLineCommand(cmd) {
			t.Errorf("expected NO match for %q", cmd)
		}
	}
}

func TestCleanShortRuneSafeAndBidiStripped(t *testing.T) {
	got := cleanShort("héllo\u202eworld", 6)
	if got != "héllow" {
		t.Fatalf("cleanShort = %q, want %q", got, "héllow")
	}
}

func TestLocalManagerSyncIfStaleSingleFlightAndBackoff(t *testing.T) {
	cfg := t.TempDir()
	home := t.TempDir()
	m := NewLocalManager(cfg, home, "/usr/bin/switcher", nil)

	calls := 0
	started := make(chan struct{})
	release := make(chan struct{})
	m.SetSyncRunner(func(ctx context.Context) (bool, error) {
		calls++
		if calls == 1 {
			close(started)
			<-release
		}
		_, err := IngestStatusLine(strings.NewReader(`{
			"product":"antigravity",
			"email":"sync@example.com",
			"quota":{"gemini-5h":{"remaining_fraction":0.7,"reset_in_seconds":1800}}
		}`), cfg, time.Now().UTC())
		return err == nil, err
	})

	// Two concurrent SyncNow calls must coalesce into one runner invocation.
	done1 := make(chan bool, 1)
	go func() {
		u, err := m.SyncNow(context.Background())
		if err != nil {
			t.Errorf("sync 1 error: %v", err)
		}
		done1 <- u
	}()
	<-started
	if !m.Syncing() {
		t.Fatal("expected Syncing() == true while runner is active")
	}
	// Acquire a second caller synchronously before releasing the first flight
	// so the test does not depend on OS goroutine scheduling order.
	f2, started2, cooldownErr := m.acquireSyncFlight()
	if started2 || cooldownErr != nil || f2 == nil {
		t.Fatalf("expected second caller to attach to active flight, got started=%v err=%v flight=%v", started2, cooldownErr, f2)
	}
	close(release)
	<-f2.done
	if !<-done1 || !f2.updated || f2.err != nil {
		t.Fatalf("expected both coalesced callers to observe updated=true (f2.updated=%v f2.err=%v)", f2.updated, f2.err)
	}
	if calls != 1 {
		t.Fatalf("expected 1 single-flight call, got %d", calls)
	}

	// Fresh snapshot must make SyncIfStale a 0-call no-op.
	updated, err := m.SyncIfStale(context.Background(), 5*time.Minute)
	if err != nil || updated || calls != 1 {
		t.Fatalf("SyncIfStale with fresh snapshot = (%v, %v), calls=%d", updated, err, calls)
	}

	// Failure triggers backoff for SyncIfStale.
	m2 := NewLocalManager(t.TempDir(), home, "/usr/bin/switcher", nil)
	failCalls := 0
	m2.SetSyncRunner(func(ctx context.Context) (bool, error) {
		failCalls++
		return false, errors.New("agy not signed in")
	})
	if _, err := m2.SyncIfStale(context.Background(), 5*time.Minute); err == nil {
		t.Fatal("expected error from failing sync runner")
	}
	if _, err := m2.SyncIfStale(context.Background(), 5*time.Minute); err != nil || failCalls != 1 {
		t.Fatalf("expected backoff to suppress second SyncIfStale, failCalls=%d err=%v", failCalls, err)
	}

	// ensureTermEnv appends TERM when missing and preserves existing TERM.
	withTerm := ensureTermEnv([]string{"HOME=/tmp"})
	if len(withTerm) != 2 || withTerm[1] != "TERM=xterm-256color" {
		t.Fatalf("ensureTermEnv missing TERM = %v", withTerm)
	}
	kept := ensureTermEnv([]string{"TERM=vt100"})
	if len(kept) != 1 || kept[0] != "TERM=vt100" {
		t.Fatalf("ensureTermEnv existing TERM = %v", kept)
	}
}

func TestLocalManagerSnapshotCachingAndStatus(t *testing.T) {
	cfg := t.TempDir()
	home := t.TempDir()
	calls := 0
	m := NewLocalManager(cfg, home, "/usr/bin/switcher", func(context.Context) (string, error) {
		calls++
		return "alice@example.com", nil
	})
	m.lookPath = func(name string) (string, error) {
		if name == "agy" {
			return "/usr/local/bin/agy", nil
		}
		return "", errors.New("not found")
	}

	now := time.Now().UTC()
	if _, err := IngestStatusLine(strings.NewReader(`{"product":"antigravity","email":"alice@example.com","plan_tier":"Pro","quota":{"gemini-5h":{"remaining_fraction":0.8,"reset_in_seconds":1800}}}`), cfg, now); err != nil {
		t.Fatal(err)
	}
	snap1, ok := m.ReadSnapshot()
	if !ok || len(snap1.Windows) != 1 || snap1.Windows[0].UsedPercent != 20 {
		t.Fatalf("snap1 = %+v, ok=%v", snap1, ok)
	}
	snap2, ok := m.ReadSnapshot()
	if !ok || snap2.UpdatedAt != snap1.UpdatedAt {
		t.Fatalf("cached read mismatch: %+v", snap2)
	}

	st := m.Status(context.Background(), "", true, "")
	if st.Mode != ModeLocal || !st.Enabled || st.DetectedEmail != "alice@example.com" || !st.AGYInstalled || !st.HasQuota {
		t.Fatalf("unexpected LocalStatus: %+v", st)
	}
	// Second call within TTL must reuse cached email detection.
	_ = m.DetectEmail(context.Background())
	if calls != 1 {
		t.Fatalf("DetectEmail called appLogin %d times within TTL, want 1", calls)
	}
	m.InvalidateDetection()
	_ = m.DetectEmail(context.Background())
	if calls != 2 {
		t.Fatalf("DetectEmail after InvalidateDetection called appLogin %d times, want 2", calls)
	}
}
