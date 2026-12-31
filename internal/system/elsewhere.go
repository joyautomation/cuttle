package system

import (
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/contract"
)

// on is the instance that unit is assigned to, "" for none.
func (s *System) on(unit string) string {
	if s != nil {
		for _, a := range s.Assign {
			if a.Unit == unit {
				return a.On
			}
		}
	}
	return ""
}

// On is the instance that unit is assigned to, "" for none.
func (s *System) On(unit string) string { return s.on(unit) }

// Moves are the units that next puts on another instance than one that had them before,
// sorted. homes are the instances that any version so far had a unit on: an instance that is
// cut off runs a unit until it hears that it shouldn't, so one that is new on an instance must
// never have been on another. prev is the version before next, whose units stay as they are;
// it may be nil.
func Moves(prev, next *System, homes map[string]map[string]bool) []Move {
	var out []Move
	for _, a := range next.Assign {
		if prev.on(a.Unit) == a.On {
			continue
		}
		var from []string
		for h := range homes[a.Unit] {
			if h != a.On {
				from = append(from, h)
			}
		}
		if len(from) > 0 {
			slices.Sort(from)
			out = append(out, Move{a.Unit, from, a.On})
		}
	}
	slices.SortFunc(out, func(a, b Move) int { return strings.Compare(a.Unit, b.Unit) })
	return out
}

// Move is a unit that goes to To, and was on From at some time.
type Move struct {
	Unit string
	From []string
	To   string
}

// Stops are the units that an instance had in prev and not in next, "pump on plc-2", sorted.
func Stops(prev, next *System) []string {
	var out []string
	for _, a := range prev.Assign {
		if next.on(a.Unit) != a.On {
			out = append(out, a.Unit+" on "+a.On)
		}
	}
	slices.Sort(out)
	return out
}

// Elsewhere says which units a change reaches that another instance than here runs.
// prev and next are system.yaml before and after it; prev may be nil. touched says
// whether the change alters what a unit runs. noneHere: it reaches such units and
// none of here's own.
func Elsewhere(prev, next *System, here string, touched func(unit string) bool) (away []contract.Elsewhere, noneHere bool) {
	var units []string
	for _, s := range []*System{next, prev} {
		if s == nil {
			continue
		}
		for _, a := range s.Assign {
			if !slices.Contains(units, a.Unit) {
				units = append(units, a.Unit)
			}
		}
	}
	slices.Sort(units)
	local := false
	for _, u := range units {
		was, is := next.on(u), next.on(u)
		if prev != nil {
			was = prev.on(u)
		}
		if was == is && !touched(u) {
			continue
		}
		if was == here || is == here {
			local = true
		}
		if is != "" && is != here {
			away = append(away, contract.Elsewhere{Unit: u, On: is})
		}
		// The instance it was on has it until it takes the change.
		if was != "" && was != is && was != here {
			away = append(away, contract.Elsewhere{Unit: u, On: was, Removed: true})
		}
	}
	return away, len(away) > 0 && !local
}

// Unassigned are the units that a change touches and no instance runs after it: of changed,
// the units with a changed file, and of those that it takes off their instance. there says
// whether the repo still has a unit after the change: one that is taken off its instance and
// out of the repo is no such unit.
func Unassigned(prev, next *System, changed []string, there func(unit string) (bool, error)) ([]string, error) {
	units := slices.Clone(changed)
	if prev != nil {
		for _, a := range prev.Assign {
			units = append(units, a.Unit)
		}
	}
	slices.Sort(units)
	var out []string
	for _, u := range slices.Compact(units) {
		if next.on(u) != "" {
			continue
		}
		if prev != nil && prev.on(u) != "" {
			if ok, err := there(u); err != nil {
				return nil, err
			} else if !ok {
				continue
			}
		}
		out = append(out, u)
	}
	return out, nil
}
