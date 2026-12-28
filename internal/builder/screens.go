package builder

import (
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/store"
)

// The IDs of what the gate says of a unit's screens, which the person who approves
// must know. The gate gives them; approved compares them.
const (
	ScreensNotChecked = "cuttle/screens-not-checked"
	ScreensOpened     = "cuttle/screens-opened"
	RuleOff           = "cuttle/rule-off"
	ProjectNotChecked = "cuttle/project-not-checked" // a project in a folder of the unit, which naut left out
	ScreenLostTag     = "cuttle/screen-lost-tag"     // on a revert: a screen shows a tag that the unit doesn't have with it
)

// unseenNotices are the units of which now, the gate of a rebased round, has a
// notice about the screens that seen, the gate of the round that a person approved,
// didn't have. The same words are the same notice. A unit whose screens step opened
// none of them when it was approved can't have lost anything since: there the
// reason alone may differ.
func unseenNotices(seen, now []store.GateStep) (units []string) {
	type notice struct{ unit, id, text string }
	had, blind := map[notice]bool{}, map[string]bool{}
	for _, s := range seen {
		opened := false
		for _, d := range s.Diagnostics {
			had[notice{s.Unit, d.ID, d.Message}] = true
			opened = opened || d.ID == ScreensOpened
		}
		if s.Step == store.StepScreens && !opened {
			blind[s.Unit] = true
		}
	}
	for _, s := range now {
		for _, d := range s.Diagnostics {
			switch {
			case d.ID != ScreensNotChecked && d.ID != RuleOff && d.ID != ProjectNotChecked && d.ID != ScreenLostTag, had[notice{s.Unit, d.ID, d.Message}]:
			case d.ID == ScreensNotChecked && blind[s.Unit]:
			case !slices.Contains(units, s.Unit):
				units = append(units, s.Unit)
			}
		}
	}
	return units
}

// gateSeen is the gate of the round that r's decision names: what the person had
// before them. nil when there is none, and then nothing counts as seen.
func gateSeen(r store.Request) []store.GateStep {
	for _, x := range r.Rounds {
		if r.Decision != nil && x.N == r.Decision.Round {
			return x.Gate
		}
	}
	return nil
}

func screensUnseen(units []string) store.Flag {
	return store.Flag{Kind: store.FlagScreensUnseen, Severity: store.Red,
		Detail: "main moved, so the checks ran again, and they now say something about the screens, or what wasn't looked at, in " + strings.Join(units, ", ") +
			" that they didn't say when this was approved. Read the notice at Approve. Approve this round to merge it."}
}
