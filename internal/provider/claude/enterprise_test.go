package claude

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"switcher/internal/provider"
	"switcher/internal/store"
)

// usageFixture answers /api/oauth/usage with the body for its query.
func usageFixture(t *testing.T, body func(skipSpend bool) string) *int {
	t.Helper()
	calls := 0
	old := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/api/oauth/usage" {
			t.Fatalf("unexpected request %s", req.URL.Path)
		}
		calls++
		b := body(req.URL.Query().Get("skip_spend") == "1")
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(b))}, nil
	})}
	t.Cleanup(func() { http.DefaultClient = old })
	return &calls
}

func usageOf(t *testing.T) provider.Usage {
	t.Helper()
	u, err := New().Usage(context.Background(), store.Account{ID: "e", Plan: "enterprise", Token: store.Token{AccessToken: "fixture-access"}})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// An Enterprise seat paid by use has no session or weekly window: what it
// may spend this month is its limit, shown as a Monthly window in dollars.
func TestEnterpriseSeatShowsItsMonthlySpendLimit(t *testing.T) {
	usageFixture(t, func(bool) string {
		return `{"five_hour":null,"seven_day":null,"seven_day_opus":null,"limits":[],
			"extra_usage":{"is_enabled":true,"monthly_limit":30000,"used_credits":22,"utilization":0.07,"currency":"USD"}}`
	})
	u := usageOf(t)
	if len(u.Windows) != 1 {
		t.Fatalf("windows = %+v", u.Windows)
	}
	w := u.Windows[0]
	y, m, _ := time.Now().UTC().Date()
	if w.Label != "Monthly" || w.UsedPercent != 0 || w.Spent == nil || *w.Spent != 0.22 || w.Limit != 300 || w.Currency != "USD" || w.Uncapped ||
		w.ResetsAt != time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC).Unix() {
		t.Fatalf("monthly window = %+v (spent %v)", w, w.Spent)
	}
}

// Extra usage on a Pro or Max plan is paid on top of the plan: it never
// becomes a window, so a spent overage budget cannot park a plan with room.
func TestExtraUsageOnAPlanIsNotAWindow(t *testing.T) {
	usageFixture(t, func(bool) string {
		return `{"five_hour":{"utilization":20},"seven_day":{"utilization":30},
			"extra_usage":{"is_enabled":true,"monthly_limit":5000,"used_credits":5000,"utilization":100}}`
	})
	for _, w := range usageOf(t).Windows {
		if w.Label == "Monthly" {
			t.Fatalf("a plan's extra usage became a window: %+v", w)
		}
	}
}

// Should the first answer leave the spend out, Switcher asks once more
// without skip_spend and reads the newer spend object.
func TestSpendIsAskedForWhenTheFirstAnswerHasNone(t *testing.T) {
	calls := usageFixture(t, func(skipSpend bool) string {
		if skipSpend {
			return `{"five_hour":null,"seven_day":null}`
		}
		return `{"five_hour":null,"seven_day":null,
			"spend":{"enabled":true,"used":{"amount_minor":9000,"currency":"usd","exponent":2},"limit":{"amount_minor":10000,"currency":"usd","exponent":2}}}`
	})
	u := usageOf(t)
	if *calls != 2 || len(u.Windows) != 1 || u.Windows[0].UsedPercent != 90 || u.Windows[0].Limit != 100 || u.Windows[0].Currency != "USD" {
		t.Fatalf("calls %d, windows %+v", *calls, u.Windows)
	}
}

// A seat with no limit set shows what it spent and never looks full.
func TestUncappedSeatShowsSpendOnly(t *testing.T) {
	usageFixture(t, func(bool) string {
		return `{"five_hour":null,"seven_day":null,"extra_usage":{"is_enabled":true,"monthly_limit":null,"used_credits":1250}}`
	})
	u := usageOf(t)
	if len(u.Windows) != 1 || !u.Windows[0].Uncapped || u.Windows[0].UsedPercent != 0 || *u.Windows[0].Spent != 12.5 {
		t.Fatalf("windows %+v", u.Windows)
	}
}

// Nothing reported (extra usage off, amounts null) is no window and no
// error: the account stays usable.
func TestSeatWithNoSpendFiguresHasNoWindow(t *testing.T) {
	usageFixture(t, func(bool) string {
		return `{"five_hour":null,"seven_day":null,"extra_usage":{"is_enabled":false,"monthly_limit":null,"used_credits":null}}`
	})
	if u := usageOf(t); !u.Available || len(u.Windows) != 0 {
		t.Fatalf("usage %+v", u)
	}
}

func TestOrganizationSeatsHaveAPlan(t *testing.T) {
	for typ, want := range map[string]string{"claude_enterprise": "enterprise", "claude_team": "team"} {
		var p claudeProfile
		p.Organization.Type = typ
		if got := p.plan(); got != want {
			t.Errorf("%s: plan %q, want %q", typ, got, want)
		}
	}
}
