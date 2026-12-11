package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"switcher/internal/quota"
	"switcher/internal/usage"
)

const insightsHelp = `Shows how much the user's AI tools used: tokens and their cost at API
prices, by model, provider and computer, the busiest day and hour, sessions,
streaks, and this week and month against the last. This is what the
dashboard's Insights tab shows. It counts the local logs of Claude Code,
Codex and the other tools on every computer that shares its usage.

  switcher insights                 the last 30 days
  switcher insights --range 7       7, 30, 90 or 365 days, or all
  switcher insights --full          also every day, hour and month (long)
`

func runInsights(c *ctx, args []string) error {
	fs := c.flags("insights")
	span := fs.String("range", "30", "")
	full := fs.Bool("full", false, "")
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	if !slices.Contains([]string{"7", "30", "90", "365", "all"}, *span) {
		return usagef("--range takes 7, 30, 90, 365 or all")
	}
	var answer struct {
		Scanning bool            `json:"scanning"`
		Stale    bool            `json:"stale"`
		Insights *usage.Insights `json:"insights"`
		Sharing  json.RawMessage `json:"sharing,omitempty"`
	}
	// The first look after a start reads the logs; it takes a moment.
	err := wait(60*time.Second, time.Second, func() (bool, error) {
		answer.Insights = nil
		if err := c.cl.call(http.MethodGet, "/api/insights?range="+url.QueryEscape(*span), nil, &answer); err != nil {
			return false, err
		}
		return !answer.Scanning && answer.Insights != nil, nil
	})
	if err != nil {
		return err
	}
	in := answer.Insights
	if c.json {
		if *full {
			c.emit(answer)
			return nil
		}
		// Without --full the long per-day, per-hour and per-month lists
		// are left out, so an agent reads the summary.
		short, _ := withoutKeys(in).(map[string]any)
		for _, key := range []string{"days", "weekdays", "hours", "grid", "months"} {
			delete(short, key)
		}
		out := map[string]any{"stale": answer.Stale, "insights": short}
		if len(answer.Sharing) > 0 {
			out["sharing"] = answer.Sharing
		}
		c.emit(out)
		return nil
	}
	t := in.Totals
	lines := []string{fmt.Sprintf("%s to %s: %s tokens, %s at API prices, %d sessions on %d days",
		in.Since, in.Until, tokens(t.Tokens), money(t.Cost, "USD"), t.Sessions, t.ActiveDays)}
	if t.CacheSavings > 0 {
		lines = append(lines, fmt.Sprintf("Cache reads saved %s (%.0f%% of input came from the cache).", money(t.CacheSavings, "USD"), t.CachedShare*100))
	}
	cmp := in.Compare
	lines = append(lines, fmt.Sprintf("This week %s (%s), last week %s (%s).", tokens(cmp.ThisWeek.Tokens), money(cmp.ThisWeek.Cost, "USD"), tokens(cmp.LastWeek.Tokens), money(cmp.LastWeek.Cost, "USD")))
	if in.PeakDay != nil {
		lines = append(lines, fmt.Sprintf("Busiest day: %s, %s tokens (%s).", in.PeakDay.Day, tokens(in.PeakDay.Tokens), money(in.PeakDay.Cost, "USD")))
	}
	if in.Streaks.Current > 0 || in.Streaks.Longest > 0 {
		lines = append(lines, fmt.Sprintf("Streak: %d days now, %d at most.", in.Streaks.Current, in.Streaks.Longest))
	}
	if len(in.Providers) > 0 {
		var rows [][]string
		for _, p := range in.Providers {
			rows = append(rows, []string{"  " + providerName(p.Provider), tokens(p.Tokens), money(p.Cost, "USD"), fmt.Sprintf("%.0f%%", p.CostShare*100)})
		}
		lines = append(lines, "", "By provider:", table(rows))
	}
	if len(in.Models) > 0 {
		var rows [][]string
		for i, m := range in.Models {
			if i == 8 {
				break
			}
			rows = append(rows, []string{"  " + plainName(m.Model), tokens(m.Tokens), money(m.Cost, "USD"), fmt.Sprintf("%.0f%%", m.CostShare*100)})
		}
		lines = append(lines, "", "By model:", table(rows))
	}
	if len(in.Devices) > 1 {
		var rows [][]string
		for _, d := range in.Devices {
			rows = append(rows, []string{"  " + plainName(d.Name), tokens(d.Tokens), money(d.Cost, "USD")})
		}
		lines = append(lines, "", "By computer:", table(rows))
	}
	fmt.Fprintln(c.out, strings.Join(lines, "\n"))
	return nil
}

// tokens writes a count of tokens short: 1.2M, 830K.
func tokens(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	case n >= 1_000:
		return fmt.Sprintf("%.0fK", float64(n)/1e3)
	}
	return strconv.FormatInt(n, 10)
}

const forecastHelp = `Shows where each provider's accounts are heading: how much of each
window is left across all its accounts, how fast it is being used, when the
first account and all of them would run out at that pace, the next reset,
and what happened (limits reached, resets, switches). This is the
dashboard's Insights → Limits view.

  switcher forecast                 the last 7 days, at the last 3 hours' pace
  switcher forecast --days 1        1, 7 or 30 days of history
  switcher forecast --burn 24       the pace of the last 1, 3, 6 or 24 hours
  switcher forecast --full          also every recorded point (long)
`

func runForecast(c *ctx, args []string) error {
	fs := c.flags("forecast")
	days := fs.Int("days", 7, "")
	burn := fs.Int("burn", 3, "")
	full := fs.Bool("full", false, "")
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	if !slices.Contains([]int{1, 7, 30}, *days) {
		return usagef("--days takes 1, 7 or 30")
	}
	if !slices.Contains([]int{1, 3, 6, 24}, *burn) {
		return usagef("--burn takes 1, 3, 6 or 24")
	}
	var r quota.Report
	if err := c.cl.call(http.MethodGet, fmt.Sprintf("/api/insights/limits?days=%d&burn=%d", *days, *burn), nil, &r); err != nil {
		return err
	}
	if c.json {
		if *full {
			c.emit(r)
			return nil
		}
		// Without --full the recorded and projected points are left out.
		c.emit(withoutKeys(r, "recorded", "projected", "series"))
		return nil
	}
	when := func(t int64) string { return time.Unix(t, 0).Local().Format("Mon Jan 2 15:04") }
	var lines []string
	for _, p := range r.Pools {
		line := fmt.Sprintf("%s %s: %d%% left of %d%% (%d account%s)", providerName(p.Provider), p.Window, p.Remaining, p.Capacity, p.Accounts, plural(p.Accounts))
		if rate := p.Burn[strconv.Itoa(r.BurnHours)+"h"]; rate > 0 {
			line += fmt.Sprintf(", using %.1f points an hour", rate)
		}
		if p.EmptyNow > 0 {
			line += fmt.Sprintf(", %d empty now", p.EmptyNow)
		}
		lines = append(lines, line)
		if p.FirstEmpty != nil {
			lines = append(lines, fmt.Sprintf("  first to run out: %s, %s", plainName(p.FirstEmpty.Name), when(p.FirstEmpty.T)))
		}
		if p.PoolEmpty > 0 {
			lines = append(lines, "  all run out: "+when(p.PoolEmpty))
		}
		if p.NextReset != nil {
			lines = append(lines, fmt.Sprintf("  next reset: %s, %s (+%d%%)", plainName(p.NextReset.Name), when(p.NextReset.T), p.NextReset.Gain))
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "No usage history recorded yet.")
	}
	events := append([]quota.EventReport(nil), r.Events...)
	sort.SliceStable(events, func(i, j int) bool { return events[i].T > events[j].T })
	if len(events) > 0 {
		lines = append(lines, "", "Lately:")
		for i, e := range events {
			if i == 10 {
				break
			}
			lines = append(lines, "  "+when(e.T)+"  "+eventText(e))
		}
	}
	fmt.Fprintln(c.out, strings.Join(lines, "\n"))
	return nil
}

func eventText(e quota.EventReport) string {
	name := plainName(orDefault(e.Name, e.Account))
	switch e.Kind {
	case quota.EventSwitch:
		return fmt.Sprintf("%s moved from %s to %s", providerName(e.Provider), name, plainName(orDefault(e.ToName, e.To)))
	case quota.EventLimit:
		return fmt.Sprintf("%s used up its %s window", name, e.Window)
	case quota.EventRefused:
		return fmt.Sprintf("%s was refused for its limit", name)
	case quota.EventReset:
		return fmt.Sprintf("%s's %s window reset", name, e.Window)
	case quota.EventEarlyReset:
		return fmt.Sprintf("%s's %s window reset early", name, e.Window)
	}
	return name + " " + e.Kind
}

const awakeHelp = `Keeps this Mac awake, as the menu bar's Keep awake does (macOS only).

  switcher awake                    show whether it is on, and until when
  switcher awake on                 until turned off
  switcher awake on 2h              for 30m, 2h, 1h30m and so on
  switcher awake on 18:30           until that time (today, or tomorrow if past)
  switcher awake off
  switcher awake --display-sleep on let the screen turn off meanwhile
  switcher awake --lid on           keep running with the lid closed; the
                                    first time asks for an administrator
                                    password on the Mac
  switcher awake --battery 20       stop on battery at 20% or less (0: never)
`

type awakeState struct {
	Supported         bool   `json:"supported"`
	Active            bool   `json:"active"`
	Until             int64  `json:"until,omitempty"`
	LidActive         bool   `json:"lid_active"`
	LidReady          bool   `json:"lid_ready"`
	AllowDisplaySleep bool   `json:"allow_display_sleep"`
	LidClosed         bool   `json:"lid_closed"`
	BatteryFloor      int    `json:"battery_floor"`
	Ended             string `json:"ended,omitempty"`
	Error             string `json:"error,omitempty"`
}

func (s awakeState) text() string {
	text := "Keep awake is off."
	if s.Active {
		text = "Keep awake is on until turned off."
		if s.Until > 0 {
			text = "Keep awake is on until " + time.Unix(s.Until, 0).Local().Format("15:04") + "."
		}
	} else if s.Ended == "battery" {
		text += " It stopped on low battery."
	} else if s.Ended == "time" {
		text += " Its time ran out."
	}
	var opts []string
	if s.AllowDisplaySleep {
		opts = append(opts, "the screen may sleep")
	}
	if s.LidClosed {
		opts = append(opts, "runs with the lid closed")
	}
	if s.BatteryFloor > 0 {
		opts = append(opts, fmt.Sprintf("stops on battery at %d%%", s.BatteryFloor))
	}
	if len(opts) > 0 {
		text += " It " + strings.Join(opts, ", ") + "."
	}
	if s.Error != "" {
		text += " " + s.Error
	}
	return text
}

func runAwake(c *ctx, args []string) error {
	fs := c.flags("awake")
	display := fs.String("display-sleep", "", "")
	lid := fs.String("lid", "", "")
	battery := fs.Int("battery", -1, "")
	pos, err := c.parse(fs, args, 0, 2)
	if err != nil {
		return err
	}
	onOff := func(name, v string) (*bool, error) {
		switch v {
		case "":
			return nil, nil
		case "on":
			t := true
			return &t, nil
		case "off":
			f := false
			return &f, nil
		}
		return nil, usagef("%s takes on or off", name)
	}
	patch := map[string]any{}
	if v, err := onOff("--display-sleep", *display); err != nil {
		return err
	} else if v != nil {
		patch["allow_display_sleep"] = *v
	}
	if v, err := onOff("--lid", *lid); err != nil {
		return err
	} else if v != nil {
		patch["lid_closed"] = *v
	}
	if *battery >= 0 {
		if *battery > 90 {
			return usagef("--battery takes 0 to 90")
		}
		patch["battery_floor"] = *battery
	}
	var st awakeState
	if len(patch) > 0 {
		if err := c.cl.call(http.MethodPatch, "/api/awake", patch, &st); err != nil {
			return err
		}
	}
	if len(pos) > 0 {
		body := map[string]any{}
		switch pos[0] {
		case "on":
			body["on"] = true
			if len(pos) == 2 {
				if until, err := awakeUntil(pos[1], time.Now()); err == nil {
					body["until"] = until.Unix()
				} else if d, err := time.ParseDuration(pos[1]); err == nil && d >= time.Minute {
					body["minutes"] = int(d.Minutes())
				} else {
					return usagef("say how long (2h, 45m) or until when (18:30)")
				}
			}
		case "off":
			if len(pos) == 2 {
				return usagef("unexpected argument %q", pos[1])
			}
			body["on"] = false
		default:
			return usagef("use on or off, not %q", pos[0])
		}
		if err := c.cl.call(http.MethodPost, "/api/awake", body, &st); err != nil {
			return err
		}
	}
	if len(patch) == 0 && len(pos) == 0 {
		if err := c.cl.call(http.MethodGet, "/api/awake", nil, &st); err != nil {
			return err
		}
	}
	c.result(st, st.text())
	return nil
}

// awakeUntil reads a time of day, today or, once past, tomorrow.
func awakeUntil(s string, now time.Time) (time.Time, error) {
	t, err := time.ParseInLocation("15:04", s, now.Location())
	if err != nil {
		return time.Time{}, err
	}
	at := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
	if !at.After(now) {
		at = at.AddDate(0, 0, 1)
	}
	return at, nil
}

const providersHelp = `Shows and changes the order of the providers in the dashboard and the
menu bar, and which are hidden there. A hidden provider keeps working.

  switcher providers                   the order, and which are hidden
  switcher providers order codex claude   these first, in this order
  switcher providers hide grok
  switcher providers show grok
`

func runProviders(c *ctx, args []string) error {
	pos, err := c.parse(c.flags("providers"), args, 0, -1)
	if err != nil {
		return err
	}
	var st struct {
		Order  []string `json:"order"`
		Hidden []string `json:"hidden"`
	}
	if err := c.cl.call(http.MethodGet, "/api/state", nil, &st); err != nil {
		return err
	}
	known := func(id string) error {
		if _, ok := providerNames[id]; !ok && !slices.Contains(st.Order, id) {
			return usagef("%q is not a provider; use one of: %s", id, strings.Join(st.Order, ", "))
		}
		return nil
	}
	if len(pos) > 0 {
		switch pos[0] {
		case "order":
			if len(pos) < 2 {
				return usagef("name the providers in the order you want")
			}
			var order []string
			for _, id := range pos[1:] {
				id = strings.ToLower(id)
				if err := known(id); err != nil {
					return err
				}
				if !slices.Contains(order, id) {
					order = append(order, id)
				}
			}
			// The ones not named keep their order after these.
			for _, id := range st.Order {
				if !slices.Contains(order, id) {
					order = append(order, id)
				}
			}
			if err := c.cl.call(http.MethodPatch, "/api/providers/order", map[string]any{"order": order}, nil); err != nil {
				return err
			}
		case "hide", "show":
			if len(pos) != 2 {
				return usagef("name one provider")
			}
			id := strings.ToLower(pos[1])
			if err := known(id); err != nil {
				return err
			}
			action := "/show"
			if pos[0] == "hide" {
				action = "/hide"
			}
			if err := c.cl.call(http.MethodPost, "/api/providers/"+url.PathEscape(id)+action, nil, nil); err != nil {
				return err
			}
		default:
			return usagef("use order, hide or show, not %q", pos[0])
		}
		if err := c.cl.call(http.MethodGet, "/api/state", nil, &st); err != nil {
			return err
		}
	}
	if st.Hidden == nil {
		st.Hidden = []string{}
	}
	names := func(ids []string) string {
		out := make([]string, len(ids))
		for i, id := range ids {
			out[i] = providerName(id)
		}
		return strings.Join(out, ", ")
	}
	human := "Order: " + names(st.Order)
	if len(st.Hidden) > 0 {
		human += "\nHidden: " + names(st.Hidden)
	}
	c.result(map[string]any{"order": st.Order, "hidden": st.Hidden}, human)
	return nil
}

const updateHelp = `Shows whether a newer Switcher is out, and installs it.

  switcher update                   the version here and the newest known
  switcher update check             ask for the newest release now
  switcher update install --yes     install it; Switcher restarts, and
                                    requests in flight are cut off

Before installing, check that nothing is in flight: switcher desktop --json
shows in_flight. For the host this computer uses: switcher update-host.
`

func runUpdate(c *ctx, args []string) error {
	fs := c.flags("update")
	yes := fs.Bool("yes", false, "")
	pos, err := c.parse(fs, args, 0, 1)
	if err != nil {
		return err
	}
	type state struct {
		Current   string `json:"current,omitempty"`
		Latest    string `json:"latest,omitempty"`
		Available bool   `json:"update_available"`
		Install   *struct {
			Step     string  `json:"step"`
			Fraction float64 `json:"fraction"`
		} `json:"install,omitempty"`
		Error string `json:"error,omitempty"`
	}
	read := func() (state, error) {
		var st state
		err := c.cl.call(http.MethodGet, "/api/update", nil, &st)
		// Versions read the same everywhere: 1.53.0, not v1.53.0.
		st.Current, st.Latest = strings.TrimPrefix(st.Current, "v"), strings.TrimPrefix(st.Latest, "v")
		return st, err
	}
	action := ""
	if len(pos) == 1 {
		action = pos[0]
	}
	switch action {
	case "":
	case "check":
		if err := c.cl.call(http.MethodPost, "/api/update/check", nil, nil); err != nil {
			return err
		}
	case "install":
		if !*yes {
			return usagef("installing restarts Switcher and cuts off requests in flight; add --yes to confirm")
		}
		st, err := read()
		if err != nil {
			return err
		}
		if !st.Available {
			c.result(st, "Switcher "+st.Current+" is the newest release.")
			return nil
		}
		if err := c.cl.call(http.MethodPost, "/api/update", nil, nil); err != nil {
			return err
		}
		c.result(map[string]any{"installing": st.Latest, "from": st.Current}, "Installing Switcher "+st.Latest+"; it restarts by itself. Check with: switcher version")
		return nil
	default:
		return usagef("use check or install, not %q", action)
	}
	st, err := read()
	if err != nil {
		return err
	}
	human := "Switcher " + st.Current + " is the newest release."
	switch {
	case st.Install != nil:
		human = fmt.Sprintf("Installing Switcher %s: %s, %.0f%%.", st.Latest, st.Install.Step, st.Install.Fraction*100)
	case st.Available:
		human = fmt.Sprintf("Switcher %s is out (this is %s). Install it with: switcher update install --yes", st.Latest, st.Current)
	case st.Latest == "":
		human = "Switcher " + st.Current + "; no release check yet. Run: switcher update check"
	}
	c.result(st, human)
	return nil
}

const autoResetHelp = `Sets whether Switcher spends an account's banked usage-limit reset by
itself, before falling back to a Free account or one at its usage limit.

  switcher auto-reset <account>          show the setting
  switcher auto-reset <account> on       always for this account
  switcher auto-reset <account> off      never for this account
  switcher auto-reset <account> global   follow the auto_use_reset setting
                                         (Codex accounts; Claude accounts
                                         only when on here)

For Claude's Fable resets, see: switcher fable-reset.
`

func runAutoReset(c *ctx, args []string) error {
	pos, err := c.parse(c.flags("auto-reset"), args, 1, 2)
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
	if len(pos) == 2 {
		mode := strings.ToLower(pos[1])
		if mode != "on" && mode != "off" && mode != "global" {
			return usagef("use on, off or global")
		}
		var answer struct {
			Account *apiAccount `json:"account"`
		}
		if err := c.cl.call(http.MethodPatch, "/api/accounts/"+url.PathEscape(account.ID), map[string]string{"auto_use_reset": mode}, &answer); err != nil {
			return err
		}
		if updated := answer.Account.added(); updated != nil {
			account = *updated
		} else {
			account.AutoUseReset = mode
		}
	}
	text := account.Email + " follows the global setting: "
	switch account.AutoUseReset {
	case "on":
		text = account.Email + " spends its banked resets by itself."
	case "off":
		text = account.Email + " never spends its banked resets by itself."
	default:
		if account.AutoUseResetEffective {
			text += "it spends its banked resets by itself."
		} else {
			text += "it does not spend its banked resets by itself."
		}
	}
	c.result(map[string]any{"account": account}, text)
	return nil
}

const antigravityHelp = `Antigravity's quota comes one of two ways. Safe local (the default) reads
it from the agy command already signed in on this computer: one account,
no sign-in by Switcher. Direct OAuth signs in to Google itself for several
accounts and Use in Antigravity, with a risk to the Google account under
Google's terms.

  switcher antigravity              the mode, and what Safe local reads
  switcher antigravity local on     read the quota through agy
  switcher antigravity local off    stop reading it
  switcher antigravity sync         read it through agy now
  switcher antigravity dismiss      stop offering the agy account's card
  switcher antigravity mode local
  switcher antigravity mode oauth --yes
`

func runAntigravity(c *ctx, args []string) error {
	fs := c.flags("antigravity")
	yes := fs.Bool("yes", false, "")
	pos, err := c.parse(fs, args, 0, 2)
	if err != nil {
		return err
	}
	var answer map[string]any
	path := ""
	var body any
	switch {
	case len(pos) == 0:
		if err := c.cl.call(http.MethodGet, "/api/antigravity/local", nil, &answer); err != nil {
			return err
		}
		c.result(answer, antigravityText(answer["status"]))
		return nil
	case pos[0] == "local" && len(pos) == 2 && (pos[1] == "on" || pos[1] == "off"):
		path = "/api/antigravity/local/enable"
		if pos[1] == "off" {
			path = "/api/antigravity/local/disable"
		}
	case pos[0] == "sync" && len(pos) == 1:
		path = "/api/antigravity/local/sync"
	case pos[0] == "dismiss" && len(pos) == 1:
		path = "/api/antigravity/local/dismiss"
	case pos[0] == "mode" && len(pos) == 2 && (pos[1] == "local" || pos[1] == "oauth"):
		if pos[1] == "oauth" && !*yes {
			return usagef("Direct OAuth signs in to Google with an unofficial client, which Google's terms may count against the account; add --yes if the user chose that")
		}
		path, body = "/api/antigravity/local/mode", map[string]string{"mode": pos[1]}
	default:
		return usagef("use: switcher antigravity [local on|off | sync | dismiss | mode local|oauth]")
	}
	if err := c.cl.call(http.MethodPost, path, body, &answer); err != nil {
		return err
	}
	human := antigravityText(answer["antigravity_local"])
	if msg, _ := answer["message"].(string); msg != "" {
		human = msg + "\n" + human
	}
	c.result(answer, human)
	return nil
}

func antigravityText(status any) string {
	st, _ := status.(map[string]any)
	mode, _ := st["mode"].(string)
	enabled, _ := st["enabled"].(bool)
	email, _ := st["detected_email"].(string)
	if installed, ok := st["agy_installed"].(bool); ok && !installed && mode != "oauth" {
		return "Antigravity: Safe local, but agy is not installed on this computer."
	}
	switch {
	case mode == "oauth":
		return "Antigravity: Direct OAuth (Switcher signs in to Google for each account)."
	case enabled && email != "":
		return "Antigravity: Safe local, reading " + plainName(email) + "'s quota through agy."
	case enabled:
		return "Antigravity: Safe local, reading the quota through agy."
	}
	return "Antigravity: Safe local, not reading the quota (switcher antigravity local on)."
}

func runQuit(c *ctx, args []string) error {
	fs := c.flags("quit")
	yes := fs.Bool("yes", false, "")
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	if !*yes {
		return usagef("quitting stops routing for Claude Code, Claude Desktop and Codex until Switcher starts again; add --yes to confirm")
	}
	if err := c.cl.call(http.MethodPost, "/api/quit", nil, nil); err != nil {
		return err
	}
	c.result(map[string]bool{"quit": true}, "Switcher is quitting. Start it again with: switcher start")
	return nil
}

// withoutKeys is v as JSON without the named keys, at any depth.
func withoutKeys(v any, keys ...string) any {
	raw, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(raw, &out)
	var walk func(any)
	walk = func(x any) {
		switch x := x.(type) {
		case map[string]any:
			for _, k := range keys {
				delete(x, k)
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(out)
	return out
}
