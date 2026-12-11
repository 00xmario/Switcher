package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"switcher/internal/sysload"
)

// Every computer's load: a paired computer sends its own reading to the
// host, with its apps by name while someone looks at them, and reads
// everyone's, so each menu can show all of them. See server/fleet.go.

// ErrNoFleet says the host is an older Switcher without everyone's load.
var ErrNoFleet = errors.New("the host does not share every computer's load")

// LoadReply is the host's answer to a reading: when to send the next one,
// and whether to send the apps too, as someone is looking at them.
type LoadReply struct {
	EveryMs int  `json:"every_ms"`
	Apps    bool `json:"apps"`
}

// Every is how soon to send again, within sensible bounds.
func (r LoadReply) Every() time.Duration {
	d := time.Duration(r.EveryMs) * time.Millisecond
	return max(time.Second, min(d, time.Minute))
}

// fleetCache keeps the host's last answer for a moment, so a menu and a
// dashboard reading at once ask the host once; and a failure for longer,
// so a host that does not answer does not hold up every reading.
type fleetCache struct {
	mu      sync.Mutex
	at      time.Time
	pairing string
	fleet   []sysload.Machine
	err     error
}

const (
	fleetFresh     = 1500 * time.Millisecond
	fleetFailFresh = 10 * time.Second
	fleetWait      = 3 * time.Second
)

// SendLoad gives the host this computer's reading. It reaches the host also
// while this Mac works without it, as it is not routing.
func (c *Client) SendLoad(ctx context.Context, view sysload.AppsView) (LoadReply, error) {
	body, err := json.Marshal(view)
	if err != nil {
		return LoadReply{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, "https://switcher-host/api/system/device", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.send(req, true)
	if err != nil {
		return LoadReply{}, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return LoadReply{}, ErrNoFleet
	case resp.StatusCode != http.StatusOK:
		return LoadReply{}, &hostError{status: resp.StatusCode, message: "the host did not take this computer's load"}
	}
	var reply LoadReply
	if json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&reply) != nil {
		return LoadReply{}, errors.New("the host's answer was not understood")
	}
	return reply, nil
}

// Fleet asks the host for every computer's load. The host is named as it
// was paired here; the others by the names their pairings carry, made
// plain. The computer marked This is this one.
func (c *Client) Fleet(ctx context.Context) ([]sysload.Machine, error) {
	pairing := c.pairingKey()
	c.fleet.mu.Lock()
	if c.fleet.pairing == pairing && !c.fleet.at.IsZero() {
		age := time.Since(c.fleet.at)
		if c.fleet.err == nil && age < fleetFresh || c.fleet.err != nil && age < fleetFailFresh {
			fleet, err := c.fleet.fleet, c.fleet.err
			c.fleet.mu.Unlock()
			return cloneMachines(fleet), err
		}
	}
	c.fleet.mu.Unlock()
	fleet, err := c.readFleet(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	c.fleet.mu.Lock()
	c.fleet.at, c.fleet.pairing, c.fleet.fleet, c.fleet.err = time.Now(), pairing, fleet, err
	c.fleet.mu.Unlock()
	return cloneMachines(fleet), err
}

func cloneMachines(m []sysload.Machine) []sysload.Machine {
	out := make([]sysload.Machine, len(m))
	for i, x := range m {
		out[i] = x
		if x.GPU != nil {
			g := *x.GPU
			out[i].GPU = &g
		}
	}
	return out
}

// pairingKey names the pairing in use, so a cached answer from another host
// is not shown.
func (c *Client) pairingKey() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cfg == nil {
		return ""
	}
	return c.cfg.DeviceID + "|" + c.cfg.Fingerprint
}

func (c *Client) readFleet(ctx context.Context) ([]sysload.Machine, error) {
	ctx, cancel := context.WithTimeout(ctx, fleetWait)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://switcher-host/api/system/fleet", nil)
	resp, err := c.send(req, true)
	if err != nil {
		return nil, errUnreachable
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNoFleet
	case resp.StatusCode != http.StatusOK:
		return nil, errUnreachable
	}
	var got sysload.Fleet
	if json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&got) != nil {
		return nil, errUnreachable
	}
	host := c.Status().HostName
	out := make([]sysload.Machine, 0, len(got.Machines))
	seen := map[string]bool{}
	for _, m := range got.Machines {
		if len(out) >= 64 || seen[m.ID] || m.ID == "self" || !sysload.ValidMachineID(m.ID) {
			continue
		}
		seen[m.ID] = true
		out = append(out, cleanMachine(m, host))
	}
	return out, nil
}

// cleanMachine keeps a computer the host listed within what one can be: its
// numbers in range, its name plain and short, the host named as paired here.
func cleanMachine(m sysload.Machine, host string) sysload.Machine {
	name, reason, this, seen := m.Machine, m.Reason, m.This, m.SeenAt
	m.View.Sanitize()
	m.Machine = shortName(plainText(name))
	if m.ID == "host" {
		m.Machine, m.Role = host, "host"
	} else {
		m.Role = "device"
	}
	switch reason {
	case "unsupported", "offline", "waiting", "update":
		if !m.Available {
			m.Reason = reason
		}
	}
	m.Remote, m.This, m.Menu = true, this, false
	if seen < 0 || seen > time.Now().Add(time.Hour).Unix() {
		seen = 0
	}
	m.SeenAt = seen
	return m
}

// shortName keeps a computer's name to what a menu row can hold.
func shortName(s string) string {
	r := []rune(s)
	if len(r) > 48 {
		r = r[:48]
	}
	return string(r)
}

// FleetApps asks the host what is using one computer: "host" for the host,
// or a paired device's id. Another device's apps arrive once it is asked
// for them, a few seconds later; until then the answer has none.
func (c *Client) FleetApps(ctx context.Context, id string) sysload.AppsView {
	host := c.Status().HostName
	view := sysload.AppsView{View: sysload.View{Machine: host, Remote: true}}
	if id != "host" {
		view.Machine = ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://switcher-host/api/system/fleet/apps?id="+url.QueryEscape(id), nil)
	resp, err := c.send(req, true)
	if err != nil {
		view.Reason = "unreachable"
		return view
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		view.Reason = "update"
		return view
	case resp.StatusCode != http.StatusOK:
		view.Reason = "unreachable"
		return view
	}
	var got sysload.AppsView
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&got) != nil {
		view.Reason = "unreachable"
		return view
	}
	name, reason := got.Machine, got.Reason
	got.Sanitize()
	got.Machine, got.Remote = shortName(plainText(name)), true
	if id == "host" {
		got.Machine = host
	}
	switch reason {
	case "unsupported", "offline", "waiting", "update", "pending":
		if !got.Available || reason == "pending" {
			got.Reason = reason
		}
	}
	if got.Apps == nil {
		got.Apps = []sysload.App{}
	}
	return got
}
