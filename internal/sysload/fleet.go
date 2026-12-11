package sysload

import "slices"

// Machine is one computer in GET /api/system/fleet: this one, the host whose
// accounts it uses, or another computer paired with that host. Each sends
// its own reading to the host, so every computer can show all of them.
type Machine struct {
	View
	// ID names the computer as the asking Switcher sees it: "self" for
	// itself, "host" for the host it is paired with, and a paired device's
	// id for the others. Menu choices are kept by these ids.
	ID string `json:"id"`
	// Role is "host" for the computer sharing its accounts, "device" for a
	// computer paired with it, and "" for a Switcher that does neither.
	Role string `json:"role,omitempty"`
	// This marks the computer asking.
	This bool `json:"this,omitempty"`
	// SeenAt is when another computer's reading arrived, in Unix seconds.
	SeenAt int64 `json:"seen_at,omitempty"`
	// Menu says the menu bar shows this computer.
	Menu bool `json:"menu,omitempty"`
}

// Fleet is GET /api/system/fleet: every computer's load, and how this
// computer's menu bar shows them.
type Fleet struct {
	Machines []Machine `json:"machines"`
	// Layout is the menu bar's: "auto", "rings", "rows" or "peak".
	Layout string `json:"layout"`
	// Auto says no computers were chosen, so the menu shows the one doing
	// the work: the host while its accounts are used, otherwise this one.
	Auto bool `json:"auto"`
}

// Menu layouts. Auto draws rings for one computer and rows for more.
const (
	LayoutAuto  = "auto"
	LayoutRings = "rings"
	LayoutRows  = "rows"
	LayoutPeak  = "peak"
)

// ValidLayout reports whether s is a menu layout.
func ValidLayout(s string) bool {
	return slices.Contains([]string{LayoutAuto, LayoutRings, LayoutRows, LayoutPeak}, s)
}

// ValidMachineID reports whether s can name a computer in a menu choice:
// "self", "host", or a paired device's id (hex).
func ValidMachineID(s string) bool {
	if s == "self" || s == "host" {
		return true
	}
	if len(s) < 8 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// MaxMenuMachines bounds how many computers a menu choice may name.
const MaxMenuMachines = 32
