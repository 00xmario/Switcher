package codex

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"switcher/internal/provider"
	"switcher/internal/store"
)

// codexCredits is the usage response's credits: the account's Codex credit
// balance, which ChatGPT spends once the plan's windows run out. The balance
// is a decimal string, such as "58672" or "260.9493799584".
type codexCredits struct {
	HasCredits bool    `json:"has_credits"`
	Unlimited  bool    `json:"unlimited"`
	Balance    *string `json:"balance"`
}

// topUpURL is where ChatGPT keeps a Codex account's auto-reload settings,
// as its Settings → Usage page shows them.
const topUpURL = "https://chatgpt.com/backend-api/subscriptions/auto_top_up/settings"

// topUpTTL is how long auto-reload settings stay fresh: they change only
// when the user changes them, so one request per half hour is plenty.
const topUpTTL = 30 * time.Minute

// topUpStaleAfter is how long a setting outlives failed checks before it
// is dropped rather than shown as current.
const topUpStaleAfter = 2 * time.Hour

type topUpEntry struct {
	at       time.Time // last check, successful or not
	fetched  time.Time // when settings was last read
	token    string
	settings *topUpSettings
}

// topUpSettings is a known auto-reload setting; amounts are in credits.
type topUpSettings struct {
	enabled           bool
	threshold, target float64
}

// credits turns the usage response's credits into a balance, nil when the
// account has none to show: no credits and none on the way.
func (p *Provider) credits(ctx context.Context, a store.Account, c *codexCredits) *provider.Credits {
	if c == nil {
		return nil
	}
	balance := 0.0
	if c.Balance != nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(*c.Balance), 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			balance = v
		}
	}
	out := &provider.Credits{Balance: balance, Unlimited: c.Unlimited}
	if !c.Unlimited {
		if s := p.topUp(ctx, a); s != nil {
			on := s.enabled
			out.AutoReload = &on
			if on {
				out.ReloadBelow, out.ReloadTo = s.threshold, s.target
			}
		}
	}
	if !c.Unlimited && !c.HasCredits && balance == 0 && (out.AutoReload == nil || !*out.AutoReload) {
		return nil
	}
	return out
}

// topUp reads the account's auto-reload settings, from cache when fresh. A
// failure is cached too, so an account without the feature is asked once
// per half hour, and the usage reading never waits on it twice.
func (p *Provider) topUp(ctx context.Context, a store.Account) *topUpSettings {
	p.mu.Lock()
	entry, ok := p.topUps[a.ID]
	p.mu.Unlock()
	if ok && entry.token == a.Token.AccessToken && time.Since(entry.at) < topUpTTL {
		return entry.settings
	}
	settings := p.fetchTopUp(ctx, a)
	now := time.Now()
	fetched := now
	if settings == nil && ok && entry.token == a.Token.AccessToken && entry.settings != nil && now.Sub(entry.fetched) < topUpStaleAfter {
		settings, fetched = entry.settings, entry.fetched // keep the last known setting through a failed check
	}
	p.mu.Lock()
	if p.topUps == nil {
		p.topUps = map[string]topUpEntry{}
	}
	p.topUps[a.ID] = topUpEntry{at: now, fetched: fetched, token: a.Token.AccessToken, settings: settings}
	p.mu.Unlock()
	return settings
}

func (p *Provider) fetchTopUp(ctx context.Context, a store.Account) *topUpSettings {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, topUpURL, nil)
	if err != nil || p.ApplyAuth(req, a) != nil {
		return nil
	}
	resp, err := oauthHTTPClient.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	return parseTopUp(io.LimitReader(resp.Body, 64<<10))
}

// parseTopUp reads ChatGPT's auto-reload settings: is_enabled, and the
// threshold and target as decimal strings (numbers are taken too).
func parseTopUp(r io.Reader) *topUpSettings {
	var raw struct {
		Enabled   *bool           `json:"is_enabled"`
		Threshold json.RawMessage `json:"recharge_threshold"`
		Target    json.RawMessage `json:"recharge_target"`
	}
	if json.NewDecoder(r).Decode(&raw) != nil || raw.Enabled == nil {
		return nil
	}
	return &topUpSettings{enabled: *raw.Enabled, threshold: amount(raw.Threshold), target: amount(raw.Target)}
}

// amount reads a JSON number or a decimal string; 0 when it is neither.
func amount(raw json.RawMessage) float64 {
	s := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}
