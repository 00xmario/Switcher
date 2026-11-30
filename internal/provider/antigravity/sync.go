package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	// DefaultAutoSyncInterval is how often Switcher refreshes Antigravity quota
	// via the official agy CLI when no interactive agy session has already
	// pushed a fresher snapshot.
	DefaultAutoSyncInterval = 5 * time.Minute

	syncManualCooldown = 10 * time.Second
	syncFailureBackoff = 2 * time.Minute
	syncMaxDuration    = 15 * time.Second
	syncPollInterval   = 150 * time.Millisecond
)

type syncFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	updated bool
	err     error
}

// findAGYBinary locates the official agy CLI executable.
func (m *LocalManager) findAGYBinary() (string, error) {
	if m.lookPath != nil {
		if p, err := m.lookPath("agy"); err == nil && p != "" {
			return p, nil
		}
	}
	for _, candidate := range []string{
		filepath.Join(m.homeDir, ".local", "bin", "agy"),
		"/opt/homebrew/bin/agy",
		"/usr/local/bin/agy",
	} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", errors.New("Antigravity CLI (agy) not found")
}

// SyncIfStale triggers a local agy sync only when no fresh quota snapshot
// exists (older than minAge) and recent failures are not in backoff.
func (m *LocalManager) SyncIfStale(ctx context.Context, minAge time.Duration) (bool, error) {
	if minAge <= 0 {
		minAge = DefaultAutoSyncInterval
	}
	if snap, ok := m.ReadSnapshot(); ok && len(snap.Windows) > 0 && snap.UpdatedAt > 0 {
		if time.Since(time.Unix(snap.UpdatedAt, 0)) < minAge {
			return false, nil
		}
	}
	m.mu.Lock()
	inBackoff := !m.lastSyncFail.IsZero() && time.Since(m.lastSyncFail) < syncFailureBackoff
	m.mu.Unlock()
	if inBackoff {
		return false, nil
	}
	return m.sync(ctx)
}

// SyncNow runs an on-demand quota refresh via the official agy CLI (subject to
// single-flight deduplication and a 10-second cooldown so rapid clicks never
// spawn multiple agy instances).
func (m *LocalManager) SyncNow(ctx context.Context) (bool, error) {
	return m.sync(ctx)
}

// StartSyncAsync begins a background sync synchronously registering the flight
// before returning so callers immediately observe Syncing() == true. If a sync
// is already running or in cooldown, it is a no-op (still calling onDone once
// the active flight finishes if one is running).
func (m *LocalManager) StartSyncAsync(onDone func()) {
	flight, started, _ := m.acquireSyncFlight()
	if flight == nil {
		return
	}
	if !started {
		if onDone != nil {
			go func() {
				<-flight.done
				onDone()
			}()
		}
		return
	}
	if onDone != nil {
		go func() {
			<-flight.done
			onDone()
		}()
	}
}

// CancelSync cancels any in-flight local agy sync and waits briefly for the
// child process group and temp directory to clean up (used on Disable, reexec,
// and daemon shutdown).
func (m *LocalManager) CancelSync() {
	m.mu.Lock()
	flight := m.syncFlight
	m.mu.Unlock()
	if flight == nil {
		return
	}
	if flight.cancel != nil {
		flight.cancel()
	}
	select {
	case <-flight.done:
	case <-time.After(2500 * time.Millisecond):
	}
}

// Syncing reports whether a local agy sync is currently in progress.
func (m *LocalManager) Syncing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.syncFlight != nil
}

// SetSyncRunner overrides the PTY sync executor (used by tests to avoid
// spawning the real agy binary).
func (m *LocalManager) SetSyncRunner(fn func(context.Context) (bool, error)) {
	m.mu.Lock()
	m.syncRunner = fn
	m.mu.Unlock()
}

func (m *LocalManager) sync(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	flight, _, cooldownErr := m.acquireSyncFlight()
	if cooldownErr != nil {
		return false, cooldownErr
	}
	if flight == nil {
		return false, nil
	}
	select {
	case <-flight.done:
		return flight.updated, flight.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

// acquireSyncFlight returns the active flight (or starts a new one in a
// goroutine), or returns (nil, false, err) when suppressed by cooldown.
func (m *LocalManager) acquireSyncFlight() (*syncFlight, bool, error) {
	m.mu.Lock()
	if f := m.syncFlight; f != nil {
		m.mu.Unlock()
		return f, false, nil
	}
	if !m.lastSyncAt.IsZero() && time.Since(m.lastSyncAt) < syncManualCooldown {
		recentFail := !m.lastSyncFail.IsZero() && !m.lastSyncFail.Before(m.lastSyncAt)
		m.mu.Unlock()
		if recentFail {
			return nil, false, errors.New("last agy sync failed; please wait a few seconds before retrying")
		}
		return nil, false, nil
	}
	runCtx, cancel := context.WithTimeout(context.Background(), syncMaxDuration)
	flight := &syncFlight{
		done:   make(chan struct{}),
		cancel: cancel,
	}
	runner := m.syncRunner
	m.syncFlight = flight
	m.mu.Unlock()

	go m.executeSyncFlight(runCtx, flight, runner)
	return flight, true, nil
}

func (m *LocalManager) executeSyncFlight(runCtx context.Context, flight *syncFlight, runner func(context.Context) (bool, error)) {
	var updated bool
	var err error
	defer func() {
		if r := recover(); r != nil {
			updated = false
			err = errors.New("agy sync panicked")
		}
		flight.cancel()
		flight.updated = updated
		flight.err = err
		now := time.Now()
		m.mu.Lock()
		m.lastSyncAt = now
		if err != nil {
			m.lastSyncFail = now
		} else {
			m.lastSyncFail = time.Time{}
		}
		if m.syncFlight == flight {
			m.syncFlight = nil
		}
		close(flight.done)
		m.mu.Unlock()
	}()

	if runner != nil {
		updated, err = runner(runCtx)
		return
	}
	updated, err = m.runAGYPTYSync(runCtx)
}

// runAGYPTYSync launches the official agy CLI briefly inside a PTY in an empty
// temporary working directory with a session-only --settings statusLine hook,
// waits for agy to emit its quota snapshot, and terminates the PTY cleanly.
// Switcher never reads Google tokens or calls Google's servers directly.
func (m *LocalManager) runAGYPTYSync(ctx context.Context) (bool, error) {
	agyBin, err := m.findAGYBinary()
	if err != nil {
		return false, err
	}
	exe := strings.TrimSpace(m.exePath)
	if exe == "" || strings.ContainsAny(exe, "\r\n\x00") {
		return false, errors.New("could not determine Switcher binary path for agy sync")
	}

	var beforeStamp fileStamp
	var beforeUpdatedAt int64
	var beforeHasQuota bool
	if info, statErr := os.Lstat(m.SnapshotPath()); statErr == nil && info.Mode().IsRegular() {
		beforeStamp = stampFromInfo(info)
	}
	if prev, ok := m.ReadSnapshot(); ok && len(prev.Windows) > 0 {
		beforeUpdatedAt = prev.UpdatedAt
		beforeHasQuota = true
	}

	enabled := true
	inlineDoc := map[string]any{
		"statusLine": agyStatusLineConfig{
			Type:             "command",
			Command:          shellSingleQuote(exe) + " " + statusLineSubcommand,
			StackWithDefault: true,
			Enabled:          &enabled,
		},
	}
	settingsJSON, err := json.Marshal(inlineDoc)
	if err != nil {
		return false, err
	}

	tmpDir, err := os.MkdirTemp("", "switcher-agy-sync-*")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmpDir)

	master, slave, err := openPTY()
	if err != nil {
		return false, err
	}
	defer master.Close()

	cmd := exec.Command(agyBin, "--settings", string(settingsJSON))
	cmd.Dir = tmpDir
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.Env = ensureTermEnv(os.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}

	if err := cmd.Start(); err != nil {
		_ = slave.Close()
		return false, err
	}
	_ = slave.Close()

	// Drain PTY output so agy never stalls on a full terminal buffer. Because
	// openPTY keeps master in non-blocking netpoller mode, SetReadDeadline +
	// Close reliably interrupts this goroutine.
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		_, _ = io.Copy(io.Discard, master)
	}()

	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	closeMaster := func() {
		_ = master.SetReadDeadline(time.Now())
		_ = master.Close()
		select {
		case <-drainDone:
		case <-time.After(500 * time.Millisecond):
		}
	}

	stopGroup := func(alreadyExited bool) {
		pid := 0
		if cmd.Process != nil {
			pid = cmd.Process.Pid
		}
		if !alreadyExited && pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			select {
			case <-waitCh:
			case <-time.After(1500 * time.Millisecond):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				<-waitCh
			}
		}
		// Ensure any remaining helper process in the process group (such as
		// a stray statusLine subshell holding tmpDir or the slave PTY) exits
		// before closing master and removing tmpDir.
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
		closeMaster()
	}

	ticker := time.NewTicker(syncPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			stopGroup(false)
			if m.snapshotUpdated(beforeStamp, beforeUpdatedAt, beforeHasQuota) {
				m.InvalidateDetection()
				return true, nil
			}
			return false, errors.New("timed out waiting for agy to report quota")
		case waitErr := <-waitCh:
			stopGroup(true)
			if m.snapshotUpdated(beforeStamp, beforeUpdatedAt, beforeHasQuota) {
				m.InvalidateDetection()
				return true, nil
			}
			if waitErr != nil {
				return false, errors.New("agy exited before reporting quota (check that agy is signed in)")
			}
			return false, errors.New("agy exited without reporting quota")
		case <-ticker.C:
			if m.snapshotUpdated(beforeStamp, beforeUpdatedAt, beforeHasQuota) {
				stopGroup(false)
				m.InvalidateDetection()
				return true, nil
			}
		}
	}
}

func (m *LocalManager) snapshotUpdated(beforeStamp fileStamp, beforeUpdatedAt int64, beforeHasQuota bool) bool {
	info, err := os.Lstat(m.SnapshotPath())
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if stampFromInfo(info) == beforeStamp {
		return false
	}
	snap, ok := m.ReadSnapshot()
	if !ok || len(snap.Windows) == 0 {
		return false
	}
	if beforeHasQuota {
		return snap.UpdatedAt > beforeUpdatedAt
	}
	return true
}

func ensureTermEnv(env []string) []string {
	for _, kv := range env {
		if strings.HasPrefix(kv, "TERM=") && len(kv) > len("TERM=") {
			return env
		}
	}
	out := make([]string, len(env), len(env)+1)
	copy(out, env)
	return append(out, "TERM=xterm-256color")
}
