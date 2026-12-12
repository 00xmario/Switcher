package cli

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Account is one account as the command line reports it.
type Account struct {
	ID         string   `json:"id"`
	Provider   string   `json:"provider"`
	Email      string   `json:"email"`
	Plan       string   `json:"plan,omitempty"`
	Active     bool     `json:"active"`
	ClaudeCode bool     `json:"claude_code,omitempty"`
	Health     string   `json:"health,omitempty"`
	Usage      []Window `json:"usage"`
	// Credits is the account's prepaid balance, when it has one: Codex
	// credits, or Claude's usage credits (extra usage) in money.
	Credits *Credits `json:"credits,omitempty"`
	// BankedResets counts the account's unused usage-limit resets (Codex,
	// Claude); ResetKinds splits them by kind, such as Claude's Fable reset.
	BankedResets int         `json:"banked_resets,omitempty"`
	ResetKinds   []ResetKind `json:"reset_kinds,omitempty"`
	// UsageLimit is the share of the weekly or monthly usage the account
	// keeps; AtLimit says it reached it, so Switcher moved away from it.
	UsageLimit int  `json:"usage_limit,omitempty"`
	AtLimit    bool `json:"at_limit,omitempty"`
	// EndDate is the day the account's subscription ends (YYYY-MM-DD), as
	// set with switcher ends; Ending says it is not over, so Switcher uses
	// the account first. PaidThrough is when the provider says it is paid
	// through (Codex), a unix time.
	EndDate     string `json:"end_date,omitempty"`
	Ending      bool   `json:"ending,omitempty"`
	PaidThrough int64  `json:"paid_through,omitempty"`
	// AutoFableReset is when Switcher spends a banked Fable reset by itself
	// (Claude): "off", "fable", "weekly" or "both".
	AutoFableReset string `json:"auto_fable_reset,omitempty"`
	// Inactive: kept, but hidden from the menu bar and never checked or used.
	Inactive bool `json:"inactive,omitempty"`
	// AutoUseReset is whether Switcher spends a banked reset by itself:
	// "on", "off" or "global" (the auto_use_reset setting decides);
	// AutoUseResetEffective is what that comes to.
	AutoUseReset          string `json:"auto_use_reset,omitempty"`
	AutoUseResetEffective bool   `json:"auto_use_reset_effective,omitempty"`
	nextReset             string
	// loginKept: Claude Code is signed in with this account, but its requests
	// use the selected one.
	loginKept bool
}

// Credits is a prepaid balance an account spends beyond its plan. Balance
// counts credits when Currency is empty (Codex), otherwise money (Claude).
// AutoReload is absent when not known; it tops the balance up to ReloadTo
// once it falls to ReloadBelow. ExpiresAt (unix) is when the part that
// expires first does, Expiring how much that is. MonthSpent and MonthLimit
// are this month's extra usage and its cap (Claude Pro and Max).
type Credits struct {
	Balance     float64  `json:"balance"`
	Currency    string   `json:"currency,omitempty"`
	Unlimited   bool     `json:"unlimited,omitempty"`
	AutoReload  *bool    `json:"auto_reload,omitempty"`
	ReloadBelow float64  `json:"reload_below,omitempty"`
	ReloadTo    float64  `json:"reload_to,omitempty"`
	ExpiresAt   int64    `json:"expires_at,omitempty"`
	Expiring    float64  `json:"expiring,omitempty"`
	MonthSpent  *float64 `json:"month_spent,omitempty"`
	MonthLimit  float64  `json:"month_limit,omitempty"`
}

// ResetKind is one kind of banked reset and how many are left. Unusable says
// why the provider would refuse one right now.
type ResetKind struct {
	Kind     string `json:"kind"`
	Count    int    `json:"count"`
	Unusable string `json:"unusable,omitempty"`
	nextID   string
}

// Window is one usage window, such as a five-hour session or a week.
type Window struct {
	Label       string  `json:"label"`
	UsedPercent float64 `json:"used_percent"`
	ResetsAt    int64   `json:"resets_at,omitempty"`
	// A window measured in money, such as a Claude Enterprise or Team
	// seat's monthly spend limit: Spent and Limit in Currency's units.
	// Uncapped means no limit is set, so UsedPercent says nothing.
	Spent    *float64 `json:"spent,omitempty"`
	Limit    float64  `json:"limit,omitempty"`
	Currency string   `json:"currency,omitempty"`
	Uncapped bool     `json:"uncapped,omitempty"`
}

type serverState struct {
	Version    string `json:"version"`
	HandedBack bool   `json:"handed_back,omitempty"`
	Update     *struct {
		Latest    string `json:"latest"`
		Available bool   `json:"update_available"`
	} `json:"update"`
	Order        []string       `json:"order"`
	Accounts     []apiAccount   `json:"accounts"`
	DesktopRelay map[string]any `json:"desktop_relay"`
}

// apiAccount is one account as the server's API sends it: in the state, and
// in the answers to a login import or an added key.
type apiAccount struct {
	ID           string `json:"id"`
	Provider     string `json:"provider"`
	Email        string `json:"email"`
	Plan         string `json:"plan"`
	Active       bool   `json:"active"`
	NativeActive bool   `json:"native_active"`
	NativeSwitch bool   `json:"native_switch_available"`
	Usage        *struct {
		Windows []Window `json:"windows"`
		Credits *Credits `json:"credits"`
	} `json:"usage"`
	Health *struct {
		Condition string `json:"condition"`
	} `json:"health"`
	ResetCredits *struct {
		Count  int    `json:"count"`
		NextID string `json:"next_id"`
		Kinds  []struct {
			Kind     string `json:"kind"`
			Count    int    `json:"count"`
			NextID   string `json:"next_id"`
			Unusable string `json:"unusable"`
		} `json:"kinds"`
	} `json:"reset_credits"`
	UsageLimit     int    `json:"usage_limit"`
	AtLimit        bool   `json:"at_limit"`
	EndDate        string `json:"end_date"`
	Ending         bool   `json:"ending"`
	PaidThrough    int64  `json:"paid_through"`
	AutoFableReset string `json:"auto_fable_reset"`
	Inactive       bool   `json:"inactive"`
	AutoUseReset   string `json:"auto_use_reset"`
	AutoUseResetOn bool   `json:"auto_use_reset_effective"`
}

func (a apiAccount) account() Account {
	account := Account{ID: a.ID, Provider: a.Provider, Email: a.Email, Plan: a.Plan, Active: a.Active, ClaudeCode: a.NativeActive, loginKept: a.NativeActive && !a.NativeSwitch, Usage: []Window{},
		UsageLimit: a.UsageLimit, AtLimit: a.AtLimit && a.UsageLimit > 0,
		EndDate: a.EndDate, Ending: a.Ending && a.EndDate != "", PaidThrough: a.PaidThrough, AutoFableReset: a.AutoFableReset, Inactive: a.Inactive,
		AutoUseReset: a.AutoUseReset, AutoUseResetEffective: a.AutoUseResetOn}
	if a.Usage != nil && a.Usage.Windows != nil {
		account.Usage = a.Usage.Windows
	}
	if a.Usage != nil {
		account.Credits = a.Usage.Credits
	}
	if a.Health != nil {
		account.Health = a.Health.Condition
	}
	if a.ResetCredits != nil {
		account.BankedResets, account.nextReset = a.ResetCredits.Count, a.ResetCredits.NextID
		for _, k := range a.ResetCredits.Kinds {
			account.ResetKinds = append(account.ResetKinds, ResetKind{Kind: k.Kind, Count: k.Count, Unusable: k.Unusable, nextID: k.NextID})
		}
	}
	return account
}

// added is the account a login import or an added key answers with, or nil.
func (a *apiAccount) added() *Account {
	if a == nil {
		return nil
	}
	account := a.account()
	return &account
}

func (c *ctx) state() (serverState, []Account, error) {
	var st serverState
	if err := c.cl.call(http.MethodGet, "/api/state", nil, &st); err != nil {
		return st, nil, err
	}
	accounts := make([]Account, 0, len(st.Accounts))
	for _, a := range st.Accounts {
		accounts = append(accounts, a.account())
	}
	// Providers in the dashboard's order, active account first.
	rank := func(p string) int {
		if i := slices.Index(st.Order, p); i >= 0 {
			return i
		}
		return len(st.Order)
	}
	slices.SortStableFunc(accounts, func(a, b Account) int {
		if d := rank(a.Provider) - rank(b.Provider); d != 0 {
			return d
		}
		if a.Provider != b.Provider {
			return strings.Compare(a.Provider, b.Provider)
		}
		if a.Active != b.Active {
			if a.Active {
				return -1
			}
			return 1
		}
		return 0
	})
	return st, accounts, nil
}

// resolve finds one account by id, provider:email, email, the start of its id
// or a unique part of its email.
func resolve(ref string, accounts []Account) (Account, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return Account{}, usagef("missing account")
	}
	for _, a := range accounts {
		if a.ID == ref {
			return a, nil
		}
	}
	provider, email, scoped := strings.Cut(ref, ":")
	matchers := []func(Account) bool{
		func(a Account) bool { return scoped && a.Provider == provider && strings.EqualFold(a.Email, email) },
		func(a Account) bool { return strings.EqualFold(a.Email, ref) },
		func(a Account) bool { return strings.HasPrefix(a.ID, ref) },
		func(a Account) bool { return strings.Contains(strings.ToLower(a.Email), strings.ToLower(ref)) },
	}
	for _, match := range matchers {
		var found []Account
		for _, a := range accounts {
			if match(a) {
				found = append(found, a)
			}
		}
		switch len(found) {
		case 0:
			continue
		case 1:
			return found[0], nil
		}
		names := make([]string, len(found))
		for i, a := range found {
			names[i] = fmt.Sprintf("%s:%s (%s)", a.Provider, a.Email, a.ID)
		}
		return Account{}, fmt.Errorf("%q matches %d accounts: %s", ref, len(found), strings.Join(names, ", "))
	}
	return Account{}, fmt.Errorf("no account matches %q; run 'switcher accounts' to list them", ref)
}

// usageText says each window's share left, as the dashboard and the menu
// do; --json keeps used_percent.
func usageText(windows []Window) string {
	parts := make([]string, 0, len(windows))
	for _, w := range windows {
		spent := 0.0
		if w.Spent != nil {
			spent = *w.Spent
		}
		switch {
		case w.Uncapped:
			parts = append(parts, fmt.Sprintf("%s %s spent, no limit", w.Label, money(spent, w.Currency)))
		case w.Limit > 0:
			parts = append(parts, fmt.Sprintf("%s %.0f%% left (%s of %s spent)", w.Label, max(0, 100-w.UsedPercent), money(spent, w.Currency), money(w.Limit, w.Currency)))
		default:
			parts = append(parts, fmt.Sprintf("%s %.0f%% left", w.Label, max(0, 100-w.UsedPercent)))
		}
	}
	return strings.Join(parts, "  ")
}

// creditsText is a prepaid balance: "Credits 58,672 (auto-reload off)", or
// for Claude "Credits $197.86 ($12.40 of $50.00 this month)".
func creditsText(c *Credits, now time.Time) string {
	if c == nil {
		return ""
	}
	text := "Credits "
	switch {
	case c.Unlimited:
		text += "unlimited"
	case c.Currency == "":
		text += thousands(c.Balance)
	default:
		text += money(c.Balance, c.Currency)
	}
	var notes []string
	if c.AutoReload != nil {
		switch {
		case *c.AutoReload && c.ReloadTo > 0 && c.ReloadBelow > 0:
			notes = append(notes, fmt.Sprintf("auto-reload to %s below %s", creditAmount(c.ReloadTo, c.Currency), creditAmount(c.ReloadBelow, c.Currency)))
		case *c.AutoReload:
			notes = append(notes, "auto-reload on")
		default:
			notes = append(notes, "auto-reload off")
		}
	}
	if c.Currency != "" && c.MonthSpent != nil {
		if c.MonthLimit > 0 {
			notes = append(notes, fmt.Sprintf("%s of %s this month", money(*c.MonthSpent, c.Currency), money(c.MonthLimit, c.Currency)))
		} else {
			notes = append(notes, money(*c.MonthSpent, c.Currency)+" this month")
		}
	}
	if c.ExpiresAt > now.Unix() && c.Expiring > 0 {
		notes = append(notes, fmt.Sprintf("%s expire %s", creditAmount(c.Expiring, c.Currency), time.Unix(c.ExpiresAt, 0).Format("Jan 2")))
	}
	if len(notes) > 0 {
		text += " (" + strings.Join(notes, ", ") + ")"
	}
	return text
}

// creditAmount is an amount of credits or money.
func creditAmount(v float64, currency string) string {
	if currency == "" {
		return thousands(v)
	}
	return money(v, currency)
}

// thousands writes a whole number with separators: 58,672.
func thousands(v float64) string {
	whole := strconv.FormatInt(int64(math.Round(max(0, v))), 10)
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	return whole
}

// money writes an amount in its currency, as $12.50 for dollars.
func money(amount float64, currency string) string {
	symbols := map[string]string{"": "$", "USD": "$", "EUR": "€", "GBP": "£"}
	if sym, ok := symbols[strings.ToUpper(currency)]; ok {
		return fmt.Sprintf("%s%.2f", sym, amount)
	}
	return fmt.Sprintf("%.2f %s", amount, strings.ToUpper(currency))
}

func healthText(condition string) string {
	switch condition {
	case "", "usage_current", "checking":
		return ""
	case "needs_relogin":
		return "needs relogin"
	case "usage_unavailable":
		return "usage unavailable"
	}
	return strings.ReplaceAll(condition, "_", " ")
}

// accountTable lists accounts by provider, the active one marked.
func accountTable(accounts []Account) string {
	if len(accounts) == 0 {
		return "No accounts yet. Add one with: switcher login claude"
	}
	var rows [][]string
	last := ""
	for _, a := range accounts {
		if a.Provider != last {
			if last != "" {
				rows = append(rows, nil)
			}
			rows = append(rows, []string{providerName(a.Provider)})
			last = a.Provider
		}
		mark := " "
		if a.Active {
			mark = "●"
		}
		notes := []string{}
		switch {
		case a.loginKept:
			// Claude Code is signed in here, but uses the account marked ●.
			notes = append(notes, "Claude Code's login")
		case a.ClaudeCode:
			notes = append(notes, "Claude Code")
		}
		if a.Inactive {
			notes = append(notes, "inactive")
		} else if h := healthText(a.Health); h != "" {
			notes = append(notes, h)
		}
		switch {
		case a.AtLimit:
			notes = append(notes, fmt.Sprintf("at its %d%% limit", a.UsageLimit))
		case a.UsageLimit > 0:
			notes = append(notes, fmt.Sprintf("keeps %d%%", a.UsageLimit))
		}
		if e := endingText(a, time.Now()); e != "" {
			notes = append(notes, e)
		}
		plan := planNames[a.Plan]
		if plan == "" {
			plan = a.Plan
		}
		row := []string{"  " + mark + " " + a.Email, plan, strings.TrimSpace(usageText(a.Usage) + "  " + creditsText(a.Credits, time.Now()))}
		if len(notes) > 0 {
			row = append(row, "· "+strings.Join(notes, ", "))
		}
		rows = append(rows, row)
	}
	return table(rows)
}

func runAccounts(c *ctx, args []string) error {
	fs := c.flags("accounts")
	provider := fs.String("provider", "", "")
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	_, accounts, err := c.state()
	if err != nil {
		return err
	}
	if *provider != "" {
		if err := knownProvider(*provider); err != nil {
			return err
		}
		accounts = slices.DeleteFunc(accounts, func(a Account) bool { return a.Provider != *provider })
	}
	c.result(map[string]any{"accounts": accounts}, accountTable(accounts))
	return nil
}

func runUse(c *ctx, args []string) error {
	pos, err := c.parse(c.flags("use"), args, 1, 1)
	if err != nil {
		return err
	}
	_, accounts, err := c.state()
	if err != nil {
		return err
	}
	account, err := resolve(pos[0], accounts)
	if err != nil {
		return err
	}
	var answer struct {
		Host   string `json:"host"` // the host whose Claude Code a switch from here changes
		Native *struct {
			Changed bool   `json:"changed"`
			Message string `json:"message"`
		} `json:"native"`
		// Apps is what an Antigravity switch did to agy and its app.
		Apps *struct {
			Changed bool   `json:"changed"`
			Message string `json:"message"`
		} `json:"apps"`
	}
	if err := c.cl.call(http.MethodPost, "/api/accounts/"+url.PathEscape(account.ID)+"/activate", nil, &answer); err != nil {
		return err
	}
	account.Active = true
	switched := answer.Native != nil && answer.Native.Changed
	human := fmt.Sprintf("%s now uses %s.", providerName(account.Provider), account.Email)
	switch {
	case answer.Apps != nil:
		human += " " + answer.Apps.Message
	case answer.Host != "" && answer.Native != nil:
		human += " " + answer.Native.Message // about the host's Claude Code
	case switched:
		human += " Claude Code switched too."
	case answer.Native != nil:
		human += " Claude Code already used it."
	}
	out := map[string]any{"account": account, "claude_code_switched": switched}
	if answer.Apps != nil {
		out["antigravity_switched"] = answer.Apps.Changed
	}
	if answer.Host != "" {
		out["claude_code_host"] = answer.Host // whose Claude Code claude_code_switched is about
	}
	c.result(out, human)
	return nil
}

const limitHelp = `Keeps a share of an account's weekly or monthly usage for what Switcher
cannot route, such as the Claude and ChatGPT chat apps. Once the account has
that much or less left, Switcher moves its provider to the account with the
most usage left and does not move back to it on its own. With no other
account to move to, it keeps using this one.

  switcher limit me@example.com 10     keep 10%: switch away at 10% left
  switcher limit me@example.com off    use it all again
  switcher limit me@example.com        show its limit

On a Mac that uses another Switcher's accounts, the limit is set on that
Switcher and applies everywhere.
`

func runLimit(c *ctx, args []string) error {
	pos, err := c.parse(c.flags("limit"), args, 1, 2)
	if err != nil {
		return err
	}
	_, accounts, err := c.state()
	if err != nil {
		return err
	}
	account, err := resolve(pos[0], accounts)
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		human := fmt.Sprintf("%s has no usage limit.", account.Email)
		switch {
		case account.AtLimit:
			human = fmt.Sprintf("%s keeps %d%% of its usage and has reached that.", account.Email, account.UsageLimit)
		case account.UsageLimit > 0:
			human = fmt.Sprintf("%s keeps %d%% of its usage: Switcher moves away at %d%% left.", account.Email, account.UsageLimit, account.UsageLimit)
		}
		c.result(map[string]any{"account": account}, human)
		return nil
	}
	limit, err := parseLimit(pos[1])
	if err != nil {
		return err
	}
	var answer struct {
		Account *apiAccount `json:"account"`
	}
	if err := c.cl.call(http.MethodPatch, "/api/accounts/"+url.PathEscape(account.ID), map[string]int{"usage_limit": limit}, &answer); err != nil {
		return err
	}
	if updated := answer.Account.added(); updated != nil {
		account = *updated
	} else {
		account.UsageLimit = limit
	}
	human := fmt.Sprintf("%s has no usage limit now.", account.Email)
	if limit > 0 {
		human = fmt.Sprintf("%s keeps %d%%: Switcher moves %s to another account at %d%% left.", account.Email, limit, providerName(account.Provider), limit)
	}
	c.result(map[string]any{"account": account}, human)
	return nil
}

const endsHelp = `Tell Switcher the day an account's subscription ends, such as a Claude
subscription canceled for November 29: no provider tells Switcher that. Until
that day is over, Switcher uses the account first, so the usage you paid for
is not lost. It picks it over the others, and moves its provider onto it
whenever it has room again, unless you picked another account yourself.
Claude Code's own login moves only with Switch Claude automatically on.

  switcher ends me@example.com 2026-11-29   it ends with November 29
  switcher ends me@example.com off          forget the date
  switcher ends me@example.com              show it

Claude shows the day under Settings → Billing ("Your subscription will be
canceled on ..."). For a Codex account Switcher shows the day ChatGPT says
it is paid through; set it here if that is when it ends.
`

func runEnds(c *ctx, args []string) error {
	pos, err := c.parse(c.flags("ends"), args, 1, 2)
	if err != nil {
		return err
	}
	_, accounts, err := c.state()
	if err != nil {
		return err
	}
	account, err := resolve(pos[0], accounts)
	if err != nil {
		return err
	}
	if len(pos) == 1 {
		human := fmt.Sprintf("%s has no end date.", account.Email)
		if e := endingText(account, time.Now()); e != "" {
			human = fmt.Sprintf("%s: %s.", account.Email, e)
		}
		c.result(map[string]any{"account": account}, human)
		return nil
	}
	day := strings.ToLower(strings.TrimSpace(pos[1]))
	if day == "off" || day == "none" {
		day = ""
	} else if _, err := time.ParseInLocation(time.DateOnly, day, time.Local); err != nil {
		return usagef("an end date is a day like 2026-11-29, or off")
	}
	var answer struct {
		Account *apiAccount `json:"account"`
	}
	if err := c.cl.call(http.MethodPatch, "/api/accounts/"+url.PathEscape(account.ID), map[string]string{"end_date": day}, &answer); err != nil {
		return err
	}
	if updated := answer.Account.added(); updated != nil {
		account = *updated
	} else {
		account.EndDate, account.Ending = day, day != ""
	}
	human := fmt.Sprintf("%s has no end date now.", account.Email)
	if day != "" {
		human = fmt.Sprintf("%s ends with %s: Switcher uses it first until then.", account.Email, endDayText(day))
	}
	c.result(map[string]any{"account": account}, human)
	return nil
}

const inactiveHelp = `Make an account inactive instead of removing it, such as one whose
subscription ended. Switcher keeps it but leaves it out of the menu bar,
forgets its usage, and never checks, selects or switches to it; the selection
and Claude Code's login move off it. Make it active again to use it.

  switcher inactive me@example.com on    make it inactive
  switcher inactive me@example.com off   make it active again
  switcher inactive me@example.com       show which it is`

func runInactive(c *ctx, args []string) error {
	pos, err := c.parse(c.flags("inactive"), args, 1, 2)
	if err != nil {
		return err
	}
	_, accounts, err := c.state()
	if err != nil {
		return err
	}
	account, err := resolve(pos[0], accounts)
	if err != nil {
		return err
	}
	text := func(a Account) string {
		if a.Inactive {
			return a.Email + " is inactive: hidden from the menu bar, not checked or used."
		}
		return a.Email + " is active."
	}
	if len(pos) == 1 {
		c.result(map[string]any{"account": account}, text(account))
		return nil
	}
	var on bool
	switch strings.ToLower(strings.TrimSpace(pos[1])) {
	case "on", "yes", "true":
		on = true
	case "off", "no", "false":
	default:
		return usagef("say on or off")
	}
	var answer struct {
		Account *apiAccount `json:"account"`
	}
	if err := c.cl.call(http.MethodPatch, "/api/accounts/"+url.PathEscape(account.ID), map[string]bool{"inactive": on}, &answer); err != nil {
		return err
	}
	if updated := answer.Account.added(); updated != nil {
		account = *updated
	} else {
		account.Inactive = on
	}
	c.result(map[string]any{"account": account}, text(account))
	return nil
}

const fableResetHelp = `Let a Claude account spend its banked Fable resets by itself. A Fable reset
refills Fable's own limit and gives back part of the weekly usage. Off by
default; Switcher checks after every usage poll, whichever way the account is
used, and spends at most one at a time.

  switcher fable-reset me@example.com fable    when Fable's limit is used up
  switcher fable-reset me@example.com weekly   when the weekly limit is used up
  switcher fable-reset me@example.com both     when either is used up
  switcher fable-reset me@example.com off      never by itself
  switcher fable-reset me@example.com          show the setting`

// fableResetText says when an account spends a Fable reset by itself.
func fableResetText(setting string) string {
	switch setting {
	case "fable":
		return "spends a Fable reset by itself when Fable's limit is used up"
	case "weekly":
		return "spends a Fable reset by itself when the weekly limit is used up"
	case "both":
		return "spends a Fable reset by itself when Fable's or the weekly limit is used up"
	}
	return "never spends a Fable reset by itself"
}

func runFableReset(c *ctx, args []string) error {
	pos, err := c.parse(c.flags("fable-reset"), args, 1, 2)
	if err != nil {
		return err
	}
	_, accounts, err := c.state()
	if err != nil {
		return err
	}
	account, err := resolve(pos[0], accounts)
	if err != nil {
		return err
	}
	if account.Provider != "claude" {
		return usagef("only Claude accounts bank Fable resets")
	}
	if len(pos) == 1 {
		c.result(map[string]any{"account": account}, fmt.Sprintf("%s %s.", account.Email, fableResetText(account.AutoFableReset)))
		return nil
	}
	setting := strings.ToLower(strings.TrimSpace(pos[1]))
	switch setting {
	case "fable", "weekly", "both", "off":
	case "either":
		setting = "both"
	default:
		return usagef("say fable, weekly, both or off")
	}
	var answer struct {
		Account *apiAccount `json:"account"`
	}
	if err := c.cl.call(http.MethodPatch, "/api/accounts/"+url.PathEscape(account.ID), map[string]string{"auto_fable_reset": setting}, &answer); err != nil {
		return err
	}
	if updated := answer.Account.added(); updated != nil {
		account = *updated
	} else {
		account.AutoFableReset = setting
	}
	c.result(map[string]any{"account": account}, fmt.Sprintf("%s %s.", account.Email, fableResetText(account.AutoFableReset)))
	return nil
}

// endDayText writes a day (YYYY-MM-DD) as "Nov 29", with the year when it is
// not this one.
func endDayText(day string) string {
	t, err := time.ParseInLocation(time.DateOnly, day, time.Local)
	if err != nil {
		return day
	}
	if t.Year() != time.Now().Year() {
		return t.Format("Jan 2, 2006")
	}
	return t.Format("Jan 2")
}

// inDays says how far off a day is: "today", "tomorrow", "in 7 days".
func inDays(n int) string {
	switch {
	case n <= 0:
		return "today"
	case n == 1:
		return "tomorrow"
	}
	return fmt.Sprintf("in %d days", n)
}

// endingText is what the account list says about when a subscription ends:
// the day set and the days left, or the day the provider says it is paid
// through; "" for neither.
func endingText(a Account, now time.Time) string {
	if a.EndDate != "" {
		day, err := time.ParseInLocation(time.DateOnly, a.EndDate, time.Local)
		if err != nil {
			return ""
		}
		if !a.Ending {
			return "ended " + endDayText(a.EndDate)
		}
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
		return fmt.Sprintf("ends %s (%s), used first", endDayText(a.EndDate), inDays(int(day.Sub(today).Round(24*time.Hour).Hours()/24)))
	}
	if a.PaidThrough > now.Unix() {
		return "paid through " + endDayText(time.Unix(a.PaidThrough, 0).Format(time.DateOnly))
	}
	return ""
}

// parseLimit reads a usage limit: a percentage from 1 to 95, with or without
// the percent sign, or off (0).
func parseLimit(text string) (int, error) {
	text = strings.TrimSuffix(strings.TrimSpace(strings.ToLower(text)), "%")
	if text == "off" || text == "none" || text == "0" {
		return 0, nil
	}
	var limit int
	if _, err := fmt.Sscanf(text, "%d", &limit); err != nil || fmt.Sprint(limit) != text || limit < 1 || limit > 95 {
		return 0, usagef("a limit is a percentage from 1 to 95, or off")
	}
	return limit, nil
}

func runRemove(c *ctx, args []string) error {
	fs := c.flags("remove")
	yes := fs.Bool("yes", false, "")
	pos, err := c.parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	_, accounts, err := c.state()
	if err != nil {
		return err
	}
	account, err := resolve(pos[0], accounts)
	if err != nil {
		return err
	}
	if !*yes {
		return usagef("this removes %s:%s from Switcher; add --yes to confirm", account.Provider, account.Email)
	}
	if err := c.cl.call(http.MethodDelete, "/api/accounts/"+url.PathEscape(account.ID), nil, nil); err != nil {
		return err
	}
	c.result(map[string]any{"removed": account}, fmt.Sprintf("Removed %s account %s.", providerName(account.Provider), account.Email))
	return nil
}

const resetHelp = `Spends one banked usage-limit reset (Codex, Claude) on an account, so it can
be used again right away. Name the account, or a provider for its active account:

  switcher reset codex --yes
  switcher reset me@example.com --yes

Claude banks kinds of reset, such as a Fable reset and a weekly reset. Choose
one with --kind (the start of its name is enough); without it the reset
Claude suggests is used:

  switcher reset claude --kind fable --yes

Banked resets cannot be given back, so the command asks for --yes.
`

func runReset(c *ctx, args []string) error {
	fs := c.flags("reset")
	yes := fs.Bool("yes", false, "")
	kind := fs.String("kind", "", "")
	pos, err := c.parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	_, accounts, err := c.state()
	if err != nil {
		return err
	}
	var account Account
	if _, provider := providerNames[pos[0]]; provider {
		found := false
		for _, a := range accounts {
			if a.Provider == pos[0] && a.Active {
				account, found = a, true
			}
		}
		if !found {
			return fmt.Errorf("no %s account is in use", providerName(pos[0]))
		}
	} else if account, err = resolve(pos[0], accounts); err != nil {
		return err
	}
	if account.nextReset == "" {
		return fmt.Errorf("%s has no banked reset", account.Email)
	}
	credit, count, what := account.nextReset, account.BankedResets, "banked reset"
	if want := strings.ToLower(strings.TrimSpace(*kind)); want != "" || len(account.ResetKinds) > 0 {
		var chosen *ResetKind
		for i, k := range account.ResetKinds {
			if want == "" && k.nextID == account.nextReset || want != "" && strings.HasPrefix(strings.ToLower(k.Kind), want) {
				if chosen != nil && want != "" {
					return usagef("--kind %q fits both %s and %s; give more of the name", *kind, chosen.Kind, k.Kind)
				}
				if chosen == nil {
					chosen = &account.ResetKinds[i]
				}
			}
		}
		if chosen == nil && want != "" {
			names := make([]string, 0, len(account.ResetKinds))
			for _, k := range account.ResetKinds {
				names = append(names, k.Kind)
			}
			if len(names) == 0 {
				return fmt.Errorf("%s has no kinds of reset to choose from", account.Email)
			}
			return fmt.Errorf("%s has no %q reset; it has: %s", account.Email, *kind, strings.Join(names, ", "))
		}
		if chosen != nil {
			credit, count, what = chosen.nextID, chosen.Count, strings.ToLower(chosen.Kind)
		}
	}
	if !*yes {
		plural := "s"
		if count == 1 {
			plural = ""
		}
		return usagef("this spends one of the %d %s%s of %s; add --yes to confirm", count, what, plural, account.Email)
	}
	var answer struct {
		Outcome string `json:"outcome"`
		Usage   *struct {
			Windows []Window `json:"windows"`
		} `json:"usage"`
		Account *struct {
			ResetCredits *struct {
				Count int `json:"count"`
			} `json:"reset_credits"`
		} `json:"account"`
	}
	if err := c.cl.call(http.MethodPost, "/api/accounts/"+url.PathEscape(account.ID)+"/use-reset", map[string]string{"credit_id": credit}, &answer); err != nil {
		return err
	}
	left := 0
	if answer.Account != nil && answer.Account.ResetCredits != nil {
		left = answer.Account.ResetCredits.Count
	}
	human := map[string]string{
		"reset":            fmt.Sprintf("Used a banked reset on %s.", account.Email),
		"already_redeemed": fmt.Sprintf("That reset was already used on %s.", account.Email),
		"nothing_to_reset": fmt.Sprintf("%s has nothing to reset right now; the reset was kept.", account.Email),
		"already_used":     fmt.Sprintf("That reset was already used on %s.", account.Email),
		"cooldown":         fmt.Sprintf("That reset is cooling down on %s; nothing was used.", account.Email),
		"unavailable":      fmt.Sprintf("Claude couldn't reset the limits of %s; nothing was used.", account.Email),
		"not_next_grant":   fmt.Sprintf("Claude wants the reset it suggests used first on %s; nothing was used. Try without --kind.", account.Email),
	}[answer.Outcome]
	if human == "" {
		human = fmt.Sprintf("The provider answered %q for %s.", answer.Outcome, account.Email)
	}
	human += fmt.Sprintf(" %d banked reset%s left.", left, map[bool]string{true: "", false: "s"}[left == 1])
	c.result(map[string]any{"account": account.ID, "outcome": answer.Outcome, "banked_resets_left": left}, human)
	return nil
}

func runRefresh(c *ctx, args []string) error {
	pos, err := c.parse(c.flags("refresh"), args, 0, 1)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		if err := c.cl.call(http.MethodPost, "/api/usage/refresh", nil, nil); err != nil {
			return err
		}
		c.result(map[string]any{"refreshed": "all"}, "Refreshing usage for every account.")
		return nil
	}
	_, accounts, err := c.state()
	if err != nil {
		return err
	}
	account, err := resolve(pos[0], accounts)
	if err != nil {
		return err
	}
	if err := c.cl.call(http.MethodPost, "/api/accounts/"+url.PathEscape(account.ID)+"/refresh", nil, nil); err != nil {
		return err
	}
	c.result(map[string]any{"refreshed": account.ID}, fmt.Sprintf("Refreshed usage for %s.", account.Email))
	return nil
}
