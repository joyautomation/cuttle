package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

type heldRemote struct {
	builder.Remote
	held  string
	err   error
	block bool
}

func (h heldRemote) HeldHead(ctx context.Context, _ string) (string, error) {
	if h.block {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return h.held, h.err
}

type recApplier struct{ got []contract.ApplyRequest }

func (r *recApplier) Apply(_ context.Context, q contract.ApplyRequest) (contract.ApplyResult, error) {
	r.got = append(r.got, q)
	return contract.ApplyResult{OK: true}, nil
}

type cutApplier struct{}

func (cutApplier) Apply(context.Context, contract.ApplyRequest) (contract.ApplyResult, error) {
	return contract.ApplyResult{}, errors.New("cut off")
}

// requestLister is the store as a start reads it.
type requestLister interface {
	List() ([]store.Request, error)
}

type listed struct {
	all []store.Request
	err error
}

func (l listed) List() ([]store.Request, error) { return l.all, l.err }

func noMerges() ([]builder.Merge, error) { return nil, errors.New("main was asked for") }

var everything = func(string) bool { return true }

func req(id, merge, onto string, pushed bool, age time.Duration) store.Request {
	return store.Request{ID: id, Merge: merge, UpdatedAt: time.Now().Add(-age),
		Remote: &store.RemoteGate{MainPushed: pushed, Onto: onto}}
}

// startOf is a start whose main is m0, m1, ... up to head.
func startOf(rem builder.Remote, head string, st requestLister, exists func(string) bool, merges func() ([]builder.Merge, error), logf func(string, ...any)) builder.Start {
	return builder.Start{Remote: rem, Head: head, List: st.List, Merges: merges, Exists: exists, Logf: logf,
		Holds: func(c, old string) bool { return old <= c }, Wants: func(string, string) bool { return true }}
}

func runStart(t *testing.T, rem builder.Remote, head string, st requestLister, exists func(string) bool) (string, string, error) {
	t.Helper()
	ap := &recApplier{}
	var log []string
	_, _, err := startPlant(context.Background(), ap, startOf(rem, head, st, exists, func() ([]builder.Merge, error) { return nil, nil }, func(f string, a ...any) {
		log = append(log, strings.TrimSpace(strings.ReplaceAll(fmt.Sprintf(f, a...), "\n", " ")))
	}))
	if err != nil {
		return "", strings.Join(log, "|"), err
	}
	if len(ap.got) != 1 {
		t.Fatalf("applied %d times", len(ap.got))
	}
	return ap.got[0].Commit, strings.Join(log, "|"), nil
}

// with a remote the plant starts on the commit the remote holds, never
// on local main's unpushed head, and logs both commits when they differ.
func TestStartPlantRemoteAnswers(t *testing.T) {
	st := listed{}
	if c, log, err := runStart(t, nil, "aaa", st, everything); err != nil || c != "aaa" || log != "" {
		t.Fatalf("no remote: %q %q %v", c, log, err)
	}
	if c, log, err := runStart(t, heldRemote{held: "aaa"}, "aaa", st, everything); err != nil || c != "aaa" || log != "" {
		t.Fatalf("remote has it: %q %q %v", c, log, err)
	}
	c, log, err := runStart(t, heldRemote{held: "old"}, "new", st, everything)
	if err != nil || c != "old" || !strings.Contains(log, "new") || !strings.Contains(log, "old") {
		t.Fatalf("remote behind: %q %q %v", c, log, err)
	}
}

// F1: a remote that can't be asked still lets the plant start, but never on
// a merge that isn't known pushed; the log says which case it took and names
// both commits.
func TestStartPlantRemoteDown(t *testing.T) {
	down := heldRemote{err: errors.New("dial tcp: i/o timeout")}
	pushed1 := req("r-1", "m1", "m0", true, 3*time.Hour)
	pushed2 := req("r-2", "m2", "m1", true, 2*time.Hour)
	stuck := req("r-3", "m3", "m2", false, time.Hour)
	later := req("r-4", "m4", "m3", false, 0)

	// A pushed merge and a later unpushed one: the commit before the unpushed.
	c, log, err := runStart(t, down, "m4", listed{all: []store.Request{pushed1, pushed2, stuck, later}}, everything)
	if err != nil || c != "m2" || !strings.Contains(log, "r-3") || !strings.Contains(log, "m4") || !strings.Contains(log, "i/o timeout") {
		t.Fatalf("unpushed: %q %q %v", c, log, err)
	}
	// Only unpushed ones (the first approval after a plant had no remote):
	// before the first, never the unpushed head.
	c, _, err = runStart(t, down, "m3", listed{all: []store.Request{stuck}}, everything)
	if err != nil || c != "m2" {
		t.Fatalf("only unpushed: %q %v", c, err)
	}
	// Stopped or refused (apply-failed, not pushed) is unpushed too.
	af := stuck
	af.State = store.ApplyFailed
	if c, _, err = runStart(t, down, "m3", listed{all: []store.Request{pushed1, af}}, everything); err != nil || c != "m2" {
		t.Fatalf("apply-failed: %q %v", c, err)
	}
	// Everything pushed: the newest pushed merge, by main's order.
	c, log, err = runStart(t, down, "m9", listed{all: []store.Request{pushed2, pushed1}}, everything)
	if err != nil || c != "m2" || !strings.Contains(log, "newest merge recorded as pushed") {
		t.Fatalf("pushed: %q %q %v", c, log, err)
	}
	// Also when an older one was saved again since, whichever the store lists first.
	again1, stuck2 := pushed1, later
	again1.UpdatedAt = time.Now().Add(time.Hour)
	stuck2.UpdatedAt = stuck.UpdatedAt.Add(-time.Hour)
	for _, all := range [][]store.Request{{again1, pushed2}, {pushed2, again1}, {again1, pushed2, stuck, stuck2}, {stuck2, stuck, pushed2, again1}} {
		if c, _, err = runStart(t, down, "m9", listed{all: all}, everything); err != nil || c != "m2" {
			t.Errorf("saved again: %q %v", c, err)
		}
	}
	// No request ever went through the remote: local head, and it says so.
	c, log, err = runStart(t, down, "m0", listed{all: []store.Request{{ID: "r-0", Merge: "m0"}}}, everything)
	if err != nil || c != "m0" || !strings.Contains(log, "no request ever went through the remote") {
		t.Fatalf("none: %q %q %v", c, log, err)
	}
	// A token the remote refused is the same as down.
	refused := heldRemote{err: &builder.RefusedError{Why: "401"}}
	if c, _, err = runStart(t, refused, "m4", listed{all: []store.Request{pushed2, stuck}}, everything); err != nil || c != "m2" {
		t.Fatalf("refused: %q %v", c, err)
	}
}

// F3: a recorded commit the repo doesn't hold is skipped, and the log says
// when nothing usable is left.
func TestStartPlantSkipsCommitsTheRepoLacks(t *testing.T) {
	down := heldRemote{err: errors.New("down")}
	pushed1 := req("r-1", "m1", "m0", true, 3*time.Hour)
	pushed2 := req("r-2", "m2", "m1", true, 2*time.Hour)
	has := func(c string) bool { return c != "m2" }
	c, _, err := runStart(t, down, "m9", listed{all: []store.Request{pushed1, pushed2}}, has)
	if err != nil || c != "m1" {
		t.Fatalf("newest is missing: %q %v", c, err)
	}
	c, log, err := runStart(t, down, "m9", listed{all: []store.Request{pushed1, pushed2}}, func(string) bool { return false })
	if err != nil || c != "m9" || !strings.Contains(log, "LOCAL HEAD") {
		t.Fatalf("none held: %q %q %v", c, log, err)
	}
	// The commit before an unpushed merge that the repo lacks falls through.
	stuck := req("r-3", "m3", "gone", false, time.Hour)
	if c, _, err = runStart(t, down, "m9", listed{all: []store.Request{pushed1, stuck}}, func(c string) bool { return c != "gone" }); err != nil || c != "m1" {
		t.Fatalf("onto missing: %q %v", c, err)
	}
}

// F1: a store that can't be read is an error, never a silent fallback.
func TestStartPlantStoreUnreadable(t *testing.T) {
	ap := &recApplier{}
	_, _, err := startPlant(context.Background(), ap, startOf(heldRemote{err: errors.New("down")}, "m9",
		listed{err: errors.New("closed")}, everything, noMerges, func(string, ...any) {}))
	if err == nil || len(ap.got) != 0 {
		t.Fatalf("started with an unreadable store: %v applies %d", err, len(ap.got))
	}
}

// F4: the start's question to the remote is bounded, so a black-holed
// remote doesn't hold the plant for the git timeout.
func TestStartPlantProbeIsBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("waits out the probe")
	}
	t0 := time.Now()
	c, _, err := runStart(t, heldRemote{block: true}, "m1", listed{}, everything)
	if err != nil || c != "m1" {
		t.Fatalf("%q %v", c, err)
	}
	if d := time.Since(t0); d > builder.StartProbe+5*time.Second || d < builder.StartProbe-time.Second {
		t.Errorf("took %v, the probe is %v", d, builder.StartProbe)
	}
}

// While a revert is on the plant that the remote lacks, the start stays on it, whatever
// the remote says: its commit would bring the bad change back. Once it is pushed the
// start asks the remote again.
func TestStartPlantOnARevertAhead(t *testing.T) {
	bad := req("r-1", "m1", "m0", true, time.Hour)
	rv := req("r-2", "m2", "m1", false, 0)
	rv.State = store.Applying
	rv.Decision = &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{}} // merged, and cut off before it was applied
	at := time.Now()
	on := rv
	on.Decision = &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{AppliedAt: &at}}
	main := func() ([]builder.Merge, error) {
		return []builder.Merge{{ID: "r-2", Commit: "m2"}, {ID: "r-1", Commit: "m1"}}, nil
	}
	start := func(rem builder.Remote, x store.Request, merges func() ([]builder.Merge, error)) (string, error) {
		ap := &recApplier{}
		_, _, err := startPlant(context.Background(), ap, startOf(rem, "m2", listed{all: []store.Request{x, bad}}, everything, merges, func(string, ...any) {}))
		if len(ap.got) == 0 {
			return "", err
		}
		return ap.got[0].Commit, err
	}
	for name, rem := range map[string]builder.Remote{
		"up": heldRemote{held: "m1"}, "down": heldRemote{err: errors.New("down")}, "none": nil,
		"refusing": heldRemote{err: &builder.RefusedError{Why: "401"}}, "moved": heldRemote{err: &builder.RefusedError{Diverged: true}},
	} {
		for _, x := range []store.Request{rv, on} {
			if c, err := start(rem, x, main); err != nil || c != "m2" {
				t.Errorf("%s: %q %v", name, c, err)
			}
		}
	}
	pushed := on
	pushed.Remote = &store.RemoteGate{MainPushed: true, Onto: "m1"}
	if c, err := start(heldRemote{held: "asked"}, pushed, noMerges); err != nil || c != "asked" {
		t.Errorf("pushed: %q %v", c, err)
	}
	if c, err := start(heldRemote{held: "m1"}, on, noMerges); err == nil {
		t.Errorf("main can't be read, and it starts on %q", c)
	}
}

// An older store has none of it, and one that can't be read is never guessed at, also
// when the remote answers.
func TestStartPlantStoreUnreadableAndTheRemoteUp(t *testing.T) {
	if _, _, err := runStart(t, heldRemote{held: "m1"}, "m2", listed{err: errors.New("closed")}, everything); err == nil {
		t.Error("it guesses")
	}
}

// A start that leaves the commit which ran everywhere last forgets it before it applies: a
// crash right after that, or a unit that fails, must not leave it to the next start. The plan
// is still made with it. One that keeps it forgets nothing.
func TestStartPlantForgetsWhatItLeaves(t *testing.T) {
	rv := req("r-2", "m2", "m1", false, 0)
	rv.RevertOf, rv.State = "r-1", store.Applied
	bad := req("r-1", "m1", "m0", true, time.Hour)
	for name, c := range map[string]struct {
		held, last, on string
		forgets        bool
	}{
		"goes below it":  {"m1", "m3", "m2", true},
		"is on it":       {"m1", "m2", "m2", false},
		"goes above it":  {"m1", "m1", "m2", false},
		"nothing to say": {"m1", "", "m2", false},
	} {
		n := 0
		s := startOf(heldRemote{held: c.held}, "m3", listed{all: []store.Request{rv, bad}}, everything,
			func() ([]builder.Merge, error) {
				return []builder.Merge{{ID: "r-2", Commit: "m2"}, {ID: "r-1", Commit: "m1"}}, nil
			}, t.Logf)
		s.Last = c.last
		ap := &recApplier{}
		s.Forget = func() error {
			if n++; len(ap.got) > 0 {
				t.Errorf("%s: it applies first", name)
			}
			return errors.New("disk full") // logged; the plant starts all the same
		}
		if _, _, err := startPlant(context.Background(), ap, s); err != nil || len(ap.got) != 1 || ap.got[0].Commit != c.on || (n == 1) != c.forgets {
			t.Errorf("%s: %v, %+v, forgot %d times", name, err, ap.got, n)
		}
	}
	// Cut off between the two: nothing was applied. The next start gets no answer, and
	// doesn't go back up to what this one left.
	last := "m3"
	start := func(rem builder.Remote, ap contract.Applier) {
		s := startOf(rem, "m3", listed{all: []store.Request{rv, bad}}, everything,
			func() ([]builder.Merge, error) {
				return []builder.Merge{{ID: "r-2", Commit: "m2"}, {ID: "r-1", Commit: "m1"}}, nil
			}, t.Logf)
		s.Last, s.Forget = last, func() error { last = ""; return nil }
		startPlant(context.Background(), ap, s)
	}
	start(heldRemote{held: "m1"}, cutApplier{})
	ap := &recApplier{}
	if start(heldRemote{err: errors.New("down")}, ap); last != "" || len(ap.got) != 1 || ap.got[0].Commit != "m2" {
		t.Errorf("after the cut: last %q, %+v", last, ap.got)
	}
}

// Told to stop while the start still plans: git answers nothing any more, so a commit that is
// above the last good one looks as if it weren't. Nothing is forgotten and nothing applied.
func TestStartPlantToldToStopForgetsNothing(t *testing.T) {
	r := req("r-1", "m2", "m1", true, 0)
	for name, tc := range map[string]struct {
		list store.Request
		late time.Duration // git, which got the signal too, went this long before Cuttle knew
		bad  error
		main bool // main can't be read, so nothing is known to go back to
	}{
		"in the plan":             {list: r},
		"git went first":          {list: r, late: 20 * time.Millisecond},
		"and the plan is no good": {bad: errors.New("closed")},
		"no way back":             {list: r, late: 20 * time.Millisecond, main: true},
	} {
		ctx, stop := context.WithCancel(context.Background())
		end := func() {
			if tc.late > 0 {
				time.AfterFunc(tc.late, stop)
			} else {
				stop()
			}
		}
		s := startOf(heldRemote{held: "m2"}, "m2", listed{all: []store.Request{tc.list}, err: tc.bad}, everything,
			func() ([]builder.Merge, error) { return []builder.Merge{{ID: "r-1", Commit: "m2"}}, nil }, t.Logf)
		s.Last = "m1"
		s.Holds = func(string, string) bool { end(); return false }
		s.Forget = func() error { t.Errorf("%s: it forgets", name); return nil }
		if tc.main {
			s.Last = ""
			s.Merges = func() ([]builder.Merge, error) { end(); return nil, errors.New("git: exit -1") }
		}
		if tc.bad != nil {
			end()
		}
		ap := &recApplier{}
		if _, _, err := startPlant(ctx, ap, s); !errors.Is(err, contract.ErrCutOff) || len(ap.got) != 0 {
			t.Errorf("%s: %v, applied %+v", name, err, ap.got)
		}
		stop()
	}
	// The start apply's own read of system.yaml, before the first unit.
	ctx, stop := context.WithCancel(context.Background())
	s := startOf(heldRemote{held: "m2"}, "m2", listed{all: []store.Request{r}}, everything,
		func() ([]builder.Merge, error) { return []builder.Merge{{ID: "r-1", Commit: "m2"}}, nil }, t.Logf)
	if _, _, err := startPlant(ctx, stoppedApplier(stop), s); !errors.Is(err, contract.ErrCutOff) {
		t.Errorf("in the apply: %v", err)
	}
}

// The same error with nobody stopping Cuttle is a failure: serve says it, and ends with 1.
func TestStartPlantThatFailsIsNoStop(t *testing.T) {
	r := req("r-1", "m2", "m1", true, 0)
	s := startOf(heldRemote{held: "m2"}, "m2", listed{all: []store.Request{r}}, everything,
		func() ([]builder.Merge, error) { return []builder.Merge{{ID: "r-1", Commit: "m2"}}, nil }, t.Logf)
	if _, _, err := startPlant(context.Background(), stoppedApplier(func() {}), s); err == nil || errors.Is(err, contract.ErrCutOff) || !strings.Contains(err.Error(), "system.yaml") {
		t.Errorf("%v", err)
	}
}

type stoppedApplier func()

func (a stoppedApplier) Apply(context.Context, contract.ApplyRequest) (contract.ApplyResult, error) {
	a()
	return contract.ApplyResult{}, errors.New("reading system.yaml")
}
