package reconcile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// linkHost is a fakeHost whose units read each other.
type linkHost struct {
	*fakeHost
	reads    map[string][]string
	drops    map[string][]string
	readsErr error
	linked   map[string][]string
	held     map[string][]string
	moved    map[string]int // how many looks say that a unit would be linked otherwise
}

func (l *linkHost) Reads(context.Context, string) (reads, drops map[string][]string, err error) {
	return l.reads, l.drops, l.readsErr
}
func (l *linkHost) Linked(u string) []string { return l.linked[u] }
func (l *linkHost) HoldCut(c map[string][]string) {
	l.held = c
	l.calls = append(l.calls, strings.TrimSpace("hold "+strings.TrimSuffix(strings.TrimPrefix(fmt.Sprint(c), "map["), "]")))
}
func (l *linkHost) LinksMoved(_ context.Context, u string) bool {
	if l.held != nil {
		l.calls = append(l.calls, "looked at while held")
	}
	l.moved[u]--
	return l.moved[u] >= 0
}

// The order of an apply, and what is done to each unit.
func TestTheOrderByLinks(t *testing.T) {
	type cuts = map[string][]string
	all := func(units ...string) map[string][]string {
		out := map[string][]string{}
		for _, u := range units {
			out[u] = []string{"nautilus.yaml"}
		}
		return out
	}
	old := func(units ...string) map[string]string {
		out := map[string]string{}
		for _, u := range units {
			out[u] = "old"
		}
		return out
	}
	sick := func(unit string) func(string, string) error {
		return func(u, c string) error {
			if u == unit && c == "new" {
				return errors.New("sick")
			}
			return nil
		}
	}
	for name, c := range map[string]struct {
		units   string
		run     map[string]string
		reads   cuts
		drops   cuts
		err     error
		linked  cuts
		cuts    cuts
		cutsErr error
		changed cuts
		stay    map[string]string
		moved   map[string]int
		healthy func(string, string) error
		want    string
		bad     string // the units that aren't OK
	}{
		"no links":                     {units: "a b c", want: "start a new, start b new, start c new"},
		"owners first":                 {units: "a b c", reads: cuts{"a": {"c"}, "b": {"a"}}, want: "start c new, start a new, start b new"},
		"two owners by name":           {units: "a b c", reads: cuts{"a": {"c", "b"}}, want: "start b new, start c new, start a new"},
		"a ring by name":               {units: "a b c", reads: cuts{"a": {"b"}, "b": {"a"}, "c": {"a"}}, want: "start b new, start a new, start c new"},
		"an owner that isn't here":     {units: "a b", reads: cuts{"a": {"far"}}, want: "start a new, start b new"},
		"what they read isn't known":   {units: "a b", err: errors.New("x"), want: "start a new, start b new"},
		"the reader first":             {units: "a b", run: old("a", "b"), linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, changed: all("a"), want: "hold b:[a], stop b, start b new, stop a, start a new, hold"},
		"it isn't linked":              {units: "a b", run: old("a", "b"), cuts: cuts{"b": {"a"}}, changed: all("a"), want: "stop a, start a new"},
		"the owner is there":           {units: "a b", run: map[string]string{"a": "new", "b": "old"}, linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, want: ""},
		"the owner stays":              {units: "a b", run: old("a", "b"), linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, changed: all("a"), stay: map[string]string{"a": "old"}, want: "", bad: "a"},
		"the reader stays":             {units: "a b", run: old("a", "b"), linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, changed: all("a"), stay: map[string]string{"b": "old"}, want: "hold b:[a], stop b, start b old, stop a, start a new, hold", bad: "b"},
		"the history isn't here":       {units: "a b", run: old("a", "b"), linked: cuts{"b": {"a"}}, cutsErr: errors.New("x"), changed: all("a"), want: "stop a, start a new"},
		"the reader doesn't take it":   {units: "a b", run: old("a", "b"), linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, changed: all("a"), healthy: sick("b"), want: "hold b:[a], stop b, start b new, stop b, start b old, stop a, start a new, hold", bad: "b"},
		"one that stops reading":       {units: "a b", run: old("a", "b"), drops: cuts{"b": {"a"}}, changed: all("a", "b"), want: "stop b, start b new, stop a, start a new"},
		"it goes on with other tags":   {units: "a b", run: old("a", "b"), reads: cuts{"b": {"a"}}, drops: cuts{"b": {"a"}}, changed: all("a", "b"), want: "stop b, start b new, stop a, start a new"},
		"and its name is before":       {units: "a b", run: old("a", "b"), reads: cuts{"a": {"b"}}, drops: cuts{"a": {"b"}}, changed: all("a", "b"), want: "stop a, start a new, stop b, start b new"},
		"two that stop, by name":       {units: "a b c", run: old("a", "b", "c"), drops: cuts{"c": {"a"}, "b": {"a"}}, changed: all("a", "b", "c"), want: "stop b, start b new, stop c, start c new, stop a, start a new"},
		"a chain that stops":           {units: "a b c", run: old("a", "b", "c"), drops: cuts{"b": {"a"}, "c": {"b"}}, changed: all("a", "b", "c"), want: "stop c, start c new, stop b, start b new, stop a, start a new"},
		"a ring that stops":            {units: "a b", run: old("a", "b"), drops: cuts{"b": {"a"}, "a": {"b"}}, changed: all("a", "b"), want: "stop b, start b new, stop a, start a new"},
		"it stops one, reads another":  {units: "a b c", run: old("a", "b", "c"), reads: cuts{"b": {"c"}}, drops: cuts{"b": {"a"}}, changed: all("a", "b", "c"), want: "stop c, start c new, stop b, start b new, stop a, start a new"},
		"it stops, and only the owner": {units: "a b", run: old("a", "b"), drops: cuts{"b": {"a"}}, changed: all("a"), want: "stop a, start a new"},
		"it stops and goes back":       {units: "a b", run: old("a", "b"), drops: cuts{"b": {"a"}}, changed: all("a", "b"), healthy: sick("b"), moved: map[string]int{"b": 1}, want: "stop b, start b new, stop b, start b old, stop a, start a new, stop b, start b old", bad: "b"},
		"the owner isn't touched":      {units: "a b c", run: old("a", "b", "c"), linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, changed: all("c"), stay: map[string]string{"b": "old"}, want: "stop c, start c new", bad: "b"},
		"a file that all may read":     {units: "a b", run: old("a", "b"), linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, changed: cuts{"": {"shared.yaml"}}, want: "hold b:[a], stop b, start b new, stop a, start a new, hold"},
		"a comment in links.yaml":      {units: "a b", run: old("a", "b"), changed: cuts{"b": {"links.yaml"}}, want: "stop b, start b new"},
		"once more":                    {units: "a b", run: old("a", "b"), linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, changed: all("a"), healthy: sick("a"), moved: map[string]int{"b": 1}, want: "hold b:[a], stop b, start b new, stop a, start a new, stop a, start a old, hold, stop b, start b new", bad: "a"},
		"once, whatever it says":       {units: "a", run: old("a"), changed: all("a"), moved: map[string]int{"a": 5}, want: "stop a, start a new, stop a, start a new"},
		"one that wasn't started":      {units: "a b", run: old("a", "b"), changed: all("a"), moved: map[string]int{"b": 1}, want: "stop a, start a new"},
		"a reader that is taken away":  {units: "a", run: old("a", "b"), linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, changed: all("a"), want: "stop a, start a new, stop b"},
		"an owner that is taken away ": {units: "b", run: old("a", "b"), linked: cuts{"b": {"a"}}, cuts: cuts{"b": {"a"}}, want: "stop a"},
	} {
		t.Run(name, func(t *testing.T) {
			h := &linkHost{fakeHost: newHost(strings.Fields(c.units)...), reads: c.reads, drops: c.drops, readsErr: c.err, linked: c.linked, moved: map[string]int{}}
			for u, v := range c.run {
				h.run[u] = v
			}
			for u, n := range c.moved {
				h.moved[u] = n
			}
			h.healthy = c.healthy
			log.SetOutput(new(bytes.Buffer))
			defer log.SetOutput(os.Stderr)
			r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond,
				Changes: func(context.Context, string, string) (map[string][]string, error) { return c.changed, nil },
				Cuts: func(_ context.Context, from, to string) (map[string][]string, error) {
					if from != "old" || to != "new" {
						t.Errorf("asked for %s..%s", from, to)
					}
					return c.cuts, c.cutsErr
				}}
			res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "new", Prev: "old", Changed: c.changed, Stay: c.stay})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(h.calls, ", "); got != c.want {
				t.Errorf("did  %s\nwant %s", got, c.want)
			}
			var bad, names []string
			for _, u := range res.Units {
				names = append(names, u.Unit)
				if !u.OK {
					bad = append(bad, u.Unit)
				}
			}
			if got := strings.Join(bad, " "); got != c.bad || res.OK != (c.bad == "") {
				t.Errorf("not OK: %q, want %q: %+v", got, c.bad, res)
			}
			if !slices.IsSorted(names) {
				t.Error("not by name:", names)
			}
			for _, u := range res.Units {
				if last, ok := r.LastApply(u.Unit); ok && !reflect.DeepEqual(last, u) {
					t.Errorf("it remembers %+v, and said %+v", last, u)
				}
			}
		})
	}
}

// A second start that goes wrong once, and the unit is well on its version again: nothing of the change failed.
func TestASecondStartThatFailsOnce(t *testing.T) {
	h := &linkHost{fakeHost: newHost("a"), moved: map[string]int{"a": 1}}
	n := 0
	h.startErr = func(string, string) error {
		if n++; n == 2 {
			return errors.New("sick")
		}
		return nil
	}
	h.run["a"] = "old"
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond}
	res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "new", Prev: "old", Changed: map[string][]string{"a": {"nautilus.yaml"}}})
	if err != nil || !res.OK || !res.Units[0].OK || res.Units[0].Commit != "new" || h.run["a"] != "new" || n != 3 {
		t.Errorf("%+v %v, %d starts", res, err, n)
	}
}

// A unit that doesn't come up at the second start: the result says so, and the unit before its first
// failure isn't called well.
func TestASecondStartThatFails(t *testing.T) {
	h := &linkHost{fakeHost: newHost("a"), moved: map[string]int{"a": 1}}
	n := 0
	h.healthy = func(string, string) error {
		if n++; n > 1 {
			return errors.New("sick")
		}
		return nil
	}
	h.run["a"] = "old"
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond}
	res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "new", Prev: "old", Changed: map[string][]string{"a": {"nautilus.yaml"}}})
	if err != nil || res.OK || res.Units[0].OK || !strings.Contains(res.Units[0].Error, "once more for its links") {
		t.Errorf("%+v %v", res, err)
	}
	if last, _ := r.LastApply("a"); last.OK {
		t.Errorf("%+v", last)
	}
}
