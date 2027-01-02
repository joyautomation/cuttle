package unitvalue

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/yamlfile"
)

// ErrNoValue is the error for an ID that the list doesn't have.
var ErrNoValue = errors.New("the unit has no such value to set")

// Set gives the files that change when the values, by ID, are set, and changes nothing itself. All
// of them fit or none is set: each its own type, and a setpoint within its limits, as
// both are after the change.
//
// What it gives is the files as Read had them, with the new values. A caller that writes them where a file
// has changed since undoes that change: compare Sum with that of a new Read first.
//
// It reads every file that it wrote again. Were anything in it different but those values, or
// had a value not become what was asked, that is an error.
func (l *List) Set(to map[string]string) (map[string][]byte, error) {
	edits := map[string][]edit{} // by file
	after := map[string]string{} // by ID
	touched := map[string]bool{}
	for _, v := range l.Values {
		after[v.ID] = v.Now
	}
	for _, id := range slices.Sorted(maps.Keys(to)) {
		v, ok := l.Find(id)
		if !ok {
			return nil, fmt.Errorf("%q: %w", id, ErrNoValue)
		}
		s, err := v.written(to[id])
		if err != nil {
			return nil, err
		}
		if s != v.Now {
			edits[v.File] = append(edits[v.File], edit{v, s})
			after[id] = s
			touched[owner(v.Kind, v.Name)] = true
		}
	}
	if err := l.fits(touched, after); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for name, es := range edits {
		f := l.files[name]
		slices.SortFunc(es, func(a, b edit) int { return cmp.Compare(a.v.off, b.v.off) })
		var data []byte
		want, done := map[*yaml.Node]string{}, 0
		for _, e := range es {
			data = append(append(data, f.data[done:e.v.off]...), e.text...)
			done = e.v.off + len(e.v.Now)
			want[e.v.node] = e.text
		}
		data = append(data, f.data[done:]...)
		doc, err := parse(data, yamlfile.NewAllowance())
		if err != nil {
			return nil, fmt.Errorf("%s can't be read with the new values: %w", name, err)
		}
		if !sameBut(f.doc, doc, want) {
			return nil, fmt.Errorf("the new values would change more of %s than themselves, so nothing is written", name)
		}
		out[name] = data
	}
	return out, nil
}

type edit struct {
	v    Value
	text string
}

// fits checks the setpoints that change against their limits, as naut does.
func (l *List) fits(touched map[string]bool, after map[string]string) error {
	num := func(id string) *float64 {
		if f, err := strconv.ParseFloat(after[id], 64); err == nil {
			return &f
		}
		return nil
	}
	seen := map[string]bool{}
	for _, v := range l.Values {
		of := owner(v.Kind, v.Name)
		if v.Kind != "setpoint" || !touched[of] || seen[of] {
			continue
		}
		seen[of] = true
		init, lo, hi := num(of+"/init"), num(of+"/min"), num(of+"/max")
		switch {
		case lo != nil && hi != nil && *lo > *hi:
			return fmt.Errorf("the min of %q would be above its max", v.Name)
		case init != nil && lo != nil && *init < *lo:
			return fmt.Errorf("%s is below the min of %q, %s", after[of+"/init"], v.Name, after[of+"/min"])
		case init != nil && hi != nil && *init > *hi:
			return fmt.Errorf("%s is above the max of %q, %s", after[of+"/init"], v.Name, after[of+"/max"])
		}
	}
	return nil
}

// sameBut reports whether b is a but for the scalars in want, which have those texts in b. Comments count.
func sameBut(a, b *yaml.Node, want map[*yaml.Node]string) bool {
	value, tag := a.Value, a.ShortTag()
	if s, ok := want[a]; ok {
		value, tag = s, b.ShortTag() // a min of 1 can become 1.5
	}
	if a.Kind != b.Kind || a.Style != b.Style || tag != b.ShortTag() || b.Value != value || len(a.Content) != len(b.Content) ||
		a.HeadComment != b.HeadComment || a.LineComment != b.LineComment || a.FootComment != b.FootComment {
		return false
	}
	for i := range a.Content {
		if !sameBut(a.Content[i], b.Content[i], want) {
			return false
		}
	}
	return true
}
