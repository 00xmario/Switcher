// Package claude implements the provider.Provider interface for Claude
// (Claude Pro/Max subscription logins). It performs the same OAuth PKCE
// flow the Claude Code CLI uses and forwards requests to the Anthropic API.
package claude

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"switcher/internal/claudecode"
	"switcher/internal/provider"
	"switcher/internal/store"
)

// Public OAuth client of the Claude Code CLI.
const (
	authURL      = "https://claude.ai/oauth/authorize"
	tokenURL     = "https://platform.claude.com/v1/oauth/token"
	refreshURL   = "https://platform.claude.com/v1/oauth/token"
	upstreamBase = "https://api.anthropic.com"
	scope        = "user:profile user:inference user:sessions:claude_code user:mcp_servers user:file_upload"
	clientID     = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	redirectURI  = "http://localhost:54545/callback"
	oauthBeta    = "oauth-2025-04-20"
)

// Provider implements provider.Provider for Claude.
type Provider struct {
	mu         sync.Mutex
	verifier   map[string]verifierEntry
	limits     map[string]cachedUsage
	resets     map[string]resetSnapshot
	resetsWait map[string]time.Time
	// usageWait is when an account's usage may be asked again after Claude
	// refused it (429), by ParseRateLimit; the poll keeps its own pause.
	usageWait map[string]time.Time
	// prepaidCache keeps each account's usage credits (credits.go).
	prepaidCache map[string]creditsEntry
	Native       *claudecode.Manager
	nativeError  error
}

// usageBackoff is how long ParseRateLimit waits before asking an account's
// usage again after Claude refused it: asking on every refused request kept
// the refusal going for hours. usageStaleLimit is how old a reading it uses
// meanwhile may be.
const (
	usageBackoff    = 5 * time.Minute
	usageStaleLimit = 15 * time.Minute
)

// cachedUsage lets a burst of 429s share one usage lookup.
type cachedUsage struct {
	usage provider.Usage
	at    time.Time
}

type verifierEntry struct {
	value     string
	startedAt time.Time
}

// verifierTTL bounds how long PKCE verifiers for abandoned logins linger.
const verifierTTL = 10 * time.Minute

// New returns a ready-to-register Claude provider.
func New() *Provider {
	return &Provider{verifier: map[string]verifierEntry{}}
}

// ID implements provider.Provider.
func (p *Provider) ID() string { return "claude" }

// DisplayName implements provider.Provider.
func (p *Provider) DisplayName() string { return "Claude (Anthropic)" }

// LoginStart builds the OAuth authorization URL the user must open. The
// redirect URI is fixed by Anthropic's client registration and uses port
// 54545, so Switcher runs a callback listener on that port too.
func (p *Provider) LoginStart(_ context.Context) (provider.LoginInfo, error) {
	verifierBytes := make([]byte, 32)
	if _, err := rand.Read(verifierBytes); err != nil {
		return provider.LoginInfo{}, fmt.Errorf("generate pkce verifier: %w", err)
	}
	// Anthropic's authorize endpoint rejects a random state nonce with
	// "Invalid request format": the state must be the PKCE verifier (the
	// Claude Code CLI does the same), so we key the verifier map by the
	// verifier itself.
	verifier := base64.RawURLEncoding.EncodeToString(verifierBytes)

	p.mu.Lock()
	p.gcVerifiersLocked()
	p.verifier[verifier] = verifierEntry{value: verifier, startedAt: time.Now()}
	p.mu.Unlock()

	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{}
	q.Set("code", "true")
	q.Set("client_id", clientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", scope)
	q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
	q.Set("code_challenge_method", "S256")
	q.Set("state", verifier)
	return provider.LoginInfo{Kind: "browser", URL: authURLPath() + "?" + q.Encode(), State: verifier, PKCE: true}, nil
}

func authURLPath() string {
	return "https://claude.ai/oauth/authorize"
}

// LoginExchange swaps the authorization code for tokens. The callback code
// may carry a "#state" fragment that takes precedence over the query state.
func (p *Provider) LoginExchange(ctx context.Context, state, code string) (store.Account, error) {
	// The verifier is kept until an exchange succeeds: a callback with a
	// wrong code, which any web page can send while a sign-in is under way,
	// must not leave the real one unable to finish.
	p.mu.Lock()
	p.gcVerifiersLocked()
	entry, ok := p.verifier[state]
	p.mu.Unlock()
	if !ok {
		return store.Account{}, errors.New("unknown or expired login state")
	}

	// Claude Code appends the OAuth state to the code after a '#'; honor it.
	exchangedState := state
	if i := strings.Index(code, "#"); i >= 0 {
		if fragment := strings.TrimSpace(code[i+1:]); fragment != "" {
			exchangedState = fragment
		}
		code = code[:i]
	}

	reqBody, err := json.Marshal(struct {
		GrantType    string `json:"grant_type"`
		Code         string `json:"code"`
		RedirectURI  string `json:"redirect_uri"`
		ClientID     string `json:"client_id"`
		CodeVerifier string `json:"code_verifier"`
		State        string `json:"state"`
	}{
		GrantType:    "authorization_code",
		Code:         code,
		RedirectURI:  redirectURI,
		ClientID:     clientID,
		CodeVerifier: entry.value,
		State:        exchangedState,
	})
	if err != nil {
		return store.Account{}, fmt.Errorf("encode token request: %w", err)
	}

	tok, err := tokenRequest(ctx, tokenURL, reqBody)
	if err != nil {
		return store.Account{}, err
	}
	account, err := accountFromToken(tok)
	if err == nil {
		p.mu.Lock()
		delete(p.verifier, state)
		p.mu.Unlock()
	}
	if err == nil && p.Native != nil {
		if id := p.Native.ExistingID(claudecode.Identity{UUID: tok.Account.UUID, Email: account.Email, OrganizationUUID: tok.Organization.UUID}); id != "" {
			account.ID = id
		}
	}
	return account, err
}

// Refresh renews the account's tokens with a JSON refresh request.
func (p *Provider) Refresh(ctx context.Context, a *store.Account) error {
	if p.nativeError != nil {
		return fmt.Errorf("%w: %v", provider.ErrNativeCredentialBusy, p.nativeError)
	}
	if p.Native != nil {
		if err := p.Native.Refresh(ctx, a, p.refreshGrant); err != nil {
			if errors.Is(err, provider.ErrReloginRequired) {
				return err
			}
			if errors.Is(err, claudecode.ErrRefreshFenced) {
				return fmt.Errorf("%w: %w", provider.ErrReloginRequired, err)
			}
			return fmt.Errorf("%w: %v", provider.ErrNativeCredentialBusy, err)
		}
		return nil
	}
	return p.refreshGrant(ctx, a)
}

// RefreshAfter401 is optional to proxy callers. It preserves the rejected
// generation across native reconciliation so an unexpired 401 is refreshed,
// while another client's already-issued successor never consumes twice.
func (p *Provider) RefreshAfter401(ctx context.Context, a *store.Account, rejectedAccessToken string) error {
	if p.nativeError != nil {
		return fmt.Errorf("%w: %v", provider.ErrNativeCredentialBusy, p.nativeError)
	}
	if rejectedAccessToken == "" {
		return provider.ErrNativeCredentialBusy
	}
	if p.Native != nil {
		if err := p.Native.RefreshAfter401(ctx, a, rejectedAccessToken, p.refreshGrant); err != nil {
			if errors.Is(err, provider.ErrReloginRequired) {
				return err
			}
			if errors.Is(err, claudecode.ErrRefreshFenced) {
				return fmt.Errorf("%w: %w", provider.ErrReloginRequired, err)
			}
			return fmt.Errorf("%w: %v", provider.ErrNativeCredentialBusy, err)
		}
		return nil
	}
	if a.Token.AccessToken != rejectedAccessToken {
		return nil
	}
	return p.refreshGrant(ctx, a)
}

func (p *Provider) refreshGrant(ctx context.Context, a *store.Account) error {
	if a.Token.RefreshToken == "" {
		return fmt.Errorf("claude refresh: missing refresh token: %w", provider.ErrReloginRequired)
	}
	reqBody, err := json.Marshal(map[string]any{
		"client_id":     clientID,
		"grant_type":    "refresh_token",
		"refresh_token": a.Token.RefreshToken,
	})
	if err != nil {
		return fmt.Errorf("encode refresh request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, refreshURL, bytes.NewReader(reqBody))
	if err != nil {
		return fmt.Errorf("refresh request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-beta", oauthBeta)
	// A failure before any connection was obtained (DNS, dial, TLS, a cancel
	// while waiting) cannot have reached the token endpoint, so the grant is
	// unspent. Once a connection exists the request may have been written:
	// HTTP/2 can return on a cancel before reporting a finished write.
	var connected atomic.Bool
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { connected.Store(true) },
	}))
	resp, err := oauthHTTPClient.Do(req)
	if err != nil {
		if !connected.Load() {
			return fmt.Errorf("refresh request: %w", errors.Join(err, claudecode.ErrGrantNotConsumed))
		}
		return fmt.Errorf("refresh request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("refresh response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var marker error
		if definitiveGrantRejection(resp.StatusCode, raw) {
			marker = claudecode.ErrGrantRejected
		} else if resp.StatusCode == http.StatusTooManyRequests {
			// Rate limiting answers before the grant is examined.
			marker = claudecode.ErrGrantNotConsumed
		}
		if provider.RefreshCredentialRejected(resp.StatusCode, raw) {
			return fmt.Errorf("refresh failed: http %d: %w", resp.StatusCode, errors.Join(provider.ErrReloginRequired, marker))
		}
		return errors.Join(fmt.Errorf("refresh failed: http %d", resp.StatusCode), marker)
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil {
		return fmt.Errorf("refresh response: %w", err)
	}
	if tok.AccessToken == "" || tok.ExpiresIn <= 0 {
		return errors.New("Claude refresh response missing a usable successor token")
	}
	if tok.AccessToken != "" {
		a.Token.AccessToken = tok.AccessToken
	}
	if tok.RefreshToken != "" {
		a.Token.RefreshToken = tok.RefreshToken
	}
	if tok.ExpiresIn > 0 {
		a.Token.ExpiresAt = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).Unix()
	}
	a.LastRefresh = time.Now().Unix()
	return nil
}

func definitiveGrantRejection(status int, body []byte) bool {
	if status != 400 && status != 401 && status != 403 {
		return false
	}
	var payload struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &payload) != nil {
		return false
	}
	switch payload.Error {
	case "invalid_grant", "invalid_client", "invalid_request", "invalid_scope", "unauthorized_client":
		return true
	}
	return false
}

// DeviceStart implements provider.Provider: claude has no device flow.
func (p *Provider) DeviceStart(ctx context.Context) (provider.LoginInfo, func(ctx context.Context) (store.Account, error), error) {
	return provider.LoginInfo{}, nil, provider.ErrUnsupported
}

// AddByKey implements provider.Provider: claude accounts come from OAuth.
func (p *Provider) AddByKey(ctx context.Context, key string) (store.Account, error) {
	return store.Account{}, provider.ErrUnsupported
}

// UpstreamURL maps a Switcher path (e.g. "/v1/messages") to the Anthropic API.
func (p *Provider) UpstreamURL(path string) string {
	return upstreamBase + path
}

// ApplyAuth sets the headers Claude's API expects for OAuth requests.
func (p *Provider) ApplyAuth(req *http.Request, a store.Account) error {
	// A client API key must not accompany the active subscription's OAuth
	// bearer token. Preserve the client's feature betas and add only the
	// OAuth capability if it was not already present.
	req.Header.Del("X-Api-Key")
	seen := map[string]bool{}
	betas := make([]string, 0, 4)
	for _, value := range req.Header.Values("Anthropic-Beta") {
		for _, part := range strings.Split(value, ",") {
			part = strings.TrimSpace(part)
			if part == "" || seen[strings.ToLower(part)] {
				continue
			}
			seen[strings.ToLower(part)] = true
			betas = append(betas, part)
		}
	}
	if !seen[oauthBeta] {
		betas = append(betas, oauthBeta)
	}
	joined := strings.Join(betas, ",")
	if len(joined) > 8<<10 {
		return errors.New("claude beta header too large")
	}
	req.Header.Set("Authorization", "Bearer "+a.Token.AccessToken)
	req.Header.Set("anthropic-beta", joined)
	return nil
}

// IsExpired implements provider.Provider.
func (p *Provider) IsExpired(a store.Account) bool {
	return a.Token.ExpiresAt > 0 && time.Now().Unix() >= a.Token.ExpiresAt-60
}

// Usage queries Anthropic's OAuth usage endpoint, which reports the five
// hour and seven day windows plus per-model weekly scopes.
func (p *Provider) Usage(ctx context.Context, a store.Account) (provider.Usage, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	raw, err := p.fetchUsage(ctx, a, true)
	if err != nil {
		return provider.Usage{}, err
	}
	usage, spendFound, err := p.parseUsage(a, raw, true)
	if err != nil {
		return provider.Usage{}, err
	}
	// A seat paid by use (Enterprise, Team) has no session or weekly window:
	// its limit is the organization's monthly spend. Should skip_spend have
	// left that out, ask once more without it.
	if len(usage.Windows) == 0 && !spendFound && organizationSeat(a.Plan) {
		if again, err := p.fetchUsage(ctx, a, false); err == nil {
			if u, _, err := p.parseUsage(a, again, false); err == nil {
				usage, raw = u, again
			}
		}
	}
	// A seat paid by use already shows its spend as its Monthly window; any
	// other account may have usage credits beyond its plan.
	if !organizationSeat(a.Plan) {
		var extra struct {
			ExtraUsage *claudeExtraUsage `json:"extra_usage"`
		}
		_ = json.Unmarshal(raw, &extra)
		usage.Credits = p.credits(ctx, a, extra.ExtraUsage)
	}
	return usage, nil
}

// fetchUsage reads /api/oauth/usage for the account.
func (p *Provider) fetchUsage(ctx context.Context, a store.Account, skipSpend bool) ([]byte, error) {
	// cedar_ember=1 adds the banked resets, as Claude Code asks for them,
	// so listing them needs no second request.
	query := "?cedar_ember=1"
	if skipSpend {
		query += "&skip_spend=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, claudeAPIBase+"/api/oauth/usage"+query, nil)
	if err != nil {
		return nil, provider.ErrUsageUnavailable
	}
	if err := p.ApplyAuth(req, a); err != nil {
		return nil, provider.ErrUsageUnavailable
	}
	req.Header.Set("User-Agent", claudeCodeUserAgent)
	resp, err := provider.Client().Do(req)
	if err != nil {
		return nil, provider.ErrUsageUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusTooManyRequests {
			p.mu.Lock()
			if p.usageWait == nil {
				p.usageWait = map[string]time.Time{}
			}
			p.usageWait[a.ID] = time.Now().Add(usageBackoff)
			p.mu.Unlock()
		}
		return nil, provider.UsageStatusError(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, provider.ErrUsageUnavailable
	}
	return raw, nil
}

// parseUsage turns a usage response into windows. spendFound says the
// response said what the account may spend this month.
func (p *Provider) parseUsage(a store.Account, raw []byte, remember bool) (provider.Usage, bool, error) {
	var parsed struct {
		FiveHour *claudeWindow `json:"five_hour"`
		SevenDay *claudeWindow `json:"seven_day"`
		Limits   []struct {
			Kind     string   `json:"kind"`
			Percent  *float64 `json:"percent"`
			ResetsAt *string  `json:"resets_at"`
			Scope    *struct {
				Model *struct {
					DisplayName string `json:"display_name"`
				} `json:"model"`
			} `json:"scope"`
		} `json:"limits"`
		ExtraUsage *claudeExtraUsage `json:"extra_usage"`
		Spend      *claudeSpend      `json:"spend"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return provider.Usage{}, false, provider.ErrUsageUnavailable
	}
	if remember {
		p.rememberResets(a, raw)
	}

	var windows []provider.UsageWindow
	if w := windowOf("Session", parsed.FiveHour); w != nil {
		windows = append(windows, *w)
	}
	if w := windowOf("Weekly", parsed.SevenDay); w != nil {
		windows = append(windows, *w)
	}
	for _, l := range parsed.Limits {
		if l.Kind != "weekly_scoped" || l.Scope == nil || l.Scope.Model == nil || l.Percent == nil {
			continue
		}
		windows = append(windows, provider.UsageWindow{
			Label:       l.Scope.Model.DisplayName,
			UsedPercent: int(*l.Percent),
			ResetsAt:    parseTimeOrZero(l.ResetsAt),
		})
	}
	// Only a seat with no subscription window is limited by its monthly
	// spend: on Pro or Max, extra usage is paid on top of the plan and says
	// nothing about the plan's own room.
	spend, found := monthlySpend(parsed.ExtraUsage, parsed.Spend, time.Now())
	if len(windows) == 0 && spend != nil {
		windows = append(windows, *spend)
	}
	return provider.Usage{Available: true, Windows: windows}, found, nil
}

// organizationSeat reports a seat an organization pays for: Enterprise or
// Team, from the profile or Claude Code's own subscription type.
func organizationSeat(plan string) bool {
	switch plan {
	case "enterprise", "team", "claude_enterprise", "claude_team":
		return true
	}
	return false
}

// claudeExtraUsage is the usage response's extra_usage: what an account may
// spend beyond a plan, or, on a seat paid by use, all it may spend. Amounts
// are in cents.
type claudeExtraUsage struct {
	IsEnabled    bool     `json:"is_enabled"`
	MonthlyLimit *float64 `json:"monthly_limit"`
	UsedCredits  *float64 `json:"used_credits"`
	Utilization  *float64 `json:"utilization"`
	Currency     string   `json:"currency"`
}

// claudeSpend is the newer spend object: amounts in minor units.
type claudeSpend struct {
	Enabled bool         `json:"enabled"`
	Used    *claudeMoney `json:"used"`
	Limit   *claudeMoney `json:"limit"`
}

type claudeMoney struct {
	AmountMinor *float64 `json:"amount_minor"`
	Currency    string   `json:"currency"`
	Exponent    *int     `json:"exponent"`
}

func (m *claudeMoney) amount() (float64, bool) {
	if m == nil || m.AmountMinor == nil {
		return 0, false
	}
	exp := 2
	if m.Exponent != nil && *m.Exponent >= 0 && *m.Exponent <= 6 {
		exp = *m.Exponent
	}
	return *m.AmountMinor / math.Pow10(exp), true
}

// monthlySpend is a "Monthly" window from what a seat paid by use may spend
// this month and has spent, resetting on the 1st (UTC), as Claude's own
// settings say; nil when the response says nothing usable. found reports
// that the response carried a spend figure at all.
func monthlySpend(extra *claudeExtraUsage, spend *claudeSpend, now time.Time) (*provider.UsageWindow, bool) {
	y, m, _ := now.UTC().Date()
	w := provider.UsageWindow{Label: "Monthly", ResetsAt: time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC).Unix()}
	if extra != nil && extra.IsEnabled && (extra.UsedCredits != nil || extra.MonthlyLimit != nil) {
		w.Currency = strings.ToUpper(extra.Currency)
		if extra.UsedCredits != nil {
			spent := *extra.UsedCredits / 100
			w.Spent = &spent
		}
		if extra.MonthlyLimit != nil && *extra.MonthlyLimit > 0 {
			w.Limit = *extra.MonthlyLimit / 100
			switch {
			case extra.Utilization != nil:
				w.UsedPercent = clampPercent(*extra.Utilization)
			case w.Spent != nil:
				w.UsedPercent = clampPercent(*w.Spent / w.Limit * 100)
			}
		} else {
			w.Uncapped = true
		}
		return &w, true
	}
	if spend != nil && spend.Enabled {
		used, hasUsed := spend.Used.amount()
		limit, hasLimit := spend.Limit.amount()
		if !hasUsed && !hasLimit {
			return nil, false
		}
		if hasUsed {
			w.Spent = &used
			w.Currency = strings.ToUpper(spend.Used.Currency)
		}
		if hasLimit && limit > 0 {
			w.Limit = limit
			w.UsedPercent = clampPercent(used / limit * 100)
			if w.Currency == "" {
				w.Currency = strings.ToUpper(spend.Limit.Currency)
			}
		} else {
			w.Uncapped = true
		}
		return &w, true
	}
	return nil, false
}

func clampPercent(v float64) int {
	switch {
	case math.IsNaN(v) || v < 0:
		return 0
	case v > 100:
		return 100
	}
	return int(v)
}

type claudeWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *string  `json:"resets_at"`
}

func windowOf(label string, w *claudeWindow) *provider.UsageWindow {
	if w == nil || w.Utilization == nil {
		return nil
	}
	return &provider.UsageWindow{
		Label:       label,
		UsedPercent: int(*w.Utilization),
		ResetsAt:    parseTimeOrZero(w.ResetsAt),
	}
}

func parseTimeOrZero(s *string) int64 {
	if s == nil || *s == "" {
		return 0
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05.999Z"} {
		if t, err := time.Parse(layout, *s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

// ParseRateLimit distinguishes subscription exhaustion from burst throttling.
// An unavailable usage endpoint alone is not evidence against the account.
func (p *Provider) ParseRateLimit(ctx context.Context, a store.Account, status int, body []byte) (time.Time, bool) {
	if status != http.StatusTooManyRequests {
		return time.Time{}, false
	}
	exhausted := explicitSubscriptionExhaustion(body)
	p.mu.Lock()
	cached, ok := p.limits[a.ID]
	backingOff := time.Now().Before(p.usageWait[a.ID])
	p.mu.Unlock()
	usage, err := cached.usage, error(nil)
	if backingOff && (!ok || time.Since(cached.at) > time.Minute) {
		// Claude refused this account's usage lately: decide on the last
		// reading, if recent enough, instead of asking again.
		if !ok || time.Since(cached.at) > usageStaleLimit {
			err = provider.ErrUsageUnavailable
		}
	} else if !ok || time.Since(cached.at) > time.Minute {
		if usage, err = p.Usage(ctx, a); err == nil {
			p.mu.Lock()
			if p.limits == nil {
				p.limits = make(map[string]cachedUsage)
			}
			p.limits[a.ID] = cachedUsage{usage: usage, at: time.Now()}
			p.mu.Unlock()
		}
	}
	if err != nil {
		if exhausted {
			return time.Now().Add(time.Hour), true
		}
		return time.Time{}, false
	}
	var latest time.Time
	now := time.Now()
	for _, w := range usage.Windows {
		// No request model reaches this interface. Of the models' own
		// windows only Fable's, the model the account is used for, makes
		// the account spent (provider.SpendsAccount).
		if !provider.SpendsAccount(w.Label) {
			continue
		}
		if w.UsedPercent < 100 {
			continue
		}
		if w.ResetsAt == 0 {
			exhausted = true
			continue
		}
		if t := time.Unix(w.ResetsAt, 0); t.After(now) {
			exhausted = true
			if t.After(latest) {
				latest = t
			}
		}
	}
	if !exhausted {
		return time.Time{}, false
	}
	if latest.IsZero() {
		return time.Now().Add(time.Hour), true
	}
	return latest, true
}

func explicitSubscriptionExhaustion(body []byte) bool {
	var payload struct {
		Error json.RawMessage `json:"error"`
	}
	if len(body) > 8<<10 || json.Unmarshal(body, &payload) != nil {
		return false
	}
	var code string
	if json.Unmarshal(payload.Error, &code) == nil {
		return code == "usage_limit_reached"
	}
	var detail struct {
		Type string `json:"type"`
		Code string `json:"code"`
	}
	return json.Unmarshal(payload.Error, &detail) == nil && (detail.Type == "usage_limit_reached" || detail.Code == "usage_limit_reached")
}

// oauthToken mirrors the token endpoint response, which embeds the account
// identity directly.
type oauthToken struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	Organization struct {
		UUID string `json:"uuid"`
		Name string `json:"name"`
	} `json:"organization"`
	Account struct {
		UUID         string `json:"uuid"`
		EmailAddress string `json:"email_address"`
	} `json:"account"`
}

func tokenRequest(ctx context.Context, target string, body []byte) (oauthToken, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return oauthToken{}, fmt.Errorf("token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-beta", oauthBeta)
	resp, err := provider.Client().Do(req)
	if err != nil {
		return oauthToken{}, fmt.Errorf("token request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return oauthToken{}, fmt.Errorf("token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return oauthToken{}, fmt.Errorf("token request failed: http %d", resp.StatusCode)
	}
	var tok oauthToken
	if err := json.Unmarshal(raw, &tok); err != nil {
		return oauthToken{}, fmt.Errorf("token response: %w", err)
	}
	if tok.AccessToken == "" {
		return oauthToken{}, errors.New("token response missing access_token")
	}
	return tok, nil
}

// accountFromToken builds the stored account from a token exchange.
func accountFromToken(tok oauthToken) (store.Account, error) {
	acc := store.Account{
		Provider:  "claude",
		Email:     tok.Account.EmailAddress,
		CreatedAt: time.Now().Unix(),
		Token: store.Token{
			IDToken:      "",
			AccessToken:  tok.AccessToken,
			RefreshToken: tok.RefreshToken,
			AccountID:    tok.Account.UUID,
			ExpiresAt:    time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second).Unix(),
		},
	}
	if acc.Email == "" {
		return store.Account{}, errors.New("token response has no account email")
	}
	sum := sha256.Sum256([]byte(acc.Provider + "|" + acc.Email + "|" + tok.Account.UUID + "|" + tok.Organization.UUID))
	acc.ID = fmt.Sprintf("%s-%x", acc.Provider, sum[:4])
	identity, _ := json.Marshal(claudecode.Identity{UUID: tok.Account.UUID, Email: acc.Email, OrganizationUUID: tok.Organization.UUID, OrganizationName: tok.Organization.Name})
	credential, _ := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{"accessToken": tok.AccessToken, "refreshToken": tok.RefreshToken, "expiresAt": acc.Token.ExpiresAt * 1000, "scopes": strings.Fields(scope)}})
	acc.ClaudeCode = &store.ClaudeCodeLogin{Credentials: credential, OAuthAccount: identity}
	return acc, nil
}

// oauthHTTPClient bounds token and refresh exchanges so a stalled upstream
// cannot hold the callback request open.
var oauthHTTPClient = &http.Client{Timeout: 30 * time.Second, CheckRedirect: provider.SameHostRedirect}

// keychainCreds mirrors the JSON the Claude Code CLI stores in the macOS
// keychain (service "Claude Code-credentials").
type keychainCreds struct {
	McpOAuth      map[string]any `json:"mcpOAuth"`
	ClaudeAiOauth struct {
		AccessToken      string   `json:"accessToken"`
		RefreshToken     string   `json:"refreshToken"`
		ExpiresAt        int64    `json:"expiresAt"` // unix ms
		SubscriptionType string   `json:"subscriptionType"`
		Scopes           []string `json:"scopes"`
	} `json:"claudeAiOauth"`
}

// profile mirrors api.anthropic.com/api/oauth/profile.
type claudeProfile struct {
	Account struct {
		UUID  string `json:"uuid"`
		Email string `json:"email"`
	} `json:"account"`
	Organization struct {
		UUID          string `json:"uuid"`
		Name          string `json:"name"`
		Type          string `json:"organization_type"`
		RateLimitTier string `json:"rate_limit_tier"`
	} `json:"organization"`
	HasClaudeMax bool `json:"has_claude_max"`
	HasClaudePro bool `json:"has_claude_pro"`
	raw          []byte
}

// ImportFromKeychain implements the optional importer interface: it lifts
// the tokens the Claude Code CLI already stores in the macOS keychain, so a
// machine that signed in to Claude Code gets a Switcher account with no
// browser flow at all (the same trick T3 Code plays). The first import may
// prompt the user to approve keychain access for the `security` tool.
func (p *Provider) ImportFromKeychain(ctx context.Context) (store.Account, error) {
	if p.nativeError != nil {
		return store.Account{}, p.nativeError
	}
	if p.Native != nil {
		return p.importNative(ctx)
	}
	out, err := storedCLICredentials(ctx)
	if err != nil {
		return store.Account{}, err
	}
	var creds keychainCreds
	if err := json.Unmarshal(bytes.TrimSpace(out), &creds); err != nil {
		return store.Account{}, fmt.Errorf("decode keychain credentials: %w", err)
	}
	oauth := creds.ClaudeAiOauth
	if oauth.AccessToken == "" || oauth.RefreshToken == "" {
		return store.Account{}, errors.New("keychain credentials have no OAuth token")
	}

	acc := store.Account{
		Provider:  "claude",
		Plan:      oauth.SubscriptionType,
		CreatedAt: time.Now().Unix(),
		Token: store.Token{
			AccessToken:  oauth.AccessToken,
			RefreshToken: oauth.RefreshToken,
			ExpiresAt:    oauth.ExpiresAt / 1000,
		},
	}
	// Expired or about to: refresh right away so the account is usable.
	if time.Now().Add(2*time.Minute).Unix() >= acc.Token.ExpiresAt {
		if err := p.Refresh(ctx, &acc); err != nil {
			return store.Account{}, fmt.Errorf("refresh expired CLI token: %w", err)
		}
	}

	profile, err := p.fetchProfile(ctx, acc.Token.AccessToken)
	if err != nil {
		return store.Account{}, fmt.Errorf("claude profile: %w", err)
	}
	acc.Email = profile.Account.Email
	acc.Token.AccountID = profile.Account.UUID
	if plan := profile.plan(); plan != "" {
		acc.Plan = plan
	}
	if acc.Email == "" {
		return store.Account{}, errors.New("claude profile has no email")
	}
	sum := sha256.Sum256([]byte(acc.Provider + "|" + acc.Email + "|" + profile.Account.UUID))
	acc.ID = fmt.Sprintf("%s-%x", acc.Provider, sum[:4])
	return acc, nil
}

// storedCLICredentials reads Claude Code's login where it keeps it: the
// Keychain on a Mac, ~/.claude/.credentials.json (or CLAUDE_CONFIG_DIR's)
// elsewhere, as Claude Code does on Linux.
func storedCLICredentials(ctx context.Context) ([]byte, error) {
	if runtime.GOOS == "darwin" {
		// By its full path: a program named "security" earlier in PATH must
		// not be handed the question for Claude Code's login.
		out, err := exec.CommandContext(ctx, "/usr/bin/security", "find-generic-password",
			"-s", "Claude Code-credentials", "-w").Output()
		if err != nil {
			return nil, fmt.Errorf("no Claude Code CLI credentials in the keychain")
		}
		return out, nil
	}
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(home, ".claude")
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".credentials.json"))
	if err != nil {
		return nil, fmt.Errorf("no Claude Code CLI credentials in %s", filepath.Join(dir, ".credentials.json"))
	}
	return raw, nil
}

// ResolvePlan reads the provider's tier, not an assumption based on a
// generic Max subscription flag. The proxy calls this at most hourly.
func (p *Provider) ResolvePlan(ctx context.Context, a store.Account) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	profile, err := p.fetchProfile(ctx, a.Token.AccessToken)
	if err != nil {
		return "", err
	}
	return profile.plan(), nil
}

func (p claudeProfile) plan() string {
	switch p.Organization.RateLimitTier {
	case "default_claude_max_5x":
		return "claude_max_5x"
	case "default_claude_max_20x":
		return "claude_max_20x"
	case "default_claude_pro":
		return "claude_pro"
	}
	if p.Organization.Type == "claude_max" || p.HasClaudeMax {
		return "claude_max"
	}
	if p.Organization.Type == "claude_pro" || p.HasClaudePro {
		return "claude_pro"
	}
	// Seats an organization pays for, often by use with a monthly limit.
	switch p.Organization.Type {
	case "claude_enterprise":
		return "enterprise"
	case "claude_team":
		return "team"
	}
	return ""
}

func (p *Provider) fetchProfile(ctx context.Context, accessToken string) (claudeProfile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.anthropic.com/api/oauth/profile", nil)
	if err != nil {
		return claudeProfile{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("anthropic-beta", oauthBeta)
	resp, err := provider.Client().Do(req)
	if err != nil {
		return claudeProfile{}, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return claudeProfile{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return claudeProfile{}, fmt.Errorf("profile http %d", resp.StatusCode)
	}
	var profile claudeProfile
	if err := json.Unmarshal(raw, &profile); err != nil {
		return claudeProfile{}, err
	}
	profile.raw = raw
	return profile, nil
}

// gcVerifiersLocked drops verifiers for abandoned logins.
func (p *Provider) gcVerifiersLocked() {
	now := time.Now()
	for state, entry := range p.verifier {
		if now.Sub(entry.startedAt) > verifierTTL {
			delete(p.verifier, state)
		}
	}
}
