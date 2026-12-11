package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fleetServer answers like a client paired with k12, with a MacBook that
// sends its readings and a Mini that is offline. The MacBook's apps arrive
// on the second ask, as they do through the host.
func fleetServer(t *testing.T) (string, func() []string) {
	var mu sync.Mutex
	var patches []string
	appsAsked := 0
	menu := `"machines":["self"]`
	layout := "auto"
	seen := time.Now().Add(-5 * time.Minute).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/system/fleet":
			onMenu := func(id string) string {
				if strings.Contains(menu, `"`+id+`"`) {
					return `,"menu":true`
				}
				return ""
			}
			io.WriteString(w, `{"machines":[`+
				`{"id":"self","role":"device","this":true,"machine":"Studio","remote":false,"available":true,"cpu":12,"cores":8,"memory":40,"memory_used":1,"memory_total":2`+onMenu("self")+`},`+
				`{"id":"host","role":"host","machine":"k12","remote":true,"available":true,"cpu":23,"cores":16,"memory":72,"gpu":0`+onMenu("host")+`},`+
				`{"id":"a1b2c3d4e5","role":"device","machine":"Mario's MacBook Air","remote":true,"available":true,"cpu":91,"cores":8,"memory":55,"gpu":30`+onMenu("a1b2c3d4e5")+`},`+
				`{"id":"ffee0011","role":"device","machine":"Mac mini","remote":true,"available":false,"reason":"offline","cpu":0,"memory":0,"seen_at":`+mustString(seen)+onMenu("ffee0011")+`}`+
				`],"layout":"`+layout+`","auto":`+mustString(strings.Contains(menu, "null"))+`}`)
		case "GET /api/system/fleet/apps":
			if r.URL.Query().Get("id") != "a1b2c3d4e5" {
				http.Error(w, `{"error":"unknown computer"}`, http.StatusNotFound)
				return
			}
			appsAsked++
			if appsAsked == 1 {
				io.WriteString(w, `{"machine":"Mario's MacBook Air","remote":true,"available":false,"reason":"pending","cpu":0,"memory":0,"apps":[],"processes":0,"gpu_apps":false}`)
				return
			}
			io.WriteString(w, `{"machine":"Mario's MacBook Air","remote":true,"available":true,"cpu":91,"memory":55,"processes":420,"gpu_apps":false,"apps":[{"name":"node","processes":12,"cpu":80.5,"memory":2147483648},{"name":"Safari","processes":9,"cpu":6,"memory":1073741824}]}`)
		case "PATCH /api/settings":
			raw, _ := io.ReadAll(r.Body)
			patches = append(patches, string(raw))
			var body struct {
				MenuLoad struct {
					Machines json.RawMessage `json:"machines"`
					Layout   string          `json:"layout"`
				} `json:"menu_load"`
			}
			json.Unmarshal(raw, &body)
			if body.MenuLoad.Machines != nil {
				menu = `"machines":` + string(body.MenuLoad.Machines)
			}
			if body.MenuLoad.Layout != "" {
				layout = body.MenuLoad.Layout
			}
			io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), patches...) }
}

func mustString(v any) string { return string(mustJSON(v)) }

func TestLoadShowsEveryComputer(t *testing.T) {
	url, patches := fleetServer(t)

	code, out, errOut := run(t, url, "", "load")
	for _, want := range []string{
		"Studio (this computer)", "CPU 12% of 8 cores",
		"k12 (the host whose accounts this computer uses)", "GPU 0%",
		"Mario's MacBook Air (paired)", "CPU 91% of 8 cores",
		"Mac mini (paired)", "offline, last reading 5 min ago",
		"Busiest: Mario's MacBook Air, CPU 91%.",
		"Menu bar: Studio, as rings for one computer, rows for more",
	} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("load: %d %q %q, want %q", code, out, errOut, want)
		}
	}

	code, out, _ = run(t, url, "", "load", "--json")
	var all loadAnswer
	if code != 0 || json.Unmarshal([]byte(out), &all) != nil || len(all.Machines) != 4 || all.Busiest == nil ||
		all.Busiest.ID != "a1b2c3d4e5" || all.Busiest.Resource != "cpu" || all.Busiest.Percent != 91 {
		t.Fatalf("load --json: %d %q", code, out)
	}

	// One computer, by a part of its name, by id prefix, or by its part.
	for arg, want := range map[string]string{"macbook": "Mario's MacBook Air (paired): CPU 91%", "a1b2": "Mario's MacBook Air", "host": "k12 (the host", "this": "Studio (this computer)"} {
		if code, out, _ := run(t, url, "", "load", arg); code != 0 || !strings.Contains(out, want) {
			t.Errorf("load %s: %d %q", arg, code, out)
		}
	}
	if code, _, errOut := run(t, url, "", "load", "mac"); code != 2 || !strings.Contains(errOut, "more than one computer") {
		t.Errorf("ambiguous: %d %q", code, errOut)
	}
	if code, _, errOut := run(t, url, "", "load", "laptop"); code != 2 || !strings.Contains(errOut, "the computers are:") {
		t.Errorf("unknown: %d %q", code, errOut)
	}

	// Another computer's apps wait for their arrival.
	code, out, _ = run(t, url, "", "load", "macbook", "--apps")
	if code != 0 || !strings.Contains(out, "Mario's MacBook Air (paired): CPU 91% · Memory 55% · 420 processes") || !strings.Contains(out, "node") {
		t.Fatalf("apps: %d %q", code, out)
	}

	// The menu bar: two computers as rows, then back to automatic.
	code, out, _ = run(t, url, "", "load", "menu", "macbook", "this", "--layout", "rows")
	if code != 0 || !strings.Contains(out, "Menu bar: Studio, Mario's MacBook Air, as one row per computer") {
		t.Fatalf("menu: %d %q", code, out)
	}
	code, out, _ = run(t, url, "", "load", "menu", "all")
	if code != 0 || !strings.Contains(out, "Menu bar: Studio, k12, Mario's MacBook Air, Mac mini, as one row per computer") {
		t.Fatalf("menu all: %d %q", code, out)
	}
	code, out, _ = run(t, url, "", "load", "menu", "auto", "--json")
	if code != 0 || !strings.Contains(out, `"auto":true`) {
		t.Fatalf("menu auto: %d %q", code, out)
	}
	got := patches()
	if len(got) != 3 || got[0] != `{"menu_load":{"layout":"rows","machines":["a1b2c3d4e5","self"]}}` ||
		got[1] != `{"menu_load":{"machines":["self","host","a1b2c3d4e5","ffee0011"]}}` || got[2] != `{"menu_load":{"machines":null}}` {
		t.Fatalf("patches: %q", got)
	}
	if code, _, _ := run(t, url, "", "load", "menu", "--layout", "grid"); code != 2 {
		t.Errorf("bad layout: exit %d", code)
	}
}

// An older Switcher knows one computer's load; it is the whole list.
func TestLoadOnAnOlderSwitcher(t *testing.T) {
	url, _ := limitServer(t)
	code, out, _ := run(t, url, "", "load", "--json")
	var all loadAnswer
	if code != 0 || json.Unmarshal([]byte(out), &all) != nil || len(all.Machines) != 1 || all.Machines[0].ID != "host" || all.Busiest.Percent != 72 {
		t.Fatalf("load --json: %d %q", code, out)
	}
	if code, _, errOut := run(t, url, "", "load", "menu", "this"); code != 1 || !strings.Contains(errOut, "update it to 1.52.0") {
		t.Fatalf("menu: %d %q", code, errOut)
	}
}

// Enterprise and Team seats are measured in money.
func TestUsageTextShowsSpend(t *testing.T) {
	spent := 0.22
	if got := usageText([]Window{{Label: "Monthly", UsedPercent: 0, Spent: &spent, Limit: 300, Currency: "USD"}}); got != "Monthly 100% left ($0.22 of $300.00 spent)" {
		t.Errorf("capped: %q", got)
	}
	big := 12.5
	if got := usageText([]Window{{Label: "Monthly", Spent: &big, Uncapped: true}}); got != "Monthly $12.50 spent, no limit" {
		t.Errorf("uncapped: %q", got)
	}
}
