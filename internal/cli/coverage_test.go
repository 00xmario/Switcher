package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Agents drive Switcher through this command line and learn it from the
// skill (internal/agentskill/SKILL.md), so everything the app can do must
// be a command, and every command must be in the skill and in docs/cli.md.
// These tests fail when a feature is added without that.

// notForAgents are the server's routes no command uses, each with why.
// A new route belongs here only when agents must not, or need not, use it.
var notForAgents = map[string]string{
	"GET /api/state/changes":             "a long poll for the dashboards; agents read /api/state",
	"PUT /api/system/device":             "each computer sends its own load to the host by itself",
	"PUT /api/tokens/device":             "each computer sends its own usage to the host by itself",
	"GET /api/tokens":                    "the dashboard's cost cards; switcher insights answers the same",
	"GET /api/tokens/ledgers":            "usage ledgers the host collects from its computers",
	"POST /api/tokens/refresh":           "a rescan of the logs; switcher insights rescans when they are old",
	"GET /api/insights/codex-days":       "the host's Codex day totals for its computers",
	"POST /api/accounts/{id}/recheck":    "the dashboard's queued check; switcher refresh checks at once",
	"POST /api/accounts/{id}/inactive":   "the phone's way to set inactive; switcher inactive uses the account PATCH",
	"GET /api/autostart":                 "switcher autostart manages the login items itself",
	"POST /api/autostart":                "switcher autostart manages the login items itself",
	"GET /api/auth/status":               "the dashboard password is changed only in the app",
	"POST /api/auth/login":               "the dashboard password is changed only in the app",
	"POST /api/auth/logout":              "the dashboard password is changed only in the app",
	"POST /api/auth/password":            "the dashboard password is changed only in the app",
	"POST /api/auth/disable":             "the dashboard password is changed only in the app",
	"POST /api/auth/rotate-device-token": "the dashboard password is changed only in the app",
	"DELETE /api/auth/sessions":          "the dashboard password is changed only in the app",
}

func TestEveryRouteHasACommand(t *testing.T) {
	routes := regexp.MustCompile(`Handle(?:Func)?\("([A-Z]+) (/api/[^"]+)"`)
	var all []string
	for _, file := range goFiles(t, filepath.Join("..", "server")) {
		for _, m := range routes.FindAllStringSubmatch(file, -1) {
			all = append(all, m[1]+" "+m[2])
		}
	}
	if len(all) < 50 {
		t.Fatalf("found only %d routes; did the server's routes move?", len(all))
	}
	cli := strings.Join(goFiles(t, "."), "\n")
	for _, route := range all {
		if _, ok := notForAgents[route]; ok {
			continue
		}
		path := strings.SplitN(route, " ", 2)[1]
		prefix, rest, param := strings.Cut(path, "{")
		if !strings.Contains(cli, `"`+prefix) {
			t.Errorf("%s has no command: add one (and put it in the skill and docs/cli.md), or say in notForAgents why agents do without", route)
			continue
		}
		if param {
			if _, suffix, _ := strings.Cut(rest, "}"); suffix != "" && !strings.Contains(cli, suffix) {
				t.Errorf("%s has no command: nothing asks for %q", route, suffix)
			}
		}
	}
	for route := range notForAgents {
		if !slices.Contains(all, route) {
			t.Errorf("notForAgents lists %s, which the server no longer has", route)
		}
	}
}

func TestEveryCommandIsInTheSkillAndDocs(t *testing.T) {
	skill := readFile(t, filepath.Join("..", "agentskill", "SKILL.md"))
	docs := readFile(t, filepath.Join("..", "..", "docs", "cli.md"))
	for _, cmd := range commands {
		if !strings.Contains(skill, "switcher "+cmd.name) {
			t.Errorf("the skill (internal/agentskill/SKILL.md) does not mention switcher %s", cmd.name)
		}
		if !strings.Contains(docs, "`switcher "+cmd.name) {
			t.Errorf("docs/cli.md does not list switcher %s", cmd.name)
		}
	}
}

// Every setting the command line may change is in the skill.
func TestEverySettingIsInTheSkill(t *testing.T) {
	skill := readFile(t, filepath.Join("..", "agentskill", "SKILL.md"))
	for _, key := range settingKeys {
		if !strings.Contains(skill, "`"+key+"`") {
			t.Errorf("the skill does not explain the setting %s", key)
		}
	}
}

func goFiles(t *testing.T, dir string) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range names {
		if !strings.HasSuffix(name, "_test.go") {
			out = append(out, readFile(t, name))
		}
	}
	return out
}

func readFile(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
