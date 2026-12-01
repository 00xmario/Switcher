package antigravity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"switcher/internal/provider"
)

const (
	// LocalAccountID is the synthetic read-only account ID used when Antigravity
	// quota is read locally from agy's official statusLine hook (no OAuth).
	LocalAccountID = "antigravity-local"

	// ModeLocal reads quota passively from agy's documented statusLine hook.
	ModeLocal = "local"
	// ModeOAuth is the opt-in legacy mode that signs in via Google OAuth directly.
	ModeOAuth = "oauth"

	statusLineSubcommand = "antigravity-statusline"
	snapshotFileName     = "antigravity-local-quota.json"
	backupFileName       = "antigravity-cli-settings.backup.json"
	maxStatusLineBytes   = 256 << 10
	maxLocalBuckets      = 32
	maxResetInSeconds    = 366 * 24 * 3600
	detectCacheTTL       = 2 * time.Minute
	detectTimeout        = 5 * time.Second
	installCacheTTL      = 60 * time.Second
)

// ErrExistingStatusLine is returned when agy already has a custom statusLine
// configured by the user, so Switcher refuses to overwrite it.
var ErrExistingStatusLine = errors.New("agy already has a custom statusLine configured")

// LocalQuotaSnapshot is the sanitized quota snapshot written by
// `switcher antigravity-statusline` when agy pipes its statusLine JSON payload.
type LocalQuotaSnapshot struct {
	Email      string                 `json:"email,omitempty"`
	Plan       string                 `json:"plan,omitempty"`
	CLIVersion string                 `json:"cli_version,omitempty"`
	Windows    []provider.UsageWindow `json:"windows,omitempty"`
	UpdatedAt  int64                  `json:"updated_at"`
}

// LocalStatus summarizes the safe local agy integration for the dashboard and
// Settings UI. Never carries tokens or filesystem paths.
type LocalStatus struct {
	Mode               string `json:"mode"`
	Enabled            bool   `json:"enabled"`
	DetectedEmail      string `json:"detected_email,omitempty"`
	DismissedEmail     string `json:"dismissed_email,omitempty"`
	AGYInstalled       bool   `json:"agy_installed"`
	HookInstalled      bool   `json:"hook_installed"`
	ExistingStatusLine bool   `json:"existing_statusline,omitempty"`
	UpdatedAt          int64  `json:"updated_at,omitempty"`
	HasQuota           bool   `json:"has_quota,omitempty"`
	Syncing            bool   `json:"syncing,omitempty"`
}

// NormalizeMode maps any stored setting value to ModeLocal or ModeOAuth.
// Safe local mode is the default.
func NormalizeMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), ModeOAuth) {
		return ModeOAuth
	}
	return ModeLocal
}

// statusLinePayload mirrors the documented JSON payload piped by agy to a
// configured statusLine command (https://antigravity.google/docs/cli/statusline).
type statusLinePayload struct {
	Product  string `json:"product"`
	Email    string `json:"email"`
	PlanTier string `json:"plan_tier"`
	Version  string `json:"version"`
	Quota    map[string]struct {
		RemainingFraction *float64 `json:"remaining_fraction"`
		RemainingAmount   *float64 `json:"remaining_amount"`
		ResetTime         string   `json:"reset_time"`
		ResetInSeconds    int64    `json:"reset_in_seconds"`
		Disabled          bool     `json:"disabled"`
	} `json:"quota"`
}

// IngestStatusLine parses one documented agy statusLine JSON payload from r
// and atomically persists a sanitized snapshot under configDir.
func IngestStatusLine(r io.Reader, configDir string, now time.Time) (LocalQuotaSnapshot, error) {
	if configDir == "" {
		return LocalQuotaSnapshot{}, errors.New("missing switcher config dir")
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxStatusLineBytes+1))
	if err != nil {
		return LocalQuotaSnapshot{}, err
	}
	if len(raw) == 0 || len(raw) > maxStatusLineBytes {
		return LocalQuotaSnapshot{}, errors.New("empty or oversized statusline payload")
	}
	var payload statusLinePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return LocalQuotaSnapshot{}, err
	}
	if payload.Product != "" && !strings.EqualFold(strings.TrimSpace(payload.Product), "antigravity") {
		return LocalQuotaSnapshot{}, errors.New("unexpected statusline product")
	}

	snap := LocalQuotaSnapshot{
		Email:      cleanShort(payload.Email, 254),
		Plan:       normalizeLocalPlan(payload.PlanTier),
		CLIVersion: cleanShort(payload.Version, 64),
		UpdatedAt:  now.Unix(),
	}

	keys := make([]string, 0, len(payload.Quota))
	for k := range payload.Quota {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareBucketID)
	for _, k := range keys {
		if len(snap.Windows) >= maxLocalBuckets {
			break
		}
		b := payload.Quota[k]
		if b.Disabled || b.RemainingFraction == nil {
			continue
		}
		frac := *b.RemainingFraction
		if !(frac >= 0 && frac <= 1) {
			continue
		}
		used := int(math.Round((1 - frac) * 100))
		if frac > 0 {
			used = min(used, 99)
		}
		if used < 0 {
			used = 0
		}
		var resetsAt int64
		if b.ResetTime != "" {
			if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil {
				resetsAt = t.Unix()
			}
		}
		if resetsAt == 0 && b.ResetInSeconds > 0 {
			secs := min(b.ResetInSeconds, maxResetInSeconds)
			resetsAt = now.Unix() + secs
		}
		snap.Windows = append(snap.Windows, provider.UsageWindow{
			Label:       bucketLabel(k),
			UsedPercent: used,
			ResetsAt:    resetsAt,
		})
	}

	dest := filepath.Join(configDir, snapshotFileName)
	// If this tick has no quota buckets yet (e.g., startup before agy finishes
	// loading quota), preserve the last cached windows for the same account so
	// the dashboard does not flicker blank.
	if len(snap.Windows) == 0 {
		if prev, ok := readSnapshotFile(configDir, dest); ok && (snap.Email == "" || prev.Email == "" || strings.EqualFold(snap.Email, prev.Email)) {
			snap.Windows = prev.Windows
			if snap.Plan == "" {
				snap.Plan = prev.Plan
			}
			if snap.Email == "" {
				snap.Email = prev.Email
			}
			if prev.UpdatedAt > 0 && len(snap.Windows) > 0 {
				snap.UpdatedAt = prev.UpdatedAt
			}
		}
	}
	if err := writePrivateJSON(configDir, dest, snap); err != nil {
		return LocalQuotaSnapshot{}, err
	}
	return snap, nil
}

func normalizeLocalPlan(tier string) string {
	raw := strings.ToLower(cleanShort(tier, 64))
	switch {
	case raw == "":
		return ""
	case strings.Contains(raw, "ultra") || strings.Contains(raw, "helium"):
		return "google_ai_ultra"
	case strings.Contains(raw, "free") || strings.Contains(raw, "starter"):
		return "free"
	case strings.Contains(raw, "pro") || strings.Contains(raw, "premium") || strings.Contains(raw, "advanced"):
		return "google_ai_pro"
	case strings.Contains(raw, "enterprise") || strings.Contains(raw, "business") || strings.Contains(raw, "standard"):
		return "enterprise"
	default:
		return raw
	}
}

func bucketRank(id string) int {
	switch strings.ToLower(id) {
	case "gemini-5h":
		return 0
	case "gemini-weekly":
		return 1
	case "3p-5h", "claude-5h":
		return 2
	case "3p-weekly", "claude-weekly":
		return 3
	default:
		return 10
	}
}

func compareBucketID(a, b string) int {
	ra, rb := bucketRank(a), bucketRank(b)
	if ra != rb {
		return ra - rb
	}
	return strings.Compare(a, b)
}

func bucketLabel(id string) string {
	low := strings.ToLower(cleanShort(id, 64))
	switch low {
	case "gemini-5h":
		return "5-hour"
	case "gemini-weekly":
		return "Weekly"
	case "3p-5h", "claude-5h":
		return OtherModelsPrefix + "5-hour"
	case "3p-weekly", "claude-weekly":
		return OtherModelsPrefix + "weekly"
	}
	parts := strings.FieldsFunc(low, func(r rune) bool { return r == '-' || r == '_' })
	if len(parts) == 0 {
		return "Antigravity"
	}
	for i, part := range parts {
		switch {
		case part == "5h":
			parts[i] = "5-hour"
		case part == "3p":
			parts[i] = "Claude & GPT"
		case i == 0 && len(part) > 0:
			r, size := utf8.DecodeRuneInString(part)
			if r != utf8.RuneError {
				parts[i] = string(unicode.ToUpper(r)) + part[size:]
			}
		}
	}
	return ShortLabel(strings.Join(parts, " "))
}

func isBidiRune(r rune) bool {
	return (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) || r == 0x200e || r == 0x200f || r == 0x061c
}

func cleanShort(s string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(s) {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == utf8.RuneError || isBidiRune(r) {
			continue
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

type fileStamp struct {
	exists bool
	mod    time.Time
	size   int64
	ino    uint64
}

func stampFromInfo(info os.FileInfo) fileStamp {
	st := fileStamp{exists: true, mod: info.ModTime(), size: info.Size()}
	if sys, ok := info.Sys().(*syscall.Stat_t); ok && sys != nil {
		st.ino = sys.Ino
	}
	return st
}

// LocalManager manages safe read-only Antigravity quota detection, snapshot
// caching, and agy's documented statusLine hook without touching Google OAuth.
type LocalManager struct {
	configDir string
	homeDir   string
	exePath   string
	appLogin  func(context.Context) (string, error)
	lookPath  func(string) (string, error)

	mu              sync.Mutex
	hookMu          sync.Mutex
	cachedSnapStamp fileStamp
	cachedSnap      LocalQuotaSnapshot
	hasCachedSnap   bool

	cachedHookStamp     fileStamp
	cachedHookValid     bool
	cachedHookInstalled bool
	cachedHookOther     bool

	agyInstalled   bool
	agyInstalledAt time.Time

	detectedEmail string
	detectedAt    time.Time
	detectCh      chan struct{}

	syncFlight   *syncFlight
	lastSyncAt   time.Time
	lastSyncFail time.Time
	syncRunner   func(context.Context) (bool, error)
}

// NewLocalManager constructs a LocalManager rooted at Switcher's configDir and
// the user's homeDir. exePath is the Switcher binary path invoked by agy's
// statusLine hook.
func NewLocalManager(configDir, homeDir, exePath string, appLogin func(context.Context) (string, error)) *LocalManager {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	return &LocalManager{
		configDir: configDir,
		homeDir:   homeDir,
		exePath:   exePath,
		appLogin:  appLogin,
		lookPath:  exec.LookPath,
	}
}

// SettingsPath is agy's documented settings.json location.
func (m *LocalManager) SettingsPath() string {
	return filepath.Join(m.homeDir, ".gemini", "antigravity-cli", "settings.json")
}

// SnapshotPath is where Switcher stores the last quota snapshot piped by agy.
func (m *LocalManager) SnapshotPath() string {
	return filepath.Join(m.configDir, snapshotFileName)
}

func (m *LocalManager) backupPath() string {
	return filepath.Join(m.configDir, backupFileName)
}

// AGYInstalled reports whether the official agy CLI appears to be installed on
// this computer (cached briefly so 500ms stateWatch polls do not scan PATH).
func (m *LocalManager) AGYInstalled() bool {
	m.mu.Lock()
	if !m.agyInstalledAt.IsZero() && time.Since(m.agyInstalledAt) < installCacheTTL {
		v := m.agyInstalled
		m.mu.Unlock()
		return v
	}
	m.mu.Unlock()

	found := m.probeAGYInstalled()
	m.mu.Lock()
	m.agyInstalled = found
	m.agyInstalledAt = time.Now()
	m.mu.Unlock()
	return found
}

func (m *LocalManager) probeAGYInstalled() bool {
	if m.lookPath != nil {
		if _, err := m.lookPath("agy"); err == nil {
			return true
		}
	}
	for _, candidate := range []string{
		filepath.Join(m.homeDir, ".local", "bin", "agy"),
		"/opt/homebrew/bin/agy",
		"/usr/local/bin/agy",
	} {
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return true
		}
	}
	if info, err := os.Stat(filepath.Join(m.homeDir, ".gemini", "antigravity-cli")); err == nil && info.IsDir() {
		return true
	}
	return false
}

// DetectEmail reports the email currently signed in to agy/Antigravity on this
// machine. Cached for 2 minutes and deduplicated across concurrent callers so
// state polls never stampede or hang on the OS keychain.
func (m *LocalManager) DetectEmail(ctx context.Context) string {
	for {
		m.mu.Lock()
		if !m.detectedAt.IsZero() && time.Since(m.detectedAt) < detectCacheTTL {
			email := m.detectedEmail
			m.mu.Unlock()
			return email
		}
		if ch := m.detectCh; ch != nil {
			m.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				m.mu.Lock()
				email := m.detectedEmail
				m.mu.Unlock()
				return email
			}
		}
		ch := make(chan struct{})
		m.detectCh = ch
		started := time.Now()
		m.mu.Unlock()

		email := m.runDetectProbe(ch, started)
		return email
	}
}

func (m *LocalManager) runDetectProbe(ch chan struct{}, started time.Time) string {
	var email string
	finished := false
	defer func() {
		m.mu.Lock()
		if finished && !m.detectedAt.After(started) {
			m.detectedEmail = email
			m.detectedAt = time.Now()
		}
		if m.detectCh == ch {
			m.detectCh = nil
		}
		close(ch)
		m.mu.Unlock()
	}()
	if m.appLogin != nil {
		probeCtx, cancel := context.WithTimeout(context.Background(), detectTimeout)
		found, err := m.appLogin(probeCtx)
		cancel()
		if err == nil {
			email = cleanShort(found, 254)
		}
	}
	if email == "" {
		if snap, ok := m.ReadSnapshot(); ok && snap.Email != "" {
			email = snap.Email
		}
	}
	finished = true
	return email
}

// InvalidateDetection clears cached detection state so the next check reads freshly.
func (m *LocalManager) InvalidateDetection() {
	m.mu.Lock()
	m.detectedAt = time.Time{}
	m.agyInstalledAt = time.Time{}
	m.cachedHookValid = false
	m.mu.Unlock()
}

// ReadSnapshot returns the latest sanitized quota snapshot written by agy's
// statusLine hook, caching in memory by file mtime, size, and inode.
func (m *LocalManager) ReadSnapshot() (LocalQuotaSnapshot, bool) {
	p := m.SnapshotPath()
	if verifyNoSymlinkAncestors(m.configDir, p) != nil {
		m.clearSnapshotCache()
		return LocalQuotaSnapshot{}, false
	}
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() {
		m.clearSnapshotCache()
		return LocalQuotaSnapshot{}, false
	}
	stamp := stampFromInfo(info)
	m.mu.Lock()
	if m.hasCachedSnap && m.cachedSnapStamp == stamp {
		snap := m.cachedSnap
		m.mu.Unlock()
		return snap, true
	}
	m.mu.Unlock()

	snap, ok := readSnapshotFile(m.configDir, p)
	m.mu.Lock()
	if ok {
		m.cachedSnap = snap
		m.cachedSnapStamp = stamp
		m.hasCachedSnap = true
	} else {
		m.hasCachedSnap = false
	}
	m.mu.Unlock()
	return snap, ok
}

func (m *LocalManager) clearSnapshotCache() {
	m.mu.Lock()
	m.hasCachedSnap = false
	m.cachedSnapStamp = fileStamp{}
	m.mu.Unlock()
}

func readSnapshotFile(root, path string) (LocalQuotaSnapshot, bool) {
	raw, exists, err := readRegularFile(root, path, maxStatusLineBytes)
	if err != nil || !exists {
		return LocalQuotaSnapshot{}, false
	}
	var snap LocalQuotaSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return LocalQuotaSnapshot{}, false
	}
	snap.Email = cleanShort(snap.Email, 254)
	snap.Plan = cleanShort(snap.Plan, 64)
	snap.CLIVersion = cleanShort(snap.CLIVersion, 64)
	return snap, true
}

type agyStatusLineConfig struct {
	Type             string `json:"type,omitempty"`
	Command          string `json:"command,omitempty"`
	StackWithDefault bool   `json:"stack_with_default,omitempty"`
	Enabled          *bool  `json:"enabled,omitempty"`
}

// isSwitcherStatusLineCommand matches ONLY Switcher's exact single-command
// invocation (`'<path>/switcher' antigravity-statusline` or unquoted
// `<path>/switcher antigravity-statusline`) with no shell pipes, redirections,
// or chaining, so custom user wrapper scripts are never overwritten or deleted.
func isSwitcherStatusLineCommand(cmd string) bool {
	s := strings.TrimSpace(cmd)
	if s == "" || strings.ContainsAny(s, "\n\r\x00") {
		return false
	}
	var exe, rest string
	if strings.HasPrefix(s, "'") {
		// Parse POSIX single-quoted word (supporting '\'' escapes). Shell
		// metacharacters inside single quotes are literal path characters.
		var b strings.Builder
		i := 1
		closed := false
		for i < len(s) {
			if s[i] == '\'' {
				if strings.HasPrefix(s[i:], `'\''`) {
					b.WriteByte('\'')
					i += 4
					continue
				}
				i++
				closed = true
				break
			}
			b.WriteByte(s[i])
			i++
		}
		if !closed {
			return false
		}
		exe = b.String()
		rest = s[i:]
	} else {
		if strings.ContainsAny(s, "|;&><`$") {
			return false
		}
		idx := strings.IndexAny(s, " \t")
		if idx < 0 {
			return false
		}
		exe = s[:idx]
		rest = s[idx:]
	}
	if len(rest) == 0 || (rest[0] != ' ' && rest[0] != '\t') || strings.ContainsAny(rest, "|;&><`$") {
		return false
	}
	if strings.TrimSpace(rest) != statusLineSubcommand {
		return false
	}
	base := strings.ToLower(filepath.Base(exe))
	return base == "switcher" || strings.HasPrefix(base, "switcher-") || strings.HasPrefix(base, "switcher.")
}

// HookStatus inspects ~/.gemini/antigravity-cli/settings.json without modifying
// it, caching the result by file stamp so frequent polls avoid re-parsing JSON.
func (m *LocalManager) HookStatus() (installed, existingOther bool, err error) {
	settingsPath := m.SettingsPath()
	if err := verifyNoSymlinkAncestors(m.homeDir, settingsPath); err != nil {
		return false, false, err
	}
	var stamp fileStamp
	if info, statErr := os.Lstat(settingsPath); statErr == nil {
		if !info.Mode().IsRegular() {
			return false, false, fmt.Errorf("refusing non-regular file: %s", filepath.Base(settingsPath))
		}
		stamp = stampFromInfo(info)
	} else if !os.IsNotExist(statErr) {
		return false, false, statErr
	}

	m.mu.Lock()
	if m.cachedHookValid && m.cachedHookStamp == stamp {
		inst, other := m.cachedHookInstalled, m.cachedHookOther
		m.mu.Unlock()
		return inst, other, nil
	}
	m.mu.Unlock()

	if !stamp.exists {
		m.mu.Lock()
		m.cachedHookStamp = stamp
		m.cachedHookInstalled = false
		m.cachedHookOther = false
		m.cachedHookValid = true
		m.mu.Unlock()
		return false, false, nil
	}

	raw, exists, err := readRegularFile(m.homeDir, settingsPath, 2<<20)
	if err != nil || !exists {
		return false, false, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false, false, err
	}
	if doc == nil {
		m.cacheHook(stamp, false, false)
		return false, false, nil
	}
	slRaw, ok := doc["statusLine"]
	trimmed := bytes.TrimSpace(slRaw)
	if !ok || len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		m.cacheHook(stamp, false, false)
		return false, false, nil
	}
	var sl agyStatusLineConfig
	if err := json.Unmarshal(trimmed, &sl); err != nil {
		m.cacheHook(stamp, false, true)
		return false, true, nil
	}
	cmd := strings.TrimSpace(sl.Command)
	if cmd == "" {
		m.cacheHook(stamp, false, false)
		return false, false, nil
	}
	if isSwitcherStatusLineCommand(cmd) {
		enabled := sl.Enabled == nil || *sl.Enabled
		m.cacheHook(stamp, enabled, false)
		return enabled, false, nil
	}
	m.cacheHook(stamp, false, true)
	return false, true, nil
}

func (m *LocalManager) cacheHook(stamp fileStamp, installed, other bool) {
	m.mu.Lock()
	m.cachedHookStamp = stamp
	m.cachedHookInstalled = installed
	m.cachedHookOther = other
	m.cachedHookValid = true
	m.mu.Unlock()
}

// InstallHook configures agy's documented statusLine command in
// ~/.gemini/antigravity-cli/settings.json without touching any other settings
// or overwriting a user's existing custom statusLine.
func (m *LocalManager) InstallHook() error {
	m.hookMu.Lock()
	defer m.hookMu.Unlock()
	exe := strings.TrimSpace(m.exePath)
	if exe == "" || strings.ContainsAny(exe, "\r\n\x00") {
		return errors.New("could not determine Switcher binary path for agy statusLine")
	}
	settingsPath := m.SettingsPath()
	raw, exists, err := readRegularFile(m.homeDir, settingsPath, 2<<20)
	if err != nil {
		return err
	}
	doc := map[string]json.RawMessage{}
	if exists && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("agy settings.json is not valid JSON: %w", err)
		}
		if doc == nil {
			doc = map[string]json.RawMessage{}
		}
		if slRaw, ok := doc["statusLine"]; ok {
			trimmed := bytes.TrimSpace(slRaw)
			if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
				var sl agyStatusLineConfig
				if err := json.Unmarshal(trimmed, &sl); err != nil {
					return ErrExistingStatusLine
				}
				if cmd := strings.TrimSpace(sl.Command); cmd != "" && !isSwitcherStatusLineCommand(cmd) {
					return ErrExistingStatusLine
				}
			}
		}
		// Keep one backup of the user's original settings.json before first edit.
		if _, statErr := os.Lstat(m.backupPath()); os.IsNotExist(statErr) {
			_ = writePrivateBytes(m.configDir, m.backupPath(), raw)
		}
	}

	enabled := true
	sl := agyStatusLineConfig{
		Type:             "command",
		Command:          shellSingleQuote(exe) + " " + statusLineSubcommand,
		StackWithDefault: true,
		Enabled:          &enabled,
	}
	encodedSL, err := json.Marshal(sl)
	if err != nil {
		return err
	}
	doc["statusLine"] = encodedSL
	if err := writePrivateJSON(m.homeDir, settingsPath, doc); err != nil {
		return err
	}
	m.InvalidateDetection()
	return nil
}

// UninstallHook removes Switcher's statusLine entry from agy's settings.json,
// leaving all other keys and any user-replaced custom statusLine untouched.
func (m *LocalManager) UninstallHook() error {
	m.hookMu.Lock()
	defer m.hookMu.Unlock()
	settingsPath := m.SettingsPath()
	raw, exists, err := readRegularFile(m.homeDir, settingsPath, 2<<20)
	if err != nil || !exists || len(bytes.TrimSpace(raw)) == 0 {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil || doc == nil {
		return nil
	}
	slRaw, ok := doc["statusLine"]
	if !ok {
		return nil
	}
	var sl agyStatusLineConfig
	if json.Unmarshal(slRaw, &sl) != nil || !isSwitcherStatusLineCommand(sl.Command) {
		return nil
	}
	delete(doc, "statusLine")
	if err := writePrivateJSON(m.homeDir, settingsPath, doc); err != nil {
		return err
	}
	m.InvalidateDetection()
	return nil
}

// Status builds the current LocalStatus snapshot for API responses.
func (m *LocalManager) Status(ctx context.Context, mode string, enabled bool, dismissedEmail string) LocalStatus {
	mode = NormalizeMode(mode)
	hookInstalled, existingOther, _ := m.HookStatus()
	snap, hasSnap := m.ReadSnapshot()
	detected := m.DetectEmail(ctx)
	return LocalStatus{
		Mode:               mode,
		Enabled:            enabled,
		DetectedEmail:      detected,
		DismissedEmail:     cleanShort(dismissedEmail, 254),
		AGYInstalled:       m.AGYInstalled(),
		HookInstalled:      hookInstalled,
		ExistingStatusLine: existingOther,
		UpdatedAt:          snap.UpdatedAt,
		HasQuota:           hasSnap && len(snap.Windows) > 0,
		Syncing:            m.Syncing(),
	}
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// verifyNoSymlinkAncestors rejects any symlink component between root and the
// parent directory of targetPath (inclusive of root itself if present).
func verifyNoSymlinkAncestors(root, targetPath string) error {
	if root == "" {
		return errors.New("missing root directory")
	}
	cleanRoot := filepath.Clean(root)
	cleanDir := filepath.Clean(filepath.Dir(targetPath))
	rel, err := filepath.Rel(cleanRoot, cleanDir)
	if err != nil || strings.HasPrefix(rel, "..") {
		return errors.New("path escapes root directory")
	}
	if info, err := os.Lstat(cleanRoot); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink directory: %s", filepath.Base(cleanRoot))
		}
		if !info.IsDir() {
			return fmt.Errorf("expected directory: %s", filepath.Base(cleanRoot))
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if rel == "." {
		return nil
	}
	cur := cleanRoot
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink directory: %s", part)
		}
		if !info.IsDir() {
			return fmt.Errorf("expected directory: %s", part)
		}
	}
	return nil
}

func readRegularFile(root, path string, maxBytes int64) ([]byte, bool, error) {
	if err := verifyNoSymlinkAncestors(root, path); err != nil {
		return nil, false, err
	}
	cleanRoot := filepath.Clean(root)
	rel, err := filepath.Rel(cleanRoot, filepath.Clean(path))
	if err != nil || strings.HasPrefix(rel, "..") {
		return nil, false, errors.New("path escapes root directory")
	}
	rootFS, err := os.OpenRoot(cleanRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer rootFS.Close()
	linfo, err := rootFS.Lstat(rel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, false, fmt.Errorf("refusing symlink: %s", filepath.Base(path))
	}
	if !linfo.Mode().IsRegular() {
		return nil, false, fmt.Errorf("refusing non-regular file: %s", filepath.Base(path))
	}
	f, err := rootFS.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(linfo, info) {
		return nil, false, fmt.Errorf("refusing non-regular file: %s", filepath.Base(path))
	}
	if info.Size() > maxBytes {
		return nil, false, fmt.Errorf("file too large: %s", filepath.Base(path))
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, false, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, false, fmt.Errorf("file too large: %s", filepath.Base(path))
	}
	return raw, true, nil
}

func writePrivateJSON(root, path string, value any) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return writePrivateBytes(root, path, raw)
}

func writePrivateBytes(root, path string, data []byte) error {
	if err := verifyNoSymlinkAncestors(root, path); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular destination: %s", filepath.Base(path))
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
