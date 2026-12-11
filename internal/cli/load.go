package cli

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"switcher/internal/sysload"
)

const loadHelp = `Shows how busy your computers are: this one, the host whose accounts it
uses, and every other computer paired with that host. Each sends its
processor, memory and graphics load to the host, so any of them shows all.

  switcher load                     every computer, and the busiest reading
  switcher load macbook             one computer, by name, part of a name or id
  switcher load macbook --apps      what is using that computer, by app
  switcher load --apps              what is using this computer, or the host
                                    whose accounts it uses

The menu bar shows the computers chosen for it (Settings → General → Load in
the menu bar); with none chosen it shows the computer doing the work.

  switcher load menu                which computers the menu bar shows, and how
  switcher load menu k12 macbook    show these computers
  switcher load menu all            show every computer
  switcher load menu auto           show the computer doing the work
  switcher load menu --layout rows  rings, rows, peak (the busiest reading
                                    only) or auto (rings for one computer,
                                    rows for more)

Names: "this" is this computer and "host" the host it uses.
`

// loadAnswer is the JSON of switcher load: every computer, how the menu
// bar shows them, and the busiest reading among them.
type loadAnswer struct {
	sysload.Fleet
	Busiest *busiest `json:"busiest,omitempty"`
}

// busiest is the highest reading of any computer: which computer, which
// resource ("cpu", "memory" or "gpu") and how much.
type busiest struct {
	ID       string `json:"id"`
	Machine  string `json:"machine"`
	Resource string `json:"resource"`
	Percent  int    `json:"percent"`
}

func runLoad(c *ctx, args []string) error {
	fs := c.flags("load")
	apps := fs.Bool("apps", false, "")
	layout := fs.String("layout", "", "")
	pos, err := c.parse(fs, args, 0, -1)
	if err != nil {
		return err
	}
	if len(pos) > 0 && pos[0] == "menu" {
		if *apps {
			return usagef("--apps does not go with menu")
		}
		return runLoadMenu(c, pos[1:], *layout)
	}
	if *layout != "" {
		return usagef("--layout goes with: switcher load menu --layout %s", *layout)
	}
	if len(pos) > 1 {
		return usagef("name one computer, or none for all of them")
	}
	fleet, legacy, err := c.fleet()
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		if *apps {
			return runLoadApps(c, "", "")
		}
		answer := loadAnswer{Fleet: fleet, Busiest: busiestOf(fleet.Machines)}
		if len(fleet.Machines) == 1 {
			m := fleet.Machines[0]
			c.result(answer, machineLabel(m)+": "+readingText(m))
			return nil
		}
		c.result(answer, fleetText(answer))
		return nil
	}
	m, err := pickMachine(fleet.Machines, pos[0])
	if err != nil {
		return err
	}
	if *apps {
		id := m.ID
		if legacy {
			id = ""
		}
		return runLoadApps(c, id, machineLabel(m))
	}
	c.result(m, machineLabel(m)+": "+readingText(m))
	return nil
}

// fleet reads every computer's load. A Switcher older than 1.52.0 knows
// only one computer's: that one is the whole list, and legacy says so.
func (c *ctx) fleet() (sysload.Fleet, bool, error) {
	var f sysload.Fleet
	err := c.cl.call(http.MethodGet, "/api/system/fleet", nil, &f)
	var answer *apiError
	if !errors.As(err, &answer) || answer.Status != http.StatusNotFound {
		return f, false, err
	}
	var v sysload.View
	if err := c.cl.call(http.MethodGet, "/api/system", nil, &v); err != nil {
		return f, true, err
	}
	m := sysload.Machine{View: v, ID: "self", This: true, Menu: true}
	if v.Remote {
		m.ID, m.Role, m.This = "host", "host", false
	}
	return sysload.Fleet{Machines: []sysload.Machine{m}, Layout: sysload.LayoutAuto, Auto: true}, true, nil
}

// pickMachine finds the computer a name means: "this" or "host", its id or
// the start of it, its name, or a part of its name only it has.
func pickMachine(ms []sysload.Machine, query string) (sysload.Machine, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	var hit []sysload.Machine
	for _, rule := range []func(sysload.Machine) bool{
		func(m sysload.Machine) bool {
			return m.This && (q == "this" || q == "self" || q == "here")
		},
		func(m sysload.Machine) bool { return q == "host" && m.Role == "host" },
		func(m sysload.Machine) bool { return m.ID == q || strings.ToLower(m.Machine) == q },
		func(m sysload.Machine) bool { return len(q) >= 4 && strings.HasPrefix(m.ID, q) },
		func(m sysload.Machine) bool { return q != "" && strings.Contains(strings.ToLower(m.Machine), q) },
	} {
		hit = hit[:0]
		for _, m := range ms {
			if rule(m) {
				hit = append(hit, m)
			}
		}
		if len(hit) == 1 {
			return hit[0], nil
		}
		if len(hit) > 1 {
			break
		}
	}
	names := make([]string, 0, len(ms))
	for _, m := range ms {
		names = append(names, fmt.Sprintf("%s (%s)", plainName(m.Machine), m.ID))
	}
	if len(hit) > 1 {
		return sysload.Machine{}, usagef("%q matches more than one computer; use one of: %s", query, strings.Join(names, ", "))
	}
	return sysload.Machine{}, usagef("no computer called %q; the computers are: %s", query, strings.Join(names, ", "))
}

// machineLabel names a computer and its part: this one, the host, or a
// computer paired with the host.
func machineLabel(m sysload.Machine) string {
	name := plainName(m.Machine)
	if name == "" {
		name = "This computer"
		if !m.This {
			name = "A computer"
		}
	}
	switch {
	case m.This && m.Role == "host":
		return name + " (this computer, the host)"
	case m.This:
		return name + " (this computer)"
	case m.Role == "host":
		return name + " (the host whose accounts this computer uses)"
	case m.Role == "device":
		return name + " (paired)"
	}
	return name
}

// readingText says a computer's load, or why there is none.
func readingText(m sysload.Machine) string {
	v := m.View
	if v.Available {
		text := fmt.Sprintf("CPU %d%%", v.CPU)
		if v.Cores > 0 {
			text += fmt.Sprintf(" of %d cores", v.Cores)
		}
		text += fmt.Sprintf(" · Memory %d%%", v.Memory)
		if v.MemTotal > 0 {
			text += fmt.Sprintf(" (%.1f of %.1f GB)", float64(v.MemUsed)/(1<<30), float64(v.MemTotal)/(1<<30))
		}
		if v.GPU != nil {
			text += fmt.Sprintf(" · GPU %d%%", *v.GPU)
		} else {
			text += " · GPU no reading"
		}
		return text
	}
	switch v.Reason {
	case "unreachable":
		return "not reachable right now"
	case "update":
		return "update it to see its load"
	case "waiting":
		return "no reading yet; it sends one once it runs Switcher 1.52.0 or later"
	case "offline":
		if m.SeenAt > 0 {
			return "offline, last reading " + agoText(time.Unix(m.SeenAt, 0))
		}
		return "offline"
	}
	return "no load readings here"
}

func agoText(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d days ago", int(d.Hours()/24))
}

// busiestOf finds the highest reading of any computer with one.
func busiestOf(ms []sysload.Machine) *busiest {
	var top *busiest
	for _, m := range ms {
		if !m.Available {
			continue
		}
		try := func(resource string, percent int) {
			if top == nil || percent > top.Percent {
				top = &busiest{ID: m.ID, Machine: m.Machine, Resource: resource, Percent: percent}
			}
		}
		try("cpu", m.CPU)
		try("memory", m.Memory)
		if m.GPU != nil {
			try("gpu", *m.GPU)
		}
	}
	return top
}

var resourceNames = map[string]string{"cpu": "CPU", "memory": "memory", "gpu": "GPU"}

func fleetText(a loadAnswer) string {
	var rows [][]string
	for _, m := range a.Machines {
		rows = append(rows, []string{machineLabel(m), readingText(m)})
	}
	lines := []string{table(rows)}
	if b := a.Busiest; b != nil {
		lines = append(lines, "", fmt.Sprintf("Busiest: %s, %s %d%%.", plainName(b.Machine), resourceNames[b.Resource], b.Percent))
	}
	lines = append(lines, "Menu bar: "+menuText(a.Fleet))
	return strings.Join(lines, "\n")
}

// menuText says which computers the menu bar shows, and how.
func menuText(f sysload.Fleet) string {
	var shown []string
	for _, m := range f.Machines {
		if m.Menu {
			shown = append(shown, plainName(m.Machine))
		}
	}
	text := strings.Join(shown, ", ")
	if text == "" {
		text = "no computer"
	}
	if f.Auto {
		text += " (the computer doing the work)"
	}
	layouts := map[string]string{
		sysload.LayoutAuto:  "rings for one computer, rows for more",
		sysload.LayoutRings: "rings",
		sysload.LayoutRows:  "one row per computer",
		sysload.LayoutPeak:  "the busiest reading only",
	}
	if l, ok := layouts[f.Layout]; ok {
		text += ", as " + l
	}
	return text
}

// runLoadMenu shows or changes which computers the menu bar shows, and in
// which layout. The choice belongs to this computer.
func runLoadMenu(c *ctx, names []string, layout string) error {
	if layout != "" && !sysload.ValidLayout(layout) {
		return usagef("--layout takes auto, rings, rows or peak")
	}
	if len(names) > 0 || layout != "" {
		fleet, legacy, err := c.fleet()
		if err != nil {
			return err
		}
		if legacy {
			return errors.New("this Switcher shows one computer's load; update it to 1.52.0 or later to choose computers")
		}
		patch := map[string]any{}
		switch {
		case len(names) == 1 && (names[0] == "auto" || names[0] == "off"):
			patch["machines"] = nil
		case len(names) == 1 && names[0] == "all":
			ids := []string{}
			for _, m := range fleet.Machines {
				id := m.ID
				if m.This {
					id = "self"
				}
				ids = append(ids, id)
			}
			patch["machines"] = ids
		case len(names) > 0:
			var ids []string
			for _, name := range names {
				m, err := pickMachine(fleet.Machines, name)
				if err != nil {
					return err
				}
				// The menu keeps the host and this computer by their part,
				// so the choice holds when either is renamed.
				id := m.ID
				if m.This {
					id = "self"
				}
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
			if len(ids) > sysload.MaxMenuMachines {
				return usagef("the menu bar shows at most %d computers", sysload.MaxMenuMachines)
			}
			patch["machines"] = ids
		}
		if layout != "" {
			patch["layout"] = layout
		}
		if err := c.cl.call(http.MethodPatch, "/api/settings", map[string]any{"menu_load": patch}, nil); err != nil {
			return err
		}
	}
	fleet, _, err := c.fleet()
	if err != nil {
		return err
	}
	type menuAnswer struct {
		Machines []string `json:"machines"`
		Layout   string   `json:"layout"`
		Auto     bool     `json:"auto"`
	}
	answer := menuAnswer{Machines: []string{}, Layout: fleet.Layout, Auto: fleet.Auto}
	for _, m := range fleet.Machines {
		if m.Menu {
			answer.Machines = append(answer.Machines, m.ID)
		}
	}
	c.result(answer, "Menu bar: "+menuText(fleet))
	return nil
}

// runLoadApps prints what is using a computer, by app: the leaders by
// processor and by memory, and by graphics where the computer reports it.
// An empty id is this computer, or the host whose accounts it uses.
func runLoadApps(c *ctx, id, label string) error {
	var v sysload.AppsView
	read := func() error {
		if id == "" {
			return c.cl.call(http.MethodGet, "/api/system/apps", nil, &v)
		}
		v = sysload.AppsView{}
		return c.cl.call(http.MethodGet, "/api/system/fleet/apps?id="+url.QueryEscape(id), nil, &v)
	}
	// Another computer sends its apps to the host when asked; the first
	// answer may say they are on their way.
	var readErr error
	_ = wait(10*time.Second, time.Second, func() (bool, error) {
		if readErr = read(); readErr != nil {
			return false, readErr
		}
		return v.Reason != "pending", nil
	})
	if readErr != nil {
		return readErr
	}
	name := label
	if name == "" {
		name = "This computer"
		if v.Remote {
			name = plainName(v.Machine) + " (the host whose accounts this computer uses)"
		}
	}
	if !v.Available {
		human := name + ": no readings"
		switch v.Reason {
		case "update":
			human = name + ": update it to see what is using it"
		case "unreachable":
			human = name + ": not reachable right now"
		case "pending":
			human = name + ": its apps have not arrived yet; try again in a moment"
		case "offline":
			human = name + ": offline"
		case "waiting":
			human = name + ": no reading yet; it sends one once it runs Switcher 1.52.0 or later"
		}
		c.result(v, human)
		return nil
	}
	if v.AppsUnavailable {
		c.result(v, fmt.Sprintf("%s: CPU %d%% · Memory %d%%\nCould not list the apps this time; try again in a moment.", name, v.CPU, v.Memory))
		return nil
	}
	lines := []string{fmt.Sprintf("%s: CPU %d%% · Memory %d%% · %d processes", name, v.CPU, v.Memory, v.Processes)}
	top := func(title string, less func(a, b sysload.App) bool, show func(a sysload.App) string) {
		apps := append([]sysload.App(nil), v.Apps...)
		sort.SliceStable(apps, func(i, j int) bool { return less(apps[i], apps[j]) })
		lines = append(lines, "", title)
		for i, a := range apps {
			if i == 8 {
				break
			}
			lines = append(lines, fmt.Sprintf("  %-28s %s", plainName(a.Name), show(a)))
		}
	}
	top("By processor:", func(a, b sysload.App) bool { return a.CPU > b.CPU }, func(a sysload.App) string {
		unit := "processes"
		if a.Processes == 1 {
			unit = "process"
		}
		return fmt.Sprintf("%5.1f%%  (%d %s)", a.CPU, a.Processes, unit)
	})
	top("By memory:", func(a, b sysload.App) bool { return a.Memory > b.Memory }, func(a sysload.App) string {
		return fmt.Sprintf("%6.1f GB", float64(a.Memory)/(1<<30))
	})
	if v.GPUApps {
		gpu := func(a sysload.App) float64 {
			if a.GPU == nil {
				return 0
			}
			return *a.GPU
		}
		top("By graphics:", func(a, b sysload.App) bool { return gpu(a) > gpu(b) || gpu(a) == gpu(b) && a.GPUMemory > b.GPUMemory }, func(a sysload.App) string {
			return fmt.Sprintf("%5.1f%%  %6.0f MB graphics memory", gpu(a), float64(a.GPUMemory)/(1<<20))
		})
	}
	c.result(v, strings.Join(lines, "\n"))
	return nil
}
