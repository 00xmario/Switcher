package claude

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"switcher/internal/provider"
	"switcher/internal/store"
)

// Claude keeps an account's usage credits (the prepaid balance extra usage
// spends) apart from its usage, at the organization's prepaid/credits, as
// Claude Code's /usage-credits reads it.
const (
	// creditsTTL is how long a balance stays fresh. It moves only while the
	// account spends extra usage, so a few minutes is close enough.
	creditsTTL = 10 * time.Minute
	// creditsMissingTTL is how long an organization that has no prepaid
	// balance (Claude answered 403 or 404) is left alone.
	creditsMissingTTL = 6 * time.Hour
	// creditsStaleAfter is how long a balance outlives failed checks before
	// it is dropped rather than shown as current.
	creditsStaleAfter = time.Hour
)

type creditsEntry struct {
	at      time.Time // last check, successful or not
	fetched time.Time // when credits was last read from Claude
	ttl     time.Duration
	token   string
	credits *provider.Credits
}

// claudePrepaid is the prepaid/credits response. Amounts are in minor
// units of the currency; the balance object, when present, carries the
// exponent.
type claudePrepaid struct {
	Amount   *float64 `json:"amount"`
	Currency string   `json:"currency"`
	Balance  *struct {
		Money   *claudeMoney `json:"money"`
		Credits *claudeMoney `json:"credits"`
	} `json:"balance"`
	AutoReload *struct {
		Enabled   *bool    `json:"enabled"`
		Threshold *float64 `json:"threshold_in_minor_units"`
		ReloadTo  *float64 `json:"reload_to_in_minor_units"`
	} `json:"auto_reload_settings"`
	Tranches      []claudeTranche `json:"tranches"`
	PromoTranches []claudeTranche `json:"promo_tranches"`
}

type claudeTranche struct {
	Remaining *float64 `json:"remaining_amount_minor_units"`
	ExpiresAt *string  `json:"expires_at"`
}

// credits is the account's usage credits: the prepaid balance, with what
// this month's extra usage spent of it when the usage response said. nil
// when the account has none and extra usage is off.
func (p *Provider) credits(ctx context.Context, a store.Account, extra *claudeExtraUsage) *provider.Credits {
	var out *provider.Credits
	if c := p.prepaid(ctx, a); c != nil {
		copied := *c
		out = &copied
	}
	extraOn := extra != nil && extra.IsEnabled
	if out == nil && !extraOn {
		return nil
	}
	if out == nil {
		out = &provider.Credits{Currency: currencyCode(extra.Currency)}
	}
	if extraOn {
		if extra.UsedCredits != nil {
			spent := *extra.UsedCredits / 100
			out.MonthSpent = &spent
		}
		if extra.MonthlyLimit != nil && *extra.MonthlyLimit > 0 {
			out.MonthLimit = *extra.MonthlyLimit / 100
		}
		if out.Currency == "" {
			out.Currency = currencyCode(extra.Currency)
		}
	}
	if out.Currency == "" {
		out.Currency = "USD"
	}
	if !extraOn && out.Balance == 0 && (out.AutoReload == nil || !*out.AutoReload) {
		return nil
	}
	return out
}

// prepaid reads the organization's prepaid balance, from cache when fresh.
// A failed check keeps the last known balance.
func (p *Provider) prepaid(ctx context.Context, a store.Account) *provider.Credits {
	p.mu.Lock()
	entry, ok := p.prepaidCache[a.ID]
	p.mu.Unlock()
	if ok && entry.token == a.Token.AccessToken && time.Since(entry.at) < entry.ttl {
		return entry.credits
	}
	credits, missing, err := p.fetchPrepaid(ctx, a)
	now := time.Now()
	ttl, fetched := creditsTTL, now
	switch {
	case missing:
		ttl = creditsMissingTTL
	case err != nil && ok && entry.token == a.Token.AccessToken && now.Sub(entry.fetched) < creditsStaleAfter:
		credits, fetched = entry.credits, entry.fetched
	}
	p.mu.Lock()
	if p.prepaidCache == nil {
		p.prepaidCache = map[string]creditsEntry{}
	}
	p.prepaidCache[a.ID] = creditsEntry{at: now, fetched: fetched, ttl: ttl, token: a.Token.AccessToken, credits: credits}
	p.mu.Unlock()
	return credits
}

// fetchPrepaid asks Claude for the balance. missing says the organization
// has none to ask about.
func (p *Provider) fetchPrepaid(ctx context.Context, a store.Account) (*provider.Credits, bool, error) {
	org := organizationOf(a)
	if !validOrganization(org) {
		return nil, true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, claudeAPIBase+"/api/oauth/organizations/"+org+"/prepaid/credits", nil)
	if err != nil {
		return nil, false, err
	}
	if err := p.ApplyAuth(req, a); err != nil {
		return nil, false, err
	}
	req.Header.Set("User-Agent", claudeCodeUserAgent)
	resp, err := provider.Client().Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound:
		return nil, true, nil
	case resp.StatusCode != http.StatusOK:
		return nil, false, provider.UsageStatusError(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return nil, false, err
	}
	credits, err := parsePrepaid(raw, time.Now())
	return credits, false, err
}

// parsePrepaid turns a prepaid/credits response into a balance.
func parsePrepaid(raw []byte, now time.Time) (*provider.Credits, error) {
	var r claudePrepaid
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	exp := 2
	minor, currency := r.Amount, currencyCode(r.Currency)
	if r.Balance != nil {
		for _, m := range []*claudeMoney{r.Balance.Money, r.Balance.Credits} {
			if m == nil || m.AmountMinor == nil {
				continue
			}
			if m.Exponent != nil && *m.Exponent >= 0 && *m.Exponent <= 6 {
				exp = *m.Exponent
			}
			if minor == nil {
				minor = m.AmountMinor
			}
			if currency == "" {
				currency = currencyCode(m.Currency)
			}
			break
		}
	}
	scale := math.Pow10(exp)
	out := &provider.Credits{Currency: currency}
	if minor != nil && *minor > 0 && !math.IsInf(*minor, 0) {
		out.Balance = *minor / scale
	}
	if s := r.AutoReload; s != nil && s.Enabled != nil {
		on := *s.Enabled
		out.AutoReload = &on
		if on && s.Threshold != nil && *s.Threshold > 0 {
			out.ReloadBelow = *s.Threshold / scale
		}
		if on && s.ReloadTo != nil && *s.ReloadTo > 0 {
			out.ReloadTo = *s.ReloadTo / scale
		}
	}
	// The part of the balance that expires first: promotional credits, or
	// purchased ones under an expiry policy.
	for _, t := range append(append([]claudeTranche(nil), r.Tranches...), r.PromoTranches...) {
		if t.Remaining == nil || *t.Remaining <= 0 || t.ExpiresAt == nil {
			continue
		}
		at, err := time.Parse(time.RFC3339, *t.ExpiresAt)
		if err != nil || !at.After(now) {
			continue
		}
		switch when := at.Unix(); {
		case out.ExpiresAt == 0 || when < out.ExpiresAt:
			out.ExpiresAt, out.Expiring = when, *t.Remaining/scale
		case when == out.ExpiresAt:
			out.Expiring += *t.Remaining / scale
		}
	}
	return out, nil
}

// organizationOf is the account's organization, which the sign-in saved
// with its Claude Code identity.
func organizationOf(a store.Account) string {
	if a.ClaudeCode == nil {
		return ""
	}
	var identity struct {
		OrganizationUUID string `json:"organizationUuid"`
	}
	_ = json.Unmarshal(a.ClaudeCode.OAuthAccount, &identity)
	return strings.TrimSpace(identity.OrganizationUUID)
}

// validOrganization says org looks like the UUID Claude gives, so nothing
// else can reach the request path.
func validOrganization(org string) bool {
	if len(org) != 36 {
		return false
	}
	for i, c := range org {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// currencyCode is an ISO 4217 code such as USD, or "" for anything else, so
// an odd value never reaches a terminal or the menu bar.
func currencyCode(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) != 3 {
		return ""
	}
	for _, c := range s {
		if c < 'A' || c > 'Z' {
			return ""
		}
	}
	return s
}
