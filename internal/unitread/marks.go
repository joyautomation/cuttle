package unitread

import "strings"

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
