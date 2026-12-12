// Package provider defines the contract every upstream provider (Codex,
// Claude, Grok, OpenCode) implements. Adding a provider means implementing
// this interface and registering it.
package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"switcher/internal/claudecode"
	"time"

	"switcher/internal/store"
)

// UsageWindow is one quota window (session, weekly, ...) of one account.
type UsageWindow struct {
	Label       string `json:"label"`
	UsedPercent int    `json:"used_percent"`
	ResetsAt    int64  `json:"resets_at,omitempty"` // unix seconds
	// A window measured in money, such as a Claude Enterprise seat's monthly
	// spend limit: Spent and Limit in Currency's units. Uncapped means no
	// limit is set, so UsedPercent says nothing.
	Spent    *float64 `json:"spent,omitempty"`
	Limit    float64  `json:"limit,omitempty"`
	Currency string   `json:"currency,omitempty"`
	Uncapped bool     `json:"uncapped,omitempty"`
}

// FableWindow reports Claude's own weekly window for Fable, the model a
// Claude account is used for: once it is used up the account is spent for
// Switcher, as with the session or weekly window, even while the weekly one
// has room. Other models' windows (Sonnet) do not count.
func FableWindow(label string) bool {
	return strings.Contains(strings.ToLower(label), "fable")
}

// OtherModelWindow reports a Claude model's own window other than Fable's
// (Sonnet, Opus, Haiku): at its limit, the account still serves.
func OtherModelWindow(label string) bool {
	l := strings.ToLower(label)
	return !FableWindow(label) && (strings.Contains(l, "sonnet") || strings.Contains(l, "opus") || strings.Contains(l, "haiku"))
}

// SubscriptionRefused reports Anthropic's refusal of a lapsed Claude
// subscription (canceled, or a payment past due): a 401 or 403 saying OAuth
// is not allowed for the organization, which Claude Code shows as "Claude
// Code can't use your Claude subscription, usually because a payment is past
// due". No usage limit, reset or new sign-in clears it.
func SubscriptionRefused(status int, body []byte) bool {
	return (status == http.StatusUnauthorized || status == http.StatusForbidden) &&
		bytes.Contains(body, []byte("OAuth authentication is currently not allowed for this organization"))
}

// SpendsAccount reports whether a window at its limit leaves the account out
// of usage: the session or weekly window, or Claude's Fable window.
func SpendsAccount(label string) bool {
	return label == "Session" || label == "Weekly" || FableWindow(label)
}

// Usage is a provider-specific usage snapshot for the UI. It is best
// effort: providers that cannot query usage return ErrUsageUnavailable and
// the UI shows "unknown" instead of a hard failure.
type Usage struct {
	Available bool          `json:"available"`
	Windows   []UsageWindow `json:"windows,omitempty"`
	// Plan is current upstream account metadata from the same usage response.
	// Empty means not reported, never an inferred free or paid subscription.
	Plan string `json:"plan,omitempty"`
	// Credits is the account's prepaid balance, when the provider reports
	// one: what it spends once the plan's windows run out.
	Credits *Credits `json:"credits,omitempty"`
	// Refused means the provider said in the same response that it refuses
	// requests now, whatever the windows show.
	Refused bool `json:"-"`
}

// Credits is a prepaid balance an account spends beyond its plan: Codex
// credits, counted in credits, or Claude's usage credits (extra usage), in
// money. Fields a provider does not report stay empty, never guessed.
type Credits struct {
	// Balance is what is left: credits when Currency is empty, otherwise an
	// amount in Currency (an ISO code such as "USD").
	Balance  float64 `json:"balance"`
	Currency string  `json:"currency,omitempty"`
	// Unlimited says the account's credits have no balance to run out of.
	Unlimited bool `json:"unlimited,omitempty"`
	// AutoReload says whether the balance tops itself up; nil when not
	// known. With it on, it reloads to ReloadTo once it falls to ReloadBelow
	// (either may be 0 when not reported).
	AutoReload  *bool   `json:"auto_reload,omitempty"`
	ReloadBelow float64 `json:"reload_below,omitempty"`
	ReloadTo    float64 `json:"reload_to,omitempty"`
	// ExpiresAt is when the part of the balance that expires first does,
	// and Expiring how much of it that is; 0 when nothing expires.
	ExpiresAt int64   `json:"expires_at,omitempty"`
	Expiring  float64 `json:"expiring,omitempty"`
	// MonthSpent is how much of the balance was spent this month, and
	// MonthLimit the most that may be (0 for none), where the provider caps
	// it (Claude's monthly extra usage limit on Pro and Max).
	MonthSpent *float64 `json:"month_spent,omitempty"`
	MonthLimit float64  `json:"month_limit,omitempty"`
}

// ErrUsageUnavailable reports that usage could not be determined.
var ErrUsageUnavailable = errors.New("usage unavailable")

// ErrUsageAuthRequired means a usage request was rejected with HTTP 401.
// Callers may refresh the access token and retry once. Usage errors also
// match ErrUsageUnavailable, but never ErrReloginRequired.
var ErrUsageAuthRequired = errors.New("usage authentication required")

// ErrUsageRateLimited means the quota endpoint returned HTTP 429. Callers
// may back off usage polling without changing request routing or credentials.
var ErrUsageRateLimited = errors.New("usage rate limited")

// UsageStatusError classifies a usage endpoint's non-200 HTTP status without
// retaining its response body or credentials in the error.
func UsageStatusError(status int) error {
	if status == http.StatusUnauthorized {
		return fmt.Errorf("%w: http %d: %w", ErrUsageUnavailable, status, ErrUsageAuthRequired)
	}
	if status == http.StatusTooManyRequests {
		return fmt.Errorf("%w: http %d: %w", ErrUsageUnavailable, status, ErrUsageRateLimited)
	}
	return fmt.Errorf("%w: http %d", ErrUsageUnavailable, status)
}

// ErrReloginRequired means Refresh confirmed that the stored refresh
// credential is missing or rejected. Callers should use errors.Is; the
// surrounding error retains the provider and HTTP status for logs.
var ErrReloginRequired = errors.New("relogin required")

// Native credentials may be owned by Claude Code or temporarily unreadable.
// This is not evidence that a refresh token died, and must not park accounts.
var ErrNativeCredentialBusy = errors.New("native Claude credentials unavailable or managed by Claude Code")

type NativeLoginProvider interface {
	NativeEnabled() bool
	NativeStatus() claudecode.Status
	SwitchNative(context.Context, string, func(string) error) (claudecode.SwitchResult, error)
	SyncNative(context.Context, *store.Account) (bool, error)
}

// RefreshCredentialRejected classifies token-endpoint responses, not usage
// or upstream API responses. A 400 must carry a recognized OAuth error code;
// a 401 with an explicit, unrecognized code is not evidence against an account.
func RefreshCredentialRejected(status int, body []byte) bool {
	if status != http.StatusUnauthorized && status != http.StatusBadRequest {
		return false
	}
	// A large or truncated error document is not safe to classify as an
	// individual credential rejection.
	if len(body) > 8<<10 {
		return false
	}
	var payload struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return status == http.StatusUnauthorized
	}
	var code string
	if json.Unmarshal(payload.Error, &code) != nil {
		var detail struct {
			Code string `json:"code"`
			Type string `json:"type"`
		}
		if json.Unmarshal(payload.Error, &detail) != nil {
			return status == http.StatusUnauthorized
		}
		code = detail.Code
		if code == "" {
			code = detail.Type
		}
	}
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "invalid_client", "invalid_client_error", "invalid_client_credentials", "invalid_client_secret", "unauthorized_client", "invalid_request", "client_authentication_failed", "client_authentication_error":
		return false
	case "invalid_grant", "invalid_grant_error", "invalid_refresh_token", "expired_token", "token_expired", "refresh_token_expired", "refresh_token_reused", "token_reused", "reused":
		return true
	}
	if strings.TrimSpace(code) != "" {
		return false
	}
	return status == http.StatusUnauthorized
}

// ErrUnsupported reports that a provider does not implement an optional
// flow (e.g. an OAuth-only provider asked for device login).
var ErrUnsupported = errors.New("unsupported flow for this provider")

// OAuthHTTPClient bounds every OAuth and control-plane HTTP call (token
// exchanges, userinfo, onboarding, quota lookups) so a stalled upstream
// cannot hold a login or usage request open indefinitely. Providers share
// one client so the timeout policy has a single home.
var OAuthHTTPClient = &http.Client{Timeout: 30 * time.Second, CheckRedirect: SameHostRedirect}

// Client is the HTTP client for requests that carry an account's
// credential: http.DefaultClient as it is at the call (tests swap its
// transport), following a redirect only on the host the request went to.
// The standard client would follow one anywhere, resending a 307's body,
// with a refresh token or a sign-in code in it, and headers it does not
// know to drop, such as ChatGPT-Account-Id.
func Client() *http.Client {
	c := *http.DefaultClient
	c.CheckRedirect = SameHostRedirect
	return &c
}

// SameHostRedirect keeps a sign-in or usage request with the host it was
// sent to. A followed 307 or 308 repeats the request's body, a refresh
// token or a sign-in code, at the new address: on the same host over the
// same scheme that is the provider moving a path, anywhere else it is not
// followed and the redirect itself is the answer.
func SameHostRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	if first := via[0].URL; req.URL.Scheme != first.Scheme || !strings.EqualFold(req.URL.Host, first.Host) {
		return http.ErrUseLastResponse
	}
	return nil
}

// LoginInfo describes how the user completes a login.
type LoginInfo struct {
	// Kind is "browser" (open URL, provider calls back) or "device"
	// (user visits VerificationURL and enters UserCode).
	Kind string `json:"kind"`
	// URL is the browser authorization URL for kind "browser".
	URL string `json:"url,omitempty"`
	// VerificationURL is where the user confirms a device code.
	VerificationURL string `json:"verification_url,omitempty"`
	// UserCode is the short code shown to the user for device flows.
	UserCode string `json:"user_code,omitempty"`
	// State identifies the attempt for polling.
	State string `json:"state"`
	// PKCE reports that the code exchange proves this attempt's verifier, so
	// a callback whose redirect drops the state may still complete it.
	// Without PKCE the state is the only proof and the callback must carry it.
	PKCE bool `json:"-"`
}

// ResetCredit is one banked usage-limit reset.
type ResetCredit struct {
	ID        string `json:"id"`
	ExpiresAt int64  `json:"expires_at"` // unix seconds
	// Kind names the reset when a provider banks more than one kind, such
	// as Claude's "Fable reset" and "Weekly reset". Empty for Codex.
	Kind string `json:"kind,omitempty"`
	// Unusable says why the provider would refuse this reset right now;
	// empty when it can be used. Switcher never spends one automatically.
	Unusable string `json:"unusable,omitempty"`
}

type freshCreditsKey struct{}

// FreshCredits asks ListResetCredits for the provider's current answer, not
// one remembered from a recent usage check: before spending a reset.
func FreshCredits(ctx context.Context) context.Context {
	return context.WithValue(ctx, freshCreditsKey{}, true)
}

// WantsFreshCredits reports whether the listing must ask the provider now.
func WantsFreshCredits(ctx context.Context) bool {
	fresh, _ := ctx.Value(freshCreditsKey{}).(bool)
	return fresh
}

// ResetCreditProvider is an optional interface for providers that bank
// usage-limit reset credits (Codex, Claude). The account view lists how many
// credits are available so the UI can offer spending one.
type ResetCreditProvider interface {
	ListResetCredits(ctx context.Context, a store.Account) ([]ResetCredit, error)
	ConsumeResetCredit(ctx context.Context, a store.Account, creditID string) (outcome string, err error)
}

// AppLoginProvider is an optional interface for providers whose own apps
// share one sign-in that Switcher sets only when the user picks an account
// (Antigravity: agy and the Antigravity app). Switcher never calls UseInApps
// by itself. AppLogin is the email signed in there now, "" for none.
type AppLoginProvider interface {
	AppLogin(ctx context.Context) (string, error)
	UseInApps(ctx context.Context, a store.Account) error
}

// PaidThroughProvider is an optional interface for providers whose sign-in
// says until when an account's subscription is paid (Codex). It reads what
// Switcher already holds, with no request, and gives 0 when it does not say.
// Paid through is not an end: a subscription that renews moves it on.
type PaidThroughProvider interface {
	PaidThrough(a store.Account) int64
}

// DayTokens is the tokens an account used on one day, as its provider
// counts them: on every computer and in the cloud.
type DayTokens struct {
	Day    string // 2026-09-09
	Tokens int64
}

// ProfileProvider is an optional interface for providers that keep an
// account's daily token totals themselves (codex), for usage the logs on
// these computers no longer hold.
type ProfileProvider interface {
	ProfileDays(ctx context.Context, a store.Account) ([]DayTokens, error)
}

// Provider encapsulates everything Switcher needs to log in, refresh, and
// forward traffic for one upstream.
type Provider interface {
	// ID is the stable provider key, e.g. "codex".
	ID() string
	// DisplayName is shown in the UI.
	DisplayName() string

	// LoginStart begins a browser (PKCE) OAuth login. Returns the URL the
	// user must open plus an opaque state that round-trips the callback.
	LoginStart(ctx context.Context) (LoginInfo, error)
	// LoginExchange converts an OAuth callback code into an Account.
	LoginExchange(ctx context.Context, state, code string) (store.Account, error)

	// DeviceStart begins a device-code login (grok). The returned poll
	// function blocks until the user authorizes or the flow expires.
	DeviceStart(ctx context.Context) (info LoginInfo, poll func(ctx context.Context) (store.Account, error), err error)

	// AddByKey creates an account from an API key (opencode).
	AddByKey(ctx context.Context, key string) (store.Account, error)

	// Refresh renews the account's token in place (updates Token fields).
	// API-key accounts are never expired, so this is a no-op for them.
	Refresh(ctx context.Context, a *store.Account) error
	// IsExpired reports whether the access token needs a refresh before use.
	IsExpired(a store.Account) bool
	// UpstreamURL maps a Switcher request path (already stripped of the
	// provider prefix) to the upstream URL.
	UpstreamURL(path string) string
	// ApplyAuth sets the authentication headers on an outgoing request.
	ApplyAuth(req *http.Request, a store.Account) error

	// Usage queries the account's current quota, best effort.
	Usage(ctx context.Context, a store.Account) (Usage, error)
	// ParseRateLimit classifies an upstream response: is the account out of
	// usage, and if so until when? exhausted=false means the failure is
	// something else (e.g. a burst limit) and must not trigger switching.
	ParseRateLimit(ctx context.Context, a store.Account, status int, body []byte) (resetsAt time.Time, exhausted bool)
}
