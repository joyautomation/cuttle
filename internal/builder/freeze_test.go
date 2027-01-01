package builder

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

type fakeFleet struct {
	landed rollout.Landed
	err    error
	seen   map[string]rollout.Seen
	own    map[string]rollout.Unit
	asked  int
}

func (f *fakeFleet) Landed(context.Context) (rollout.Landed, error) {
	f.asked++
	return f.landed, f.err
}
func (f *fakeFleet) Own(context.Context) map[string]rollout.Unit { return f.own }
func (f *fakeFleet) Seen(name string) rollout.Seen               { return f.seen[name] }

// runsNow is a report that is heard: what each unit runs.
func runsNow(units map[string]string) rollout.Seen {
	s := rollout.Seen{CanReport: true, Heard: true, OK: true, Units: map[string]rollout.Unit{}}
	for u, c := range units {
		s.Units[u] = rollout.Unit{Commit: c, Healthy: c != ""}
	}
	return s
}

const threeBoxes = "version: 1\ninstances: [{name: b}, {name: a}, {name: c}]\n" +
	"assign: [{unit: lift, on: a}, {unit: well, on: b}, {unit: tank, on: b}, {unit: booster, on: c}]\nroles: [{role: builder, on: a}]\n"

// fleetOf has the builder a and those of threeBoxes that follow it, each at main, which it gives.
func fleetOf(t *testing.T, e *env, fr *fakeRemote) (*fakeFleet, string) {
	t.Helper()
	e.ws.commitOnMain(map[string]string{"system.yaml": threeBoxes, "units/well/programs/main.st": "1", "units/tank/programs/main.st": "1", "units/booster/programs/main.st": "1"})
	m, _ := e.ws.Head(e.ctx)
	f := &fakeFleet{landed: rollout.Landed{Term: 1, Number: 7, Hash: "h", Commits: map[string]string{"a": m, "b": m, "c": m}},
		seen: map[string]rollout.Seen{"b": runsNow(map[string]string{"well": m, "tank": m}), "c": runsNow(map[string]string{"booster": m})}}
	fr.signs = true
	e.b.Remote, e.b.Fleet, e.b.Instance = fr, f, "a"
	e.b.Runs = func(string) (map[string]string, error) { return map[string]string{"lift": m}, nil }
	e.b.System = func(c string) (*system.System, error) {
		x := e.ws.commits[c]
		if x == nil {
			return nil, errors.New("no such commit")
		}
		return system.Parse([]byte(x.files["system.yaml"]))
	}
	return f, m
}

func (e *env) onMain(change map[string]string) string {
	e.ws.commitOnMain(change)
	m, _ := e.ws.Head(e.ctx)
	return m
}

// What a change does to an instance is told from what that one runs, and the builder's own comes first.
func TestFreeze(t *testing.T) {
	box := func(name string, runs, stops []string) rollout.Box {
		return rollout.Box{Name: name, Runs: runs, Stops: stops}
	}
	well := map[string]string{"units/well/programs/main.st": "2"}
	moved := strings.Replace(threeBoxes, ", {unit: tank, on: b}", "", 1)
	type boxes = []rollout.Box
	for name, c := range map[string]struct {
		change map[string]string
		with   func(e *env, f *fakeFleet, main string)
		want   boxes
	}{
		"one unit": {well, nil, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), box("c", nil, nil)}},
		"a file that every unit may read": {map[string]string{"shared/limits.yaml": "x"}, nil,
			boxes{box("a", []string{"lift"}, nil), box("b", []string{"tank", "well"}, nil), box("c", []string{"booster"}, nil)}},
		"nothing that runs": {map[string]string{"units/well/README.md": "x", ".cuttle/requests/r.md": "x"}, nil,
			boxes{box("a", nil, nil), box("b", nil, nil), box("c", nil, nil)}},
		"a unit goes": {map[string]string{"system.yaml": moved}, nil,
			boxes{box("a", nil, nil), box("b", nil, []string{"tank"}), box("c", nil, nil)}},
		"a unit goes that is down": {map[string]string{"system.yaml": moved}, func(_ *env, f *fakeFleet, m string) {
			f.seen["b"] = runsNow(map[string]string{"well": m, "tank": ""})
		}, boxes{box("a", nil, nil), box("b", nil, nil), box("c", nil, nil)}},
		"one is down": {well, func(_ *env, f *fakeFleet, m string) {
			f.seen["c"] = runsNow(map[string]string{"booster": ""})
		}, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), box("c", []string{"booster"}, nil)}},
		"one runs a version that isn't here": {well, func(_ *env, f *fakeFleet, m string) {
			f.seen["c"] = runsNow(map[string]string{"booster": "gone"})
		}, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), box("c", []string{"booster"}, nil)}},
		"a new instance": {well, func(_ *env, f *fakeFleet, m string) {
			delete(f.landed.Commits, "c")
			delete(f.seen, "c")
		}, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), {Name: "c", New: true, Runs: []string{"booster"}}}},
		"nobody was named yet": {well, func(_ *env, f *fakeFleet, m string) {
			f.landed, f.seen = rollout.Landed{}, nil
		}, boxes{{Name: "a", New: true}, {Name: "b", New: true, Runs: []string{"tank", "well"}}, {Name: "c", New: true, Runs: []string{"booster"}}}},
		"one isn't heard, and has nothing to do": {well, func(_ *env, f *fakeFleet, m string) {
			delete(f.seen, "c")
		}, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), box("c", nil, nil)}},
		"one isn't heard, and loses a unit": {map[string]string{"system.yaml": moved}, func(_ *env, f *fakeFleet, m string) {
			delete(f.seen, "b")
		}, boxes{box("a", nil, nil), box("b", nil, []string{"tank"}), box("c", nil, nil)}},
		// What it said last still counts for a unit that it isn't to run: it may run that one yet.
		"one was heard with a unit of no version": {well, func(_ *env, f *fakeFleet, m string) {
			s := runsNow(map[string]string{"booster": m, "old": m})
			s.Heard = false
			f.seen["c"] = s
		}, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), box("c", nil, []string{"old"})}},
		"one was heard long ago, when its unit was down": {well, func(_ *env, f *fakeFleet, m string) {
			s := runsNow(map[string]string{"booster": ""})
			s.Heard = false
			f.seen["c"] = s
		}, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), box("c", nil, nil)}},
		"two report as one": {well, func(_ *env, f *fakeFleet, m string) {
			s := runsNow(map[string]string{"booster": ""})
			s.Twice = true
			f.seen["c"] = s
		}, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), box("c", nil, nil)}},
		"one reports in a form that can't be read": {well, func(_ *env, f *fakeFleet, m string) {
			f.seen["c"] = rollout.Seen{CanReport: true, Heard: true}
		}, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), box("c", nil, nil)}},
		"the builder's own is behind": {well, func(e *env, f *fakeFleet, m string) {
			e.b.Runs = func(string) (map[string]string, error) { return map[string]string{"lift": ""}, nil }
		}, boxes{box("a", []string{"lift"}, nil), box("b", []string{"well"}, nil), box("c", nil, nil)}},
		"the builder's own can't be read": {well, func(e *env, f *fakeFleet, m string) {
			e.b.Runs = func(string) (map[string]string, error) { return nil, errors.New("no") }
		}, boxes{box("a", nil, nil), box("b", []string{"well"}, nil), box("c", nil, nil)}},
	} {
		t.Run(name, func(t *testing.T) {
			e, fr, _ := remoteEnv(t)
			f, m := fleetOf(t, e, fr)
			if c.with != nil {
				c.with(e, f, m)
			}
			got, err := e.b.freeze(e.ctx, e.onMain(c.change), taken{})
			got = withoutRan(got)
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Errorf("%v\n got %+v\nwant %+v", err, got, c.want)
			}
		})
	}
}

// H got to a alone. Its revert is on main, but was never pushed, so the next change takes it along: a is waited
// for, as it still runs H, and the others aren't. From main before that change, a would have nothing to do.
func TestFreezeAfterARevertThatWasNotPushed(t *testing.T) {
	e, fr, _ := remoteEnv(t)
	f, base := fleetOf(t, e, fr)
	const booster = "units/booster/programs/main.st"
	h := e.onMain(map[string]string{booster: "H"})
	f.landed.Commits["c"], f.seen["c"] = h, runsNow(map[string]string{"booster": h})
	e.onMain(map[string]string{booster: "1"})
	next := e.onMain(map[string]string{"units/lift/programs/main.st": "2"})
	got, err := e.b.freeze(e.ctx, next, taken{})
	got = withoutRan(got)
	want := []rollout.Box{{Name: "a", Runs: []string{"lift"}}, {Name: "b"}, {Name: "c", Runs: []string{"booster"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%v %+v", err, got)
	}
	// And all of them go to next, wherever they are.
	landed := map[string]string{"a": base, "b": base, "c": h}
	var w rollout.Watch
	at := time.Now()
	p := rollout.Plan{Commit: next, Boxes: got, Window: time.Minute, Grace: time.Minute}
	for range 20 {
		seen := map[string]rollout.Seen{}
		for n, u := range map[string]string{"a": "lift", "b": "well", "c": "booster"} {
			seen[n] = runsNow(map[string]string{u: landed[n]})
		}
		s := w.Next(at, p, rollout.Landed{Commits: landed}, seen)
		if s.Do == rollout.Done {
			break
		}
		if s.Do == rollout.Halt {
			t.Fatalf("%+v", s)
		}
		if s.Do == rollout.Bring {
			for _, n := range s.Boxes {
				landed[n] = next
			}
		}
		at = at.Add(30 * time.Second)
	}
	if !reflect.DeepEqual(landed, map[string]string{"a": next, "b": next, "c": next}) {
		t.Errorf("they end at %v, not all at %s", landed, next)
	}
}

// Where no change goes from one instance to the next, nothing is frozen, and nobody is asked.
func TestNothingToFreeze(t *testing.T) {
	for name, f := range map[string]func(e *env, fr *fakeRemote){
		"no fleet":          func(e *env, _ *fakeRemote) { e.b.Fleet = nil },
		"no remote":         func(e *env, _ *fakeRemote) { e.b.Remote = nil },
		"nothing is signed": func(_ *env, fr *fakeRemote) { fr.signs = false },
		"no system.yaml":    func(e *env, _ *fakeRemote) { e.b.System = nil },
		"one instance": func(e *env, _ *fakeRemote) {
			e.onMain(map[string]string{"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, fr, _ := remoteEnv(t)
			fl, _ := fleetOf(t, e, fr)
			f(e, fr)
			head, _ := e.ws.Head(e.ctx)
			if got, err := e.b.freeze(e.ctx, head, taken{}); got != nil || err != nil || fl.asked != 0 {
				t.Errorf("%+v %v, asked %d times", got, err, fl.asked)
			}
			if o := e.b.newRollout("m", nil, nil); o != nil {
				t.Errorf("%+v", o)
			}
		})
	}
}

// What isn't known of our own records is an error, and never "it has nothing to do".
func TestFreezeCannotTell(t *testing.T) {
	for name, f := range map[string]func(e *env, f *fakeFleet){
		"the last go-ahead":  func(_ *env, f *fakeFleet) { f.err = errors.New("no") },
		"the change":         func(e *env, _ *fakeFleet) { e.onMain(map[string]string{"system.yaml": "{"}) },
		"what one was given": func(_ *env, f *fakeFleet) { delete(f.seen, "c"); f.landed.Commits["c"] = "gone" },
		"Cuttle ends": func(e *env, _ *fakeFleet) {
			ctx, end := context.WithCancel(e.ctx)
			end()
			e.ctx = ctx
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, fr, _ := remoteEnv(t)
			fl, _ := fleetOf(t, e, fr)
			f(e, fl)
			if _, err := e.b.freeze(e.ctx, e.ws.main, taken{}); err == nil {
				t.Error("no error")
			}
		})
	}
}

// As long as nobody sets a Fleet, a change in a system of several instances has no rollout on any way to main, so
// nothing holds main after it, and nothing that a rollout needs to know can fail it.
func TestWithoutAFleetNothingRolls(t *testing.T) {
	for name, fails := range map[string]bool{"applied": false, "given up": true} {
		t.Run(name, func(t *testing.T) {
			e, fr, ck := remoteEnv(t)
			fl, _ := fleetOf(t, e, fr)
			fl.err = errors.New("no")
			e.b.Fleet = nil
			fr.ci = []CIResult{{State: CIPass, Seen: true}}
			id := toWaiting(t, e)
			ck.add(11 * time.Second)
			want := store.Applied
			if fails {
				want = store.ApplyFailed
				e.b.Store = &failApplying{Store: e.st, n: MaxErrors}
				for range MaxErrors {
					e.b.Step(e.ctx) //nolint:errcheck // it is given up below
					ck.add(time.Minute)
				}
			} else {
				e.step()
			}
			r := e.want(id, want)
			all, _ := e.st.List()
			if r.Merge == "" || r.Rollout != nil || r.Shown() != want || rolling(all) != nil || fl.asked != 0 {
				t.Errorf("merged as %q, shown as %s, asked %d times, with the rollout %+v", r.Merge, r.Shown(), fl.asked, r.Rollout)
			}
		})
	}
}

// failFailed can't save that an apply failed.
type failFailed struct{ store.Store }

func (f failFailed) Transition(id string, to store.State, fn func(*store.Request) error) (store.Request, error) {
	if to == store.ApplyFailed {
		return store.Request{}, errors.New("disk full")
	}
	return f.Store.Transition(id, to, fn)
}

// begun wants the first try of r's rollout, saved with where r is merged.
func begun(t *testing.T, r store.Request) {
	t.Helper()
	o := r.Rollout
	if r.Merge == "" || o == nil || len(o.Tries) != 1 || o.Try().Commit != r.Merge || o.Try().At.IsZero() || o.End != "" {
		t.Fatalf("merged as %q, with the rollout %+v", r.Merge, o)
	}
	if b := o.Try().Boxes; len(b) != 3 || b[0].Name != "a" || !reflect.DeepEqual(b[0].Runs, []string{"lift"}) || len(b[1].Runs)+len(b[2].Runs) > 0 {
		t.Errorf("frozen %+v", b)
	}
}

// Every way to main saves the rollout in the write that says that it is there.
func TestARolloutBeginsWithTheMerge(t *testing.T) {
	start := func(t *testing.T) (*env, *fakeFleet, string, *clock) {
		e, fr, ck := remoteEnv(t)
		f, _ := fleetOf(t, e, fr)
		fr.ci = []CIResult{{State: CIPass, Seen: true}}
		id := toWaiting(t, e)
		if e.get(id).Rollout != nil {
			t.Fatal("it holds main before it is there")
		}
		ck.add(11 * time.Second)
		return e, f, id, ck
	}
	t.Run("after CI", func(t *testing.T) {
		e, _, id, _ := start(t)
		e.step()
		begun(t, e.want(id, store.Applied))
	})
	t.Run("ended before it was saved", func(t *testing.T) {
		e, _, id, ck := start(t)
		e.b.Store = &failApplying{Store: e.st, n: 1}
		if _, err := e.b.Step(e.ctx); err == nil {
			t.Fatal("no error")
		}
		if r := e.want(id, store.Approved); r.Rollout != nil {
			t.Fatalf("%+v", r.Rollout)
		}
		ck.add(time.Minute)
		e.step()
		begun(t, e.want(id, store.Applied))
	})
	t.Run("it can't be worked out", func(t *testing.T) {
		e, f, id, _ := start(t)
		main := e.ws.main
		f.err = errors.New("no")
		if _, err := e.b.Step(e.ctx); err == nil {
			t.Fatal("no error")
		}
		if r := e.want(id, store.Approved); r.Merge != "" || e.ws.main != main {
			t.Errorf("it is on main all the same: %q", r.Merge)
		}
	})
	for name, unknown := range map[string]bool{"given up": false, "given up, and nobody knows what it does": true} {
		t.Run(name, func(t *testing.T) {
			e, f, id, ck := start(t)
			n := MaxErrors
			if unknown {
				n-- // the last try fails before the write
			}
			e.b.Store = &failApplying{Store: e.st, n: n}
			for i := range MaxErrors {
				if i == MaxErrors-1 && unknown {
					f.err = errors.New("no")
				}
				if _, err := e.b.Step(e.ctx); err == nil {
					t.Fatalf("step %d: no error", i)
				}
				ck.add(time.Minute)
			}
			r := e.want(id, store.ApplyFailed)
			// It was never pushed, so the next approval takes it along, and it doesn't hold that up.
			if r.Rollout == nil || r.Rollout.End != store.RolloutNever || r.Shown() != store.ApplyFailed {
				t.Fatalf("%s, %+v", r.Shown(), r.Rollout)
			}
			if !unknown {
				r.Rollout.End = ""
				begun(t, r)
			} else if o := r.Rollout.Try(); o.Commit != r.Merge || o.Boxes != nil {
				t.Errorf("%+v", r.Rollout)
			}
		})
	}
	// Somebody's hand brought it to the git server, or nobody can say: then it stands still, and a person decides.
	for name, set := range map[string]func(*fakeRemote){"main is there": func(f *fakeRemote) { f.reached = Reached{Main: true} },
		"not known": func(f *fakeRemote) { f.reachedErr = errors.New("no route to host") }} {
		t.Run("given up, and "+name, func(t *testing.T) {
			e, _, id, ck := start(t)
			set(e.b.Remote.(*fakeRemote))
			e.b.Store = &failApplying{Store: e.st, n: MaxErrors}
			for range MaxErrors {
				e.b.Step(e.ctx) //nolint:errcheck // it fails
				ck.add(time.Minute)
			}
			if o := e.want(id, store.ApplyFailed).Rollout; !o.Stopped() || o.Stop.Why != rollout.OwnFailed {
				t.Errorf("%+v", o)
			}
		})
	}
	// Cuttle can end between the two writes of giving up: nobody may be brought to a change that nobody knows.
	t.Run("ended while it was given up", func(t *testing.T) {
		e, f, id, _ := start(t)
		e.b.Store = &failApplying{Store: e.st, n: 1} // it is on main, and not saved as that
		if _, err := e.b.Step(e.ctx); err == nil {
			t.Fatal("no error")
		}
		f.err = errors.New("no")
		e.b.Store = failFailed{e.st}
		e.b.giveUp(e.get(id), errors.New("disk full"))
		if o := e.want(id, store.Applying).Rollout; !o.Stopped() || o.Try().Boxes != nil {
			t.Errorf("%+v", o)
		}
	})
	// A person sent the revert onto the plant before its push.
	t.Run("ahead of the push", func(t *testing.T) {
		e := aheadCase(t, "checkmain")
		e.fr.signs = true
		e.b.Instance, e.b.Fleet = "a", &fakeFleet{}
		e.b.System = func(string) (*system.System, error) { return system.Parse([]byte(threeBoxes)) }
		e.ok(e.click(e.rv))
		if e.get(e.rv).Rollout != nil {
			t.Fatal("before its merge")
		}
		e.b.Step(e.ctx)
		r := e.get(e.rv)
		if o := r.Rollout; r.Merge == "" || !o.Open() || o.Try().Commit != r.Merge || len(o.Try().Boxes) != 3 {
			t.Errorf("%s %q %+v", r.State, r.Merge, o)
		}
	})
}
