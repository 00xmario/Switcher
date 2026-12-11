package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// recorder answers the commands an agent uses beyond accounts, and records
// every request that changes something.
func recorder(t *testing.T) (string, func() []string) {
	var mu sync.Mutex
	var changes []string
	insightsAsked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet {
			changes = append(changes, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(raw)))
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/state":
			io.WriteString(w, strings.Replace(fakeState, `"order":["claude","codex"]`, `"order":["claude","codex","grok"],"hidden":["grok"]`, 1))
		case "PATCH /api/providers/order", "POST /api/providers/grok/show":
			io.WriteString(w, `{"status":"ok"}`)
		case "PATCH /api/accounts/c2":
			io.WriteString(w, `{"account":{"id":"c2","provider":"claude","email":"home@example.com","auto_use_reset":"on","auto_use_reset_effective":true}}`)
		case "GET /api/insights":
			insightsAsked++
			if insightsAsked == 1 {
				w.WriteHeader(http.StatusAccepted)
				io.WriteString(w, `{"scanning":true}`)
				return
			}
			io.WriteString(w, `{"scanning":false,"insights":{"range":"7","since":"2026-12-05","until":"2026-12-11",
				"totals":{"tokens":3400000000,"cost_usd":1258.43,"sessions":65,"active_days":7},
				"compare":{"this_week":{"tokens":2300000000,"cost_usd":779.2},"last_week":{"tokens":6400000000,"cost_usd":2181.06}},
				"models":[{"provider":"claude","model":"claude-opus-5-5","tokens":2900000000,"cost_usd":914.88,"cost_share":0.73}],
				"providers":[{"provider":"claude","tokens":3300000000,"cost_usd":1234.86,"cost_share":0.98}],
				"days":[{"day":"2026-12-11","tokens":5}],"grid":[[1]]}}`)
		case "GET /api/insights/limits":
			if r.URL.Query().Get("days") != "1" || r.URL.Query().Get("burn") != "24" {
				t.Errorf("forecast asked %s", r.URL.RawQuery)
			}
			io.WriteString(w, `{"days":1,"burn_hours":24,"pools":[{"provider":"codex","window":"Weekly","accounts":1,"capacity":100,"remaining":66,
				"burn":{"24h":1.0},"first_empty":{"t":1765732680,"account":"x1","name":"work@outlook.com"},"recorded":[{"t":1,"remaining":70,"capacity":100}]}],
				"accounts":[{"id":"x1","provider":"codex","name":"work@outlook.com","windows":[{"label":"Weekly","used":34,"series":[[1,30]]}]}],
				"events":[{"t":1765400000,"kind":"switch","provider":"claude","account":"c1","to":"c2","name":"work@example.com","to_name":"home@example.com"}]}`)
		case "GET /api/awake":
			io.WriteString(w, `{"supported":true,"active":false,"battery_floor":10}`)
		case "PATCH /api/awake":
			io.WriteString(w, `{"supported":true,"active":false,"battery_floor":20,"lid_closed":true}`)
		case "POST /api/awake":
			io.WriteString(w, `{"supported":true,"active":true,"until":1765480000,"battery_floor":20,"lid_closed":true}`)
		case "GET /api/update":
			io.WriteString(w, `{"current":"1.52.0","latest":"v1.53.0","update_available":true}`)
		case "POST /api/update", "POST /api/update/check", "POST /api/quit":
			io.WriteString(w, `{"status":"ok"}`)
		case "GET /api/antigravity/local":
			io.WriteString(w, `{"status":{"mode":"local","enabled":true,"detected_email":"me@gmail.com","agy_installed":true},"oauth_accounts":0}`)
		case "POST /api/antigravity/local/mode":
			io.WriteString(w, `{"status":"ok","antigravity_local":{"mode":"oauth","enabled":true}}`)
		case "POST /api/claude/sync":
			io.WriteString(w, `{"status":"ok","detail":"Added 3 session pointers."}`)
		case "POST /api/cli-setup/codex/reselect":
			io.WriteString(w, `{"codex":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), changes...) }
}

func TestEveryFeatureHasACommand(t *testing.T) {
	url, changes := recorder(t)
	expect := func(want string, args ...string) string {
		t.Helper()
		code, out, errOut := run(t, url, "", args...)
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("%v: %d %q %q, want %q", args, code, out, errOut, want)
		}
		return out
	}
	refuse := func(want string, args ...string) {
		t.Helper()
		if code, _, errOut := run(t, url, "", args...); code != 2 || !strings.Contains(errOut, want) {
			t.Fatalf("%v: %d %q, want refusal %q", args, code, errOut, want)
		}
	}

	expect("Order: Claude, Codex, Grok\nHidden: Grok", "providers")
	expect("Order:", "providers", "order", "codex")
	expect("Order:", "providers", "show", "grok")
	refuse("not a provider", "providers", "hide", "myspace")

	expect("home@example.com spends its banked resets by itself.", "auto-reset", "home", "on")
	refuse("on, off or global", "auto-reset", "home", "sometimes")

	out := expect("2026-12-05 to 2026-12-11: 3.4B tokens, $1258.43 at API prices, 65 sessions on 7 days", "insights", "--range", "7")
	if !strings.Contains(out, "claude-opus-5-5") || !strings.Contains(out, "This week 2.3B ($779.20), last week 6.4B ($2181.06).") {
		t.Fatalf("insights: %q", out)
	}
	if out := expect(`"tokens":3400000000`, "insights", "--json"); strings.Contains(out, `"day":`) || strings.Contains(out, `"grid"`) {
		t.Fatalf("insights --json keeps the long lists: %q", out)
	}
	refuse("--range takes", "insights", "--range", "14")

	out = expect("Codex Weekly: 66% left of 100% (1 account), using 1.0 points an hour", "forecast", "--days", "1", "--burn", "24")
	if !strings.Contains(out, "first to run out: work@outlook.com") || !strings.Contains(out, "Claude moved from work@example.com to home@example.com") {
		t.Fatalf("forecast: %q", out)
	}
	if out := expect(`"remaining":66`, "forecast", "--days", "1", "--burn", "24", "--json"); strings.Contains(out, `"series"`) || strings.Contains(out, `"recorded"`) {
		t.Fatalf("forecast --json keeps the points: %q", out)
	}

	expect("Keep awake is off. It stops on battery at 10%.", "awake")
	expect("Keep awake is on until", "awake", "on", "2h", "--lid", "on", "--battery", "20")
	refuse("how long", "awake", "on", "soon")

	expect("Switcher 1.53.0 is out (this is 1.52.0)", "update")
	expect("Switcher 1.53.0 is out", "update", "check")
	refuse("--yes", "update", "install")
	expect("Installing Switcher 1.53.0", "update", "install", "--yes")

	expect("Safe local, reading me@gmail.com's quota through agy", "antigravity")
	refuse("--yes", "antigravity", "mode", "oauth")
	expect("Direct OAuth", "antigravity", "mode", "oauth", "--yes")

	refuse("--yes", "desktop", "sync")
	expect("Claude sessions synced. Added 3 session pointers.", "desktop", "sync", "--yes")
	expect("Codex uses Switcher again.", "setup", "codex", "--reselect")

	refuse("--yes", "quit")
	expect("Switcher is quitting.", "quit", "--yes")

	got := strings.Join(changes(), "\n")
	for _, want := range []string{
		`PATCH /api/providers/order {"order":["codex","claude","grok"]}`,
		`POST /api/providers/grok/show`,
		`PATCH /api/accounts/c2 {"auto_use_reset":"on"}`,
		`PATCH /api/awake {"battery_floor":20,"lid_closed":true}`,
		`POST /api/awake {"minutes":120,"on":true}`,
		`POST /api/update/check`,
		`POST /api/update`,
		`POST /api/antigravity/local/mode {"mode":"oauth"}`,
		`POST /api/claude/sync`,
		`POST /api/cli-setup/codex/reselect`,
		`POST /api/quit`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
}

func TestAwakeUntilATime(t *testing.T) {
	now := time.Date(2026, 12, 11, 20, 0, 0, 0, time.Local)
	if at, _ := awakeUntil("22:30", now); !at.Equal(time.Date(2026, 12, 11, 22, 30, 0, 0, time.Local)) {
		t.Errorf("later today: %v", at)
	}
	if at, _ := awakeUntil("07:00", now); !at.Equal(time.Date(2026, 12, 12, 7, 0, 0, 0, time.Local)) {
		t.Errorf("tomorrow: %v", at)
	}
}
