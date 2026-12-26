package unitread

import (
	"cmp"
	"slices"
	"strings"
)

// Key makes a name comparable: the controller's don't tell case apart.
func Key(name string) string { return strings.ToUpper(name) }

// Root is the tag a name belongs to: "Pump.Speed" and "Bank[2]" belong to
// Pump and Bank.
func Root(name string) string {
	if i := strings.IndexAny(name, ".["); i > 0 {
		return name[:i]
	}
	return name
}

// Mark is what a State says against the value of one name: that it is forced,
// or that it is not good, in the controller's word.
type Mark struct {
	Name    string // as the controller names it
	Quality string // "" when the value is good
	Forced  bool
	Value   any // what it is forced to
}

// Marks are the State's forces and qualities other than good, by Key of the
// name each is said of: a tag, or a member or element of one.
func (s State) Marks() map[string]Mark {
	out := map[string]Mark{}
	for n, q := range s.Quality {
		if q != "" && q != "good" {
			out[Key(n)] = Mark{Name: n, Quality: q}
		}
	}
	for n, v := range s.Forces {
		m := out[Key(n)]
		m.Name, m.Forced, m.Value = n, true, v
		out[Key(n)] = m
	}
	return out
}

// StuckTask is a task that isn't scanning. Until it does, what it writes, and
// for MainTask the inputs, is as it was at SinceMs. The controller doesn't say
// which tags those are.
type StuckTask struct {
	Task    string `json:"task"`
	SinceMs int64  `json:"sinceMs"`
}

// MainTask is the controller's name for the task that reads the inputs.
const MainTask = "main"

// MaxStuck is how many stuck tasks are named; the rest are counted.
const MaxStuck = 5

// Stalled are the State's stuck tasks to name, MainTask first and then by
// name, and how many more there are.
func (s State) Stalled() (named []StuckTask, more int) {
	all := slices.Clone(s.Stuck)
	slices.SortFunc(all, func(a, b StuckTask) int {
		if x, y := a.Task == MainTask, b.Task == MainTask; x != y {
			if x {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Task, b.Task)
	})
	n := min(len(all), MaxStuck)
	return all[:n], len(all) - n
}
