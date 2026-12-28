package system

import (
	"slices"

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
		switch {
		case is != "" && is != here:
			away = append(away, contract.Elsewhere{Unit: u, On: is})
		case is == "" && was != here:
			away = append(away, contract.Elsewhere{Unit: u, On: was, Removed: true})
		case was != "" && was != is && was != here:
			// It moved here: the other instance has it until it takes the change.
			away = append(away, contract.Elsewhere{Unit: u, On: was, Removed: true})
		}
	}
	return away, len(away) > 0 && !local
}
