// Package server exposes Switcher's HTTP surface: the JSON API the web UI
// talks to, plus local-origin protections.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"log"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"switcher/internal/autostart"
	"switcher/internal/awake"
	"switcher/internal/claudecode"
	"switcher/internal/claudesync"
	"switcher/internal/codexcfg"
	"switcher/internal/config"
	"switcher/internal/desktoprelay"
	"switcher/internal/handback"
	"switcher/internal/login"
	"switcher/internal/phone"
	"switcher/internal/provider"
	"switcher/internal/provider/antigravity"
	"switcher/internal/proxy"
	"switcher/internal/quota"
	"switcher/internal/reexec"
	"switcher/internal/remote"
	"switcher/internal/sessionmeta"
	"switcher/internal/settings"
	"switcher/internal/store"
	"switcher/internal/sysload"
	"switcher/internal/update"
	"switcher/internal/usage"
	"sync"
)

// UpdateChecker separates metadata refresh from installation and lets route
// tests supply an updater without network, subprocess, or restart effects.
type UpdateChecker interface {
	State() update.State
	Check(context.Context) (update.State, error)
	InstallAndRestart() error
	InstallAndRestartUnattended() error
}

// API wraps the JSON API the web UI talks to.
type API struct {
	// CallbackReady reports whether Switcher itself answers where a browser
	// sign-in, given by its address, comes back to.
	CallbackReady func(signInURL string) error
	// UsageDevices keeps, on a host, the usage its paired computers send;
	// MachineName names this computer in the combined usage.
	UsageDevices *usage.DeviceStore
	MachineName  string
	// Quota keeps the accounts' quota history for Insights (Limits).
	Quota *quota.Recorder
	// CodexHistory keeps the Codex accounts' daily token totals from
	// OpenAI, which fill the days the logs no longer hold in Insights.
	CodexHistory *usage.CodexHistory
	codexDays    hostCodexDays
	appLogins    appLogins
	// codexProfileForTest stands in for the Codex provider's profile.
	codexProfileForTest provider.ProfileProvider
	usageShare          usageShare
	usageAnswer         usageAnswer
	usageUploaders      usageUploaders
	Store               *store.Store
	Logins              *login.Manager
	Proxy               *proxy.Manager
	DesktopRelay        *desktoprelay.Manager
	// DesktopSessionMetadata is the same explicit, lazy index supplied to the
	// relay's trusted conversation resolver. GET only decorates response copies.
	// Nil disables display lookup; the manager may still verify saved associations
	// through its current/historical trusted resolver, without acquiring credentials.
	DesktopSessionMetadata *sessionmeta.Index
	// DesktopSettingsPath is supplied by main. Empty disables settings access.
	DesktopSettingsPath   string
	RestartDesktopForTest func(context.Context) error // test-only app-control override
	Providers             map[string]provider.Provider
	ManagementKey         string
	Version               string
	Updater               UpdateChecker
	// Awake keeps the Mac awake on demand; nil or unsupported off macOS.
	Awake *awake.Manager
	// Home is this computer's home directory, for the agent skill; empty
	// turns that off. ClaudeConfigDir is $CLAUDE_CONFIG_DIR, where Claude
	// Code then looks for skills.
	Home            string
	ClaudeConfigDir string
	// Load measures how busy this computer is; nil answers no readings.
	Load *sysload.Sampler
	// fleet is, on a host, each paired computer's last load reading;
	// loadWantsApps says, on a paired computer, that the host asked for
	// its apps with its next reading.
	fleet         fleetLoads
	loadWantsApps atomic.Bool
	Usage         *usage.Service
	Settings      *settings.Store
	Port          int
	// RemoteHost shares this Switcher's accounts with paired devices;
	// RemoteClient uses another Switcher's. Either may be nil.
	RemoteHost   *remote.Host
	RemoteClient *remote.Client
	Tailnet      *remote.Tailnet // optional "Away from home" add-on
	// Quit stops this server, for the tray's Quit Switcher; nil refuses.
	Quit func()
	// Autostart starts Switcher at login on Linux; nil or unsupported elsewhere.
	Autostart *autostart.Manager
	// Handback hands the tools back to their providers; nil disables it.
	Handback *handback.Manager
	// AntigravityLocal manages safe read-only Antigravity quota via agy's
	// documented statusLine hook without Google OAuth; nil disables it.
	AntigravityLocal  *antigravity.LocalManager
	Phone             *phone.Access // optional phone dashboard over the add-on
	CodexConfigPath   string        // optional test override
	probeCodexForTest func(context.Context) proxy.ProbeCodexResult
	syncClaudeForTest func(context.Context, map[string]string) (claudesync.Result, error)

	creditsMu     sync.Mutex
	creditsCache  map[string]creditsEntry
	creditsSerial uint64

	watchOnce sync.Once
	changes   *stateWatch
}

type creditsEntry struct {
	credits       []provider.ResetCredit
	ok            bool
	at            time.Time
	loading       bool
	version       uint64
	token         string
	resetID       string
	resetSequence uint64
}

// Register mounts the API on the given mux, initialising the lazily
// allocated caches first.
func (a *API) Register(mux *http.ServeMux) {
	if a.creditsCache == nil {
		a.creditsCache = map[string]creditsEntry{}
	}
	mux.HandleFunc("GET /api/state", a.handleState)
	mux.HandleFunc("GET /api/state/changes", a.handleStateChanges)
	mux.HandleFunc("GET /api/system", a.handleSystem)
	mux.HandleFunc("GET /api/system/apps", a.handleSystemApps)
	mux.HandleFunc("GET /api/system/fleet", a.handleFleet)
	mux.HandleFunc("GET /api/system/fleet/apps", a.handleFleetApps)
	mux.HandleFunc("PUT /api/system/device", a.handleLoadDevice)
	mux.HandleFunc("GET /api/agent-skill", a.handleAgentSkill)
	mux.HandleFunc("POST /api/agent-skill", a.handleAgentSkill)
	a.registerRemoteRoutes(mux)
	a.registerPhoneRoutes(mux)
	a.registerAntigravityLocalRoutes(mux)
	mux.HandleFunc("POST /api/claude/sync", a.handleClaudeSync)
	mux.HandleFunc("GET /api/cli-setup", a.handleCLISetup)
	mux.HandleFunc("POST /api/cli-setup/codex/install", a.handleCLISetupInstall)
	mux.HandleFunc("POST /api/cli-setup/codex/reselect", a.handleCLISetupReselect)
	mux.HandleFunc("POST /api/cli-setup/codex/restore", a.handleCLISetupRestore)
	mux.HandleFunc("POST /api/cli-setup/codex/remove-legacy", a.handleCLISetupRemoveLegacy)
	mux.HandleFunc("POST /api/cli-setup/codex/test", a.handleCodexRouteTest)
	mux.HandleFunc("POST /api/login", a.handleLoginStart)
	mux.HandleFunc("POST /remote/login/callback", a.changing(a.handleRemoteLoginCallback))
	mux.HandleFunc("POST /remote/login/discard", a.handleRemoteLoginDiscard)
	a.registerAuthRoutes(mux)
	a.registerDesktopRelayRoutes(mux)
	mux.HandleFunc("POST /api/login/import", a.changing(a.handleLoginImport))
	mux.HandleFunc("GET /api/login/{state}", a.handleLoginPoll)
	mux.HandleFunc("POST /api/accounts/{id}/activate", a.changing(a.handleActivate))
	mux.HandleFunc("POST /api/accounts/{id}/refresh", a.changing(a.handleRefreshUsage))
	mux.HandleFunc("POST /api/accounts/{id}/recheck", a.changing(a.handleRecheckAccount))
	mux.HandleFunc("POST /api/usage/refresh", a.changing(a.handleRefreshAll))
	mux.HandleFunc("GET /api/tokens", a.handleUsage)
	mux.HandleFunc("GET /api/insights", a.handleInsights)
	mux.HandleFunc("GET /api/insights/limits", a.handleInsightLimits)
	mux.HandleFunc("GET /api/insights/codex-days", a.handleCodexDays)
	mux.HandleFunc("POST /api/tokens/refresh", a.handleUsageRefresh)
	mux.HandleFunc("PUT /api/tokens/device", a.handleUsageDevice)
	mux.HandleFunc("GET /api/tokens/ledgers", a.handleUsageLedgers)
	mux.HandleFunc("POST /api/accounts", a.changing(a.handleAddKey))
	mux.HandleFunc("POST /api/accounts/{id}/use-reset", a.changing(a.handleUseReset))
	mux.HandleFunc("PATCH /api/accounts/{id}", a.changing(a.handleAccountPatch))
	mux.HandleFunc("POST /api/accounts/{id}/inactive", a.changing(a.handleAccountInactive))
	mux.HandleFunc("GET /api/update", a.handleUpdateState)
	mux.HandleFunc("POST /api/update", a.handleUpdate)
	mux.HandleFunc("POST /api/update/check", a.handleUpdateCheck)
	a.registerAwakeRoutes(mux)
	a.registerHandbackRoutes(mux)
	a.registerAutostartRoutes(mux)
	mux.HandleFunc("POST /api/quit", a.handleQuit)
	mux.HandleFunc("PATCH /api/providers/order", a.changing(a.handleProviderOrder))
	mux.HandleFunc("POST /api/providers/{id}/hide", a.changing(a.handleProviderHide))
	mux.HandleFunc("POST /api/providers/{id}/show", a.changing(a.handleProviderShow))
	mux.HandleFunc("DELETE /api/accounts/{id}", a.changing(a.handleDelete))
}

func (a *API) cliSetupPath() string {
	if a.CodexConfigPath != "" {
		return a.CodexConfigPath
	}
	return config.CodexConfigPath()
}

func (a *API) cliSetupPort() int {
	if a.Port > 0 {
		return a.Port
	}
	return config.DefaultPort
}

// CLI setup describes native clients, not provider logins. Only Codex has
// a configuration adapter today; the other rows are informational until
// their native protocol and configuration precedence have been verified.
type cliSetupClient struct {
	ID            string               `json:"id"`
	Name          string               `json:"name"`
	Provider      string               `json:"provider"`
	Capability    string               `json:"capability"`
	Stage         string               `json:"stage"`
	ReasonCode    string               `json:"reason_code,omitempty"`
	NextStep      string               `json:"next_step,omitempty"`
	LoginKept     bool                 `json:"login_kept,omitempty"`
	Installation  cliSetupInstallation `json:"installation"`
	Configuration cliSetupConfig       `json:"configuration"`
	Accounts      cliSetupAccounts     `json:"accounts"`
	Verification  cliSetupVerification `json:"verification"`
}

type cliSetupInstallation struct {
	Evidence string `json:"evidence"`
}

type cliSetupConfig struct {
	Condition        string `json:"condition"`
	Scope            string `json:"scope"`
	ExpectedURL      string `json:"expected_url,omitempty"`
	Ownership        string `json:"ownership,omitempty"`
	InstallAction    string `json:"install_action,omitempty"`
	RestoreAction    string `json:"restore_action,omitempty"`
	PendingOperation string `json:"pending_operation,omitempty"`
}

type cliSetupAccounts struct {
	Evidence string `json:"evidence"`
	Count    *int   `json:"count"`
}

var cliSetupTargets = []struct {
	id, name, provider, stage, reason, nextStep string
}{
	{"codex", "Codex CLI", "codex", "available", "", ""},
	{"claude-code", "Claude Code", "claude", "protocol_validation_pending", "oauth_coexistence_unverified",
		"Keep Claude Code's native login. Independent OAuth refresh and effective CLI routing need an isolated test before setup is offered."},
	{"opencode-go-v2", "OpenCode Go (v2)", "opencode", "protocol_validation_pending", "v2_account_model_transport_unverified",
		"Use OpenCode Go directly until its native account, selected model, background server, and HTTP or WebSocket transport are verified."},
	{"grok-build", "Grok Build", "grok", "research", "entitlement_and_relay_unverified",
		"Keep Grok's native settings. An active plan is needed to validate entitlement and the separate WebSocket relay later."},
	{"copilot-cli", "GitHub Copilot CLI", "copilot", "research", "byok_is_different_billing",
		"Keep native Copilot CLI authentication. Its custom-provider BYOK mode is not proven to use the same Copilot subscription."},
	{"gemini-cli", "Gemini CLI", "gemini", "research", "subscription_route_unverified",
		"Keep Gemini CLI settings unchanged. Account eligibility and a subscription-preserving endpoint need native verification."},
	{"antigravity-cli", "Antigravity CLI (agy)", "antigravity", "research", "proxy_use_suspends_accounts",
		"Not routed through Switcher: Google suspends Antigravity accounts used through other tools. Use in Antigravity signs agy in to the account you pick."},
}

func (a *API) handleCLISetup(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	codex := codexcfg.Check(a.cliSetupPath(), a.cliSetupPort())
	counts := map[string]int{}
	accountsKnown := false
	if a.Store != nil {
		if accounts, err := a.Store.List(); err == nil {
			accountsKnown = true
			for _, account := range accounts {
				counts[account.Provider]++
			}
		}
	}
	clients := make([]cliSetupClient, 0, len(cliSetupTargets))
	for _, target := range cliSetupTargets {
		client := cliSetupClient{
			ID: target.id, Name: target.name, Provider: target.provider,
			Capability: "information_only", Stage: target.stage,
			ReasonCode: target.reason, NextStep: target.nextStep,
			Installation:  cliSetupInstallation{Evidence: "not_checked"},
			Configuration: cliSetupConfig{Condition: "not_checked", Scope: "not_inspected"},
			Accounts:      cliSetupAccounts{Evidence: "unknown"},
			Verification:  cliSetupVerification{Condition: "not_tested"},
		}
		if target.id == "codex" {
			client.Capability = "configure_user_file"
			client.Configuration = cliSetupConfig{
				Condition: codex.Condition, Scope: "inspected_user_file", ExpectedURL: codex.ExpectedURL,
				Ownership: codex.Ownership, InstallAction: codex.InstallAction,
				RestoreAction: codex.RestoreAction, PendingOperation: codex.PendingOperation,
			}
			client.Verification = a.codexProbeStatus()
		}
		if native, ok := a.Providers[target.provider].(provider.NativeLoginProvider); target.id == "claude-code" && ok && native.NativeEnabled() {
			status := native.NativeStatus()
			client.Capability = "switch_native_login"
			client.Stage = "available"
			client.ReasonCode = ""
			client.NextStep = "Switch the native login from a Claude account card. Desktop sign-in is separate."
			if a.Proxy != nil && a.Proxy.NativeLoginKept(target.provider) {
				client.LoginKept = true
				client.NextStep = "Claude Code uses the account selected in Switcher, through the Desktop relay. Its own login stays, so Remote Control keeps working."
			}
			client.Configuration = cliSetupConfig{Condition: status.Condition, Scope: "native_login"}
			if !status.Available || status.Condition == "unavailable" {
				client.Stage = "unavailable"
				client.ReasonCode = "native_store_unavailable"
				client.NextStep = status.Message
				if client.NextStep == "" {
					client.NextStep = "Inspect the Claude Code login status before switching."
				}
			}
		}
		if accountsKnown {
			count := counts[target.provider]
			client.Accounts = cliSetupAccounts{Evidence: "known", Count: &count}
		}
		clients = append(clients, client)
	}
	writeJSON(w, http.StatusOK, map[string]any{"codex": codex, "clients": clients})
}

func (a *API) handleCLISetupInstall(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	if err := codexcfg.InstallAt(a.cliSetupPath(), a.cliSetupPort()); err != nil {
		writeCodexSetupError(w, err)
		return
	}
	status := codexcfg.Check(a.cliSetupPath(), a.cliSetupPort())
	if status.Condition != "ready" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "Codex configuration did not verify", "codex": status})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"codex": status})
}

func writeCodexSetupError(w http.ResponseWriter, err error) {
	code, message := http.StatusInternalServerError, "Could not update Codex configuration"
	switch {
	case errors.Is(err, codexcfg.ErrSelectionChanged):
		code, message = http.StatusConflict, "Codex selected another provider; reselect Switcher explicitly"
	case errors.Is(err, codexcfg.ErrLegacyOwnershipUnknown):
		code, message = http.StatusConflict, "Legacy Switcher setup has no recoverable previous selection"
	case errors.Is(err, codexcfg.ErrInvalidConfig):
		code, message = http.StatusConflict, "Fix the existing Codex configuration before configuring Switcher"
	case errors.Is(err, codexcfg.ErrConfigConflict):
		code, message = http.StatusConflict, "Codex configuration changed or cannot be safely edited"
	}
	writeJSON(w, code, map[string]string{"error": message})
}

func (a *API) codexSetupResult(w http.ResponseWriter, err error) {
	if err != nil {
		writeCodexSetupError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"codex": codexcfg.Check(a.cliSetupPath(), a.cliSetupPort())})
}

func (a *API) handleCLISetupReselect(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	a.codexSetupResult(w, codexcfg.ReselectAt(a.cliSetupPath(), a.cliSetupPort()))
}

func (a *API) handleCLISetupRestore(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	a.codexSetupResult(w, codexcfg.Uninstall(a.cliSetupPath()))
}

func (a *API) handleCLISetupRemoveLegacy(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	a.codexSetupResult(w, codexcfg.UninstallLegacy(a.cliSetupPath()))
}

// LocalOnly guards the API against other websites: it rejects requests
// whose Host is not the local listener (DNS rebinding) and, on state
// changing methods, rejects cross-site browser requests via the Origin and
// Sec-Fetch-Site headers. The codex proxy path is intentionally exempt:
// the CLI sends no Origin header.
// LocalOptions configures the LocalOnly middleware: which port the
// listener serves and, when a LAN listener is active, the LAN host that
// counts as local.
type LocalOptions struct {
	Port    int
	LANHost string // bound LAN IP; empty means loopback-only
}

func LocalOnly(port int, next http.Handler) http.Handler {
	return LocalOnlyWith(LocalOptions{Port: port}, next)
}

func LocalOnlyWith(opts LocalOptions, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLocalHost(r.Host, opts.LANHost) {
			refuseUnread(w)
			http.Error(w, "switcher only accepts local connections", http.StatusForbidden)
			return
		}
		// Browser-initiated requests always carry Sec-Fetch-Site. The CLIs
		// send none, so their traffic stays exempt. A cross-site GET would
		// be unreadable cross-origin, but it would still spend the user's
		// subscription on an authenticated upstream call, so it is rejected.
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			refuseUnread(w)
			http.Error(w, "cross-site requests are not allowed", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if origin := r.Header.Get("Origin"); origin != "" && !isLocalOrigin(origin, opts) {
				refuseUnread(w)
				http.Error(w, "cross-origin requests are not allowed", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isLocalHost(host string, lanHost string) bool {
	host = strings.ToLower(host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if host == "127.0.0.1" || host == "localhost" || host == "::1" || host == "[::1]" {
		return true
	}
	return lanHost != "" && host == strings.ToLower(lanHost)
}

// isLocalOrigin parses the origin and requires a loopback host on the
// server's own port; any-port localhost origins are rejected.
func isLocalOrigin(origin string, opts LocalOptions) bool {
	u, err := url.Parse(strings.ToLower(origin))
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		if opts.LANHost == "" || host != strings.ToLower(opts.LANHost) {
			return false
		}
	}
	portText := u.Port()
	return portText == strconv.Itoa(opts.Port)
}

// accountView is the API representation of one account, including the
// routing status the UI renders. It deliberately never contains tokens.
type accountView struct {
	ID             string            `json:"id"`
	Provider       string            `json:"provider"`
	Source         string            `json:"source,omitempty"`
	Email          string            `json:"email"`
	Plan           string            `json:"plan,omitempty"`
	Active         bool              `json:"active"`
	ExhaustedUntil int64             `json:"exhausted_until,omitempty"`
	LastRefresh    int64             `json:"last_refresh,omitempty"`
	Usage          *provider.Usage   `json:"usage,omitempty"`
	Health         proxy.Health      `json:"health"`
	ResetCredits   *resetCreditsView `json:"reset_credits,omitempty"`
	LastReset      *proxy.ResetEvent `json:"last_reset,omitempty"`
	QuotaRevision  uint64            `json:"quota_revision"`
	QuotaEpoch     string            `json:"quota_epoch"`
	// SupportsBankedResets is true for providers that bank usage-limit
	// resets (codex), so the UI can offer the auto-use preference even when
	// the account currently has none.
	SupportsBankedResets bool `json:"supports_banked_resets,omitempty"`
	// AutoUseReset is the per-account override: "global", "on", or "off".
	AutoUseReset string `json:"auto_use_reset"`
	// AutoUseResetEffective is the resolved policy after applying the
	// global preference to the override.
	AutoUseResetEffective bool `json:"auto_use_reset_effective"`
	// FableResetAvailable says the account banks Fable resets (Claude), so
	// the UI offers AutoFableReset: "off", "fable", "weekly" or "both", the
	// limit after which Switcher spends one by itself.
	FableResetAvailable   bool   `json:"fable_reset_available,omitempty"`
	AutoFableReset        string `json:"auto_fable_reset,omitempty"`
	NativeSwitchAvailable bool   `json:"native_switch_available,omitempty"`
	NativeActive          bool   `json:"native_active,omitempty"`
	// UsageLimit is the share of the weekly or monthly usage this account
	// keeps (0 for none); AtLimit says its latest usage reached it, so
	// Switcher moves to another account.
	UsageLimit int  `json:"usage_limit,omitempty"`
	AtLimit    bool `json:"at_limit,omitempty"`
	// EndDate is the day this account's subscription ends (YYYY-MM-DD), as
	// the user entered it; Ending says that day is not over, so Switcher uses
	// the account first. PaidThrough is when the provider says the
	// subscription is paid through (Codex), while that is ahead: a
	// subscription that renews moves it on, so it is not an end.
	EndDate     string `json:"end_date,omitempty"`
	Ending      bool   `json:"ending,omitempty"`
	PaidThrough int64  `json:"paid_through,omitempty"`
	// SubscriptionRefused says Anthropic refused the subscription lately
	// (canceled or payment past due), so Switcher does not use the account.
	SubscriptionRefused bool `json:"subscription_refused,omitempty"`
	// Inactive says the user made the account inactive: kept, but hidden
	// from the menu bar, never checked or used, with no usage shown.
	Inactive bool `json:"inactive,omitempty"`
	// AppLoginAvailable says the provider's own apps share a sign-in
	// Switcher can set when asked (Antigravity's agy and app);
	// AppLoginActive that they are signed in with this account.
	AppLoginAvailable bool `json:"app_login_available,omitempty"`
	AppLoginActive    bool `json:"app_login_active,omitempty"`
}

// autoUseResetMode renders a per-account override for the API.
func autoUseResetMode(a store.Account) string {
	switch {
	case a.AutoUseReset == nil:
		return "global"
	case *a.AutoUseReset:
		return "on"
	default:
		return "off"
	}
}

// resetCreditsView surfaces banked usage-limit resets (Codex, Claude).
type resetCreditsView struct {
	Count         int     `json:"count"`
	NextID        string  `json:"next_id,omitempty"`
	NextExpiresAt int64   `json:"next_expires_at,omitempty"`
	ExpiresAt     []int64 `json:"expires_at,omitempty"`
	// Kinds groups the resets of a provider that banks more than one kind
	// (Claude's Fable and weekly resets), in the order they are offered.
	Kinds []resetKindView `json:"kinds,omitempty"`
}

// resetKindView is one kind of banked reset: how many are left, the one to
// spend next, and why the provider would refuse it now, if it would.
type resetKindView struct {
	Kind          string `json:"kind"`
	Count         int    `json:"count"`
	NextID        string `json:"next_id"`
	NextExpiresAt int64  `json:"next_expires_at,omitempty"`
	Unusable      string `json:"unusable,omitempty"`
}

func resetKinds(credits []provider.ResetCredit) []resetKindView {
	var kinds []resetKindView
	index := map[string]int{}
	for _, credit := range credits {
		if credit.Kind == "" {
			continue
		}
		i, ok := index[credit.Kind]
		if !ok {
			i = len(kinds)
			index[credit.Kind] = i
			kinds = append(kinds, resetKindView{Kind: credit.Kind, NextID: credit.ID, NextExpiresAt: credit.ExpiresAt, Unusable: credit.Unusable})
		}
		kinds[i].Count++
	}
	return kinds
}

func (a *API) viewOf(acc store.Account) accountView {
	return a.viewWithSettings(acc, a.preferenceSnapshot())
}

func (a *API) preferenceSnapshot() settings.Settings {
	if a.Settings == nil {
		return settings.Settings{}
	}
	return a.Settings.Load()
}

func (a *API) viewWithSettings(acc store.Account, preferences settings.Settings) accountView {
	v := viewBaseWithSettings(a, acc, preferences)
	// Providers with banked resets report how many are available so the UI
	// can offer spending one. The upstream call is TTL-cached: /api/state
	// is polled every few seconds and must never make the request path
	// wait on chatgpt.com or api.anthropic.com.
	if rc, ok := a.Providers[acc.Provider].(provider.ResetCreditProvider); ok && !v.Inactive {
		if credits, ok := a.cachedResetCredits(rc, acc); ok {
			expiries := make([]int64, 0, len(credits))
			for _, credit := range credits {
				if credit.ExpiresAt > 0 {
					expiries = append(expiries, credit.ExpiresAt)
				}
			}
			v.ResetCredits = &resetCreditsView{
				Count:     len(credits),
				ExpiresAt: expiries,
				Kinds:     resetKinds(credits),
			}
			if len(credits) > 0 {
				v.ResetCredits.NextID = credits[0].ID
				v.ResetCredits.NextExpiresAt = credits[0].ExpiresAt
			}
		}
	}
	return v
}

// viewOfBase builds the parts of an account view that need no upstream
// round trip, so login and import responses carry the same contract as
// /api/state.
func viewOfBase(a *API, acc store.Account) accountView {
	return viewBaseWithSettings(a, acc, a.preferenceSnapshot())
}

func viewBaseWithSettings(a *API, acc store.Account, preferences settings.Settings) accountView {
	v := accountView{
		ID:          acc.ID,
		Provider:    acc.Provider,
		Email:       acc.Email,
		Plan:        acc.Plan,
		Active:      acc.ID == a.Proxy.ActiveID(acc.Provider),
		LastRefresh: acc.LastRefresh,
		Health:      a.Proxy.AccountHealth(acc.ID),
		Inactive:    a.Proxy.Inactive(acc.ID),
	}
	if v.Inactive {
		v.Health = proxy.Health{Condition: "inactive"}
	}
	_, v.SupportsBankedResets = a.Providers[acc.Provider].(provider.ResetCreditProvider)
	v.AutoUseReset = autoUseResetMode(acc)
	v.AutoUseResetEffective = acc.AutoUseResetEnabled(preferences.AutoUseReset)
	if v.SupportsBankedResets && acc.Provider == "claude" {
		v.FableResetAvailable = true
		v.AutoFableReset = acc.AutoFableReset
		if v.AutoFableReset == "" {
			v.AutoFableReset = "off"
		}
	}
	if until, ok := a.Proxy.Exhausted(acc.ID); ok {
		v.ExhaustedUntil = until.Unix()
	}
	if v.UsageLimit = a.Proxy.UsageLimit(acc.ID); v.UsageLimit > 0 {
		v.AtLimit = a.Proxy.AtUsageLimit(acc.ID)
	}
	if v.EndDate = a.Proxy.EndDate(acc.ID); v.EndDate != "" {
		v.Ending = a.Proxy.Ending(acc.ID)
	}
	v.SubscriptionRefused = a.Proxy.Refused(acc.ID)
	if apps, ok := a.Providers[acc.Provider].(provider.AppLoginProvider); ok {
		v.AppLoginAvailable = true
		v.AppLoginActive = a.appLogins.email(acc.Provider, apps) == acc.Email && acc.Email != ""
	}
	if paid, ok := a.Providers[acc.Provider].(provider.PaidThroughProvider); ok {
		if until := paid.PaidThrough(acc); until > time.Now().Unix() {
			v.PaidThrough = until
		}
	}
	v.Usage, v.LastReset, v.QuotaRevision, v.QuotaEpoch = a.Proxy.QuotaSnapshot(acc.ID)
	if v.Inactive {
		v.Usage = nil
	}
	if v.Usage != nil && acc.Provider == "antigravity" {
		usage := *v.Usage
		usage.Windows = antigravityWindows(usage.Windows)
		v.Usage = &usage
	}
	if v.Usage != nil && v.Usage.Plan != "" {
		v.Plan = v.Usage.Plan
	}
	if native, ok := a.Providers[acc.Provider].(provider.NativeLoginProvider); ok && native.NativeEnabled() {
		// A kept login does not follow a switch, so the screens mark the
		// selected account, not the login.
		v.NativeSwitchAvailable = !a.Proxy.NativeLoginKept(acc.Provider)
		v.NativeActive = native.NativeStatus().ActiveID == acc.ID
	}
	return v
}

// resetCreditsTTL is how long a banked-reset count stays fresh.
const resetCreditsTTL = 2 * time.Minute

// cachedResetCredits serves reset credits from cache and refreshes them in
// the background when stale. Errors keep the last known value.
func (a *API) cachedResetCredits(rc provider.ResetCreditProvider, acc store.Account) ([]provider.ResetCredit, bool) {
	a.creditsMu.Lock()
	var reset *proxy.ResetEvent
	if a.Proxy != nil {
		reset = a.Proxy.LastReset(acc.ID)
	}
	if a.creditsCache == nil {
		a.creditsCache = map[string]creditsEntry{}
	}
	entry, ok := a.creditsCache[acc.ID]
	if entry.token != acc.Token.AccessToken {
		entry.token = acc.Token.AccessToken
		entry.version++
		entry.loading = false
		entry.at = time.Time{}
	}
	if reset != nil && reset.Sequence > entry.resetSequence {
		entry.resetID = reset.ID
		entry.resetSequence = reset.Sequence
		entry.version++
		entry.loading = false
		entry.at = time.Time{}
		entry.credits = append([]provider.ResetCredit(nil), reset.Remaining...)
		entry.ok = true
	}
	fresh := ok && time.Since(entry.at) < resetCreditsTTL
	// Handed back, the account's token is the tool's: only the last count.
	if fresh || entry.loading || a.handedBack() {
		a.creditsCache[acc.ID] = entry
		a.creditsMu.Unlock()
		return entry.credits, entry.ok
	}
	entry.loading = true
	a.creditsSerial++
	entry.version = a.creditsSerial
	a.creditsCache[acc.ID] = entry
	version := entry.version
	a.creditsMu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		credits, err := rc.ListResetCredits(ctx, acc)
		if a.Proxy != nil {
			credits = a.Proxy.AvailableResetCredits(acc.ID, credits)
		}
		a.creditsMu.Lock()
		defer a.creditsMu.Unlock()
		current := a.creditsCache[acc.ID]
		if current.version != version {
			return
		}
		current.loading = false
		current.at = time.Now()
		if err == nil {
			current.credits = credits
			current.ok = true
		}
		a.creditsCache[acc.ID] = current
	}()
	return entry.credits, entry.ok
}

func (a *API) handleState(w http.ResponseWriter, r *http.Request) {
	status, state := a.stateView(r)
	writeJSON(w, status, state)
}

// stateView is the answer to GET /api/state: the status and the body. The
// change watcher compares the same answer, so both always agree.
func (a *API) stateView(r *http.Request) (int, any) {
	accounts, err := a.Store.List()
	if err != nil {
		return http.StatusInternalServerError, map[string]string{"error": "could not list accounts"}
	}
	views := make([]accountView, 0, len(accounts)+1)
	preferences := a.preferenceSnapshot()
	agMode := a.antigravityMode(preferences)
	agOAuthCount := 0
	for _, acc := range accounts {
		if acc.Provider == "antigravity" {
			agOAuthCount++
			if agMode == antigravity.ModeLocal {
				// OAuth Antigravity accounts stay saved on disk, paused while
				// safe local mode is active so Switcher never polls Google.
				continue
			}
		}
		views = append(views, a.viewWithSettings(acc, preferences))
	}
	if localAG, ok := a.localAntigravityAccountView(r.Context(), preferences); ok {
		views = append(views, localAG)
	}
	order, hidden := a.Proxy.Providers()
	if hidden == nil {
		hidden = []string{}
	}
	state := map[string]any{
		"active":                  a.Proxy.ActiveAll(),
		"accounts":                views,
		"order":                   order,
		"hidden":                  hidden,
		"antigravity_local":       a.antigravityLocalStatus(r.Context(), preferences),
		"antigravity_oauth_count": agOAuthCount,
	}
	// This computer's own Claude Code login, with where its files are, is
	// not a paired device's to see; a paired Switcher shows its own.
	if native, ok := a.Providers["claude"].(provider.NativeLoginProvider); ok {
		if _, paired := remote.PairedDevice(r); !paired {
			state["claude_code"] = native.NativeStatus()
		}
	}
	if event := a.Proxy.LastAutoSwitch(); event != nil {
		state["auto_switch"] = event
	}
	for k, v := range a.LocalStateFields(r) {
		state[k] = v
	}
	return http.StatusOK, state
}

// LocalStateFields are the parts of /api/state that belong to this Mac even
// while it uses another Switcher's accounts.
func (a *API) LocalStateFields(r *http.Request) map[string]any {
	preferences := a.preferenceSnapshot()
	fields := map[string]any{
		"hub_url":                  "http://127.0.0.1:8787",
		"version":                  a.Version,
		"update":                   a.UpdateState(),
		"menu_usage_bars":          preferences.MenuUsageBars == nil || *preferences.MenuUsageBars,
		"antigravity_other_models": preferences.AntigravityOtherModels == nil || *preferences.AntigravityOtherModels,
		"reset_notifications":      preferences.ResetNotifications,
		"compact_accounts":         preferences.CompactAccounts,
		"merge_accounts":           preferences.MergeAccounts,
		"desktop_relay":            a.desktopRelayStatus(),
		"platform":                 runtime.GOOS,
		"handed_back":              a.handedBack(),
	}
	if state, ok := a.awakeState(); ok {
		fields["awake"] = state
	}
	if st := a.autostartStatus(); st.Supported {
		fields["autostart"] = st
	}
	// A paired Switcher working on its own says so; while it uses the host,
	// the remote client's state merge replaces this with the host's view.
	if a.RemoteClient != nil {
		if status := a.RemoteClient.Status(); status.Connected && (status.LocalOnly || status.Away) {
			remote := map[string]any{"role": "local", "host": status.HostName}
			if status.Away {
				// The host stopped answering: this computer works with its
				// own accounts until the host answers again, by itself.
				remote["away"] = true
				remote["away_since"] = status.AwaySince.Unix()
				remote["checked_at"] = status.CheckedAt.Unix()
			}
			fields["remote"] = remote
		}
	}
	// Only local browsers receive the independent management key. Devices
	// and LAN sessions receive public state without another control authority.
	if AuthKind(r) != AuthDevice && desktopRelayLocalRequest(r) {
		fields["hub_management_key"] = a.ManagementKey
	}
	return fields
}

// importer is the optional provider capability of reusing credentials the
// provider's own CLI already stores on this machine.
type importer interface {
	ImportFromKeychain(ctx context.Context) (store.Account, error)
}

// handleLoginImport creates an account from the provider CLI's locally
// stored credentials (Claude Code's keychain entry). Answers 501 when the
// provider has no importer and 409 when there is nothing to import, so the
// web UI can fall back to the browser flow.
func (a *API) handleLoginImport(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	var body struct {
		Provider  string `json:"provider"`
		ReloginOf string `json:"relogin_of"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	prov, ok := a.Providers[body.Provider]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown provider"})
		return
	}
	if body.Provider == "antigravity" && a.antigravityMode(a.preferenceSnapshot()) != antigravity.ModeOAuth {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Antigravity is in safe local mode; enable Direct OAuth in Settings to sign in directly"})
		return
	}
	imp, ok := prov.(importer)
	if !ok {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "provider has no import path"})
		return
	}
	var account store.Account
	var err error
	nativeImport := false
	if native, ok := prov.(provider.NativeLoginProvider); ok && native.NativeEnabled() {
		if body.ReloginOf != "" && !validID(body.ReloginOf) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid relogin account id"})
			return
		}
		account, err = a.Proxy.ImportNative(r.Context(), prov, body.ReloginOf)
		nativeImport = true
	} else {
		account, err = imp.ImportFromKeychain(r.Context())
	}
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if body.ReloginOf != "" {
		if !validID(body.ReloginOf) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid relogin account id"})
			return
		}
	}
	if !nativeImport && body.ReloginOf != "" {
		err = a.Proxy.ReplaceReloginAccount(&account, body.ReloginOf)
	} else if !nativeImport {
		err = a.Proxy.ReplaceAccount(account)
	}
	if errors.Is(err, proxy.ErrReloginTargetUnavailable) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "relogin account not found"})
		return
	}
	if errors.Is(err, proxy.ErrReloginIdentityMismatch) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "CLI login belongs to a different account"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "save account: " + err.Error()})
		return
	}
	if a.Proxy.ActiveID(account.Provider) == "" {
		_ = a.Proxy.Activate(account.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "account": viewOfBase(a, account)})
}

// registerAuthRoutes mounts the optional-authentication endpoints. Login,
// status, and credential operations enforce their own checks; logout and
// session deletion also pass through the cookie/CSRF auth gate.
func (a *API) registerAuthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/auth/status", a.handleAuthStatus)
	mux.HandleFunc("POST /api/auth/login", a.handleAuthLogin)
	mux.HandleFunc("POST /api/auth/logout", a.handleAuthLogout)
	mux.HandleFunc("DELETE /api/auth/sessions", a.handleAuthLogoutAll)
	mux.HandleFunc("POST /api/auth/password", a.handleAuthPassword)
	mux.HandleFunc("POST /api/auth/disable", a.handleAuthDisable)
	mux.HandleFunc("POST /api/auth/rotate-device-token", a.handleRotateDeviceToken)
	mux.HandleFunc("GET /api/settings", a.handleSettingsGet)
	mux.HandleFunc("PATCH /api/settings", a.changing(a.handleSettingsPatch))
}

// loopbackOnly refuses requests that did not arrive on a loopback socket.
// The socket is the authority: a LAN client can spoof Host: 127.0.0.1, but
// it cannot spoof its source address. The Host check stays as a second gate.
func isLoopbackRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	loopback := ip != nil && ip.IsLoopback()
	return loopback && isLocalHost(r.Host, "")
}

// attemptSource says which count of failed password checks a request is
// held to: this computer's, or the network's.
func attemptSource(r *http.Request) settings.Source {
	if isLoopbackRequest(r) {
		return settings.Local
	}
	return settings.Network
}

func loopbackOnly(w http.ResponseWriter, r *http.Request) bool {
	if !isLoopbackRequest(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "only local requests may change credentials"})
		return false
	}
	return true
}

func (a *API) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	st := a.Settings.Load()
	authenticated := AuthKind(r) != ""
	cookieAuthenticated := false
	if cookie, err := r.Cookie(sessionCookie); err == nil && a.Settings.ValidateSession(cookie.Value) {
		authenticated = true
		cookieAuthenticated = true
	}
	if token, err := a.Settings.ReadDeviceToken(); err == nil && isLoopbackRequest(r) && deviceAuthorized(r, token) {
		authenticated = true
	}
	if !isLoopbackRequest(r) || (a.Settings.Enabled() && !authenticated) {
		// Before authentication, disclose only whether login is required.
		// Host alone never grants machine metadata to a LAN socket.
		response := map[string]any{
			"auth_enabled": a.Settings.Enabled(),
			"password_set": a.Settings.HasPassword(),
		}
		if cookieAuthenticated {
			response["csrf"] = a.Settings.CSRFToken()
		}
		writeJSON(w, http.StatusOK, response)
		return
	}
	response := map[string]any{
		"auth_enabled":             a.Settings.Enabled(),
		"password_set":             a.Settings.HasPassword(),
		"menu_usage_bars":          a.Settings.MenuUsageBars(),
		"antigravity_other_models": a.Settings.AntigravityOtherModels(),
		"reset_notifications":      st.ResetNotifications,
		"compact_accounts":         st.CompactAccounts,
		"merge_accounts":           st.MergeAccounts,
		"auto_use_reset":           st.AutoUseReset,
		"auto_switch_claude":       a.Settings.AutoSwitchClaude(),
		"antigravity_mode":         a.antigravityMode(st),
		"bind_lan":                 st.BindLAN,
		"lan_active":               LANListenerActive(),
		"tls":                      st.TLS,
		"lan_ip":                   LANAddress(),
		"sessions":                 a.Settings.SessionCount(),
		"device_token_set":         a.Settings.HasDeviceToken(),
	}
	if native, ok := a.Providers["claude"].(provider.NativeLoginProvider); ok {
		response["claude_code"] = native.NativeStatus()
		response["claude_code_login_kept"] = a.Proxy != nil && a.Proxy.NativeLoginKept("claude")
	}
	// A valid session cookie re-learns its CSRF token (localStorage was
	// cleared but the browser kept the cookie).
	if cookieAuthenticated {
		response["csrf"] = a.Settings.CSRFToken()
	}
	writeJSON(w, http.StatusOK, response)
}

// handleAuthLogin verifies the password (rate limited, constant time) and
// issues the session cookie plus the CSRF token for the web UI.
func (a *API) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	done, err := a.Settings.BeginAttempt(attemptSource(r))
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	defer done()
	proof, ok := a.Settings.VerifyPasswordForSession(body.Password)
	if !ok {
		a.Settings.RecordFailure(attemptSource(r))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "wrong password"})
		return
	}
	token, csrf, err := a.Settings.NewVerifiedSession(proof)
	if errors.Is(err, settings.ErrCredentialsChanged) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not create session"})
		return
	}
	a.Settings.ResetFailures(attemptSource(r))
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil,
		MaxAge:   int((24 * time.Hour * 7).Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "csrf": csrf})
}

func (a *API) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if err := a.Settings.DeleteSession(cookie.Value); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save logout; repair session storage and retry"})
			return
		}
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// handleAuthLogoutAll clears every session: all browsers and devices are
// signed out, and the caller's cookie is expired too.
func (a *API) handleAuthLogoutAll(w http.ResponseWriter, r *http.Request) {
	if err := a.Settings.DeleteAllSessions(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// handleAuthPassword sets the first password or changes it; both are
// loopback-only when no password exists on disk yet (no TOFU from LAN).
func (a *API) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	var body struct {
		Current string `json:"current"`
		Next    string `json:"next"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	done, err := a.Settings.BeginAttempt(attemptSource(r))
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	defer done()
	if err := a.Settings.ChangePassword(body.Current, body.Next); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, settings.ErrWrongPassword) {
			a.Settings.RecordFailure(attemptSource(r))
			status = http.StatusUnauthorized
		} else if errors.Is(err, settings.ErrCredentialsChanged) || errors.Is(err, settings.ErrPasswordAlreadySet) {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	a.Settings.ResetFailures(attemptSource(r))
	// Ensure the device token file so the menu bar app can authenticate.
	_, _ = a.Settings.EnsureDeviceToken()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "csrf": a.Settings.CSRFToken()})
}

func (a *API) handleAuthDisable(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	done, err := a.Settings.BeginAttempt(attemptSource(r))
	if err != nil {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	defer done()
	if err := a.Settings.DisableAuthWithPassword(body.Password); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, settings.ErrWrongPassword) {
			a.Settings.RecordFailure(attemptSource(r))
			status = http.StatusUnauthorized
		} else if errors.Is(err, settings.ErrCredentialsChanged) {
			status = http.StatusConflict
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	a.Settings.ResetFailures(attemptSource(r))
	// The LAN gate already rejects traffic. Re-exec releases the bound LAN
	// socket and applies the saved local-only listener topology.
	go func() {
		time.Sleep(300 * time.Millisecond)
		restartSelf()
	}()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// handleRotateDeviceToken replaces the local device token. It is
// loopback-only AND requires proof: a valid session (with CSRF) or the
// current device token itself.
func (a *API) handleRotateDeviceToken(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	authorized := false
	if cookie, err := r.Cookie(sessionCookie); err == nil && a.Settings.ValidateSession(cookie.Value) {
		if want := a.Settings.CSRFToken(); want != "" && subtleEqual(r.Header.Get(csrfHeader), want) {
			authorized = true
		}
	}
	if !authorized {
		if token, err := a.Settings.ReadDeviceToken(); err == nil && isLoopbackRequest(r) && deviceAuthorized(r, token) {
			authorized = true
		}
	}
	if !authorized {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authenticate to rotate the device token"})
		return
	}
	if _, err := a.Settings.RotateDeviceToken(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// handleSettingsGet/Patch manage the network toggles. Enabling LAN requires
// authentication enabled AND a password on disk (no TOFU window), and the
// LAN listener is always TLS. bind_lan reports the ACTIVE listener state:
// a saved-but-not-yet-bound request shows as pending until the restart.
func (a *API) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	st := a.Settings.Load()
	lanActive := LANListenerActive()
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_enabled":             st.AuthEnabled,
		"bind_lan":                 lanActive,
		"bind_pending":             st.BindLAN && !lanActive,
		"lan_active":               lanActive,
		"tls":                      st.TLS,
		"lan_ip":                   LANAddress(),
		"password_set":             st.PasswordHash != "",
		"menu_usage_bars":          a.Settings.MenuUsageBars(),
		"antigravity_other_models": a.Settings.AntigravityOtherModels(),
		"reset_notifications":      st.ResetNotifications,
		"compact_accounts":         st.CompactAccounts,
		"merge_accounts":           st.MergeAccounts,
		"auto_use_reset":           st.AutoUseReset,
		"auto_switch_claude":       a.Settings.AutoSwitchClaude(),
		"antigravity_mode":         a.antigravityMode(st),
	})
}

func (a *API) handleSettingsPatch(w http.ResponseWriter, r *http.Request) {
	if !loopbackOnly(w, r) {
		return
	}
	var body struct {
		BindLAN                *bool   `json:"bind_lan"`
		TLS                    *bool   `json:"tls"`
		MenuUsageBars          *bool   `json:"menu_usage_bars"`
		AntigravityOtherModels *bool   `json:"antigravity_other_models"`
		ResetNotifications     *bool   `json:"reset_notifications"`
		CompactAccounts        *bool   `json:"compact_accounts"`
		MergeAccounts          *bool   `json:"merge_accounts"`
		AutoUseReset           *bool   `json:"auto_use_reset"`
		AutoSwitchClaude       *bool   `json:"auto_switch_claude"`
		AntigravityMode        *string `json:"antigravity_mode"`
		// MenuLoad's machines: absent keeps them, null shows the computer
		// doing the work, a list shows those.
		MenuLoad *struct {
			Machines json.RawMessage `json:"machines"`
			Layout   *string         `json:"layout"`
		} `json:"menu_load"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	var menuMachines []string
	menuAuto := false
	if body.MenuLoad != nil {
		if body.MenuLoad.Layout != nil && !sysload.ValidLayout(*body.MenuLoad.Layout) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "menu_load.layout must be auto, rings, rows or peak"})
			return
		}
		switch raw := bytes.TrimSpace(body.MenuLoad.Machines); {
		case len(raw) == 0:
		case string(raw) == "null":
			menuAuto = true
		default:
			if err := json.Unmarshal(raw, &menuMachines); err != nil || len(menuMachines) > sysload.MaxMenuMachines ||
				slices.ContainsFunc(menuMachines, func(id string) bool { return !sysload.ValidMachineID(id) }) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "menu_load.machines must list computers by id"})
				return
			}
			menuMachines = slices.Compact(slices.Sorted(slices.Values(menuMachines)))
			if menuMachines == nil {
				menuMachines = []string{}
			}
		}
	}
	var normalizedAGMode string
	if body.AntigravityMode != nil {
		normalizedAGMode = strings.ToLower(strings.TrimSpace(*body.AntigravityMode))
		if normalizedAGMode != antigravity.ModeLocal && normalizedAGMode != antigravity.ModeOAuth {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "antigravity_mode must be 'local' or 'oauth'"})
			return
		}
	}
	var restartRequired bool
	err := a.Settings.Update(func(st *settings.Settings) error {
		bindLAN := st.BindLAN
		if body.BindLAN != nil {
			bindLAN = *body.BindLAN
		}
		if bindLAN && (!st.AuthEnabled || st.PasswordHash == "") {
			return errors.New("set a password before binding the LAN")
		}
		tlsEnabled := st.TLS
		if body.TLS != nil {
			tlsEnabled = *body.TLS
		}
		if bindLAN {
			tlsEnabled = true
		}
		restartRequired = st.BindLAN != bindLAN || st.TLS != tlsEnabled
		st.BindLAN, st.TLS = bindLAN, tlsEnabled
		if body.MenuUsageBars != nil {
			st.MenuUsageBars = body.MenuUsageBars
		}
		if body.AntigravityOtherModels != nil {
			st.AntigravityOtherModels = body.AntigravityOtherModels
		}
		if body.ResetNotifications != nil {
			st.ResetNotifications = *body.ResetNotifications
		}
		if body.CompactAccounts != nil {
			st.CompactAccounts = *body.CompactAccounts
		}
		if body.MergeAccounts != nil {
			st.MergeAccounts = *body.MergeAccounts
		}
		// A routing preference takes effect on the next exhausted request,
		// so it never restarts the listeners.
		if body.AutoUseReset != nil {
			st.AutoUseReset = *body.AutoUseReset
		}
		if body.AutoSwitchClaude != nil {
			st.AutoSwitchClaude = body.AutoSwitchClaude
		}
		if normalizedAGMode != "" {
			st.AntigravityMode = normalizedAGMode
		}
		if body.MenuLoad != nil {
			choice := settings.MenuLoad{Layout: sysload.LayoutAuto}
			if st.MenuLoad != nil {
				choice = *st.MenuLoad
			}
			if body.MenuLoad.Layout != nil {
				choice.Layout = *body.MenuLoad.Layout
			}
			switch {
			case menuAuto:
				choice.Machines = nil
			case menuMachines != nil:
				choice.Machines = menuMachines
			}
			st.MenuLoad = &choice
		}
		return nil
	})
	if err != nil && err.Error() == "set a password before binding the LAN" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "set a password before binding the LAN"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if restartRequired {
		// Network changes need new listeners; visual preferences do not.
		go func() {
			time.Sleep(300 * time.Millisecond)
			restartSelf()
		}()
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

func (a *API) handleLoginStart(w http.ResponseWriter, r *http.Request) {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, "expected application/json body", http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		Provider  string `json:"provider"`
		ReloginOf string `json:"relogin_of"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	prov, ok := a.Providers[body.Provider]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown provider"})
		return
	}
	if body.Provider == "antigravity" && a.antigravityMode(a.preferenceSnapshot()) != antigravity.ModeOAuth {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Antigravity is in safe local mode; enable Direct OAuth in Settings to sign in directly"})
		return
	}
	if body.ReloginOf != "" && !validID(body.ReloginOf) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid relogin account id"})
		return
	}
	owner, paired := remote.PairedDeviceID(r)
	handle, err := a.Logins.StartFor(r.Context(), owner, prov, body.ReloginOf)
	if errors.Is(err, provider.ErrUnsupported) {
		// Providers without a browser callback (grok) use the device
		// authorization grant instead: also a web login, just with a code.
		handle, err = a.Logins.StartDeviceFor(context.WithoutCancel(r.Context()), owner, prov, body.ReloginOf)
	}
	if errors.Is(err, login.ErrTooManyPending) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not start login"})
		return
	}
	// The browser comes back to a port on the computer that started the login.
	// A paired client checks its own callback port before opening the browser.
	if !paired && handle.URL != "" && a.CallbackReady != nil {
		if err := a.CallbackReady(handle.URL); err != nil {
			a.Logins.DiscardFor(owner, handle.State)
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, handle)
}

// handleRemoteLoginCallback completes a browser OAuth flow whose callback
// landed on a paired client. Only authenticated paired devices may call it,
// and only for sign-ins that same device started.
func (a *API) handleRemoteLoginCallback(w http.ResponseWriter, r *http.Request) {
	owner, paired := remote.PairedDeviceID(r)
	if !paired {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "paired device required"})
		return
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, "expected application/json body", http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		Provider string `json:"provider"`
		State    string `json:"state"`
		Code     string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	switch body.Provider {
	case "", "codex", "claude", "none":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown callback provider"})
		return
	}
	if len(body.State) > 512 || len(body.Code) > 4096 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "callback parameters too large"})
		return
	}
	state := body.State
	var err error
	if state == "" {
		state, err = a.Logins.CompleteUnnamedForOwner(r.Context(), owner, body.Provider, body.Code)
	} else {
		err = a.Logins.CompleteFor(r.Context(), owner, state, body.Code)
	}
	answer := map[string]any{"ok": err == nil}
	// Never return a resolved unnamed state on error (for Claude, state is the
	// PKCE verifier). Only return state on success or when the caller named it.
	if err == nil || body.State != "" {
		answer["state"] = state
	}
	if err != nil {
		switch {
		case errors.Is(err, login.ErrUnknown):
			answer["error"] = login.ErrUnknown.Error()
		case errors.Is(err, login.ErrNoCode):
			answer["error"] = login.ErrNoCode.Error()
		case errors.Is(err, proxy.ErrReloginIdentityMismatch):
			answer["error"] = "Signed in to a different account. Use the selected account to relogin."
		case errors.Is(err, proxy.ErrReloginTargetUnavailable):
			answer["error"] = "The selected account no longer exists."
		default:
			answer["error"] = "login did not complete"
		}
	}
	writeJSON(w, http.StatusOK, answer)
}

// handleRemoteLoginDiscard drops a pending login that a paired client could
// not serve locally (for example, because its callback port was busy).
func (a *API) handleRemoteLoginDiscard(w http.ResponseWriter, r *http.Request) {
	owner, paired := remote.PairedDeviceID(r)
	if !paired {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "paired device required"})
		return
	}
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, "expected application/json body", http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		State string `json:"state"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if body.State != "" {
		a.Logins.DiscardFor(owner, body.State)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAddKey registers an API-key account (e.g. OpenCode).
func (a *API) handleAddKey(w http.ResponseWriter, r *http.Request) {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		http.Error(w, "expected application/json body", http.StatusUnsupportedMediaType)
		return
	}
	var body struct {
		Provider string `json:"provider"`
		Key      string `json:"key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	prov, ok := a.Providers[body.Provider]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown provider"})
		return
	}
	if body.Provider == "antigravity" && a.antigravityMode(a.preferenceSnapshot()) != antigravity.ModeOAuth {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Antigravity is in safe local mode; enable Direct OAuth in Settings to sign in directly"})
		return
	}
	account, err := prov.AddByKey(r.Context(), body.Key)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "that key did not work: " + err.Error()})
		return
	}
	if err := a.Proxy.ReplaceAccount(account); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not store account"})
		return
	}
	if a.Proxy.ActiveID(account.Provider) == "" {
		_ = a.Proxy.Activate(account.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "account": a.viewOf(account)})
}

func (a *API) handleLoginPoll(w http.ResponseWriter, r *http.Request) {
	state := r.PathValue("state")
	owner, _ := remote.PairedDeviceID(r)
	account, err, finished := a.Logins.OutcomeFor(owner, state, time.Second)
	if !finished {
		writeJSON(w, http.StatusOK, map[string]string{"status": "pending"})
		return
	}
	if errors.Is(err, login.ErrUnknown) {
		// Already delivered or never started: the UI stops polling.
		writeJSON(w, http.StatusOK, map[string]string{"status": "finished"})
		return
	}
	if err != nil {
		if errors.Is(err, proxy.ErrReloginIdentityMismatch) {
			writeJSON(w, http.StatusOK, map[string]string{
				"status": "failed", "error": "Signed in to a different account. Use the selected account to relogin.",
			})
			return
		}
		if errors.Is(err, proxy.ErrReloginTargetUnavailable) {
			writeJSON(w, http.StatusOK, map[string]string{
				"status": "failed", "error": "The selected account no longer exists.",
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "failed", "error": "login did not complete"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "done",
		"account": a.viewOf(account),
	})
}

func (a *API) handleActivate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		http.Error(w, "invalid account id", http.StatusBadRequest)
		return
	}
	if id == antigravity.LocalAccountID {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Antigravity is in read-only Safe local mode; switch accounts directly in agy"})
		return
	}
	account, err := a.Store.Get(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such account"})
		return
	}
	if account.Provider == "antigravity" && a.antigravityMode(a.preferenceSnapshot()) != antigravity.ModeOAuth {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Antigravity is in Safe local mode; switch to Direct OAuth in Settings to use OAuth accounts"})
		return
	}
	if a.Proxy.Inactive(id) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": proxy.ErrInactive.Error()})
		return
	}
	// Switching Claude Code's own login stays on this Mac, a phone approved
	// on it, or a Mac paired with it: a paired Mac uses this one's accounts,
	// so its switch is this Mac's switch, Claude Code's login included.
	_, paired := remote.PairedDevice(r)
	if apps, ok := a.Providers[account.Provider].(provider.AppLoginProvider); ok {
		a.activateInApps(w, r, account, apps, paired)
		return
	}
	native, nativeOK := a.Providers[account.Provider].(provider.NativeLoginProvider)
	nativeOK = nativeOK && native.NativeEnabled()
	if nativeOK {
		if _, approved := phone.ApprovedPhone(r.Context()); !approved && !paired && !loopbackOnly(w, r) {
			return
		}
	}
	if paired {
		a.activateForPairedMac(w, r, id, nativeOK)
		return
	}
	result, err := a.Proxy.ActivateForClient(r.Context(), id)
	if err != nil {
		if errors.Is(err, proxy.ErrHandedBack) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such account"})
			return
		}
		if errors.Is(err, proxy.ErrAccountUnusable) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": proxy.ErrAccountUnusable.Error()})
			return
		}
		if result != nil {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "Claude Code login was not switched", "details": err.Error(), "backup": result.Backup})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not activate account"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "active": id, "native": result})
}

// activateForPairedMac switches for a paired Mac, which uses this Mac's
// accounts: the account every Mac uses and, when Switcher manages it, this
// Mac's own Claude Code login. A Claude Code login to an account Switcher
// does not have stays this Mac's, as automatic switching leaves it too. The
// paired Mac shows the message, so it names this Mac and leaves out paths.
func (a *API) activateForPairedMac(w http.ResponseWriter, r *http.Request, id string, native bool) {
	host := remote.MachineName()
	answer := func(message string, changed bool) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "active": id, "host": host,
			"native": map[string]any{"changed": changed, "message": message}})
	}
	// A dropped connection must not cut the switch off halfway.
	ctx, cancel := context.WithTimeout(claudecode.KeepUnmanaged(context.WithoutCancel(r.Context())), time.Minute)
	defer cancel()
	result, err := a.Proxy.ActivateForClient(ctx, id)
	switch {
	case native && errors.Is(err, claudecode.ErrUnmanagedLogin):
		if aerr := a.Proxy.Activate(id); aerr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not activate account"})
			return
		}
		answer("Claude Code on "+host+" keeps its own login, which is not one of Switcher's accounts.", false)
	case errors.Is(err, proxy.ErrHandedBack):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such account"})
	case errors.Is(err, proxy.ErrAccountUnusable):
		writeJSON(w, http.StatusConflict, map[string]string{"error": proxy.ErrAccountUnusable.Error()})
	case err != nil && result != nil:
		// Claude Code's login did not switch, for example while this Mac's
		// Keychain is locked. The account the paired Macs use still does.
		if aerr := a.Proxy.Activate(id); aerr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not activate account"})
			return
		}
		answer("Claude Code on "+host+" still uses its previous login: "+err.Error(), false)
	case err != nil:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not activate account"})
	case result == nil:
		writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "active": id, "host": host})
	case result.Changed:
		answer("Claude Code on "+host+" switched too.", true)
	default:
		answer("Claude Code on "+host+" already used this login.", false)
	}
}

// handleUsage answers with the cost/token summary for a window
// (?days=1|7|30|90). It never scans inline: the latest summary is served
// even when stale, and rescans happen in the background.
func (a *API) handleUsage(w http.ResponseWriter, r *http.Request) {
	days := 30
	switch r.URL.Query().Get("days") {
	case "1", "24h":
		days = 1
	case "7":
		days = 7
	case "90":
		days = 90
	}
	if a.Usage == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "usage not configured"})
		return
	}
	summary := a.Usage.Get(days)
	if summary == nil {
		go a.Usage.Rescan()
		writeJSON(w, http.StatusAccepted, map[string]any{"scanning": true, "days": days})
		return
	}
	stale := a.Usage.Age(days) > 10*time.Minute
	if stale {
		go a.Usage.Rescan()
	}
	// On a client, the page asks for the host's usage, and the other
	// computers', to be fetched again when it is more than a minute old.
	if _, paired := remote.PairedDevice(r); !paired {
		go a.syncUsageIfOld(usagePageSync)
	}
	answer := map[string]any{"scanning": false, "stale": stale, "days": days, "summary": summary}
	if sharing := a.usageSharing(); sharing != nil {
		answer["sharing"] = sharing
	}
	writeJSON(w, http.StatusOK, answer)
}

// handleInsights answers with the long view of every computer's usage, for
// all time (?range=all, the default) or the last 365, 90, 30 or 7 days. Like
// handleUsage it never scans inline.
func (a *API) handleInsights(w http.ResponseWriter, r *http.Request) {
	days := 0
	switch r.URL.Query().Get("range") {
	case "365":
		days = 365
	case "90":
		days = 90
	case "30":
		days = 30
	case "7":
		days = 7
	}
	if a.Usage == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "usage not configured"})
		return
	}
	insights := a.Usage.InsightsWith(days, a.codexDayTotals(r.Context()))
	if insights == nil {
		go a.Usage.Rescan()
		writeJSON(w, http.StatusAccepted, map[string]any{"scanning": true})
		return
	}
	stale := a.Usage.Age(days) > 10*time.Minute
	if stale {
		go a.Usage.Rescan()
	}
	if _, paired := remote.PairedDevice(r); !paired {
		go a.syncUsageIfOld(usagePageSync)
	}
	answer := map[string]any{"scanning": false, "stale": stale, "insights": insights}
	if sharing := a.usageSharing(); sharing != nil {
		answer["sharing"] = sharing
	}
	writeJSON(w, http.StatusOK, answer)
}

// handleInsightLimits answers with the accounts' quota history: each
// provider's pool of accounts over the last days (?days=1, 7, the default,
// or 30) and projected at the burn rate of the last hours (?burn=1, 3, the
// default, 6 or 24), each account's windows and how fast they drain, and
// the limits, resets and switches. A computer that uses a host asks the
// host, which holds the accounts (see remote.Client).
func (a *API) handleInsightLimits(w http.ResponseWriter, r *http.Request) {
	days := 7
	switch r.URL.Query().Get("days") {
	case "1":
		days = 1
	case "30":
		days = 30
	}
	burn := 3
	switch r.URL.Query().Get("burn") {
	case "1":
		burn = 1
	case "6":
		burn = 6
	case "24":
		burn = 24
	}
	if a.Quota == nil || a.Store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "quota history not configured"})
		return
	}
	stored, err := a.Store.List()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not read accounts"})
		return
	}
	active := map[string]string{}
	if a.Proxy != nil {
		active = a.Proxy.ActiveAll()
	}
	accounts := make([]quota.Account, 0, len(stored))
	for _, acc := range stored {
		accounts = append(accounts, quota.Account{ID: acc.ID, Provider: acc.Provider, Name: acc.Email, Plan: acc.Plan, Active: active[acc.Provider] == acc.ID})
		a.Quota.Remember(acc.ID, acc.Provider, acc.Email)
	}
	writeJSON(w, http.StatusOK, a.Quota.Report(time.Now(), days, burn, accounts))
}

// hostCodexDays is a client's copy of its host's Codex day totals.
type hostCodexDays struct {
	mu   sync.Mutex
	at   time.Time
	days map[string]int64
}

// codexDayTotals is the Codex accounts' daily token totals from OpenAI, all
// accounts added up: this Switcher's own, or, on a computer that uses a
// host, the host's (asked every ten minutes at most, the last answer kept
// while the host is away). Nil when there are none.
func (a *API) codexDayTotals(ctx context.Context) map[string]int64 {
	if a.RemoteClient != nil && a.RemoteClient.Connected() {
		c := &a.codexDays
		c.mu.Lock()
		defer c.mu.Unlock()
		if time.Since(c.at) > 10*time.Minute {
			if days, ok := a.RemoteClient.CodexDays(ctx); ok {
				c.days = days
			}
			c.at = time.Now()
		}
		return c.days
	}
	if a.CodexHistory == nil {
		return nil
	}
	a.refreshCodexHistory(time.Hour)
	days, _ := a.CodexHistory.Days()
	return days
}

// refreshCodexHistory reads every Codex account's profile again, in the
// background, when the last read is older than every. Only the Switcher
// that holds the accounts does.
func (a *API) refreshCodexHistory(every time.Duration) {
	if a.CodexHistory == nil || a.Store == nil || a.RemoteClient != nil && a.RemoteClient.Connected() {
		return
	}
	reader, ok := a.Providers["codex"].(provider.ProfileProvider)
	if a.codexProfileForTest != nil {
		reader, ok = a.codexProfileForTest, true
	}
	if !ok || !a.CodexHistory.Begin(time.Now(), every) {
		return
	}
	go func() {
		defer a.CodexHistory.End()
		accounts, err := a.Store.List()
		if err != nil {
			return
		}
		for _, acc := range accounts {
			if acc.Provider != "codex" {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			days, err := reader.ProfileDays(ctx, acc)
			cancel()
			if err != nil {
				continue
			}
			totals := make(map[string]int64, len(days))
			for _, d := range days {
				totals[d.Day] = d.Tokens
			}
			a.CodexHistory.Merge(acc.ID, totals)
		}
		// Without an answer the time of the last read still moves on, so a
		// provider that refuses is not asked on every page view.
		_ = a.CodexHistory.Fetched(time.Now())
	}()
}

// handleCodexDays gives the Codex accounts' daily token totals, for a
// paired computer's Insights: days and numbers, no account named.
func (a *API) handleCodexDays(w http.ResponseWriter, r *http.Request) {
	if a.CodexHistory == nil {
		writeJSON(w, http.StatusOK, map[string]any{"days": map[string]int64{}})
		return
	}
	a.refreshCodexHistory(time.Hour)
	days, fetched := a.CodexHistory.Days()
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "fetched_ms": fetched})
}

// handleUsageRefresh forces a rescan of every window.
func (a *API) handleUsageRefresh(w http.ResponseWriter, r *http.Request) {
	if a.Usage == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "usage not configured"})
		return
	}
	// One scan serves every window; a client then exchanges usage with its
	// host, so the refresh shows the other computers' latest too.
	go func() {
		a.Usage.Rescan()
		a.syncUsage(context.Background())
	}()
	a.refreshCodexHistory(time.Minute)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok"})
}

// handleRefreshAll re-queries usage for every account (manual refresh from
// the menu bar or web app) and answers with the full state.
func (a *API) handleRefreshAll(w http.ResponseWriter, r *http.Request) {
	a.Proxy.RefreshUsageAll(r.Context())
	if a.AntigravityLocal != nil && (a.Proxy == nil || !a.Proxy.HandedBack()) && allowAntigravityLocalQuiet(r) {
		prefs := a.preferenceSnapshot()
		if a.antigravityMode(prefs) == antigravity.ModeLocal && prefs.AntigravityLocalEnabled {
			_, _ = a.AntigravityLocal.SyncIfStale(r.Context(), 30*time.Second)
		}
	}
	a.handleState(w, r)
}

func (a *API) handleRefreshUsage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		http.Error(w, "invalid account id", http.StatusBadRequest)
		return
	}
	account, err := a.Store.Get(id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such account"})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not read account"})
		return
	}
	if account.Provider == "antigravity" && a.antigravityMode(a.preferenceSnapshot()) != antigravity.ModeOAuth {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "Antigravity OAuth refresh is paused in Safe local mode"})
		return
	}
	usage := a.Proxy.RefreshUsage(r.Context(), account)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "usage": usage, "health": a.Proxy.AccountHealth(id)})
}

// handleRecheckAccount queues a coalesced usage check. The existing state
// poll delivers the result without holding an HTTP request through OAuth.
func (a *API) handleRecheckAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid account id"})
		return
	}
	if err := a.Proxy.QueueRecheck(id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such account"})
			return
		}
		if errors.Is(err, proxy.ErrProviderUsagePaused) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not queue account check"})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "checking", "health": a.Proxy.AccountHealth(id)})
}

func (a *API) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		http.Error(w, "invalid account id", http.StatusBadRequest)
		return
	}
	// Removing an account deletes its sign-in for good. A paired device may
	// use the accounts, never delete them: one that was lost or turned
	// against its owner could otherwise wipe every account on this host.
	if _, paired := remote.PairedDevice(r); paired {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "accounts are removed on " + remote.MachineName() + ", the computer that keeps them"})
		return
	}
	if err := a.Proxy.DeleteAccount(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not delete account"})
		return
	}
	a.creditsMu.Lock()
	delete(a.creditsCache, id)
	a.creditsMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// UpdateState wraps the updater's cached check for /api/state. An install's
// progress stays out: it changes several times a second, and each change
// would repaint the whole dashboard on its next state poll.
func (a *API) UpdateState() update.State {
	state := a.updateWithProgress()
	state.Install = nil
	return state
}

func (a *API) updateWithProgress() update.State {
	if a.Updater == nil || a.Version == "" {
		return update.State{}
	}
	return a.Updater.State()
}

// handleUpdateState answers the cached check and any install in flight. The
// menu and the dashboard poll it while an install runs.
func (a *API) handleUpdateState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		update.State
		Current string `json:"current,omitempty"`
	}{a.updateWithProgress(), a.Version})
}

// handleUpdate installs the latest release and restarts. A plain binary
// exec-restarts in place, so the response may never reach the client; the
// app answers first and is restarted a moment later. Either way the UI polls
// /api/state until the new version shows.
func (a *API) handleUpdate(w http.ResponseWriter, r *http.Request) {
	if a.Updater == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "updates unavailable"})
		return
	}
	// A paired Mac updating this one: nobody may be here to answer a
	// password prompt.
	install := a.Updater.InstallAndRestart
	if _, paired := remote.PairedDevice(r); paired {
		install = a.Updater.InstallAndRestartUnattended
	}
	if err := install(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	if a.Updater == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "updates unavailable"})
		return
	}
	// Another computer's checks reach the release servers only once in a
	// while, so it cannot use up this one's allowance there.
	check := a.Updater.Check
	if _, paired := remote.PairedDevice(r); paired {
		if throttled, ok := a.Updater.(interface {
			CheckUnlessRecent(context.Context, time.Duration) (update.State, error)
		}); ok {
			check = func(ctx context.Context) (update.State, error) {
				return throttled.CheckUnlessRecent(ctx, update.OthersCheckEvery)
			}
		}
	}
	state, err := check(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "could not check for updates", "update": state})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "update": state})
}

func (a *API) handleProviderOrder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Order []string `json:"order"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if err := a.Proxy.ReorderProviders(body.Order); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save provider order"})
		return
	}
	order, _ := a.Proxy.Providers()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "order": order})
}

func (a *API) handleProviderHide(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		http.Error(w, "invalid provider id", http.StatusBadRequest)
		return
	}
	if err := a.Proxy.HideProvider(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not hide provider"})
		return
	}
	_, hidden := a.Proxy.Providers()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "hidden": hidden})
}

func (a *API) handleProviderShow(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		http.Error(w, "invalid provider id", http.StatusBadRequest)
		return
	}
	if err := a.Proxy.ShowProvider(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not show provider"})
		return
	}
	order, hidden := a.Proxy.Providers()
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "order": order, "hidden": hidden})
}

// handleAccountPatch stores per-account preferences: the banked-reset
// auto-use override ("global" clears the override so the account follows the
// global preference again, while "on" and "off" force the behavior for this
// one account) and the usage limit, the share of the weekly or monthly usage
// to keep (0 removes it). A paired Mac's change arrives here on its host.
func (a *API) handleAccountPatch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		http.Error(w, "invalid account id", http.StatusBadRequest)
		return
	}
	if _, err := a.Store.Get(id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such account"})
		} else {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
		return
	}
	var body struct {
		AutoUseReset   *string `json:"auto_use_reset"`
		AutoFableReset *string `json:"auto_fable_reset"`
		UsageLimit     *int    `json:"usage_limit"`
		EndDate        *string `json:"end_date"`
		Inactive       *bool   `json:"inactive"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if body.AutoUseReset != nil {
		if mode := *body.AutoUseReset; mode != "global" && mode != "on" && mode != "off" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "auto_use_reset must be global, on, or off"})
			return
		}
	}
	if body.AutoFableReset != nil {
		if *body.AutoFableReset == "off" {
			*body.AutoFableReset = proxy.FableResetOff
		}
		if !proxy.ValidFableReset(*body.AutoFableReset) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "auto_fable_reset must be off, fable, weekly or both"})
			return
		}
		if account, _ := a.Store.Get(id); account.Provider != "claude" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "only Claude accounts bank Fable resets"})
			return
		}
	}
	if body.UsageLimit != nil && (*body.UsageLimit < 0 || *body.UsageLimit > proxy.MaxUsageLimit) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": proxy.ErrInvalidLimit.Error()})
		return
	}
	if body.EndDate != nil && proxy.CheckEndDate(*body.EndDate) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": proxy.ErrInvalidEndDate.Error()})
		return
	}
	if body.Inactive != nil {
		if err := a.Proxy.SetInactive(id, *body.Inactive); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, store.ErrNotFound) {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
	}
	if body.EndDate != nil {
		if err := a.Proxy.SetEndDate(id, *body.EndDate); err != nil {
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, store.ErrNotFound):
				status = http.StatusNotFound
			case errors.Is(err, proxy.ErrInvalidEndDate):
				status = http.StatusBadRequest
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
	}
	if body.UsageLimit != nil {
		if err := a.Proxy.SetUsageLimit(id, *body.UsageLimit); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, store.ErrNotFound) {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]string{"error": err.Error()})
			return
		}
	}
	if body.AutoUseReset != nil {
		mode := *body.AutoUseReset
		// Written under the same per-account lock token rotation uses, so a
		// concurrent refresh cannot be reverted by a stale save.
		err := a.Proxy.UpdateAccount(id, func(account *store.Account) error {
			switch mode {
			case "global":
				account.AutoUseReset = nil
			case "on":
				yes := true
				account.AutoUseReset = &yes
			default:
				no := false
				account.AutoUseReset = &no
			}
			return nil
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	if body.AutoFableReset != nil {
		setting := *body.AutoFableReset
		err := a.Proxy.UpdateAccount(id, func(account *store.Account) error {
			account.AutoFableReset = setting
			return nil
		})
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		// An account already at that limit gets its reset now, not after
		// the next poll.
		if setting != proxy.FableResetOff {
			go a.Proxy.CheckFableResets()
		}
	}
	account, err := a.Store.Get(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "account": a.viewOf(account)})
}

// handleAccountInactive makes an account inactive or active again, and
// nothing else: the phone's one way to change an account's settings.
func (a *API) handleAccountInactive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		http.Error(w, "invalid account id", http.StatusBadRequest)
		return
	}
	var body struct {
		Inactive *bool `json:"inactive"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.Inactive == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "say inactive true or false"})
		return
	}
	if err := a.Proxy.SetInactive(id, *body.Inactive); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrNotFound) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	account, err := a.Store.Get(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "account": a.viewOf(account)})
}

// handleUseReset redeems one banked reset for the account and clears its
// local exhaustion park so routing resumes immediately.
func (a *API) handleUseReset(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		http.Error(w, "invalid account id", http.StatusBadRequest)
		return
	}
	if a.handedBack() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": proxy.ErrHandedBack.Error()})
		return
	}
	var body struct {
		CreditID string `json:"credit_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || body.CreditID == "" || len(body.CreditID) > 256 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Choose a banked reset from refreshed account state"})
		return
	}
	outcome, err := a.Proxy.UseBankedReset(r.Context(), id, body.CreditID)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, store.ErrNotFound):
			status = http.StatusNotFound
		case errors.Is(err, proxy.ErrResetUnsupported):
			status = http.StatusBadRequest
		case errors.Is(err, proxy.ErrNoResetCredits):
			status = http.StatusConflict
		case errors.Is(err, proxy.ErrResetPending), errors.Is(err, proxy.ErrInactive):
			status = http.StatusConflict
		}
		message := "The reset did not go through"
		if status != http.StatusBadGateway {
			message = err.Error()
		}
		writeJSON(w, status, map[string]string{"error": message})
		return
	}
	account, err := a.Store.Get(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "account no longer exists"})
		return
	}
	view := a.viewOf(account)
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "outcome": outcome, "account": view, "usage": view.Usage})
}

// validID accepts only the identifiers Switcher itself generates
// (provider + hex suffix), which keeps store paths inside the accounts dir.
func validID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
		default:
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// restartForTest, when set, replaces restartSelf in tests so the exec
// restart never fires against the test binary.
var restartForTest func()

// restartSelf re-executes the running binary, preserving argv and env. Used
// after settings changes that affect the listener topology.
func restartSelf() {
	if restartForTest != nil {
		restartForTest()
		return
	}
	current, err := os.Executable()
	if err != nil {
		return
	}
	if current, err = filepath.EvalSymlinks(current); err != nil {
		return
	}
	log.Printf("settings: restarting in place for the new listener topology")
	time.Sleep(200 * time.Millisecond)
	if err := reexec.ExecSame(current, os.Args, os.Environ()); err != nil {
		log.Printf("settings: restart failed: %v", err)
	}
}
