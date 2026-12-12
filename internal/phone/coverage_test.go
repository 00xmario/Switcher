package phone

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The phone keeps up with the app: it shows everything about the accounts,
// their usage, limits and every computer's load, and does what one does
// away from the computer. Setup, sign-in, security and the app's own
// settings stay on the computer. These tests fail when the server gains a
// route, a state key or an account field the phone neither gets nor leaves
// out on purpose, with the reason here.

// notOnPhone are the server's routes the phone does not reach, each with why.
var notOnPhone = map[string]string{
	"GET /api/state/changes":                  "a long poll for the dashboards; the phone reads /api/state when it shows",
	"GET /api/insights":                       "the dashboard's long-range charts; the phone's Usage tab reads /api/tokens",
	"GET /api/insights/codex-days":            "the host's Codex day totals for its computers",
	"GET /api/tokens/ledgers":                 "usage ledgers the host collects from its computers",
	"PUT /api/tokens/device":                  "each computer sends its own usage to the host by itself",
	"PUT /api/system/device":                  "each computer sends its own load to the host by itself",
	"GET /api/system":                         "the menu bar's reading; the phone reads /api/system/fleet",
	"POST /api/accounts/{id}/recheck":         "the dashboard's queued check; the phone's refresh checks at once",
	"POST /api/accounts":                      "adding an account (a key) happens on the computer",
	"DELETE /api/accounts/{id}":               "removing an account happens on the computer",
	"POST /api/login":                         "signing in happens on the computer, in its browser",
	"GET /api/login/{state}":                  "signing in happens on the computer, in its browser",
	"POST /api/login/import":                  "importing a login reads the computer's own files",
	"GET /api/settings":                       "the app's settings stay on the computer",
	"PATCH /api/settings":                     "the app's settings stay on the computer",
	"PATCH /api/providers/order":              "the app's settings stay on the computer",
	"POST /api/providers/{id}/hide":           "the app's settings stay on the computer",
	"POST /api/providers/{id}/show":           "the app's settings stay on the computer",
	"GET /api/awake":                          "keep awake is a setting of the computer, there or with switcher awake",
	"POST /api/awake":                         "keep awake is a setting of the computer, there or with switcher awake",
	"PATCH /api/awake":                        "keep awake is a setting of the computer, there or with switcher awake",
	"GET /api/autostart":                      "the app's settings stay on the computer",
	"POST /api/autostart":                     "the app's settings stay on the computer",
	"GET /api/handback":                       "handing the tools back is set up on the computer",
	"POST /api/handback":                      "handing the tools back is set up on the computer",
	"GET /api/cli-setup":                      "setting up the Codex CLI changes the computer's files",
	"POST /api/cli-setup/codex/install":       "setting up the Codex CLI changes the computer's files",
	"POST /api/cli-setup/codex/restore":       "setting up the Codex CLI changes the computer's files",
	"POST /api/cli-setup/codex/test":          "setting up the Codex CLI changes the computer's files",
	"POST /api/cli-setup/codex/reselect":      "setting up the Codex CLI changes the computer's files",
	"POST /api/cli-setup/codex/remove-legacy": "setting up the Codex CLI changes the computer's files",
	"GET /api/agent-skill":                    "the agent skill is installed on the computer",
	"POST /api/agent-skill":                   "the agent skill is installed on the computer",
	"POST /api/claude/sync":                   "syncing Claude Desktop restarts it on the computer",
	"GET /api/antigravity/local":              "Antigravity's quota source is set up on the computer",
	"POST /api/antigravity/local/enable":      "Antigravity's quota source is set up on the computer",
	"POST /api/antigravity/local/disable":     "Antigravity's quota source is set up on the computer",
	"POST /api/antigravity/local/dismiss":     "Antigravity's quota source is set up on the computer",
	"POST /api/antigravity/local/mode":        "Antigravity's quota source is set up on the computer",
	"POST /api/antigravity/local/sync":        "Antigravity's quota source is set up on the computer",
	"GET /api/update":                         "updating Switcher restarts it; the page updates itself",
	"POST /api/update":                        "updating Switcher restarts it; the page updates itself",
	"POST /api/update/check":                  "updating Switcher restarts it; the page updates itself",
	"POST /api/quit":                          "quitting Switcher would cut the phone off",
	"GET /api/remote":                         "sharing between computers is set up on them",
	"GET /api/remote/discover":                "sharing between computers is set up on them",
	"POST /api/remote/connect":                "sharing between computers is set up on them",
	"POST /api/remote/disconnect":             "sharing between computers is set up on them",
	"POST /api/remote/use-host":               "sharing between computers is set up on them",
	"POST /api/remote/host":                   "sharing between computers is set up on them",
	"POST /api/remote/host/pairing":           "sharing between computers is set up on them",
	"POST /api/remote/host/tailnet":           "sharing between computers is set up on them",
	"DELETE /api/remote/host/devices/{id}":    "sharing between computers is set up on them",
	"POST /api/remote/tailnet":                "sharing between computers is set up on them",
	"POST /api/remote/tailnet/remove":         "sharing between computers is set up on them",
	"GET /api/remote/host-update":             "updating Switcher restarts it; the page updates itself",
	"POST /api/remote/host-update":            "updating Switcher restarts it; the page updates itself",
	"GET /api/phone":                          "approving phones happens on the computer",
	"POST /api/phone/access":                  "approving phones happens on the computer",
	"POST /api/phone/approve":                 "approving phones happens on the computer",
	"POST /api/phone/deny":                    "approving phones happens on the computer",
	"DELETE /api/phone/devices/{id}":          "approving phones happens on the computer",
	"GET /api/auth/status":                    "the dashboard password stays on the computer",
	"POST /api/auth/login":                    "the dashboard password stays on the computer",
	"POST /api/auth/logout":                   "the dashboard password stays on the computer",
	"POST /api/auth/password":                 "the dashboard password stays on the computer",
	"POST /api/auth/disable":                  "the dashboard password stays on the computer",
	"POST /api/auth/rotate-device-token":      "the dashboard password stays on the computer",
	"DELETE /api/auth/sessions":               "the dashboard password stays on the computer",
}

// stateKeysNotOnPhone are the parts of /api/state the phone does not get.
var stateKeysNotOnPhone = map[string]string{
	"antigravity_local":       "Antigravity's quota source, set up on the computer",
	"antigravity_oauth_count": "Antigravity's quota source, set up on the computer",
	"claude_code":             "Claude Code's login files on the computer; the accounts say which one it uses",
	"auto_switch":             "the dashboard's notice of a switch; the phone's Limits tab lists switches",
	"compact_accounts":        "the dashboard's layout",
	"merge_accounts":          "the dashboard's layout",
	"menu_usage_bars":         "the menu bar's layout; the phone always draws bars",
	"reset_notifications":     "the computer's notifications",
	"desktop_relay":           "Claude Desktop's routing on the computer",
	"hub_url":                 "T3 Code's hub address, a setting of the computer",
	"update":                  "updating Switcher happens on the computer; the session says the version",
	"handed_back":             "handing the tools back is set up on the computer",
	"platform":                "the session says the platform",
	"remote":                  "how this computer shares with its host, set up on them",
	"awake":                   "keep awake is a setting of the computer, there or with switcher awake",
	"autostart":               "the app's settings stay on the computer",
	"hub_management_key":      "a secret only this computer's own browser gets",
}

// accountFieldsNotOnPhone are the parts of an account the phone does not get.
var accountFieldsNotOnPhone = map[string]string{
	"health":                   "only its condition and times, picked on their own",
	"quota_revision":           "the dashboard's bookkeeping for live updates",
	"quota_epoch":              "the dashboard's bookkeeping for live updates",
	"auto_use_reset":           "spending banked resets by itself is set on the computer",
	"auto_use_reset_effective": "spending banked resets by itself is set on the computer",
	"fable_reset_available":    "spending banked resets by itself is set on the computer",
	"auto_fable_reset":         "spending banked resets by itself is set on the computer",
}

func serverSource(t *testing.T) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join("..", "server", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, string(b))
	}
	return strings.Join(all, "\n")
}

func TestEveryRouteIsOnThePhoneOrSaysWhyNot(t *testing.T) {
	routes := regexp.MustCompile(`Handle(?:Func)?\("([A-Z]+) (/api/[^"]+)"`)
	var all []string
	for _, m := range routes.FindAllStringSubmatch(serverSource(t), -1) {
		all = append(all, m[1]+" "+m[2])
	}
	if len(all) < 50 {
		t.Fatalf("found only %d routes; did the server's routes move?", len(all))
	}
	for _, route := range all {
		_, left := notOnPhone[route]
		on := slices.Contains(apiRoutes, route)
		switch {
		case on && left:
			t.Errorf("%s is on the phone and in notOnPhone", route)
		case !on && !left:
			t.Errorf("%s is not on the phone: add it to the phone (apiRoutes, the handler, web/phone.js), or say in notOnPhone why it stays on the computer", route)
		}
	}
	for _, route := range apiRoutes {
		if !slices.Contains(all, route) {
			t.Errorf("the phone lists %s, which the server no longer has", route)
		}
	}
	for route := range notOnPhone {
		if !slices.Contains(all, route) {
			t.Errorf("notOnPhone lists %s, which the server no longer has", route)
		}
	}
}

func TestEveryStateKeyAndAccountFieldReachesThePhoneOrSaysWhyNot(t *testing.T) {
	src := serverSource(t)
	start := strings.Index(src, "func (a *API) stateView(")
	end := strings.Index(src[start+1:], "\nfunc ")
	if start < 0 || end < 0 {
		t.Fatal("stateView moved")
	}
	body := src[start : start+1+end]
	// LocalStateFields adds this computer's own parts.
	local := strings.Index(src, "func (a *API) LocalStateFields(")
	localEnd := strings.Index(src[local+1:], "\nfunc ")
	if local < 0 || localEnd < 0 {
		t.Fatal("LocalStateFields moved")
	}
	body += src[local : local+1+localEnd]
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s*"([a-z_]+)":\s`).FindAllStringSubmatch(body, -1) {
		keys[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`(?:state|fields)\["([a-z_]+)"\]`).FindAllStringSubmatch(body, -1) {
		keys[m[1]] = true
	}
	if !keys["accounts"] || len(keys) < 10 {
		t.Fatalf("read only %v from stateView", keys)
	}
	delete(keys, "accounts")
	check(t, "state key", keys, stateKeys, stateKeysNotOnPhone)

	view := regexp.MustCompile(`(?s)type accountView struct \{(.*?)\n\}`).FindStringSubmatch(src)
	if view == nil {
		t.Fatal("accountView moved")
	}
	fields := map[string]bool{}
	for _, m := range regexp.MustCompile(`json:"([a-z_]+)`).FindAllStringSubmatch(view[1], -1) {
		fields[m[1]] = true
	}
	check(t, "account field", fields, accountKeys, accountFieldsNotOnPhone)
}

func check(t *testing.T, what string, found map[string]bool, kept []string, left map[string]string) {
	t.Helper()
	for key := range found {
		_, out := left[key]
		in := slices.Contains(kept, key)
		switch {
		case in && out:
			t.Errorf("%s %q is both sent to the phone and left out", what, key)
		case !in && !out:
			t.Errorf("%s %q does not reach the phone: send it (internal/phone/handler.go) and show it in web/phone.js, or say why not", what, key)
		}
	}
	for key := range left {
		if !found[key] {
			t.Errorf("%s %q is listed as left out, but the server no longer has it", what, key)
		}
	}
}
