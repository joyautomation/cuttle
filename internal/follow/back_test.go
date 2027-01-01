package follow

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/goahead"
)

const tankTwo, tankThree = unitY + "# two\n", unitY + "# three\n"

// changed is a box with pump and tank on v1, and then a version v2 that changes tank alone.
func changed(t *testing.T) (b *box, f *Follower, v1, v2 string) {
	t.Helper()
	b = newBox(t)
	v1 = b.version(map[string]string{"system.yaml": sysPump, "units/pump/nautilus.yaml": "name: pump\n"})
	b.sign(nil)
	b.fresh()
	f = b.start()
	b.runs("pump="+v1, "tank="+v1)
	v2 = b.next(f, map[string]string{"units/tank/nautilus.yaml": tankTwo})
	b.runs("pump="+v2, "tank="+v2)
	return b, f, v1, v2
}

// next brings the box a new version.
func (b *box) next(f *Follower, change map[string]string) string {
	b.t.Helper()
	v := b.version(change)
	b.sign(nil)
	b.turn(f)
	if n := f.News(); n.Commit != v || n.Refused+n.Trouble != "" {
		b.t.Fatalf("after the version %s: %+v", v, n)
	}
	return v
}

// press has the loop take one click. It gives the error that the person sees, and whether the process died.
func (b *box) press(f *Follower, do func(ctx context.Context) error) (err error, died bool) {
	done := make(chan error, 1)
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { done <- do(c) }()
	x := <-f.clicks
	died = b.dies(func() { f.clicked(ctx, x) })
	return <-done, died
}

func (b *box) goBack(f *Follower, leaves string) error {
	b.t.Helper()
	err, _ := b.press(f, func(c context.Context) error { return f.GoBack(c, "ann", leaves) })
	return err
}

func (b *box) letGo(f *Follower, left string) error {
	b.t.Helper()
	err, _ := b.press(f, func(c context.Context) error { return f.LetGo(c, "ben", left) })
	return err
}

func (b *box) must(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) wrong(err error, words string) {
	b.t.Helper()
	var e *api.Error
	if !errors.As(err, &e) || e.Code != api.CodeWrongState || !strings.Contains(e.Message, words) {
		b.t.Fatalf("got %v, want wrong_state with %q", err, words)
	}
}

func TestGoBackMovesJustWhatTheNewestVersionChanged(t *testing.T) {
	t.Parallel()
	b, f, v1, v2 := changed(t)
	o := f.News().GoBack
	if o == nil || o.Leaves != v2 || len(o.Units) != 1 || o.Units[0] != (api.GoBackUnit{Unit: "tank", To: v1}) {
		t.Fatalf("offer: %+v", o)
	}
	if len(o.Changes) != 1 || o.Changes[0] != "v" {
		t.Errorf("changes: %q", o.Changes)
	}
	b.down = true // it needs no git server
	b.must(b.goBack(f, v2))
	b.runs("pump="+v2, "tank="+v1)
	n := f.News()
	if h := n.Held; h == nil || h.By != "ann" || h.Left != v2 || len(h.Units) != 1 || n.GoBack != nil {
		t.Fatalf("held: %+v, offer: %+v", h, n.GoBack)
	}
	if req := b.plant.reqs[len(b.plant.reqs)-1]; len(req.To) != 1 || req.To["tank"] != v1 {
		t.Errorf("asked for %+v", req)
	}
	b.wrong(b.goBack(f, v2), "held already, by ann")
	b.wrong(b.letGo(f, v1), "isn't there any more")
	b.must(b.letGo(f, v2))
	b.runs("pump="+v2, "tank="+v2)
	if n := f.News(); n.Held != nil || n.GoBack == nil {
		t.Errorf("after the letting go: %+v", n)
	}
}

func TestAClickOnWhatThePageShowedBeforeIsRefused(t *testing.T) {
	t.Parallel()
	b, f, _, v2 := changed(t)
	v3 := b.next(f, map[string]string{"units/tank/nautilus.yaml": tankThree})
	b.wrong(b.goBack(f, v2), "another version now")
	b.runs("pump="+v3, "tank="+v3)
	b.must(b.goBack(f, v3))
	b.runs("pump="+v3, "tank="+v2)
}

func TestAUnitThatIsDownOrNewIsntTouched(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	v1 := b.main
	v2 := b.next(f, map[string]string{"system.yaml": sysPump, "units/pump/nautilus.yaml": "name: pump\n", "units/tank/nautilus.yaml": tankTwo})
	if o := f.News().GoBack; o == nil || len(o.Units) != 1 || o.Units[0].Unit != "tank" {
		t.Fatalf("offer: %+v", o)
	}
	delete(b.plant.runs, "tank")
	b.wrong(b.goBack(f, v2), "none of the units")
	b.runs("pump=" + v2)
	b.plant.runs["tank"] = v2
	b.must(b.goBack(f, v2))
	b.runs("pump="+v2, "tank="+v1)
}

func TestADownUnitIsNamedAndTheOthersGoBack(t *testing.T) {
	t.Parallel()
	b, f, _, v2 := changed(t)
	v3 := b.next(f, map[string]string{"units/tank/nautilus.yaml": tankThree, "units/pump/nautilus.yaml": "name: pump\n# two\n"})
	delete(b.plant.runs, "pump")
	b.must(b.goBack(f, v3))
	b.runs("tank=" + v2)
	if h := f.News().Held; h == nil || len(h.Down) != 1 || h.Down[0] != "pump" {
		t.Errorf("held: %+v", h)
	}
}

func TestAHoldOutlivesARestartAndANewGoAhead(t *testing.T) {
	t.Parallel()
	for name, down := range map[string]bool{"with the git server": false, "without it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, f, v1, v2 := changed(t)
			b.must(b.goBack(f, v2))
			b.plant.runs = map[string]string{}
			b.down = down
			f = b.start()
			b.runs("pump="+v2, "tank="+v1)
			b.down = false
			// "Try again" and a change for the other box give this one the same files.
			b.next(f, nil)
			v4 := b.next(f, map[string]string{"units/else/nautilus.yaml": "name: else\n"})
			b.runs("pump="+v2, "tank="+v1)
			if h := f.News().Held; h == nil || h.By != "ann" {
				t.Fatalf("held: %+v", h)
			}
			b.plant.runs = map[string]string{}
			f = b.start()
			b.runs("pump="+v4, "tank="+v1)
			b.must(b.letGo(f, v2))
			b.runs("pump="+v4, "tank="+v4)
		})
	}
}

func TestOtherFilesForThisBoxEndTheHold(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]map[string]string{
		"the unit that is held": {"units/tank/nautilus.yaml": tankThree},
		"another unit":          {"units/pump/nautilus.yaml": "name: pump\n# two\n"},
		"what it ran before":    {"units/tank/nautilus.yaml": unitY},
		"a file of every unit":  {"shared/limits.yaml": "high: 3\n"},
		"a unit less":           {"system.yaml": sysV1, "units/pump/nautilus.yaml": ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, f, _, v2 := changed(t)
			b.must(b.goBack(f, v2))
			v3 := b.next(f, change)
			want := []string{"pump=" + v3, "tank=" + v3}
			if name == "a unit less" {
				want = want[1:]
			}
			b.runs(want...)
			if h := f.News().Held; h != nil {
				t.Errorf("still held: %+v", h)
			}
			if w, err := f.Dir.way(f.id.hash); err != nil || w.Held != nil {
				t.Errorf("saved: %+v, %v", w, err)
			}
		})
	}
}

// A hold that ended doesn't come back when a later version has the files again that the person left.
func TestAHoldThatEndedStaysEnded(t *testing.T) {
	t.Parallel()
	b, f, _, v2 := changed(t)
	b.must(b.goBack(f, v2))
	b.version(map[string]string{"units/tank/nautilus.yaml": tankThree})
	b.sign(nil)
	b.kill = "save: state synced" // the go-ahead is obeyed, and nothing was done for it
	if !b.turn(f) {
		t.Fatal("it lives")
	}
	v4 := b.version(map[string]string{"units/tank/nautilus.yaml": tankTwo})
	b.sign(nil)
	f = b.start()
	b.runs("pump="+v4, "tank="+v4)
	if h := f.News().Held; h != nil {
		t.Errorf("held again: %+v", h)
	}
}

func TestAClickSurvivesAKillAtEachStep(t *testing.T) {
	t.Parallel()
	for step, held := range map[string]bool{
		"save: back.json written": false, "save: back.json renamed": true, "applying": true, "applied one": true,
		"save: marker written": true, "save: follow.json renamed": true, "save: old marker removed": true,
	} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			b, f, v1, v2 := changed(t)
			b.kill = step
			done := make(chan error, 1)
			c, cancel := context.WithCancel(ctx)
			go func() { done <- f.GoBack(c, "ann", v2) }()
			x := <-f.clicks
			if !b.dies(func() { f.clicked(ctx, x) }) {
				t.Fatal("it lives")
			}
			cancel()
			<-done
			f = b.start()
			if held {
				b.runs("pump="+v2, "tank="+v1)
			} else {
				b.runs("pump="+v2, "tank="+v2)
			}
			if got := f.News().Held != nil; got != held {
				t.Errorf("held: %v", got)
			}
		})
	}
}

// The way back from a version is saved before the state that says the units took it.
func TestAKillBetweenTheTwoFilesLeavesTheRightWayBack(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"save: back.json written", "save: back.json renamed", "save: marker written", "save: follow.json renamed"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			b, f, _, v2 := changed(t)
			v3 := b.version(map[string]string{"units/tank/nautilus.yaml": tankThree})
			b.sign(nil)
			f.Dir.step = func(s string) {
				if len(b.plant.reqs) > 0 && b.plant.reqs[len(b.plant.reqs)-1].Commit == v3 && "save: "+s == step {
					panic(died{s})
				}
			}
			if !b.turn(f) {
				t.Fatal("it lives")
			}
			f = b.start()
			b.runs("pump="+v3, "tank="+v3)
			if o := f.News().GoBack; o == nil || o.Leaves != v3 || o.Units[0].To != v2 {
				t.Fatalf("offer: %+v", o)
			}
			b.must(b.goBack(f, v3))
			b.runs("pump="+v3, "tank="+v2)
		})
	}
}

// What can't be read is never "no hold": nothing new is run, and the page says so until a person lets go.
func TestAHoldThatCantBeReadHoldsAll(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(t *testing.T, p string, b []byte) []byte{
		"damaged": func(_ *testing.T, _ string, b []byte) []byte { return b[:len(b)/2] },
		"empty":   func(*testing.T, string, []byte) []byte { return nil },
		"a newer format": func(_ *testing.T, _ string, b []byte) []byte {
			return []byte(strings.Replace(string(b), `"v": 1`, `"v": 2`, 1))
		},
		"of other keys": func(_ *testing.T, _ string, b []byte) []byte {
			return []byte(strings.Replace(string(b), `"joined": "`, `"joined": "0`, 1))
		},
		"a field too many": func(_ *testing.T, _ string, b []byte) []byte {
			return []byte(strings.Replace(string(b), `"v": 1`, `"v": 1, "x": 2`, 1))
		},
		"no unit in it": func(_ *testing.T, _ string, b []byte) []byte {
			return []byte(strings.Replace(string(b), `"tank"`, `"Tank": {}, "tank"`, 2))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, f, v1, v2 := changed(t)
			b.must(b.goBack(f, v2))
			p := f.Dir.file(backFile)
			was, err := os.ReadFile(p)
			b.must(err)
			b.must(os.WriteFile(p, spoil(t, p, was), 0o600))
			v3 := b.version(map[string]string{"units/tank/nautilus.yaml": tankThree})
			b.sign(nil)
			b.plant.runs = map[string]string{}
			f = b.start()
			b.runs("pump="+v2, "tank="+v1) // what each ran last
			b.turn(f)
			b.runs("pump="+v2, "tank="+v1)
			n := f.News()
			if n.HoldUnread == "" || n.Held != nil || n.GoBack != nil || n.Number != b.last.Number {
				t.Fatalf("news: %+v", n)
			}
			b.wrong(b.goBack(f, v3), "no version to go back to")
			b.wrong(b.letGo(f, v2), "isn't there any more")
			b.must(b.letGo(f, ""))
			b.runs("pump="+v3, "tank="+v3)
			if n := f.News(); n.HoldUnread != "" {
				t.Errorf("news: %+v", n)
			}
		})
	}
}

// Whether a hold stands can't be read, and the newest go-ahead has taken a unit away: it may run on another box by now.
func TestAUnitThatWasTakenAwayDoesntStartOnAHoldThatCantBeRead(t *testing.T) {
	t.Parallel()
	b, f, v1, v2 := changed(t)
	b.must(b.goBack(f, v2))
	b.must(os.WriteFile(f.Dir.file(backFile), nil, 0o600))
	b.plant.runs = map[string]string{}
	f = b.start()
	b.runs("pump="+v2, "tank="+v1)
	b.version(map[string]string{"system.yaml": strings.Replace(sysPump, "{unit: pump, on: b}, ", "", 1)})
	b.sign(nil)
	b.turn(f) // it is saved, and no unit that runs is touched for it
	b.plant.runs = map[string]string{}
	f = b.start()
	b.runs("tank=" + v1)
}

func TestNoHoldWithoutItsSave(t *testing.T) {
	t.Parallel()
	b, f, _, v2 := changed(t)
	if err := os.Mkdir(f.Dir.file(backFile+".tmp"), 0o700); err != nil { // the save fails
		t.Fatal(err)
	}
	b.must(os.WriteFile(f.Dir.file(backFile+".tmp")+"/x", nil, 0o600))
	if err := b.goBack(f, v2); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("got %v", err)
	}
	b.runs("pump="+v2, "tank="+v2)
	if f.News().Held != nil {
		t.Error("held")
	}
}

// When nobody can compare the two versions the hold stands.
func TestAHoldStandsWhenNobodyCanCompare(t *testing.T) {
	t.Parallel()
	b, f, v1, v2 := changed(t)
	b.must(b.goBack(f, v2))
	repo := f.Repo
	f.Repo = noChanges{repo}
	b.version(map[string]string{"units/tank/nautilus.yaml": tankThree})
	b.sign(nil)
	b.turn(f)
	b.runs("pump="+v2, "tank="+v1)
	if n := f.News(); n.Held == nil || !strings.Contains(n.Trouble, "stays held") {
		t.Fatalf("news: %+v", n)
	}
	f.Repo = repo
	b.turn(f)
	b.runs("pump="+b.main, "tank="+b.main)
}

type noChanges struct{ Repo }

func (noChanges) Changes(context.Context, string, string) (map[string][]string, error) {
	return nil, errors.New("no git")
}

func TestAUnitThatDidntTakeTheVersionIsntTakenFurtherBack(t *testing.T) {
	t.Parallel()
	b, f, _, v2 := changed(t)
	v3 := b.version(map[string]string{"units/tank/nautilus.yaml": tankThree})
	b.plant.bad[v3] = true
	b.sign(nil)
	b.turn(f)
	b.runs("pump="+v2, "tank="+v2)
	if o := f.News().GoBack; o != nil {
		t.Errorf("offer: %+v", o)
	}
}

// What the units ran before the newest version couldn't be saved: the way back from the one before it isn't offered.
func TestAWayBackThatIsOutOfDateIsNotOffered(t *testing.T) {
	t.Parallel()
	b, f, _, _ := changed(t)
	tmp := f.Dir.file(backFile + ".tmp")
	b.must(os.Mkdir(tmp, 0o700))
	b.must(os.WriteFile(tmp+"/x", nil, 0o600))
	v3 := b.version(map[string]string{"units/pump/nautilus.yaml": "name: pump\n# two\n"}) // tank has the files of v2 still
	b.sign(nil)
	b.turn(f)
	b.runs("pump="+v3, "tank="+v3)
	if o := f.News().GoBack; o != nil {
		t.Errorf("offer: %+v", o)
	}
	b.plant.runs = map[string]string{}
	b.must(os.RemoveAll(tmp))
	f = b.start()
	b.runs("pump="+v3, "tank="+v3)
	if o := f.News().GoBack; o != nil && (len(o.Units) != 0) {
		t.Errorf("after a start: %+v", o)
	}
}

// One of two units didn't take the version: only the other one is offered.
func TestOnlyTheUnitThatTookTheVersionIsOffered(t *testing.T) {
	t.Parallel()
	b, f, _, v2 := changed(t)
	v3 := b.version(map[string]string{"units/tank/nautilus.yaml": tankThree, "units/pump/nautilus.yaml": "name: pump\n# two\n"})
	b.sign(nil)
	h := b.real(f)
	h.sick = v3
	b.turn(f)
	b.runs("pump="+v3, "tank="+v2)
	if o := f.News().GoBack; o == nil || len(o.Units) != 1 || o.Units[0] != (api.GoBackUnit{Unit: "pump", To: v2}) {
		t.Errorf("offer: %+v", o)
	}
}

// Held, and then the step and the hold are gone: the unit's version is still one that can be exported.
func TestTheHeldVersionStaysKnown(t *testing.T) {
	t.Parallel()
	b, f, v1, _ := changed(t)
	v2 := b.next(f, nil) // from here on the state needs no v1
	if s := b.saved(); s.Files[v1] != "" {
		t.Fatalf("v1 is still there: %v", s.Files)
	}
	b.must(b.goBack(f, v2))
	s := b.saved()
	if s.Units["tank"].Good != v1 || s.Files[v1] == "" {
		t.Fatalf("%+v %v", s.Units, s.Files)
	}
	b.must(os.WriteFile(f.Dir.file(backFile), []byte("{"), 0o600))
	b.plant.runs = map[string]string{}
	b.start()
	b.runs("pump="+v2, "tank="+v1)
}

func TestAJoinKeepsTheHold(t *testing.T) {
	t.Parallel()
	b, f, v1, v2 := changed(t)
	b.must(b.goBack(f, v2))
	c, err := goahead.NewKey("c", b.key.System)
	b.must(err)
	b.also = append(b.also, c.Public())
	if _, err := OpenDir(b.state).Join(b.join(), JoinOpts{Now: time.Now(), NewKeys: true}); err != nil {
		t.Fatal(err)
	}
	b.plant.runs = map[string]string{}
	f = b.start()
	b.runs("pump="+v2, "tank="+v1)
	if f.News().Held == nil {
		t.Error("not held")
	}
}

// A click doesn't wait for a git server that hangs.
func TestAClickCutsTheQuestionToTheServerOff(t *testing.T) {
	t.Parallel()
	b, f, v1, v2 := changed(t)
	asked := make(chan bool, 9)
	f.Server = hangs{f.Server, asked}
	c, stop := context.WithCancel(ctx)
	end := make(chan bool)
	go func() { f.Run(c); close(end) }()
	<-asked
	b.must(f.GoBack(ctx, "ann", v2))
	<-asked // the loop goes on, after it moved the units
	stop()
	<-end
	b.runs("pump="+v2, "tank="+v1)
}

type hangs struct {
	Server
	asked chan bool
}

func (h hangs) Tip(ctx context.Context) (string, error) {
	select {
	case h.asked <- true:
	default:
	}
	<-ctx.Done()
	return "", ctx.Err()
}
