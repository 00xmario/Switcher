package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestCreditsText(t *testing.T) {
	on, off := true, false
	spent := 12.4
	now := time.Date(2030, 9, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		c    *Credits
		want string
	}{
		{nil, ""},
		{&Credits{Balance: 58672.4, AutoReload: &off}, "Credits 58,672 (auto-reload off)"},
		{&Credits{Balance: 300, AutoReload: &on, ReloadBelow: 125, ReloadTo: 250}, "Credits 300 (auto-reload to 250 below 125)"},
		{&Credits{Unlimited: true}, "Credits unlimited"},
		{&Credits{Balance: 197.86, Currency: "USD", MonthSpent: &spent, MonthLimit: 50, ExpiresAt: now.Add(48 * time.Hour).Unix(), Expiring: 55.96},
			"Credits $197.86 ($12.40 of $50.00 this month, $55.96 expire Sep 3)"},
	} {
		if got := creditsText(tc.c, now); got != tc.want {
			t.Errorf("creditsText(%+v) = %q, want %q", tc.c, got, tc.want)
		}
	}
}

// switcher accounts --json carries the balance from the state's usage.
func TestAccountsCarryCredits(t *testing.T) {
	var a apiAccount
	if err := json.Unmarshal([]byte(`{"id":"codex-1","provider":"codex","email":"a@example.com","usage":{"windows":[{"label":"Session","used_percent":100}],
		"credits":{"balance":58672,"auto_reload":false}}}`), &a); err != nil {
		t.Fatal(err)
	}
	account := a.account()
	if account.Credits == nil || account.Credits.Balance != 58672 || account.Credits.AutoReload == nil || *account.Credits.AutoReload {
		t.Fatalf("credits = %+v", account.Credits)
	}
	raw, _ := json.Marshal(account)
	if !strings.Contains(string(raw), `"credits":{"balance":58672,"auto_reload":false}`) {
		t.Fatalf("json = %s", raw)
	}
	if table := accountTable([]Account{account}); !strings.Contains(table, "Session 0% left  Credits 58,672 (auto-reload off)") {
		t.Fatalf("table:\n%s", table)
	}
}
