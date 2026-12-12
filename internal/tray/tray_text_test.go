package tray

import "testing"

func TestNotificationTextIsPlain(t *testing.T) {
	got := notificationText("reset for <a href=\"https://attacker.example\">you@example.com</a> & <img src=x>\x1b[2J‮")
	want := "reset for &lt;a href=\"https://attacker.example\"&gt;you@example.com&lt;/a&gt; &amp; &lt;img src=x&gt;[2J"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
	if notificationText("Codex usage window") != "Codex usage window" {
		t.Fatal("plain text changed")
	}
}

func TestCreditsLine(t *testing.T) {
	on, off := true, false
	spent := 12.4
	for _, tc := range []struct {
		c    Credits
		want string
	}{
		{Credits{Balance: 58672, AutoReload: &off}, "Credits: 58,672 · auto-reload off"},
		{Credits{Unlimited: true}, "Credits: unlimited"},
		{Credits{Balance: 197.86, Currency: "USD", AutoReload: &on, MonthSpent: &spent, MonthLimit: 50}, "Credits: $197.86 · auto-reload on · $12.40 of $50 this month"},
	} {
		if got := creditsLine(tc.c); got != tc.want {
			t.Errorf("creditsLine(%+v) = %q, want %q", tc.c, got, tc.want)
		}
	}
}
