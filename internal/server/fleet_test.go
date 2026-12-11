package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"switcher/internal/remote"
	"switcher/internal/settings"
	"switcher/internal/sysload"
)

func fleetOf(t *testing.T, api *API) sysload.Fleet {
	t.Helper()
	w := httptest.NewRecorder()
	api.handleFleet(w, httptest.NewRequest(http.MethodGet, "/api/system/fleet", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/system/fleet: %d %s", w.Code, w.Body.String())
	}
	var fleet sysload.Fleet
	if err := json.Unmarshal(w.Body.Bytes(), &fleet); err != nil {
		t.Fatal(err)
	}
	return fleet
}

func machineNamed(fleet sysload.Fleet, name string) (sysload.Machine, bool) {
	for _, m := range fleet.Machines {
		if m.Machine == name {
			return m, true
		}
	}
	return sysload.Machine{}, false
}

func appsOf(t *testing.T, api *API, id string) sysload.AppsView {
	t.Helper()
	w := httptest.NewRecorder()
	api.handleFleetApps(w, httptest.NewRequest(http.MethodGet, "/api/system/fleet/apps?id="+id, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/system/fleet/apps?id=%s: %d %s", id, w.Code, w.Body.String())
	}
	var view sysload.AppsView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

// Every computer sends its load to the host, and every computer shows all
// of them: the host its own and the paired ones', a paired computer the
// host's, the others' and its own live. The menu shows the computer doing
// the work until other computers are chosen.
func TestEveryComputerSharesItsLoad(t *testing.T) {
	if !sysload.New().Supported() {
		t.Skip("no load readings on this platform")
	}
	t.Setenv("HOME", t.TempDir())
	hostAPI := &API{Load: sysload.New(), Settings: settings.New(t.TempDir())}
	mux := http.NewServeMux()
	hostAPI.Register(mux)
	host, err := remote.NewHost(t.TempDir(), 0, mux)
	if err != nil {
		t.Fatal(err)
	}
	host.Quiet = true
	t.Cleanup(host.Close)
	hostAPI.RemoteHost = host
	if err := host.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	pair := func(name string) *API {
		code, err := host.NewPairingCode()
		if err != nil {
			t.Fatal(err)
		}
		api := &API{Load: sysload.New(), Settings: settings.New(t.TempDir()), RemoteClient: remote.NewClient(t.TempDir(), "")}
		if _, err := api.RemoteClient.Connect(context.Background(), "127.0.0.1", host.Status().Port, code.Code, name); err != nil {
			t.Fatal(err)
		}
		return api
	}
	laptop, mini := pair("MacBook"), pair("Mini")
	var miniID string
	for _, d := range host.Devices() {
		if d.Name == "Mini" {
			miniID = d.ID
		}
	}

	// Before Mini sends anything, the host lists it as waiting.
	if m, ok := machineNamed(fleetOf(t, hostAPI), "Mini"); !ok || m.Available || m.Reason != "waiting" {
		t.Fatalf("Mini before its first reading: %+v", m)
	}
	for _, api := range []*API{laptop, mini} {
		if every := api.sendLoad(context.Background()); every != loadEveryWatched {
			t.Fatalf("a computer sends every %v while the host is watched, want %v", every, loadEveryWatched)
		}
	}

	fleet := fleetOf(t, hostAPI)
	if len(fleet.Machines) != 3 || fleet.Machines[0].ID != "self" || fleet.Machines[0].Role != "host" || !fleet.Machines[0].This {
		t.Fatalf("the host's fleet: %+v", fleet.Machines)
	}
	for _, name := range []string{"MacBook", "Mini"} {
		m, ok := machineNamed(fleet, name)
		if !ok || !m.Available || m.Role != "device" || !m.Remote || m.This || m.SeenAt == 0 || m.Cores == 0 || m.MemTotal == 0 {
			t.Fatalf("%s on the host: %+v", name, m)
		}
	}
	if !fleet.Auto || fleet.Layout != sysload.LayoutAuto || !fleet.Machines[0].Menu || fleet.Machines[1].Menu || fleet.Machines[2].Menu {
		t.Fatalf("the host's menu shows itself only: %+v", fleet)
	}

	// The laptop sees the host, named as paired, itself and Mini.
	fleet = fleetOf(t, laptop)
	if len(fleet.Machines) != 3 {
		t.Fatalf("the laptop's fleet: %+v", fleet.Machines)
	}
	var hostSeen, selfSeen, miniSeen bool
	for _, m := range fleet.Machines {
		switch m.ID {
		case "host":
			hostSeen = m.Available && m.Role == "host" && m.Menu && m.Machine == laptop.RemoteClient.Status().HostName
		case "self":
			selfSeen = m.Available && m.This && !m.Remote && !m.Menu && m.Machine == "MacBook"
		case miniID:
			miniSeen = m.Available && m.Machine == "Mini" && !m.Menu
		}
	}
	if !hostSeen || !selfSeen || !miniSeen {
		t.Fatalf("the laptop's fleet: host %v self %v mini %v: %+v", hostSeen, selfSeen, miniSeen, fleet.Machines)
	}

	// The laptop's menu shows the host and Mini, in rows.
	body := `{"menu_load":{"machines":["host","` + miniID + `"],"layout":"rows"}}`
	w := httptest.NewRecorder()
	laptop.handleSettingsPatch(w, localPatch(strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("saving the menu's computers: %d %s", w.Code, w.Body.String())
	}
	time.Sleep(fleetFreshWait)
	fleet = fleetOf(t, laptop)
	if fleet.Auto || fleet.Layout != sysload.LayoutRows {
		t.Fatalf("the laptop's menu choice: %+v", fleet)
	}
	for _, m := range fleet.Machines {
		if m.Menu != (m.ID == "host" || m.ID == miniID) {
			t.Fatalf("%s shown in the menu: %v", m.ID, m.Menu)
		}
	}
	// Only the layout changes: the computers stay.
	w = httptest.NewRecorder()
	laptop.handleSettingsPatch(w, localPatch(strings.NewReader(`{"menu_load":{"layout":"peak"}}`)))
	if got := laptop.Settings.Load().MenuLoad; w.Code != http.StatusOK || got == nil || got.Layout != "peak" || len(got.Machines) != 2 {
		t.Fatalf("changing the layout alone: %d %+v", w.Code, got)
	}
	// None at all is a choice too, unlike no choice.
	w = httptest.NewRecorder()
	laptop.handleSettingsPatch(w, localPatch(strings.NewReader(`{"menu_load":{"machines":[]}}`)))
	if got := laptop.Settings.Load().MenuLoad; w.Code != http.StatusOK || got == nil || got.Machines == nil || len(got.Machines) != 0 {
		t.Fatalf("choosing no computers: %d %+v", w.Code, got)
	}
	for _, bad := range []string{`{"menu_load":{"layout":"spiral"}}`, `{"menu_load":{"machines":["../etc"]}}`, `{"menu_load":{"machines":"host"}}`} {
		w = httptest.NewRecorder()
		laptop.handleSettingsPatch(w, localPatch(strings.NewReader(bad)))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d", bad, w.Code)
		}
	}

	// What is using Mini: asked through the host, it arrives once Mini is
	// told to send its apps.
	if got := appsOf(t, laptop, miniID); got.Reason != "pending" || len(got.Apps) != 0 {
		t.Fatalf("Mini's apps before it sends them: %+v", got)
	}
	mini.sendLoad(context.Background())
	if !mini.loadWantsApps.Load() {
		t.Fatal("the host did not ask Mini for its apps")
	}
	mini.sendLoad(context.Background())
	got := appsOf(t, laptop, miniID)
	if got.Reason != "" || !got.Available || got.Machine != "Mini" || got.Processes == 0 {
		t.Fatalf("Mini's apps: %+v", got)
	}
	// The host's own, and this computer's own, are read where they are.
	if got := appsOf(t, laptop, "host"); !got.Available || got.Processes == 0 {
		t.Fatalf("the host's apps from the laptop: %+v", got)
	}
	if got := appsOf(t, laptop, "self"); !got.Available || got.Remote {
		t.Fatalf("the laptop's own apps: %+v", got)
	}
	if got := appsOf(t, hostAPI, miniID); !got.Available || got.Machine != "Mini" {
		t.Fatalf("Mini's apps on the host: %+v", got)
	}

	// A computer that stops sending shows as offline, with when it was seen.
	hostAPI.fleet.mu.Lock()
	hostAPI.fleet.devices[miniID].at = time.Now().Add(-loadOffline - time.Second)
	hostAPI.fleet.mu.Unlock()
	if m, _ := machineNamed(fleetOf(t, hostAPI), "Mini"); m.Available || m.Reason != "offline" || m.SeenAt == 0 {
		t.Fatalf("Mini after it stopped sending: %+v", m)
	}
	// One that is unpaired is gone, and its reading with it.
	if err := host.Revoke(miniID); err != nil {
		t.Fatal(err)
	}
	if _, ok := machineNamed(fleetOf(t, hostAPI), "Mini"); ok {
		t.Fatal("an unpaired computer still shows")
	}
	hostAPI.fleet.mu.Lock()
	_, kept := hostAPI.fleet.devices[miniID]
	hostAPI.fleet.mu.Unlock()
	if kept {
		t.Fatal("the host kept an unpaired computer's reading")
	}

	// With the host gone, the laptop still shows itself, and says the host
	// is not answering.
	host.Close()
	time.Sleep(fleetFreshWait)
	fleet = fleetOf(t, laptop)
	if len(fleet.Machines) != 2 {
		t.Fatalf("the laptop without its host: %+v", fleet.Machines)
	}
	for _, m := range fleet.Machines {
		if m.ID == "host" && (m.Available || m.Reason != "unreachable") || m.ID == "self" && !m.Available {
			t.Fatalf("the laptop without its host: %+v", fleet.Machines)
		}
	}
}

func localPatch(body *strings.Reader) *http.Request {
	r := httptest.NewRequest(http.MethodPatch, "/api/settings", body)
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:8787"
	return r
}

// fleetFreshWait outlasts a paired computer's cached answer.
const fleetFreshWait = 1600 * time.Millisecond

// A paired computer cannot pass off a reading as another's, nor send one
// out of range.
func TestALoadReadingIsKeptInRange(t *testing.T) {
	f := &fleetLoads{}
	gpu := 400
	view := sysload.AppsView{View: sysload.View{Available: true, CPU: 250, Memory: -4, GPU: &gpu, MemUsed: 10, MemTotal: 5}}
	view.Sanitize()
	reply := f.put("0123456789abcdef", view, time.Now())
	if reply.EveryMs != int(loadEveryIdle/time.Millisecond) || reply.Apps {
		t.Fatalf("an unwatched host's reply: %+v", reply)
	}
	got := f.machines([]remote.DeviceView{{ID: "0123456789abcdef", Name: "Mini"}}, "", time.Now())
	if len(got) != 1 || got[0].CPU != 100 || got[0].Memory != 0 || *got[0].GPU != 100 || got[0].MemTotal != 0 {
		t.Fatalf("an out of range reading: %+v", got)
	}
}
