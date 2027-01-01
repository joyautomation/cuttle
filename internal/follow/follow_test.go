package follow

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/system"
)

func TestItRunsWhatIsSignedForIt(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c1 := b.main
	f := b.start()
	b.runs("tank=" + c1)
	if n := f.News(); n.Number != 1 || n.Commit != c1 || n.Builder != "a" || n.HeardAt == nil || n.WithoutServer || n.Refused+n.Trouble+n.Waiting != "" {
		t.Errorf("news: %+v", n)
	}
	b.turn(f)
	if len(b.plant.reqs) != 1 {
		t.Errorf("the same go-ahead was applied %d times", len(b.plant.reqs))
	}
	c2 := b.version(map[string]string{"units/tank/x.st": "new"})
	was := b.last.Instances[0]
	b.sign(func(r *goahead.Record) { r.Instances[0] = was }) // the instance a stays on the version before
	b.turn(f)
	b.runs("tank=" + c2)
	if s := b.saved(); s.Seen.Number != 2 || s.Units["tank"].Good != c2 || len(s.Files) != 2 {
		t.Errorf("saved: %+v", s)
	}
	// Two commits stay needed: the one obeyed, and what a unit ran well before.
	b.version(map[string]string{"units/tank/x.st": "newer"})
	b.sign(nil)
	b.turn(f)
	if s := b.saved(); len(s.Files) != 2 {
		t.Errorf("hashes kept: %v", s.Files)
	}
	for _, e := range []string{trialPrefix, ".tmp"} {
		if m, _ := filepath.Glob(filepath.Join(b.state, "follow", "*"+e+"*")); len(m) > 0 {
			t.Errorf("left behind: %v", m)
		}
	}
}

// Each of these is on the server after a good first version. None may change a unit.
func TestWhatItRefuses(t *testing.T) {
	t.Parallel()
	signed := func(change func(b *box, r *goahead.Record)) func(b *box) {
		return func(b *box) { b.sign(func(r *goahead.Record) { change(b, r) }) }
	}
	for name, c := range map[string]struct {
		files map[string]string // the second version
		put   func(b *box)
		why   string
	}{
		"signed by a key that nobody carried": {nil, func(b *box) {
			r := b.record()
			r.Key = b.other.ID()
			rec, sig, err := b.other.Sign(r)
			if err != nil {
				b.t.Fatal(err)
			}
			b.put(rec, sig)
		}, "no key held here signed it"},
		"changed after it was signed": {nil, func(b *box) {
			rec, sig, _ := b.key.Sign(b.record())
			b.put(bytes.Replace(rec, []byte(`"number":2`), []byte(`"number":3`), 1), sig)
		}, "no key held here signed it"},
		"no go-ahead at all": {nil, func(b *box) { b.put([]byte("x"), []byte("y")) }, "signature can't be read"},
		"for another version's files": {nil, signed(func(b *box, r *goahead.Record) {
			for i := range r.Instances {
				r.Instances[i].Files = strings.Repeat("0", 64)
			}
		}), "aren't the ones that were signed"},
		"a version that didn't come": {nil, signed(func(b *box, r *goahead.Record) {
			for i := range r.Instances {
				r.Instances[i].Commit = strings.Repeat("1", 40)
			}
		}), "didn't come with it"},
		"it doesn't follow the one before": {nil, signed(func(b *box, r *goahead.Record) { r.Prev = strings.Repeat("2", 64) }), "doesn't follow"},
		"a gap that leads elsewhere":       {nil, signed(func(b *box, r *goahead.Record) { r.Number, r.Prev = 9, strings.Repeat("2", 64) }), "lead elsewhere"},
		"a gap with no way back":           {nil, signed(func(b *box, r *goahead.Record) { r.Number, r.Prev = 9, "" }), ""},
		"a unit from another instance": {map[string]string{
			"system.yaml": strings.Replace(sysV1, "[{unit: tank, on: b}]", "[{unit: tank, on: b}, {unit: pump, on: b}]", 1)}, signed(func(b *box, r *goahead.Record) {}), "moves the unit pump here"},
		"it isn't named, and the version has it": {nil, signed(func(b *box, r *goahead.Record) { r.Instances = r.Instances[:1] }), "doesn't name b, and system.yaml"},
		"it is named, and the version hasn't it": {map[string]string{
			"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: []\nroles: [{role: builder, on: a}]\n"}, signed(func(b *box, r *goahead.Record) {
			r.Instances = append(r.Instances, goahead.Instance{Name: "b", Commit: b.main, Files: r.Instances[0].Files})
		}), "names b, and system.yaml"},
		"a version that reef check refuses": {map[string]string{
			"units/tank/nautilus.yaml": "name: tank\nsparkplug:\n  password-file: /etc/shadow\n"}, signed(func(b *box, r *goahead.Record) {}), "reef check refuses"},
		"a system.yaml that can't be read": {map[string]string{"system.yaml": "version: 99\ninstances: [{name: a}, {name: b}]\n"}, func(b *box) {
			sum, err := b.repo.FilesSum(ctx, b.main)
			if err != nil {
				b.t.Fatal(err)
			}
			r := goahead.Record{V: 1, System: b.key.System, Term: 1, Number: 2, Builder: "a", Key: b.key.ID(), Prev: b.prev, At: b.last.At, Complete: true,
				Moves: []goahead.Move{}, Instances: []goahead.Instance{{Name: "a", Commit: b.main, Files: sum}, {Name: "b", Commit: b.main, Files: sum}}}
			rec, sig, err := b.key.Sign(r)
			if err != nil {
				b.t.Fatal(err)
			}
			b.put(rec, sig)
		}, "can't be used here"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBox(t)
			if strings.Contains(name, "from another instance") {
				// pump was on a from the first version on.
				b.version(map[string]string{"system.yaml": strings.Replace(sysV1, "on: b}]", "on: b}, {unit: pump, on: a}]", 1), "units/pump/nautilus.yaml": "name: pump\n"})
				b.sign(nil)
				b.fresh()
			}
			good := b.main
			f := b.start()
			b.runs("tank=" + good)
			was := b.saved()
			b.version(map[string]string{"units/tank/x.st": "new"})
			b.version(c.files)
			c.put(b)
			b.turn(f)
			b.refused(f, c.why)
			b.runs("tank=" + good)
			if s := b.saved(); s.Seen.Hash != was.Seen.Hash {
				t.Errorf("it was saved as obeyed: %+v", s.Seen)
			}
			if len(b.plant.reqs) != 1 {
				t.Errorf("a unit was touched")
			}
			// A start with it there runs the saved version, and says why it runs no newer one.
			b.plant.runs = map[string]string{}
			f = b.start()
			b.runs("tank=" + good)
			b.refused(f, c.why)
		})
	}
}

// Who signs builds, and not who has the role in the file: an old builder that follows the new one is still named there.
func TestTheRoleInTheFileStopsNoFollower(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	b.version(map[string]string{"system.yaml": strings.Replace(sysV1, "on: a}]\n", "on: b}]\n", 1)})
	b.sign(nil)
	b.turn(f)
	b.runs("tank=" + b.main)
	if n := f.News(); n.Refused != "" || n.Builder != "a" {
		t.Errorf("%+v", n)
	}
}

// What the builder let through with a warning isn't refused here.
func TestAVersionThatKeepsNothingIsObeyed(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c := b.version(map[string]string{"units/tank/nautilus.yaml": "name: tank\ntags: [{ name: Mode, role: state, init: 1, retain: true }]\n"})
	b.sign(nil)
	b.start()
	b.runs("tank=" + c)
}

// A blank or ill-drawn screen is for the builder to stop. It keeps no unit from running.
func TestAVersionWithADrawingFaultIsObeyed(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c := b.version(map[string]string{
		"units/tank/Meter.component.json": `{"ports":[{"name":"right","x":80,"y":24}]}`,
		"units/tank/a.mimic.json":         `{"equipment":[{"id":"FT","component":"Meter","width":80,"height":48}],"pipes":[{"from":{"equip":"FT","port":"right"}}]}`,
	})
	dir := t.TempDir()
	if err := b.repo.Export(ctx, c, dir); err != nil {
		t.Fatal(err)
	}
	found, err := system.Check(dir)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, x := range found {
		if !x.Warning {
			ids[x.ID] = true
		}
	}
	if len(ids) != 2 || !ids[system.IDScreenCanvas] || !ids[system.IDScreenPort] {
		t.Fatalf("not the two faults: %v", found)
	}
	b.sign(nil)
	b.start()
	b.runs("tank=" + c)
}

// A link that a revert broke is one that a person accepted at the builder.
func TestAVersionWithABrokenLinkIsObeyed(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c := b.version(map[string]string{"units/tank/links.yaml": "reads:\n  - from: gone\n    prefix: G\n    tags: [{ tag: Level, type: LREAL }]\n"})
	dir := t.TempDir()
	if err := b.repo.Export(ctx, c, dir); err != nil {
		t.Fatal(err)
	}
	if found, err := system.Check(dir); err != nil || system.Errors(found) == 0 {
		t.Fatalf("no fault: %v, %v", found, err)
	}
	b.sign(nil)
	b.start()
	b.runs("tank=" + c)
}

func TestAnOlderGoAheadIsNotObeyed(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	first := b.lastC
	c2 := b.version(map[string]string{"units/tank/x.st": "new"})
	b.sign(nil)
	f := b.start()
	b.runs("tank=" + c2)
	b.serve(first)
	b.turn(f)
	b.refused(f, "older than 2")
	b.runs("tank=" + c2)
	b.plant.runs = map[string]string{}
	f = b.start()
	b.refused(f, "older than 2")
	b.runs("tank=" + c2)
	// And one that was made before the join file isn't by a box that never ran.
	b.fresh()
	f = b.start()
	b.refused(f, "older than 2")
	b.runs()
}

func TestItCatchesUpOverAGap(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	b.down = true
	b.turn(f)
	for i := range 4 {
		b.version(map[string]string{"units/tank/x.st": fmt.Sprint(i)})
		b.sign(func(r *goahead.Record) {
			if i == 2 {
				r.Number++ // the builder gave one up
			}
		})
	}
	b.turn(f)
	if n := f.News(); n.Trouble == "" || n.Refused != "" {
		t.Errorf("news without a server: %+v", n)
	}
	b.down = false
	b.turn(f)
	b.runs("tank=" + b.main)
	if n := f.News(); n.Number != 6 || n.Trouble != "" {
		t.Errorf("news: %+v", n)
	}
}

// A box that was off holds each go-ahead that it missed to what one that saw it come would have: a term
// belongs to the key that had it first. Else nothing of them is taken.
func TestATermHasOneKeyOverAGap(t *testing.T) {
	t.Parallel()
	type by struct {
		key    string
		term   uint64
		giveUp bool // the number before it was given up
	}
	for name, c := range map[string]struct {
		seen, missed []by // before the box is off, and while it is; the last one is what it finds
		why          string
	}{
		"the first has an obeyed term":       {nil, []by{{"c", 1, false}, {"a", 1, false}, {"a", 1, false}}, "number 2, which came before it, doesn't hold: term 1 belongs to another"},
		"the last has an obeyed term":        {nil, []by{{"a", 1, false}, {"c", 1, false}, {"a", 1, false}}, "number 3, which came before it, doesn't hold: term 1 belongs to another"},
		"the last has the term of the first": {nil, []by{{"a", 2, false}, {"c", 2, false}, {"a", 3, false}}, "number 3, which came before it, doesn't hold: term 2 belongs to another"},
		"after a number that was given up":   {nil, []by{{"a", 1, false}, {"c", 1, true}, {"a", 1, false}}, "number 4, which came before it, doesn't hold: term 1 belongs to another"},
		"the newest has a term of the gap":   {nil, []by{{"a", 2, false}, {"c", 2, false}}, "is refused: term 2 belongs to another"},
		"a term that was over":               {[]by{{"c", 2, false}}, []by{{"a", 1, false}, {"c", 2, false}}, "number 3, which came before it, doesn't hold: its term 1 is over"},
		"a term that goes down in the gap":   {nil, []by{{"a", 2, false}, {"c", 3, false}, {"a", 2, false}, {"c", 3, false}}, "number 4, which came before it, doesn't hold: its term 2 is over, the newest one is 3"},
		"the newest has a term that is over": {nil, []by{{"a", 2, false}, {"c", 3, false}, {"a", 2, false}}, "is refused: its term 2 is over, the newest one is 3"},
		"over by the one just before it":     {nil, []by{{"a", 3, false}, {"c", 2, false}}, "is refused: its term 2 is over, the newest one is 3"},
		"new keys with new terms":            {nil, []by{{"a", 1, false}, {"c", 2, false}, {"c", 2, true}, {"a", 3, false}}, ""},
		"a new key at the end":               {nil, []by{{"a", 1, true}, {"c", 2, false}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBox(t)
			a := b.key
			other, err := goahead.NewKey("c", a.System)
			if err != nil {
				t.Fatal(err)
			}
			b.also = []goahead.PublicKey{other.Public()}
			b.fresh()
			terms := map[uint64]string{1: a.ID()}
			sign := func(all []by) {
				for _, x := range all {
					b.version(map[string]string{"units/tank/x.st": fmt.Sprint(b.last.Number)})
					if b.key = a; x.key == "c" {
						b.key = other
					}
					b.sign(func(r *goahead.Record) {
						if r.Builder, r.Term = x.key, x.term; x.giveUp {
							r.Number++
						}
					})
					terms[x.term] = b.key.ID()
				}
				b.key = a
			}
			sign(c.seen)
			f := b.start()
			was, before := b.main, b.saved().Seen
			b.runs("tank=" + was)
			sign(c.missed)
			b.turn(f)
			if c.why == "" {
				b.runs("tank=" + b.main)
				if got := b.saved().Seen; got.Number != b.last.Number || !maps.Equal(got.Terms, terms) {
					t.Errorf("saved %+v, the terms are %v", got, terms)
				}
				return
			}
			b.refused(f, c.why)
			b.runs("tank=" + was)
			if got := b.saved().Seen; got.Hash != before.Hash || !maps.Equal(got.Terms, before.Terms) {
				t.Errorf("saved %+v, before %+v", got, before)
			}
		})
	}
}

// Only the two files are signed, and not which commits lie below them. Here a go-ahead that
// names one before it which nobody has is put on top of a good one that follows ours.
func TestTheWayBackGoesByTheHashes(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c1 := b.main
	f := b.start()
	b.down = true
	b.version(map[string]string{"units/tank/x.st": "2"})
	b.sign(nil)
	b.version(map[string]string{"units/tank/x.st": "3"})
	b.sign(func(r *goahead.Record) { r.Number, r.Prev = 4, strings.Repeat("2", 64) })
	b.down = false
	b.turn(f)
	b.refused(f, "lead elsewhere")
	b.runs("tank=" + c1)
}

// A go-ahead has a parent for the one before it and one for each version that it names. A server can give it any
// number: no more of them are looked at.
func TestNoMoreParentsAreLookedAtThanItHas(t *testing.T) {
	t.Parallel()
	for _, before := range []int{2, 3} { // it names a version for each of two instances
		b := newBox(t)
		c1 := b.main
		f := b.start()
		b.down = true
		b.version(map[string]string{"units/tank/x.st": "2"})
		b.sign(nil)
		c3 := b.version(map[string]string{"units/tank/x.st": "3"})
		rec, sig, err := b.key.Sign(b.record())
		if err != nil {
			t.Fatal(err)
		}
		var parents []string
		for range before {
			parents = append(parents, b.junk())
		}
		b.put(rec, sig, append(parents, b.lastC, b.main)...)
		b.down = false
		b.turn(f)
		if before == 2 {
			b.runs("tank=" + c3)
		} else {
			b.refused(f, "lead elsewhere")
			b.runs("tank=" + c1)
		}
	}
}

// A git that can't be run on the way back says nothing of the go-aheads there: that is trouble here, and no refusal.
func TestAGitThatDoesNotRunRefusesNothing(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c1 := b.main
	f := b.start()
	b.down = true
	b.version(map[string]string{"units/tank/x.st": "2"})
	b.sign(nil)
	c3 := b.version(map[string]string{"units/tank/x.st": "3"})
	b.sign(nil)
	b.down, b.noGit = false, 2 // the first is the newest one
	b.turn(f)
	b.runs("tank=" + c1)
	if n := f.News(); n.Trouble == "" || strings.Contains(n.Trouble+strings.Join(b.log, " "), "lead elsewhere") || b.noGit != 0 {
		t.Errorf("news: %+v, %q", n, b.log)
	}
	b.turn(f)
	b.runs("tank=" + c3)
}

// A fetch that breaks off is tried again by itself, at the same go-ahead, and not at once.
func TestAFetchThatBreaksOffIsTriedAgain(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c1 := b.main
	f := b.start()
	c2 := b.version(map[string]string{"units/tank/x.st": "2"})
	b.sign(nil)
	b.cut, f.Poll = 1, time.Hour
	f.turn(ctx)
	if n := f.News(); n.Trouble == "" {
		t.Errorf("news: %+v", n)
	}
	f.turn(ctx)
	b.runs("tank=" + c1)
	b.cut, f.Poll, f.due = 2, 20*time.Millisecond, time.Time{}
	for end := time.Now().Add(20 * time.Second); f.News().Commit != c2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never tried again: %+v", f.News())
		}
		f.turn(ctx)
	}
	b.runs("tank=" + c2)
	if n := f.News(); n.Trouble != "" {
		t.Errorf("news: %+v", n)
	}
}

// A server can name a new go-ahead and give the old one for a while, as a copy of it that is
// behind does. The new one is asked for until it comes, ever more seldom, and the page says so.
func TestAServerThatIsBehindIsAskedAgain(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c1 := b.main
	f := b.start()
	b.behind = &given{commit: b.lastC, rec: f.st.Record, sig: f.st.Signature}
	c2 := b.version(map[string]string{"units/tank/x.st": "2"})
	b.sign(nil)
	f.Poll, b.looks = 10*time.Second, 0
	var gaps []time.Duration
	for i := range 9 {
		f.due = time.Time{}
		at := time.Now()
		f.turn(ctx)
		gaps = append(gaps, f.due.Sub(at).Round(10*time.Second))
		f.turn(ctx) // it isn't due yet
		if b.looks != i+1 {
			t.Fatalf("asked %d times after %d tries", b.looks, i+1)
		}
		if n := f.News(); !strings.Contains(n.Trouble, "names one go-ahead and gives another") || n.Refused != "" || n.Number != 1 {
			t.Fatalf("the page: %+v", n)
		}
	}
	s := time.Second
	if want := []time.Duration{10 * s, 20 * s, 40 * s, 80 * s, 160 * s, longest, longest, longest, longest}; !slices.Equal(gaps, want) {
		t.Errorf("the waits are %v, want %v", gaps, want)
	}
	b.runs("tank=" + c1)

	b.behind = nil // it has caught up, and names what it named before
	b.turn(f)
	b.runs("tank=" + c2)
	if n := f.News(); n.Trouble != "" || n.Number != 2 {
		t.Errorf("the page: %+v", n)
	}
}

// The same for the fetch of the whole version, which can come from another copy than the look.
func TestAFetchThatIsBehindIsNotObeyed(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	c2 := b.version(map[string]string{"units/tank/x.st": "2"})
	b.sign(nil)
	tip := b.lastC
	// The same two signed files in another commit: only the commit tells them apart.
	rec, sig, err := b.repo.ReadGoAhead(ctx, tip)
	if err != nil {
		t.Fatal(err)
	}
	b.behind = &given{commit: tip, rec: rec, sig: sig}
	b.named = tip
	if b.put(rec, sig, b.main) == tip {
		t.Fatal("it is the same commit: this isn't the case that it is for")
	}
	b.turn(f)
	if n := f.News(); !strings.Contains(n.Trouble, "gives another") || n.Number != 1 {
		t.Fatalf("the page: %+v", n)
	}
	b.behind, b.named = nil, ""
	b.serve(tip)
	b.turn(f)
	b.runs("tank=" + c2)
}

// What the builder signed runs, wherever the server's main is: the signature is the approval,
// and a server can refuse main and take the go-ahead.
func TestItObeysTheSignatureAndNotMain(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c1 := b.main
	b.git(b.server, "fetch", "-q", b.src, c1+":refs/heads/main")
	f := b.start()
	c2 := b.version(map[string]string{"units/tank/x.st": "2"})
	b.sign(nil)
	b.turn(f)
	b.runs("tank=" + c2)
	// And a main that nobody signed changes nothing.
	c3 := b.version(map[string]string{"units/tank/x.st": "3"})
	b.git(b.server, "fetch", "-q", b.src, c3+":refs/heads/main")
	b.turn(f)
	b.runs("tank=" + c2)
}

func TestStartWithoutTheServer(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.down = true
	f := b.start()
	b.runs() // it never had a version
	if n := f.News(); n.Trouble == "" {
		t.Errorf("news: %+v", n)
	}
	b.down = false
	b.turn(f)
	b.runs("tank=" + b.main)
	b.down, b.plant.runs = true, map[string]string{}
	f = b.start()
	b.runs("tank=" + b.main)
	// The start's own fetch broke off: it is tried again at once, and the page names no time.
	b.version(map[string]string{"units/tank/x.st": "2"})
	b.sign(nil)
	c1 := f.News().Commit
	b.down, b.cut, b.plant.runs = false, 1, map[string]string{}
	f = b.start()
	b.runs("tank=" + c1)
	if n := f.news; !n.WithoutServer || n.NextTry != nil || !f.due.IsZero() { // News leaves out a time that is over
		t.Errorf("after a fetch that broke off at the start: %+v, due %v", n, f.due)
	}
	b.down, b.plant.runs = true, map[string]string{}
	f = b.start()
	if n := f.News(); !n.WithoutServer {
		t.Errorf("news: %+v", n)
	}
	b.down = false
	b.turn(f)
	if n := f.News(); n.WithoutServer || n.Trouble != "" {
		t.Errorf("news: %+v", n)
	}
}

func TestStartWaitsForTheServerIfThatIsTheRule(t *testing.T) {
	defer func(was func() bool) { startsWithoutServer = was }(startsWithoutServer)
	startsWithoutServer = func() bool { return false }
	b := newBox(t)
	b.start()
	b.down, b.plant.runs = true, map[string]string{}
	f := b.start()
	b.runs()
	b.turn(f)
	b.runs()
	if n := f.News(); !strings.Contains(n.Waiting, "reef instance confirm") {
		t.Errorf("news: %+v", n)
	}
	if err := OpenDir(b.state).Confirm(); err != nil {
		t.Fatal(err)
	}
	b.turn(f)
	b.runs("tank=" + b.main)
	b.plant.runs = map[string]string{}
	f = b.start()
	b.runs()
	b.down = false
	b.turn(f)
	b.runs("tank=" + b.main)
	if n := f.News(); n.Waiting != "" {
		t.Errorf("news: %+v", n)
	}
}

// A unit that the version before had here is fine; one that any other instance ever had
// isn't; and an instance that was taken out and comes back gets its units again.
func TestUnitsThatComeAndGo(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	out := "version: 1\ninstances: [{name: a}]\nassign: []\nroles: [{role: builder, on: a}]\n"
	c := b.version(map[string]string{"system.yaml": out})
	b.sign(nil)
	b.turn(f)
	b.runs()
	if n := f.News(); !n.NotNamed || n.Commit != c || n.Refused != "" {
		t.Errorf("news: %+v", n)
	}
	b.plant.runs = map[string]string{}
	f = b.start()
	b.runs()
	// A new unit, and the old one.
	c = b.version(map[string]string{"units/pump/nautilus.yaml": "name: pump\n",
		"system.yaml": strings.Replace(sysV1, "on: b}]", "on: b}, {unit: pump, on: b}]", 1)})
	b.sign(nil)
	b.turn(f)
	b.runs("tank="+c, "pump="+c)
	// Away and back, while this box hears nothing: the unit was elsewhere in between.
	b.version(map[string]string{"system.yaml": strings.Replace(sysV1, "on: b}]", "on: b}, {unit: pump, on: a}]", 1)})
	b.sign(nil)
	b.version(map[string]string{"units/x": "1", "system.yaml": strings.Replace(sysV1, "on: b}]", "on: b}, {unit: pump, on: b}]", 1)})
	b.sign(nil)
	b.turn(f)
	b.refused(f, "moves the unit pump here, which was on a")
	b.runs("tank="+c, "pump="+c)
}

func TestAUnitThatDoesNotTakeAVersion(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c1 := b.main
	if s, r := b.open().Obeys(); s.Number != 0 || s.Hash != "" || len(r) != 0 {
		t.Errorf("before the first go-ahead it obeys %+v, refused %v", s, r)
	}
	f := b.start()
	c2 := b.version(map[string]string{"units/tank/x.st": "bad"})
	b.plant.bad[c2] = true
	b.sign(nil)
	b.turn(f)
	b.runs("tank=" + c1)
	if u := b.saved().Units["tank"]; u != (unit{Good: c1, Refused: c2}) {
		t.Errorf("saved: %+v", u)
	}
	if s, r := f.Obeys(); s.Number != 2 || s.Hash != b.saved().Seen.Hash || s.Hash == "" || len(r) != 1 || r["tank"] != c2 {
		t.Errorf("obeys %+v, refused %v", s, r)
	}
	// The next start doesn't try it again.
	b.plant.runs = map[string]string{}
	f = b.start()
	b.runs("tank=" + c1)
	if r := b.plant.reqs[len(b.plant.reqs)-1]; r.Stay["tank"] != c1 || len(r.Back) != 0 {
		t.Errorf("asked for %+v", r)
	}
	// Nor does a newer go-ahead for the same version, and a start after it. Another version is tried.
	b.plant.bad = map[string]bool{}
	b.sign(nil)
	asked := len(b.plant.reqs)
	b.turn(f)
	b.runs("tank=" + c1)
	if s, r := f.Obeys(); len(b.plant.reqs) != asked || s.Number != 3 || r["tank"] != c2 {
		t.Errorf("%d applies more; obeys %+v, refused %v", len(b.plant.reqs)-asked, s, r)
	}
	b.plant.runs = map[string]string{}
	f = b.start()
	b.runs("tank=" + c1)
	c3 := b.version(nil)
	b.sign(nil)
	b.kill = "applying"
	if !b.turn(f) {
		t.Fatal("it applied nothing")
	}
	// From the save on nothing says that the unit refused, also before it has the version.
	if u := b.saved().Units["tank"]; u != (unit{Good: c1}) {
		t.Errorf("saved: %+v", u)
	}
	b.kill = ""
	f = b.start()
	b.runs("tank=" + c3)
	if _, r := f.Obeys(); len(r) != 0 {
		t.Errorf("refused %v", r)
	}
}

// The process dies at every step of taking a new version. The next one, with the server or
// without, runs one of the two, whole; from the save on it is the new one; and it never
// takes its own state for a copy.
func TestItDiesAtEachStep(t *testing.T) {
	t.Parallel()
	before := []string{"asked", "looked", "fetched", "checked", "kept", "save: marker written", "save: marker synced", "save: follow.json written"}
	after := []string{"save: follow.json renamed", "save: state synced", "save: old marker removed", "applying", "applied one"}
	for i, at := range append(before, after...) {
		for _, down := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, server down %v", at, down), func(t *testing.T) {
				t.Parallel()
				b := newBox(t)
				c1 := b.main
				f := b.start()
				c2 := b.version(map[string]string{"units/tank/x.st": "new"})
				b.sign(nil)
				b.kill = at
				if !b.turn(f) {
					t.Fatal("that step didn't come")
				}
				b.down = down
				f = b.start()
				if f.hold != free {
					t.Fatalf("a false alarm: %s", f.News().Waiting)
				}
				want := c2
				if down && i < len(before) {
					want = c1
				}
				b.runs("tank=" + want)
				if r := b.plant.reqs[len(b.plant.reqs)-1]; want == c2 && r.Back["tank"] != c1 {
					t.Errorf("no way back was kept: %+v", r)
				}
				if m, _ := filepath.Glob(filepath.Join(b.state, "follow", markerPrefix+"*")); len(m) != 1 {
					t.Errorf("markers: %v", m)
				}
				b.down = false
				b.turn(f)
				b.runs("tank=" + c2)
			})
		}
	}
}

// Files that are put back as other ones than were signed never reach a unit.
func TestExportComparesEachTime(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	f.st.Files[b.main] = strings.Repeat("0", 64)
	if err := f.Export(ctx, b.main, t.TempDir()); err == nil {
		t.Error("other files than the signed ones were exported")
	}
	if err := f.Export(ctx, strings.Repeat("3", 40), t.TempDir()); err == nil {
		t.Error("a version that no go-ahead has was exported")
	}
}

// When the saved version is gone from the disk, what an earlier serve left running goes on.
func TestLeftoversLiveUntilTheVersionReads(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start()
	b.down, b.plant.ended, b.plant.runs = true, 0, map[string]string{}
	m, _ := filepath.Glob(filepath.Join(b.state, "follow", "system.git", "objects", "*"))
	for _, p := range m {
		os.RemoveAll(p)
	}
	f := b.start()
	b.runs()
	if b.plant.ended != 0 || f.News().Trouble == "" {
		t.Errorf("ended %d times; news %+v", b.plant.ended, f.News())
	}
}
