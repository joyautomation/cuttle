package reconcile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/system"
)

type fakeHost struct {
	sys      *system.System
	run      map[string]string
	calls    []string
	activate func(unit, commit string) error
	healthy  func(unit string, commit string) error
	startErr func(unit, commit string) error
}

func (f *fakeHost) System(string) (*system.System, error) { return f.sys, nil }
func (f *fakeHost) Running() map[string]string {
	out := map[string]string{}
	for k, v := range f.run {
		out[k] = v
	}
	return out
}
func (f *fakeHost) Start(ctx context.Context, u, c string) error {
	f.calls = append(f.calls, "start "+u+" "+c)
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.startErr != nil {
		if err := f.startErr(u, c); err != nil {
			return err
		}
	}
	f.run[u] = c
	return nil
}
func (f *fakeHost) Stop(u string) error {
	f.calls = append(f.calls, "stop "+u)
	delete(f.run, u)
	return nil
}
func (f *fakeHost) Activate(_ context.Context, u, c string) error {
	f.calls = append(f.calls, "activate "+u+" "+c)
	if f.activate != nil {
		if err := f.activate(u, c); err != nil {
			return err
		}
	}
	f.run[u] = c
	return nil
}
func (f *fakeHost) Health(_ context.Context, u string) error {
	if f.healthy != nil {
		return f.healthy(u, f.run[u])
	}
	return nil
}

func (f *fakeHost) Relabel(u, c string) {
	if _, ok := f.run[u]; ok {
		f.run[u] = c
	}
}

func newHost(units ...string) *fakeHost {
	s := &system.System{Version: 1, Instances: []system.Instance{{Name: "dev-1"}}}
	for _, u := range units {
		s.Assign = append(s.Assign, system.Assign{Unit: u, On: "dev-1"})
	}
	return &fakeHost{sys: s, run: map[string]string{}}
}

func apply(t *testing.T, h *fakeHost, changed map[string][]string) contract.ApplyResult {
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond}
	res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "new", Prev: "old", Changed: changed})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func action(res contract.ApplyResult, unit string) contract.UnitApply {
	for _, u := range res.Units {
		if u.Unit == unit {
			return u
		}
	}
	return contract.UnitApply{}
}

func TestProgramOnlyActivates(t *testing.T) {
	h := newHost("a")
	h.run["a"] = "old"
	res := apply(t, h, map[string][]string{"a": {"stats.st", "lib/pump.st", "a_test.yaml"}})
	if ua := action(res, "a"); ua.Action != contract.ActionActivate || !ua.OK || ua.Commit != "new" {
		t.Fatalf("%+v calls=%v", ua, h.calls)
	}
}

func TestTagChangeRestartsEvenWithPrograms(t *testing.T) {
	h := newHost("a")
	h.run["a"] = "old"
	res := apply(t, h, map[string][]string{"a": {"stats.st", "tags/station.yaml"}})
	if ua := action(res, "a"); ua.Action != contract.ActionRestart || !ua.OK {
		t.Fatalf("%+v calls=%v", ua, h.calls)
	}
	for _, c := range h.calls {
		if c == "activate a new" {
			t.Fatal("activated a commit that changed tags")
		}
	}
}

func TestActivate404FallsBackToRestart(t *testing.T) {
	h := newHost("a")
	h.run["a"] = "old"
	h.activate = func(string, string) error { return fmt.Errorf("404: %w", ErrNotActivatable) }
	res := apply(t, h, map[string][]string{"a": {"x.st"}})
	if ua := action(res, "a"); ua.Action != contract.ActionRestart || !ua.OK {
		t.Fatalf("%+v calls=%v", ua, h.calls)
	}
}

// The log says a restart is a restart where no swap was possible, and keeps
// "failed" for a swap that was tried.
func TestActivateLogWords(t *testing.T) {
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(old)
	for _, c := range []struct {
		err    error
		want   string
		failed bool
	}{
		{fmt.Errorf("no swap here: %w", ErrNotActivatable), "a: restarting to apply new: no swap here: ", false},
		{errors.New("connection reset"), "a: activate new failed (connection reset); restarting instead", true},
	} {
		out.Reset()
		h := newHost("a")
		h.run["a"] = "old"
		h.activate = func(string, string) error { return c.err }
		res := apply(t, h, map[string][]string{"a": {"x.st"}})
		if ua := action(res, "a"); ua.Action != contract.ActionRestart || !ua.OK {
			t.Errorf("%v: %+v calls=%v", c.err, ua, h.calls)
		}
		if s := out.String(); !strings.Contains(s, c.want) || strings.Contains(s, "failed") != c.failed {
			t.Errorf("%v: the log says %q", c.err, s)
		}
	}
}

func TestIdempotentAndNoChange(t *testing.T) {
	h := newHost("a", "b")
	h.run["a"], h.run["b"] = "new", "old"
	res := apply(t, h, map[string][]string{"a": {"nautilus.yaml"}, "b": {"README.md"}})
	if ua := action(res, "a"); ua.Action != contract.ActionNone {
		t.Fatalf("a: %+v", ua)
	}
	if ua := action(res, "b"); ua.Action != contract.ActionNone || ua.Commit != "new" {
		t.Fatalf("b: %+v", ua)
	}
	if len(h.calls) != 0 {
		t.Fatalf("calls: %v", h.calls)
	}
}

func TestStartAndStopByAssignment(t *testing.T) {
	h := newHost("a")
	h.run["gone"] = "old"
	res := apply(t, h, nil)
	if ua := action(res, "a"); ua.Action != contract.ActionStart || !ua.OK {
		t.Fatalf("a: %+v", ua)
	}
	if ua := action(res, "gone"); ua.Action != contract.ActionStop || !ua.OK {
		t.Fatalf("gone: %+v", ua)
	}
}

func TestUnhealthyRestartRollsBack(t *testing.T) {
	h := newHost("a")
	h.run["a"] = "old"
	h.healthy = func(_, commit string) error {
		if commit == "new" {
			return errors.New("programs not running")
		}
		return nil
	}
	res := apply(t, h, map[string][]string{"a": {"nautilus.yaml"}})
	ua := action(res, "a")
	if res.OK || ua.OK || !ua.RolledBack || ua.Commit != "old" || h.run["a"] != "old" {
		t.Fatalf("%+v run=%v", ua, h.run)
	}
}

func TestUnhealthyActivateWarmSwapsBack(t *testing.T) {
	h := newHost("a")
	h.run["a"] = "old"
	h.healthy = func(_, commit string) error {
		if commit == "new" {
			return errors.New("bad")
		}
		return nil
	}
	res := apply(t, h, map[string][]string{"a": {"x.st"}})
	ua := action(res, "a")
	if ua.OK || !ua.RolledBack || ua.Commit != "old" || h.calls[len(h.calls)-1] != "activate a old" {
		t.Fatalf("%+v calls=%v", ua, h.calls)
	}
}

func TestOnlyPrograms(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want bool
	}{
		{[]string{"a.st", "b.FBD"}, true},
		{[]string{"a.st", "hmi/x.svelte"}, false},
		{[]string{"nautilus.yaml"}, false},
		{[]string{"x_test.yaml", "README.md"}, true},
		{[]string{"lift.mimic.json"}, false},
	} {
		if got := OnlyPrograms(c.in); got != c.want {
			t.Errorf("%v: %v", c.in, got)
		}
	}
}

func TestRunningAnOlderCommitThanPrevRestarts(t *testing.T) {
	// c1 failed and rolled back to c0; main kept c1. The next apply has
	// Prev=c1 and only a program change, but the unit runs c0, so c1's tag
	// change would be skipped by a warm swap.
	h := newHost("a")
	h.run["a"] = "c0"
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond}
	res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"a": {"x.st"}}})
	if err != nil {
		t.Fatal(err)
	}
	if ua := action(res, "a"); ua.Action != contract.ActionRestart || !ua.OK || ua.Commit != "c2" {
		t.Fatalf("%+v calls=%v", ua, h.calls)
	}
	for _, c := range h.calls {
		if strings.HasPrefix(c, "activate") {
			t.Fatal("warm-swapped across an unknown change")
		}
	}
}

func TestCancelledContextStillRollsBack(t *testing.T) {
	h := newHost("a")
	h.run["a"] = "old"
	ctx, cancel := context.WithCancel(context.Background())
	h.healthy = func(_, commit string) error {
		if commit == "new" {
			cancel()
			return errors.New("bad")
		}
		return nil
	}
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond}
	res, _ := r.Apply(ctx, contract.ApplyRequest{Commit: "new", Prev: "old", Changed: map[string][]string{"a": {"nautilus.yaml"}}})
	ua := action(res, "a")
	if !ua.RolledBack || h.run["a"] != "old" {
		t.Fatalf("%+v run=%v calls=%v", ua, h.run, h.calls)
	}
}

func TestUnhealthyFirstStartIsStopped(t *testing.T) {
	h := newHost("a")
	h.healthy = func(string, string) error { return errors.New("bad") }
	res := apply(t, h, nil)
	if ua := action(res, "a"); ua.OK {
		t.Fatalf("%+v", ua)
	}
	if _, still := h.run["a"]; still {
		t.Fatal("the unhealthy unit was left running")
	}
}

func TestLastApplyDoesNotWaitForAnApply(t *testing.T) {
	h := newHost("a")
	h.run["a"] = "old"
	release := make(chan struct{})
	h.healthy = func(string, string) error { <-release; return nil }
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: time.Second}
	done := make(chan struct{})
	go func() {
		r.Apply(context.Background(), contract.ApplyRequest{Commit: "new", Prev: "old", Changed: map[string][]string{"a": {"x.st"}}})
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	got := make(chan struct{})
	go func() { r.LastApply("a"); close(got) }()
	select {
	case <-got:
	case <-time.After(time.Second):
		t.Fatal("LastApply blocked behind the apply")
	}
	close(release)
	<-done
}

func TestUnchangedUnitIsNotRestartedByTheNextApply(t *testing.T) {
	h := newHost("a", "b")
	h.run["a"], h.run["b"] = "c0", "c0"
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond}
	// Apply 1: only a changed. b is left alone and recorded on c1.
	if _, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "c1", Prev: "c0", Changed: map[string][]string{"a": {"tags/x.yaml"}}}); err != nil {
		t.Fatal(err)
	}
	if h.run["b"] != "c1" {
		t.Fatalf("b is recorded on %q, want c1", h.run["b"])
	}
	h.calls = nil
	// Apply 2: only a changed again. b must not restart.
	res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"a": {"tags/x.yaml"}}})
	if err != nil {
		t.Fatal(err)
	}
	if ua := action(res, "b"); ua.Action != contract.ActionNone {
		t.Fatalf("b: %+v calls=%v", ua, h.calls)
	}
	for _, c := range h.calls {
		if c == "stop b" || c == "start b c2" {
			t.Fatalf("b was restarted: %v", h.calls)
		}
	}
}

func TestRootFilesDecideRelabelOrRestart(t *testing.T) {
	for _, c := range []struct {
		root    []string
		restart bool
	}{
		{[]string{"system.yaml"}, false},
		{[]string{"runner-labels.yaml"}, false},
		{[]string{"units-labels.yaml"}, true},
		{[]string{"system.yaml", "AGENTS.md", ".gitignore", "NOTES.md"}, false},
		{[]string{"shared/limits.yaml"}, true},
		{[]string{"system.yaml", "shared/limits.yaml"}, true},
		{[]string{"docs/x.md"}, true},
	} {
		h := newHost("a")
		h.run["a"] = "c0"
		r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond}
		res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "c1", Prev: "c0", Changed: map[string][]string{"": c.root}})
		if err != nil {
			t.Fatal(err)
		}
		ua := action(res, "a")
		if c.restart && ua.Action != contract.ActionRestart || !c.restart && (ua.Action != contract.ActionNone || h.run["a"] != "c1") {
			t.Errorf("root %v: %+v run=%q calls=%v", c.root, ua, h.run["a"], h.calls)
		}
	}
}

// A unit that doesn't run Prev gets what differs from its own commit, no less: a unit
// that a rejection's record left behind keeps running, and one that was rolled back
// gets the change that failed too.
func TestAUnitBehindPrevIsComparedWithItsOwnCommit(t *testing.T) {
	type m = map[string][]string
	for _, c := range []struct {
		what    string
		changes m // from what the unit runs
		err     error
		want    contract.Action
	}{
		{"nothing of its own", m{"b": {"tags/x.yaml"}}, nil, contract.ActionNone},
		{"its tests and notes", m{"a": {"a_test.yaml", "NOTES.md"}}, nil, contract.ActionNone},
		{"a root file that no unit reads", m{"": {"system.yaml"}}, nil, contract.ActionNone},
		{"a root file that a unit may read", m{"": {"shared/limits.yaml"}}, nil, contract.ActionRestart},
		{"a program", m{"a": {"x.st"}}, nil, contract.ActionActivate},
		{"a program, and a tag in the change that failed", m{"a": {"tags/x.yaml", "x.st"}}, nil, contract.ActionRestart},
		{"no Prev at all", m{"b": {"x.st"}}, nil, contract.ActionNone},
		{"it can't be compared", nil, errors.New("no such commit"), contract.ActionRestart},
		{"it can't be compared, with half an answer", m{"b": {"x.st"}}, errors.New("killed"), contract.ActionRestart},
	} {
		h := newHost("a")
		h.run["a"] = "c0"
		var asked []string
		r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond,
			Changes: func(_ context.Context, from, to string) (map[string][]string, error) {
				asked = append(asked, from+".."+to)
				return c.changes, c.err
			}}
		prev := "c1"
		if c.what == "no Prev at all" {
			prev = ""
		}
		// Relative to Prev only a program changed: that must not count.
		res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "c2", Prev: prev, Changed: m{"a": {"y.st"}}})
		if err != nil {
			t.Fatal(err)
		}
		if ua := action(res, "a"); ua.Action != c.want || !ua.OK || ua.Commit != "c2" || h.run["a"] != "c2" {
			t.Errorf("%s: %+v, runs %s, calls %v", c.what, ua, h.run["a"], h.calls)
		}
		if len(asked) != 1 || asked[0] != "c0..c2" {
			t.Errorf("%s: compared %v", c.what, asked)
		}
	}

	// A unit on Prev isn't compared again.
	h := newHost("a")
	h.run["a"] = "c1"
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond,
		Changes: func(context.Context, string, string) (map[string][]string, error) {
			t.Error("compared a unit that runs Prev")
			return nil, nil
		}}
	r.Apply(context.Background(), contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: m{"a": {"y.st"}}})
}

// A rollback can leave a unit running but sick. The revert of the change that failed
// touches nothing that the unit runs, and must not call it applied unchecked.
func TestTheRevertOfAFailedChangeRestartsASickUnit(t *testing.T) {
	type m = map[string][]string
	for _, recovers := range []bool{true, false} {
		h := newHost("a")
		h.run["a"] = "c0"
		h.healthy = func(_, commit string) error {
			if recovers && commit == "c2" {
				return nil
			}
			return errors.New("sick")
		}
		r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond,
			Changes: func(context.Context, string, string) (map[string][]string, error) { return m{}, nil }}
		req := contract.ApplyRequest{Commit: "c1", Prev: "c0", Changed: m{"a": {"tags/x.yaml"}}}
		res, err := r.Apply(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if ua := action(res, "a"); ua.OK || ua.RolledBack || h.run["a"] != "c0" {
			t.Fatalf("the change that fails: %+v, runs %s", ua, h.run["a"])
		}
		h.calls = nil
		req.Commit, req.Prev = "c2", "c1"
		if res, err = r.Apply(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		ua := action(res, "a")
		if ua.Action != contract.ActionRestart || ua.OK != recovers || res.OK != recovers || len(h.calls) < 2 || h.calls[1] != "start a c2" {
			t.Errorf("the revert, recovers %v: %+v, calls %v", recovers, ua, h.calls)
		}
		if last, _ := r.LastApply("a"); last.OK != recovers {
			t.Errorf("the revert, recovers %v: the last apply is %+v", recovers, last)
		}
	}
}

// A sick unit behind Prev restarts, also when only its programs changed: a warm swap
// would keep what is sick.
func TestASickUnitBehindPrevIsNotWarmSwapped(t *testing.T) {
	h := newHost("a")
	h.run["a"] = "c0"
	h.healthy = func(_, commit string) error {
		if commit == "c0" {
			return errors.New("sick")
		}
		return nil
	}
	programs := map[string][]string{"a": {"x.st"}}
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond,
		Changes: func(context.Context, string, string) (map[string][]string, error) { return programs, nil }}
	res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: programs})
	if err != nil {
		t.Fatal(err)
	}
	if ua := action(res, "a"); ua.Action != contract.ActionRestart || !ua.OK || strings.Join(h.calls, ", ") != "stop a, start a c2" {
		t.Fatalf("%+v, calls %v", ua, h.calls)
	}
}

// A change whose push was stopped is on main, and no unit runs it. A later change that is
// applied brings it to its units, by what each unit runs, and touches no others.
func TestWhatLiesBelowGoesAlong(t *testing.T) {
	h := newHost("its", "below", "neither")
	for u := range map[string]bool{"its": true, "below": true, "neither": true} {
		h.run[u] = "before"
	}
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 10 * time.Millisecond,
		Changes: func(_ context.Context, from, to string) (map[string][]string, error) {
			if from != "before" || to != "new" {
				t.Errorf("compared %s and %s", from, to)
			}
			return map[string][]string{"its": {"tags/a.yaml"}, "below": {"tags/b.yaml"}}, nil
		}}
	res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "new", Prev: "stopped", Changed: map[string][]string{"its": {"tags/a.yaml"}}})
	if err != nil || !res.OK {
		t.Fatalf("%+v %v", res, err)
	}
	for u, want := range map[string]contract.Action{"its": contract.ActionRestart, "below": contract.ActionRestart, "neither": contract.ActionNone} {
		if ua := action(res, u); ua.Action != want || h.run[u] != "new" {
			t.Errorf("%s: %+v, runs %s", u, ua, h.run[u])
		}
	}
}

// Runs names the units that the commit wants and those that run, and says which don't.
func TestRuns(t *testing.T) {
	h := newHost("lift", "new")
	h.run["lift"], h.run["gone"] = "a", "b"
	got, err := (&Reconciler{Host: h, Instance: "dev-1"}).Runs("c")
	if err != nil || len(got) != 3 || got["lift"] != "a" || got["gone"] != "b" {
		t.Errorf("%v %v", got, err)
	}
	if c, ok := got["new"]; !ok || c != "" {
		t.Errorf("one that doesn't run: %v", got)
	}
}

// A unit that can't run the commit of a start, whichever way it fails, goes back to the
// commit it is given for that. Without one it stays down, and one that runs never uses it.
func TestStartGoesBack(t *testing.T) {
	for _, how := range []string{"error", "sick"} {
		start := func(back map[string]string, runs string) (*fakeHost, contract.UnitApply) {
			h := newHost("a", "b")
			h.run["b"] = "new"
			if runs != "" {
				h.run["a"] = runs
			}
			no := func(unit, commit string) error {
				if unit == "a" && commit == "new" {
					return errors.New("not this one")
				}
				return nil
			}
			if how == "error" {
				h.startErr = no
			} else {
				h.healthy = no
			}
			r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: time.Millisecond}
			res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "new", Back: back})
			if err != nil || res.OK {
				t.Fatalf("%s: %+v %v", how, res, err)
			}
			return h, action(res, "a")
		}
		h, ua := start(map[string]string{"a": "old"}, "")
		if h.run["a"] != "old" || ua.OK || !ua.RolledBack || ua.Commit != "old" || ua.Action != contract.ActionStart || !strings.Contains(ua.Error, "not this one") {
			t.Errorf("%s: %+v, runs %v", how, ua, h.run)
		}
		for _, back := range []map[string]string{nil, {"b": "old"}} {
			if h, ua = start(back, ""); h.run["a"] != "" || ua.RolledBack || ua.Commit != "" || strings.Contains(ua.Error, "apply failed") {
				t.Errorf("%s, nothing to go back to: %+v, runs %v", how, ua, h.run)
			}
		}
		if h, ua = start(map[string]string{"a": "old"}, "mine"); h.run["a"] != "mine" || ua.Commit != "mine" {
			t.Errorf("%s, it ran: %+v, runs %v", how, ua, h.run)
		}
	}
}

// Ran knows the commit that a unit ran last, also when it is down, and never one that it
// couldn't run.
func TestRan(t *testing.T) {
	h := newHost("a")
	r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: time.Millisecond}
	apply := func(commit, back string, sick ...string) {
		t.Helper()
		h.healthy = func(_, c string) error {
			for _, s := range sick {
				if c == s {
					return errors.New("sick")
				}
			}
			return nil
		}
		req := contract.ApplyRequest{Commit: commit, Prev: h.run["a"], Changed: map[string][]string{"a": {"units/a/nautilus.yaml"}}}
		if back != "" {
			req.Back = map[string]string{"a": back}
		}
		if _, err := r.Apply(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	want := func(what, commit string, runs bool) {
		t.Helper()
		if got := r.Ran("a"); got != commit || (h.run["a"] != "") != runs {
			t.Errorf("%s: ran %q, want %q; runs %q", what, got, commit, h.run["a"])
		}
	}
	want("nothing yet", "", false)
	apply("1", "", "1")
	want("it never ran", "", false)
	h.startErr = func(_, c string) error { return errors.New("no") }
	apply("1", "0")
	want("it ran before the start", "0", false)
	h.startErr = nil
	apply("2", "0")
	want("it runs", "2", true)
	apply("3", "", "3")
	want("put back", "2", true)
	h.startErr = func(_, c string) error { return errors.New("no") }
	apply("4", "")
	want("down, and not put back either", "2", false)
	apply("5", "")
	want("down before that", "2", false)
	h.startErr = nil
	apply("5", "")
	want("it runs again", "5", true)
	h.sys.Assign = nil
	apply("6", "")
	want("taken off the instance", "", false)
}
