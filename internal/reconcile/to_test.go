package reconcile

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/system"
)

// toHost is a linkHost whose units read others at each commit.
type toHost struct {
	*linkHost
	at      map[string]cutsBy // what is read, by commit
	dropsAt map[string]cutsBy
}

type cutsBy = map[string][]string

func (h *toHost) Reads(_ context.Context, commit string) (reads, drops map[string][]string, err error) {
	return h.at[commit], h.dropsAt[commit], nil
}

// Nothing here may ask what system.yaml says: a hold stands also when that can't be read.
func (h *toHost) System(string) (*system.System, error) {
	return nil, errors.New("system.yaml was read")
}

// An apply with To: each unit in it gets its own version, and no other is touched or named.
func TestJustTheUnitsInTo(t *testing.T) {
	type to = map[string]string
	now := to{"a": "v3", "b": "v3", "c": "v3"}
	sick := func(bad ...string) func(string, string) error {
		return func(u, c string) error {
			if slices.Contains(bad, u+" "+c) {
				return errors.New("sick")
			}
			return nil
		}
	}
	for name, c := range map[string]struct {
		run     to
		to      to
		back    to
		file    string   // the one that differs between any two versions, nautilus.yaml for ""
		same    []string // units that have no other files
		healthy func(string, string) error
		at      map[string]cutsBy
		dropsAt map[string]cutsBy
		linked  cutsBy
		cuts    map[string]cutsBy // by "from to"
		moved   map[string]int
		want    string
		bad     string
		runs    to // what is changed in run after it
	}{
		"none":                         {to: to{}},
		"one of three":                 {to: to{"a": "v1"}, want: "stop a, start a v1", runs: to{"a": "v1"}},
		"each its own":                 {to: to{"a": "v1", "b": "v2"}, want: "stop a, start a v1, stop b, start b v2", runs: to{"a": "v1", "b": "v2"}},
		"it is there":                  {to: to{"a": "v3"}},
		"just a program":               {to: to{"a": "v1"}, file: "x.st", want: "activate a v1", runs: to{"a": "v1"}},
		"the same files":               {to: to{"a": "v1"}, same: []string{"a"}, runs: to{"a": "v1"}},
		"it is sick there":             {to: to{"a": "v1"}, healthy: sick("a v1"), want: "stop a, start a v1, stop a, start a v3", bad: "a"},
		"it is sick now":               {to: to{"a": "v1"}, same: []string{"a"}, healthy: sick("a v3"), want: "stop a, start a v1", runs: to{"a": "v1"}},
		"none runs yet":                {run: to{}, to: to{"b": "v1", "a": "v2"}, want: "start a v2, start b v1", runs: to{"a": "v2", "b": "v1"}},
		"a start that goes back":       {run: to{}, to: to{"a": "v1"}, back: to{"a": "v2"}, healthy: sick("a v1"), want: "start a v1, stop a, start a v2", bad: "a", runs: to{"a": "v2"}},
		"a start of one that is alone": {run: to{"b": "v3"}, to: to{"a": "v1"}, want: "start a v1", runs: to{"a": "v1"}},

		"its owner isn't in it": {to: to{"b": "v1"}, at: map[string]cutsBy{"v1": {"b": {"a"}}}, want: "stop b, start b v1", runs: to{"b": "v1"}},
		"its reader isn't in it": {to: to{"a": "v1"}, at: map[string]cutsBy{"v1": {"b": {"a"}}}, dropsAt: map[string]cutsBy{"v1": {"b": {"a"}}}, linked: cutsBy{"b": {"a"}},
			cuts: map[string]cutsBy{"v3 v1": {"b": {"a"}}}, moved: map[string]int{"b": 1}, want: "stop a, start a v1", runs: to{"a": "v1"}},
		"a reader of what stays": {to: to{"b": "v1"}, linked: cutsBy{"b": {"a"}}, cuts: map[string]cutsBy{"v3 v1": {"b": {"a"}}, "v3 ": {"b": {"a"}}}, want: "stop b, start b v1", runs: to{"b": "v1"}},
		"both, and the owner first": {to: to{"a": "v1", "b": "v2"}, at: map[string]cutsBy{"v1": {"a": {"b"}}, "v2": {"b": {"c"}}, "v3": {"b": {"a"}}}, want: "stop b, start b v2, stop a, start a v1",
			runs: to{"a": "v1", "b": "v2"}},
		"each by its own version": {to: to{"a": "v1", "b": "v2"}, at: map[string]cutsBy{"v2": {"a": {"b"}}}, want: "stop a, start a v1, stop b, start b v2", runs: to{"a": "v1", "b": "v2"}},
		"both, and the reader stops reading it": {to: to{"a": "v1", "b": "v2"}, dropsAt: map[string]cutsBy{"v2": {"b": {"a"}}}, want: "stop b, start b v2, stop a, start a v1",
			runs: to{"a": "v1", "b": "v2"}},
		"both, and the way breaks the link": {to: to{"a": "v1", "b": "v2"}, linked: cutsBy{"b": {"a"}}, cuts: map[string]cutsBy{"v3 v1": {"b": {"a"}}},
			want: "hold b:[a], stop b, start b v2, stop a, start a v1, hold", runs: to{"a": "v1", "b": "v2"}},
		"but the owner has no other files": {to: to{"a": "v1", "b": "v2"}, same: []string{"a"}, linked: cutsBy{"b": {"a"}}, cuts: map[string]cutsBy{"v3 v1": {"b": {"a"}}},
			want: "stop b, start b v2", runs: to{"a": "v1", "b": "v2"}},
		"two owners, two ways": {to: to{"a": "v1", "b": "v2", "c": "v1"}, linked: cutsBy{"c": {"a", "b"}}, cuts: map[string]cutsBy{"v3 v1": {"c": {"a"}}, "v3 v2": {"c": {"b"}}},
			want: "hold c:[a b], stop c, start c v1, stop a, start a v1, stop b, start b v2, hold", runs: to{"a": "v1", "b": "v2", "c": "v1"}},
		"once more for its links": {to: to{"a": "v1"}, moved: map[string]int{"a": 1, "b": 1}, want: "stop a, start a v1, stop a, start a v1", runs: to{"a": "v1"}},
	} {
		t.Run(name, func(t *testing.T) {
			if c.run == nil {
				c.run = now
			}
			h := &toHost{&linkHost{fakeHost: newHost("a"), linked: c.linked, moved: map[string]int{}}, c.at, c.dropsAt}
			maps.Copy(h.run, c.run)
			maps.Copy(h.moved, c.moved)
			h.healthy = c.healthy
			log.SetOutput(io.Discard)
			defer log.SetOutput(os.Stderr)
			r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond,
				Changes: func(_ context.Context, from, to string) (map[string][]string, error) {
					if from == to || !strings.HasPrefix(from, "v") || !strings.HasPrefix(to, "v") || to == "v9" {
						return nil, fmt.Errorf("asked for %q..%q", from, to)
					}
					out := map[string][]string{}
					for _, u := range []string{"a", "b", "c"} {
						if !slices.Contains(c.same, u) {
							out[u] = []string{"nautilus.yaml"}
							if c.file != "" {
								out[u] = []string{c.file}
							}
						}
					}
					return out, nil
				},
				Cuts: func(_ context.Context, from, to string) (map[string][]string, error) { return c.cuts[from+" "+to], nil }}
			// All but To says something else, and must not count.
			req := contract.ApplyRequest{Commit: "v9", Prev: "v3", Changed: map[string][]string{"b": {"nautilus.yaml"}}, Stay: to{"a": "v3", "b": "v3"}, To: c.to, Back: c.back}
			res, err := r.Apply(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(h.calls, ", "); got != c.want {
				t.Errorf("did  %s\nwant %s", got, c.want)
			}
			want := maps.Clone(c.run)
			maps.Copy(want, c.runs)
			if !maps.Equal(h.run, want) {
				t.Errorf("runs %v, want %v", h.run, want)
			}
			var names, bad []string
			for _, u := range res.Units {
				names = append(names, u.Unit)
				if !u.OK {
					bad = append(bad, u.Unit)
				}
				if u.Commit != want[u.Unit] {
					t.Errorf("it says %+v", u)
				}
			}
			if !slices.Equal(names, slices.Sorted(maps.Keys(c.to))) || !slices.Equal(r.Units(), names) {
				t.Errorf("it names %v and remembers %v", names, r.Units())
			}
			if strings.Join(bad, " ") != c.bad || res.OK != (c.bad == "") || res.Commit != "v9" {
				t.Errorf("not OK: %v, want %q: %+v", bad, c.bad, res)
			}
		})
	}
}
