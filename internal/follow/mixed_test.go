package follow

import (
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/goahead"
)

const (
	sysThree = "version: 1\ninstances: [{name: a}, {name: b}, {name: c}]\nassign: [{unit: tank, on: b}]\nroles: [{role: builder, on: a}]\n"
	sysNoB   = "version: 1\ninstances: [{name: a}, {name: c}]\nassign: []\nroles: [{role: builder, on: a}]\n"
)

// signAt signs the next go-ahead with each of these instances at its version, and gives it a parent
// for the one before it and for each version, the newest first.
func (b *box) signAt(at map[string]string) {
	b.t.Helper()
	r := b.record()
	r.Instances = nil
	parents := []string{b.lastC, b.main}
	for _, n := range []string{"a", "b", "c", "d"} {
		c, ok := at[n]
		if !ok {
			continue
		}
		sum, err := b.repo.FilesSum(ctx, c)
		if err != nil {
			b.t.Fatal(err)
		}
		r.Instances = append(r.Instances, goahead.Instance{Name: n, Commit: c, Files: sum})
		if !slices.Contains(parents, c) {
			parents = append(parents, c)
		}
	}
	rec, sig, err := b.key.Sign(r)
	if err != nil {
		b.t.Fatal(err)
	}
	c := b.put(rec, sig, parents...)
	b.last, b.lastC, b.prev = r, c, goahead.Hash(rec)
}

func three(t *testing.T) (b *box, v1 string) {
	t.Helper()
	b = newBox(t)
	v1 = b.version(map[string]string{"system.yaml": sysThree})
	b.sign(nil)
	b.fresh()
	return b, v1
}

// A change that goes to one box at a time: each go-ahead names two versions, and this box looks at its own.
func TestAChangeThatGoesToOneBoxAtATime(t *testing.T) {
	t.Parallel()
	for _, gap := range []bool{false, true} {
		b, v1 := three(t)
		f := b.start()
		b.runs("tank=" + v1)
		v2 := b.version(map[string]string{"units/tank/x.st": "new"})
		for i, s := range []struct{ a, b, c string }{{v2, v1, v1}, {v2, v1, v2}, {v2, v2, v2}} {
			b.signAt(map[string]string{"a": s.a, "b": s.b, "c": s.c})
			if gap && i < 2 {
				continue // the box is off
			}
			b.turn(f)
			b.runs("tank=" + s.b)
			if n := f.News(); n.Refused+n.Trouble != "" || n.Commit != s.b || n.Number != b.last.Number {
				t.Errorf("gap %v, step %d: %+v", gap, i, n)
			}
		}
	}
}

// One that a change takes out keeps its version until no other box has it.
func TestABoxThatIsTakenOutGoesLast(t *testing.T) {
	t.Parallel()
	b, v1 := three(t)
	f := b.start()
	v2 := b.version(map[string]string{"system.yaml": sysNoB, "units/tank/nautilus.yaml": ""})
	b.signAt(map[string]string{"a": v2, "b": v1, "c": v1})
	b.turn(f)
	b.runs("tank=" + v1)
	if n := f.News(); n.Refused != "" || n.NotNamed {
		t.Errorf("news: %+v", n)
	}
	b.signAt(map[string]string{"a": v2, "c": v2})
	b.turn(f)
	b.runs()
	if n := f.News(); n.Refused != "" || !n.NotNamed {
		t.Errorf("news: %+v", n)
	}

	// Left out while c has the version that declares it, it refuses the go-ahead.
	b, v1 = three(t)
	f = b.start()
	v2 = b.version(map[string]string{"system.yaml": sysNoB, "units/tank/nautilus.yaml": ""})
	b.signAt(map[string]string{"a": v2, "c": v1})
	b.turn(f)
	b.refused(f, "doesn't name b, and system.yaml of the version "+v1)
	b.runs("tank=" + v1)
}

// A new one is named at the version that declares it, while this box stays on the one that doesn't.
func TestABoxThatComesWithAChange(t *testing.T) {
	t.Parallel()
	b, v1 := three(t)
	f := b.start()
	v2 := b.version(map[string]string{"system.yaml": strings.Replace(sysThree, "{name: c}", "{name: c}, {name: d}", 1)})
	b.signAt(map[string]string{"a": v2, "b": v1, "c": v1, "d": v2})
	b.turn(f)
	b.runs("tank=" + v1)
	if n := f.News(); n.Refused != "" {
		t.Errorf("news: %+v", n)
	}
	b.signAt(map[string]string{"a": v2, "b": v2, "c": v2, "d": v2})
	b.turn(f)
	b.runs("tank=" + v2)
}
