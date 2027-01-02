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
	texts, no := l.Check(to)
	edits := map[string][]edit{} // by file
	for _, id := range slices.Sorted(maps.Keys(to)) {
		if err := no[id]; err != nil {
			return nil, err
		}
		if v, _ := l.Find(id); texts[id] != v.Now {
			edits[v.File] = append(edits[v.File], edit{v, texts[id]})
		}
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

// Check gives the text that each value, by ID, is written as, and why one can't be set: it isn't there, its type
// has no such value, or the setpoint would be outside its limits. That last holds for the setpoint as it is with
// those of the values that its types take, and then none of its values is set. An ID is in one of the two.
func (l *List) Check(to map[string]string) (texts map[string]string, no map[string]error) {
	texts, no = map[string]string{}, map[string]error{}
	touched := map[string]bool{}
	for id, t := range to {
		v, ok := l.Find(id)
		if !ok {
			no[id] = fmt.Errorf("%q: %w", id, ErrNoValue)
			continue
		}
		s, err := v.written(t)
		if err != nil {
			no[id] = err
			continue
		}
		texts[id] = s
		if s != v.Now {
			touched[owner(v.Kind, v.Name)] = true
		}
	}
	out := l.misfits(touched, texts)
	for id := range texts {
		v, _ := l.Find(id)
		if err := out[owner(v.Kind, v.Name)]; err != nil {
			no[id] = err
			delete(texts, id)
		}
	}
	return texts, no
}

// misfits are the setpoints among those touched that the new texts take out of their limits, as naut sees them.
func (l *List) misfits(touched map[string]bool, texts map[string]string) map[string]error {
	out, seen := map[string]error{}, map[string]bool{}
	for _, v := range l.Values {
		of := owner(v.Kind, v.Name)
		if v.Kind != "setpoint" || !touched[of] || seen[of] {
			continue
		}
		seen[of] = true
		num := func(key string) (string, *float64) {
			s, ok := texts[of+"/"+key]
			if !ok {
				old, _ := l.Find(of + "/" + key)
				s = old.Now
			}
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return s, &f
			}
			return s, nil
		}
		is, init := num("init")
		low, lo := num("min")
		high, hi := num("max")
		switch {
		case lo != nil && hi != nil && *lo > *hi:
			out[of] = fmt.Errorf("the min of %q would be above its max", v.Name)
		case init != nil && lo != nil && *init < *lo:
			out[of] = fmt.Errorf("%s is below the min of %q, %s", is, v.Name, low)
		case init != nil && hi != nil && *init > *hi:
			out[of] = fmt.Errorf("%s is above the max of %q, %s", is, v.Name, high)
		}
	}
	return out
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
