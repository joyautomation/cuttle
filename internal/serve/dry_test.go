package serve

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

const loadedOK = "sim-only: started from the project's retain.json: 2 tags, 0 instances with retained members, 1 task with retained locals\n"

func dryKinds(a *DryAnswer) map[string]string {
	return kindsOf(&contract.Lost{Lines: a.Lines})
}

func TestDryAfter(t *testing.T) {
	const saved = `{"tags":{"SP":71.5,"Old":8.5},"substitutes":{"entries":[{"id":1,"name":"PT","untilMs":99999999999999}]}}`
	const first = `{"tags":{"SP":86420,"Old":8.5}}`
	for name, c := range map[string]struct {
		first, said, why string
		want             map[string]string
		started          string
	}{
		"fits":                       {first: `{"tags":{"SP":71.5,"Old":8.5}}`, said: loadedOK},
		"retyped":                    {first: first, said: loadedOK + refusedLine(spRefused), want: map[string]string{contract.LostType: "SP"}, started: "86420"},
		"changed since by a program": {first: `{"tags":{"SP":7,"Old":8.5}}`, said: loadedOK + refusedLine(spRefused), want: map[string]string{contract.LostType: "SP"}},
		"removed":                    {first: `{"tags":{"SP":71.5}}`, said: loadedOK, want: map[string]string{contract.LostGone: "Old"}},
		"more than it names": {first: first, said: loadedOK + refusedLine(strings.Replace(spRefused, "refused=1", "refused=2", 1)),
			want: map[string]string{contract.LostType: "SP", contract.LostSome: ""}, started: "86420"},
		"no word of the load":       {first: `{"tags":{"SP":71.5,"Old":8.5}}`, why: contract.SavedNotLoaded},
		"another file":              {first: first, said: strings.Replace(loadedOK, "retain.json", "other.json", 1), why: contract.SavedNotLoaded},
		"a file with a long name":   {first: first, said: strings.Replace(loadedOK, "retain.json", "retain.json: 2 tags", 1), why: contract.SavedNotLoaded},
		"the words inside a line":   {first: first, said: "note: " + loadedOK, why: contract.SavedNotLoaded},
		"the load failed after all": {first: first, said: loadedOK + "2026/12/24 06:08:29 ERROR " + unreadMsg + " store=file error=x\n", why: contract.SavedNotLoaded},
		"a line that goes on":       {first: first, said: strings.TrimSuffix(loadedOK, "\n") + " and more\n", why: contract.SavedNotLoaded},
		"it says that it was cut":   {first: first, said: loadedOK + cutLine + "\n", why: contract.SavedTrouble},
		"no save":                   {said: loadedOK, why: contract.SavedNoSave},
		"half a save":               {first: `{"tags":`, said: loadedOK, why: contract.SavedNoSave},
	} {
		t.Run(name, func(t *testing.T) {
			a := DryAfter([]byte(saved), []byte(c.first), []byte(c.said))
			if c.want == nil {
				c.want = map[string]string{}
			}
			if a.Quiet || a.Why != c.why || !reflect.DeepEqual(dryKinds(a), c.want) {
				t.Fatalf("%+v, want %q %v", a, c.why, c.want)
			}
			if len(a.Values) > 0 && string(a.Values[0].Started) != c.started {
				t.Errorf("started at %s, want %q", a.Values[0].Started, c.started)
			}
		})
	}
}

// An answer is of one run: a unit that was started anew has another one, on the same commit too.
func TestRunOf(t *testing.T) {
	s := newSavedHost(t)
	if run, commit, _ := s.h.RunOf("u"); run != "" || commit != "" {
		t.Fatalf("it doesn't run: %q %q", run, commit)
	}
	s.runsA()
	was, commit, began := s.h.RunOf("u")
	if was == "" || commit != "c1" || time.Since(began) > time.Minute {
		t.Fatalf("%q %q", was, commit)
	}
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if run, _, _ := s.h.RunOf("u"); run != "" {
		t.Fatalf("stopped: %q", run)
	}
	if err := s.h.Start(s.h.Ctx, "u", "c1"); err != nil {
		t.Fatal(err)
	}
	if run, commit, now := s.h.RunOf("u"); run == "" || run == was || commit != "c1" || !now.After(began) {
		t.Fatalf("started anew: %q %q, was %q", run, commit, was)
	}
}

// The values are for who could read the unit's live ones.
func TestShowsValues(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	root, _, _ := s.h.RunOf("u")
	check := func(what, why string) {
		t.Helper()
		if got := s.h.ShowsValues(s.h.Ctx, "u"); got != why {
			t.Errorf("%s: %q, want %q", what, got, why)
		}
	}
	check("open", "")
	for code, why := range map[string]string{"401": LostSignIn, "403": LostSignIn, "500": LostNoWord} {
		os.WriteFile(filepath.Join(root, "answer"), []byte(code), 0o600)
		check(code, why)
	}
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	check("stopped", LostNoWord)
}

func TestDryBefore(t *testing.T) {
	const some = `{"tags":{"SP":71.5},"substitutes":{"entries":[{"id":1,"name":"PT","untilMs":99999999999999}]}}`
	const keeps, bare = "name: u\nretain: {}\n", "name: u\n"
	gone := func(last string) map[string]string { return map[string]string{contract.LostGone: "SP", last: ""} }
	for name, c := range map[string]struct {
		saved, runs, change string // "-": there is none
		load, quiet, fresh  bool
		why                 string
		want                map[string]string
	}{
		"loads":                       {saved: some, runs: keeps, change: keeps, load: true},
		"loads 5 MiB":                 {saved: sized(some, 5<<20), runs: keeps, change: keeps, load: true},
		"names its file as it is":     {saved: some, runs: keeps, change: "name: u\nretain: { file: retain.json }\n", load: true},
		"doesn't run":                 {saved: some, runs: "-", change: keeps, why: contract.SavedDown},
		"never ran":                   {saved: "-", runs: "-", change: keeps, quiet: true},
		"doesn't run, saved nothing":  {saved: `{"tags":{}}`, runs: "-", change: keeps, quiet: true},
		"doesn't run, a broken save":  {saved: `{"tags":`, runs: "-", change: keeps, why: contract.SavedUnread},
		"nothing saved yet":           {saved: "-", runs: keeps, change: keeps, quiet: true},
		"an empty save":               {saved: `{"tags":{}}`, runs: keeps, change: keeps, quiet: true},
		"a broken save":               {saved: `{"tags":`, runs: keeps, change: keeps, why: contract.SavedUnread},
		"another file":                {saved: some, runs: keeps, change: "name: u\nretain: { file: other.json }\n", want: gone(contract.LostNoStore)},
		"another file by a merge key": {saved: some, runs: keeps, change: "x: &x { file: other.json }\nretain: { <<: *x }\n", want: gone(contract.LostNoStore)},
		"its file by another way":     {saved: some, runs: keeps, change: "name: u\nretain: { file: ./retain.json }\n", why: contract.SavedNotLoaded},
		"gets a place":                {saved: "-", runs: bare, change: keeps, fresh: true},
		"gets none":                   {saved: "-", runs: bare, change: bare, quiet: true},
		"gets one, after what?":       {saved: "-", runs: "a: [\n", change: keeps, quiet: true},
		"no manifest":                 {saved: some, runs: keeps, change: "-", why: contract.SavedTrouble},
		"stops saving":                {saved: some, runs: keeps, change: bare, want: gone(contract.LostNoStore)},
		"stops saving, after what?":   {saved: some, runs: "a: [\n", change: bare, want: gone(contract.LostNoStoreUnsure)},
		"saved nothing before either": {saved: some, runs: bare, change: bare, quiet: true},
		"saves again":                 {saved: some, runs: bare, change: keeps, load: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := &NautHost{StateDir: t.TempDir(), roots: map[string]string{}, places: map[string]savesAnswer{}}
			change := t.TempDir()
			if c.runs != "-" {
				h.roots["u"] = t.TempDir()
				os.WriteFile(filepath.Join(h.roots["u"], "nautilus.yaml"), []byte(c.runs), 0o600)
				h.places["u"] = saves(h.roots["u"])
			}
			if c.change != "-" {
				os.WriteFile(filepath.Join(change, "nautilus.yaml"), []byte(c.change), 0o600)
			}
			if c.saved != "-" {
				os.MkdirAll(filepath.Dir(h.retainPath("u")), 0o700)
				os.WriteFile(h.retainPath("u"), []byte(c.saved), 0o600)
			}
			b, a := h.DryBefore("u", change)
			// Without a change in hand: the same word on what holds for every change.
			why, has := h.HasSaved("u")
			wantHas, wantWhy := c.saved != "-" && c.saved != `{"tags":{}}`, ""
			if wantHas && strings.HasSuffix(c.saved, ":") {
				wantWhy = contract.SavedUnread
			} else if wantHas && c.runs == "-" {
				wantWhy = contract.SavedDown
			}
			if has != wantHas || why != wantWhy {
				t.Errorf("has something saved: %v %q", has, why)
			}
			if c.load {
				if a != nil || string(b) != c.saved {
					t.Fatalf("%s %+v", b, a)
				}
				return
			}
			if c.want == nil {
				c.want = map[string]string{}
			}
			if a == nil || b != nil || a.Quiet != c.quiet || a.Fresh != c.fresh || a.Why != c.why || !reflect.DeepEqual(dryKinds(a), c.want) {
				t.Fatalf("%s %+v", b, a)
			}
		})
	}
}
