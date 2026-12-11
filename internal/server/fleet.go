package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"switcher/internal/remote"
	"switcher/internal/sysload"
)

// Every computer's load. A computer paired with a host sends its reading to
// the host every few seconds (see SendLoads), with its apps by name while
// someone looks at them; the host keeps the last one of each in memory and
// answers them all, with its own, at GET /api/system/fleet. Every Switcher
// answers that route for its own menu and dashboard: a paired one asks the
// host and puts its own live reading in, so each computer shows them all.
// Which of them the menu bar shows, and how, is each computer's own choice.

const (
	// loadEveryWatched is how often a paired computer sends its reading
	// while someone looks at the load, and loadEveryIdle otherwise.
	loadEveryWatched = 2 * time.Second
	loadEveryIdle    = 10 * time.Second
	// loadWatchedFor is how long a look at the load keeps readings coming
	// quickly; menus and the dashboard read every two seconds.
	loadWatchedFor = 20 * time.Second
	// loadOffline is how old a computer's last reading may be before it
	// shows as offline: a few missed sends.
	loadOffline = 3*loadEveryIdle + 5*time.Second
	// loadAppsFor is how long a look at a computer's apps keeps them coming,
	// and loadAppsFresh how old they may be to show.
	loadAppsFor   = 12 * time.Second
	loadAppsFresh = 8 * time.Second
	// loadSendLimit bounds a reading a paired computer sends.
	loadSendLimit = 256 << 10
)

// fleetLoads is a host's last reading from each paired computer.
type fleetLoads struct {
	mu      sync.Mutex
	watched time.Time
	devices map[string]*deviceLoad
}

type deviceLoad struct {
	view       sysload.View
	at         time.Time
	apps       *sysload.AppsView
	appsAt     time.Time
	appsWanted time.Time
}

// watch notes that someone looks at the load, so readings come quickly.
func (f *fleetLoads) watch(now time.Time) {
	f.mu.Lock()
	f.watched = now
	f.mu.Unlock()
}

// put keeps a paired computer's reading and says when to send the next.
func (f *fleetLoads) put(id string, view sysload.AppsView, now time.Time) remote.LoadReply {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.devices == nil {
		f.devices = map[string]*deviceLoad{}
	}
	d := f.devices[id]
	if d == nil {
		d = &deviceLoad{}
		f.devices[id] = d
	}
	d.view, d.at = view.View, now
	if view.Apps != nil {
		apps := view
		d.apps, d.appsAt = &apps, now
	}
	every := loadEveryIdle
	if now.Sub(f.watched) < loadWatchedFor {
		every = loadEveryWatched
	}
	wantApps := now.Sub(d.appsWanted) < loadAppsFor
	if wantApps {
		every = loadEveryWatched
	}
	return remote.LoadReply{EveryMs: int(every / time.Millisecond), Apps: wantApps}
}

// machines lists the paired computers with their last readings, in the
// host's order, forgetting computers no longer paired.
func (f *fleetLoads) machines(devices []remote.DeviceView, asking string, now time.Time) []sysload.Machine {
	f.mu.Lock()
	defer f.mu.Unlock()
	paired := map[string]bool{}
	out := make([]sysload.Machine, 0, len(devices))
	for _, d := range devices {
		paired[d.ID] = true
		m := sysload.Machine{ID: d.ID, Role: "device", This: d.ID == asking,
			View: sysload.View{Machine: d.Name, Remote: true}}
		got := f.devices[d.ID]
		switch {
		case got == nil || got.at.IsZero():
			m.Reason = "waiting"
		case now.Sub(got.at) > loadOffline:
			m.Reason, m.SeenAt = "offline", got.at.Unix()
		default:
			m.View = got.view
			m.Machine, m.Remote, m.SeenAt = d.Name, true, got.at.Unix()
			if got.view.GPU != nil {
				g := *got.view.GPU
				m.GPU = &g
			}
		}
		out = append(out, m)
	}
	for id := range f.devices {
		if !paired[id] {
			delete(f.devices, id)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return strings.ToLower(out[i].Machine) < strings.ToLower(out[j].Machine) })
	return out
}

// apps answers what is using a paired computer, and asks it for its apps.
func (f *fleetLoads) apps(id, name string, now time.Time) sysload.AppsView {
	f.mu.Lock()
	defer f.mu.Unlock()
	view := sysload.AppsView{View: sysload.View{Machine: name, Remote: true}, Apps: []sysload.App{}}
	d := f.devices[id]
	if d == nil {
		if f.devices == nil {
			f.devices = map[string]*deviceLoad{}
		}
		// Asked before its first reading: it gets the request with its
		// next answer.
		f.devices[id] = &deviceLoad{appsWanted: now}
		view.Reason = "waiting"
		return view
	}
	d.appsWanted = now
	f.watched = now
	if now.Sub(d.at) > loadOffline {
		view.Reason = "offline"
		if d.at.IsZero() {
			view.Reason = "waiting"
		}
		return view
	}
	view.View = d.view
	view.Machine, view.Remote = name, true
	if d.apps != nil && now.Sub(d.appsAt) < loadAppsFresh {
		view.Apps = append([]sysload.App{}, d.apps.Apps...)
		view.Processes, view.GPUApps, view.AppsUnavailable = d.apps.Processes, d.apps.GPUApps, d.apps.AppsUnavailable
	} else {
		view.Reason = "pending"
	}
	return view
}

// handleLoadDevice keeps the reading a paired computer sends: its own.
func (a *API) handleLoadDevice(w http.ResponseWriter, r *http.Request) {
	device, ok := remote.PairedDeviceID(r)
	if !ok || !a.hostingUsage() {
		http.NotFound(w, r)
		return
	}
	var view sysload.AppsView
	if err := json.NewDecoder(io.LimitReader(r.Body, loadSendLimit)).Decode(&view); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid load reading"})
		return
	}
	hadApps := view.Apps != nil
	view.Sanitize()
	if hadApps && view.Available && view.Apps == nil {
		view.Apps = []sysload.App{}
	}
	if !hadApps {
		view.Apps = nil
	}
	view.Machine = ""
	writeJSON(w, http.StatusOK, a.fleet.put(device, view, time.Now()))
}

// ownLoad is this computer's reading as a fleet entry.
func (a *API) ownLoad(ctx context.Context) (sysload.Machine, bool) {
	m := sysload.Machine{ID: "self", This: true, View: sysload.View{Machine: machineName(), Platform: runtime.GOOS}}
	if !a.Load.Supported() {
		m.Reason = "unsupported"
		return m, true
	}
	sample, err := a.Load.Read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return m, false
		}
		m.Reason = "unsupported"
		return m, true
	}
	m.View = sysload.ViewOf(sample, m.Machine, m.Platform)
	return m, true
}

// handleFleet answers every computer's load, and which the menu shows.
func (a *API) handleFleet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	now := time.Now()
	own, ok := a.ownLoad(r.Context())
	if !ok {
		return
	}
	// A paired computer asks this host: its own reading first named as the
	// host, then every paired computer, the asking one marked.
	if device, paired := remote.PairedDeviceID(r); paired {
		if !a.hostingUsage() {
			http.NotFound(w, r)
			return
		}
		a.fleet.watch(now)
		own.ID, own.Role, own.This = "host", "host", false
		machines := append([]sysload.Machine{own}, a.fleet.machines(a.RemoteHost.Devices(), device, now)...)
		writeJSON(w, http.StatusOK, sysload.Fleet{Machines: machines, Layout: sysload.LayoutAuto})
		return
	}
	var machines []sysload.Machine
	working := "self"
	switch {
	case a.RemoteClient != nil && a.RemoteClient.Paired():
		own.Role = "device"
		if a.RemoteClient.Connected() {
			working = "host"
		}
		fleet, err := a.RemoteClient.Fleet(r.Context())
		if r.Context().Err() != nil {
			return
		}
		if err != nil {
			reason := "unreachable"
			if err == remote.ErrNoFleet {
				reason = "update"
			}
			host := sysload.Machine{ID: "host", Role: "host", View: sysload.View{Machine: a.RemoteClient.Status().HostName, Remote: true, Reason: reason}}
			// An older host still gives its own load.
			if reason == "update" {
				host.View = a.RemoteClient.SystemLoad(r.Context())
				host.Reason = ""
				if !host.Available {
					host.Reason = "update"
				}
			}
			machines = []sysload.Machine{host, own}
			break
		}
		machines = make([]sysload.Machine, 0, len(fleet)+1)
		placed := false
		for _, m := range fleet {
			if m.This {
				// This computer's own reading is live, not the one it sent,
				// under the name the others know it by.
				if !placed {
					if m.Machine != "" {
						own.Machine = m.Machine
					}
					machines = append(machines, own)
					placed = true
				}
				continue
			}
			machines = append(machines, m)
		}
		if !placed {
			machines = append(machines, own)
		}
	case a.hostingUsage():
		a.fleet.watch(now)
		own.Role = "host"
		machines = append([]sysload.Machine{own}, a.fleet.machines(a.RemoteHost.Devices(), "", now)...)
	default:
		machines = []sysload.Machine{own}
	}
	writeJSON(w, http.StatusOK, a.menuFleet(machines, working))
}

// menuFleet marks the computers the menu bar shows: the ones chosen, or,
// with no choice, the one doing the work.
func (a *API) menuFleet(machines []sysload.Machine, working string) sysload.Fleet {
	fleet := sysload.Fleet{Machines: machines, Layout: sysload.LayoutAuto}
	choice := a.preferenceSnapshot().MenuLoad
	if choice != nil && sysload.ValidLayout(choice.Layout) {
		fleet.Layout = choice.Layout
	}
	if choice == nil || choice.Machines == nil {
		fleet.Auto = true
		for i := range fleet.Machines {
			fleet.Machines[i].Menu = fleet.Machines[i].ID == working
		}
		return fleet
	}
	for i := range fleet.Machines {
		fleet.Machines[i].Menu = slices.Contains(choice.Machines, fleet.Machines[i].ID)
	}
	return fleet
}

// handleFleetApps answers what is using one computer: ?id=self (or none)
// for this one, host for the paired host, or a paired computer's id.
func (a *API) handleFleetApps(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.URL.Query().Get("id")
	if id == "" {
		id = "self"
	}
	if !sysload.ValidMachineID(id) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown computer"})
		return
	}
	now := time.Now()
	if device, paired := remote.PairedDeviceID(r); paired {
		if !a.hostingUsage() {
			http.NotFound(w, r)
			return
		}
		switch {
		case id == "host":
			a.writeOwnApps(w, r)
		case id == "self" || id == device:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "ask your own Switcher for this computer's apps"})
		default:
			a.writeDeviceApps(w, id, now)
		}
		return
	}
	switch {
	case id == "self":
		a.writeOwnApps(w, r)
	case a.RemoteClient != nil && a.RemoteClient.Paired():
		writeJSON(w, http.StatusOK, a.RemoteClient.FleetApps(r.Context(), id))
	case a.hostingUsage() && id != "host":
		a.writeDeviceApps(w, id, now)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown computer"})
	}
}

func (a *API) writeDeviceApps(w http.ResponseWriter, id string, now time.Time) {
	for _, d := range a.RemoteHost.Devices() {
		if d.ID == id {
			writeJSON(w, http.StatusOK, a.fleet.apps(id, d.Name, now))
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown computer"})
}

// writeOwnApps answers what is using this computer.
func (a *API) writeOwnApps(w http.ResponseWriter, r *http.Request) {
	view := sysload.AppsView{View: sysload.View{Machine: machineName(), Platform: runtime.GOOS}, Apps: []sysload.App{}}
	if !a.Load.Supported() {
		view.Reason = "unsupported"
		writeJSON(w, http.StatusOK, view)
		return
	}
	got, ok := a.readOwnApps(r.Context())
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, got)
}

// readOwnApps takes this computer's reading with its apps; false when the
// caller went away.
func (a *API) readOwnApps(ctx context.Context) (sysload.AppsView, bool) {
	view := sysload.AppsView{View: sysload.View{Machine: machineName(), Platform: runtime.GOOS}, Apps: []sysload.App{}}
	sample, err := a.Load.Read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return view, false
		}
		view.Reason = "unsupported"
		return view, true
	}
	view.View = sysload.ViewOf(sample, view.Machine, view.Platform)
	apps, err := a.Load.Apps(ctx)
	if err != nil && ctx.Err() != nil {
		return view, false
	}
	view.Apps, view.Processes, view.GPUApps, view.AppsUnavailable = apps.Apps, apps.Processes, apps.GPUApps, err != nil
	if view.Apps == nil {
		view.Apps = []sysload.App{}
	}
	return view, true
}

// SendLoads sends this computer's reading to its paired host until ctx
// ends: every few seconds, as often as the host asks, with the apps while
// someone looks at them. An older host, or one not sharing, is asked again
// after a while; a host that does not answer, after a short wait.
func (a *API) SendLoads(ctx context.Context) {
	if a.RemoteClient == nil || !a.Load.Supported() {
		return
	}
	wait := time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = a.sendLoad(ctx)
	}
}

// loadSendOld is how long to wait before asking an older host again.
var loadSendOld = 10 * time.Minute

func (a *API) sendLoad(ctx context.Context) time.Duration {
	if !a.RemoteClient.Paired() {
		return loadEveryIdle
	}
	var view sysload.AppsView
	if a.loadWantsApps.Load() {
		got, ok := a.readOwnApps(ctx)
		if !ok {
			return loadEveryIdle
		}
		view = got
	} else {
		own, ok := a.ownLoad(ctx)
		if !ok {
			return loadEveryIdle
		}
		view.View = own.View
	}
	view.Machine = ""
	reply, err := a.RemoteClient.SendLoad(ctx, view)
	switch {
	case err == remote.ErrNoFleet:
		a.loadWantsApps.Store(false)
		return loadSendOld
	case err != nil:
		a.loadWantsApps.Store(false)
		return 15 * time.Second
	}
	a.loadWantsApps.Store(reply.Apps)
	return reply.Every()
}
