package reconcile

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/contract"
)

// keepHost is a fakeHost that keeps copies.
type keepHost struct {
	*fakeHost
	tryErr    error
	kept      Kept
	got       []Kept // what each roll-back was given
	well      int
	lost      []string         // each ask for what wasn't taken over
	cut       bool             // Reef ends while it is asked
	staysOnly bool             // it takes all of it over, and a saved value wins over a new initial one
	lostNone  bool             // the version that starts takes all of it over
	gives     bool             // it has something to give back
	givesNot  error            // why that didn't go
	undone    *contract.Undone // what a roll-back says, nil: that all is back
	silent    bool             // it says nothing
	backNone  bool             // it made no copy
}

func (k *keepHost) TryKeep(u string) error {
	k.calls = append(k.calls, "try "+u)
	return k.tryErr
}
func (k *keepHost) StartKeep(ctx context.Context, u, c string, need bool) (Kept, error) {
	if need {
		k.calls = append(k.calls, "need")
	}
	return k.kept, k.Start(ctx, u, c)
}
func (k *keepHost) StartBack(ctx context.Context, u, c string, x Kept) (*contract.Undone, bool, error) {
	k.got = append(k.got, x)
	k.calls = append(k.calls, "back "+u+" "+c)
	k.run[u] = c
	if k.silent {
		return nil, k.backNone, nil
	}
	if k.undone != nil {
		return k.undone, k.backNone, nil
	}
	return &contract.Undone{Back: true}, k.backNone, nil
}
func (k *keepHost) Well(string) { k.well++ }
func (k *keepHost) GiveBack(u, c string, _ Kept) (bool, error) {
	k.calls = append(k.calls, "give back "+u+" "+c)
	return k.gives, k.givesNot
}
func (k *keepHost) Lost(_ context.Context, u, c string, x Kept) (lost, stays *contract.Lost, err error) {
	k.lost = append(k.lost, u+" "+c+" "+x.Copy)
	if k.cut {
		return nil, nil, contract.ErrCutOff
	}
	if k.staysOnly {
		return nil, &contract.Lost{N: 2, Lines: []contract.UndoneLine{{Kind: contract.StaysInit}}}, nil
	}
	if k.lostNone {
		return nil, nil, nil
	}
	return &contract.Lost{N: 1, Lines: []contract.UndoneLine{{Kind: contract.UndoneSubstituteEnded}}}, &contract.Lost{N: 2}, nil
}
func (k *keepHost) Ending() bool { return k.cut && len(k.lost) > 0 }

// Reef ends while the version, which is well, is asked what it didn't take over: no result,
// and nothing is stopped or put back. The next start's result has the answer.
func TestAnEndWhileTheListIsMadeCutsOff(t *testing.T) {
	h, r := keepRig("a")
	h.cut = true
	res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "b", Prev: "a", Changed: restartFiles})
	if !errors.Is(err, contract.ErrCutOff) || res.Units != nil || len(h.got) != 0 || h.run["u"] != "b" {
		t.Fatalf("%+v %v, runs %v, put back %v", res, err, h.run, h.got)
	}
}

func keepRig(run string) (*keepHost, *Reconciler) {
	h := &keepHost{fakeHost: newHost("u"), kept: Kept{Copy: "7"}}
	if run != "" {
		h.run["u"] = run
	}
	h.healthy = func(_, c string) error {
		if c == "bad" {
			return errors.New("sick")
		}
		return nil
	}
	return h, &Reconciler{Host: h, Instance: "dev-1", HealthWait: 1}
}

var restartFiles = map[string][]string{"u": {"nautilus.yaml"}}

func TestARollBackGetsTheCopyOfItsOwnStart(t *testing.T) {
	for _, tc := range []struct {
		name, run string
		req       contract.ApplyRequest
		calls     []string
	}{
		{"a restart", "a", contract.ApplyRequest{Commit: "bad", Prev: "a", Changed: restartFiles},
			[]string{"try u", "stop u", "start u bad", "stop u", "back u a"}},
		{"a start of Reef", "", contract.ApplyRequest{Commit: "bad", Back: map[string]string{"u": "a"}},
			[]string{"need", "start u bad", "stop u", "back u a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, r := keepRig(tc.run)
			res, err := r.Apply(context.Background(), tc.req)
			if err != nil || res.OK || !res.Units[0].RolledBack || res.Units[0].Undone == nil {
				t.Fatalf("%+v %v", res, err)
			}
			if !reflect.DeepEqual(h.calls, tc.calls) || !reflect.DeepEqual(h.got, []Kept{{Copy: "7"}}) || h.well != 0 {
				t.Fatalf("calls %q, given %+v, well %d", h.calls, h.got, h.well)
			}
		})
	}
}

// The result has it in one word when the old values are not back, whatever became of the unit.
func TestTheResultSaysThatTheOldValuesAreNotBack(t *testing.T) {
	others := []contract.UndoneLine{{Kind: contract.UndoneOthers}}
	for name, c := range map[string]struct {
		commit  string
		earlier string // why an earlier put-back wasn't finished
		undone  contract.Undone
		nothing bool // to say of what was undone
		want    bool
	}{
		"it is well": {commit: "b"},
		"it is well, an earlier put-back wasn't finished": {commit: "b", earlier: "no room", want: true},
		"rolled back":                                         {commit: "bad", undone: contract.Undone{Back: true}},
		"rolled back, and not put back":                       {commit: "bad", want: true},
		"rolled back to what was there, another version's":    {commit: "bad", undone: contract.Undone{Back: true, Lines: others}},
		"the same, and that is what an earlier failure left":  {commit: "bad", earlier: "no room", undone: contract.Undone{Back: true, Lines: others}, want: true},
		"rolled back, nothing to say":                         {commit: "bad", nothing: true},
		"rolled back, now all is, and that changed something": {commit: "bad", earlier: "no room", undone: contract.Undone{Back: true, Lines: []contract.UndoneLine{{Kind: contract.UndoneRest}}}},
		"rolled back, now all is":                             {commit: "bad", earlier: "no room", undone: contract.Undone{Back: true}},
	} {
		h, r := keepRig("a")
		h.kept.NotBack, h.undone, h.silent = c.earlier, &c.undone, c.nothing
		res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: c.commit, Prev: "a", Changed: restartFiles})
		if err != nil || res.Units[0].NotBack != c.want || res.Units[0].RolledBack != (c.commit == "bad") {
			t.Errorf("%s: %+v %v", name, res, err)
		}
	}
}

// A start that failed with nothing to go back to gives back what it took: after the stop, which brings what the
// version saved. Not when Reef ends, which says nothing of the version, and not beside a roll-back.
func TestAFailedStartWithNothingToGoBackToGivesBack(t *testing.T) {
	for name, c := range map[string]struct {
		commit string
		fails  error
		calls  []string
	}{
		"it is sick":       {commit: "bad", calls: []string{"start u bad", "stop u", "give back u bad"}},
		"it doesn't start": {commit: "b", fails: errors.New("no port"), calls: []string{"start u b", "give back u b"}},
		"it is well":       {commit: "b", calls: []string{"start u b"}},
	} {
		h, r := keepRig("")
		h.startErr = func(string, string) error { return c.fails }
		for _, h.gives = range []bool{false, true} {
			h.calls = nil
			res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: c.commit})
			if err != nil || !reflect.DeepEqual(h.calls, c.calls) {
				t.Fatalf("%s: %v, calls %q", name, err, h.calls)
			}
			ua := res.Units[0]
			if said := strings.Contains(ua.Error, "are back in their place"); said != (h.gives && !ua.OK) {
				t.Errorf("%s, gives %v: the result says %q", name, h.gives, ua.Error)
			}
			delete(h.run, "u")
		}
	}
	for name, c := range map[string]struct {
		not  error
		kept Kept
		want string
	}{
		"it can't":           {errors.New("no room"), Kept{NotBack: "it is damaged"}, "before this start could not be put back: no room"},
		"an earlier one not": {nil, Kept{NotBack: "it is damaged"}, "before an earlier start that failed could not be put back: it is damaged"},
		"nothing was due":    {nil, Kept{}, ""},
	} {
		h, r := keepRig("")
		h.givesNot, h.kept = c.not, c.kept
		res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "bad"})
		if err != nil {
			t.Fatal(err)
		}
		if e := res.Units[0].Error; e == "" || !strings.HasSuffix(e, c.want) || strings.Contains(e, "put back") != (c.want != "") {
			t.Errorf("%s: the result says %q", name, e)
		}
		if res.Units[0].NotBack != (c.want != "") {
			t.Errorf("%s: %+v", name, res.Units[0])
		}
	}
	h, r := keepRig("")
	over := &endingKeeper{keepHost: h}
	h.healthy = func(string, string) error { over.over = true; return errors.New("not running") }
	r.Host = over
	if _, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "b"}); !errors.Is(err, contract.ErrCutOff) || !reflect.DeepEqual(h.calls, []string{"start u b", "stop u"}) {
		t.Errorf("Reef ends: %v, calls %q", err, h.calls)
	}
}

type endingKeeper struct {
	*keepHost
	over bool
}

func (h *endingKeeper) Ending() bool { return h.over }

// A warm swap has no start, so there is no copy of its own: an old one must not be used.
func TestAFailedWarmSwapPutsNoCopyBack(t *testing.T) {
	h, r := keepRig("a")
	h.activate = func(_, c string) error {
		if c == "a" {
			return errors.New("no way back")
		}
		return nil
	}
	res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "bad", Prev: "a", Changed: map[string][]string{"u": {"p.st"}}})
	if err != nil || !res.Units[0].RolledBack || len(h.got) != 0 || h.run["u"] != "a" {
		t.Fatalf("%+v %v, given %+v", res, err, h.got)
	}
}

func TestNoCopyNoChange(t *testing.T) {
	h, r := keepRig("a")
	h.tryErr = errors.New("no room")
	res, _ := r.Apply(context.Background(), contract.ApplyRequest{Commit: "b", Prev: "a", Changed: restartFiles})
	ua := res.Units[0]
	if ua.OK || !ua.RolledBack || !ua.Untouched || ua.Commit != "a" || !reflect.DeepEqual(h.calls, []string{"try u"}) {
		t.Fatalf("%+v, calls %q", ua, h.calls)
	}
	// A sick unit is replaced all the same, also when it runs what main had: the change may be
	// what cures it. With no room it isn't: neither version could start.
	for _, prev := range []string{"a", "bad"} {
		req := contract.ApplyRequest{Commit: "b", Prev: prev, Changed: restartFiles}
		h, r = keepRig("bad")
		h.tryErr, h.kept = errors.New("it can't be read"), Kept{None: true}
		res, _ = r.Apply(context.Background(), req)
		if ua := res.Units[0]; !ua.OK || !ua.NoCopy || h.well != 1 {
			t.Fatalf("%+v, well %d", ua, h.well)
		}
		h, r = keepRig("bad")
		h.tryErr = fmt.Errorf("%w: full", ErrNoRoom)
		res, _ = r.Apply(context.Background(), req)
		if ua := res.Units[0]; ua.OK || !ua.Untouched || ua.Commit != "bad" || !reflect.DeepEqual(h.calls, []string{"try u"}) {
			t.Fatalf("no room: %+v, calls %q", ua, h.calls)
		}
	}
}

// A roll-back starts the unit whatever the disk takes, and the result says that there is no copy.
func TestARollBackWithoutACopySaysSo(t *testing.T) {
	for _, none := range []bool{false, true} {
		h, r := keepRig("a")
		h.backNone = none
		res, _ := r.Apply(context.Background(), contract.ApplyRequest{Commit: "bad", Prev: "a", Changed: restartFiles})
		if ua := res.Units[0]; ua.OK || !ua.RolledBack || ua.NoCopy != none {
			t.Errorf("none %v: %+v", none, ua)
		}
	}
}

// Without a copy, a start that fails is no start: it isn't said that the unit was started.
func TestAStartThatFailsWasNoStart(t *testing.T) {
	for _, run := range []string{"", "a"} {
		h, r := keepRig(run)
		h.kept = Kept{None: true}
		h.startErr = func(_, c string) error { return errors.New("no export") }
		res, _ := r.Apply(context.Background(), contract.ApplyRequest{Commit: "b", Prev: run, Changed: restartFiles})
		if ua := res.Units[0]; ua.OK || ua.NoCopy {
			t.Errorf("from %q: %+v", run, ua)
		}
	}
}

// A start with nothing to go back to doesn't insist on a copy, and says that there is none.
func TestAStartWithNothingToGoBackTo(t *testing.T) {
	h, r := keepRig("")
	h.kept = Kept{None: true}
	res, _ := r.Apply(context.Background(), contract.ApplyRequest{Commit: "b"})
	if ua := res.Units[0]; !ua.OK || !ua.NoCopy || !reflect.DeepEqual(h.calls, []string{"start u b"}) {
		t.Fatalf("%+v, calls %q", ua, h.calls)
	}
}

// Only a version that is healthy after a start is asked what it didn't take over.
func TestWhoIsAskedWhatWasLost(t *testing.T) {
	h, r := keepRig("a")
	res, _ := r.Apply(context.Background(), contract.ApplyRequest{Commit: "bad", Prev: "a", Changed: restartFiles})
	if res.Units[0].Lost != nil || h.lost != nil {
		t.Fatalf("after a roll-back: %+v, asked %q", res.Units[0], h.lost)
	}
	res, _ = r.Apply(context.Background(), contract.ApplyRequest{Commit: "b", Prev: "a", Changed: restartFiles})
	if ua := res.Units[0]; !ua.OK || ua.Lost == nil || ua.Stays == nil || ua.Stays.N != 2 || !reflect.DeepEqual(h.lost, []string{"u b 7"}) {
		t.Fatalf("%+v, asked %q", ua, h.lost)
	}
}

// Nothing is lost, and a saved value stays: a second apply that finds the unit there says it again.
func TestWhatStaysIsSaidAgain(t *testing.T) {
	h, r := keepRig("a")
	h.staysOnly = true
	first, _ := r.Apply(context.Background(), contract.ApplyRequest{Commit: "b", Prev: "a", Changed: restartFiles})
	again, _ := r.Apply(context.Background(), contract.ApplyRequest{Commit: "b", Prev: "a", Changed: restartFiles})
	for _, res := range []contract.ApplyResult{again, first} {
		ua := res.Units[0]
		if !ua.OK || ua.Lost != nil || ua.Stays == nil || len(ua.Stays.Lines) != 1 || ua.Stays.Lines[0].Kind != contract.StaysInit || len(h.lost) != 1 {
			t.Fatalf("%+v, asked %q", ua, h.lost)
		}
		ua.Stays.Lines[0].Kind = "" // each result has its own
	}
}

// At a start a unit stays on the version that it is said to stay on. The commit isn't tried, no
// other version wrote what is saved, and the outcome isn't OK, so nobody notes that all is well.
func TestAUnitStaysOnTheOldVersionAtAStart(t *testing.T) {
	for old, well := range map[string]bool{"a": true, "bad": false} {
		h, r := keepRig("")
		res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "b", Stay: map[string]string{"u": old}})
		if err != nil || res.OK || len(res.Units) != 1 {
			t.Fatalf("%+v %v", res, err)
		}
		ua := res.Units[0]
		if ua.OK || !ua.NotTried || ua.RolledBack != well || well && ua.Commit != old || h.run["u"] != old || h.well != 0 || len(h.lost) != 0 {
			t.Errorf("%s: %+v, runs %v, well %d, asked %v", old, ua, h.run, h.well, h.lost)
		}
		if !reflect.DeepEqual(h.calls, []string{"stop u", "back u " + old}) || !reflect.DeepEqual(h.got, []Kept{{}}) {
			t.Errorf("%s: calls %q, given %+v", old, h.calls, h.got)
		}
		if r.Ran("u") != old {
			t.Errorf("%s: ran %q", old, r.Ran("u"))
		}
	}
}

// One that runs what it is to stay on isn't touched, and what was said of it stands.
func TestAUnitThatRunsItsStayIsNotTouched(t *testing.T) {
	h, r := keepRig("a")
	stay := contract.ApplyRequest{Commit: "bad", Stay: map[string]string{"u": "a"}}
	res, err := r.Apply(context.Background(), stay)
	if ua := res.Units[0]; err != nil || res.OK || ua.OK || !ua.NotTried || !ua.RolledBack || ua.Commit != "a" || ua.Error == "" || len(h.calls) != 0 {
		t.Errorf("%+v %v, calls %q", res, err, h.calls)
	}
	h, r = keepRig("a")
	was, _ := r.Apply(context.Background(), contract.ApplyRequest{Commit: "bad"})
	h.calls = nil
	if res, _ = r.Apply(context.Background(), stay); was.OK || !reflect.DeepEqual(res, was) || len(h.calls) != 0 || h.run["u"] != "a" {
		t.Errorf("%+v, want %+v; calls %q", res, was, h.calls)
	}
}

// A start that can't have a copy doesn't try the commit, and says so: another start may.
func TestAStartWithoutACopyIsNoTry(t *testing.T) {
	for err, not := range map[error]bool{fmt.Errorf("not started: %w: full", ErrNotCopied): true, errors.New("no"): false} {
		h, r := keepRig("")
		h.startErr = func(_, c string) error { return err }
		res, _ := r.Apply(context.Background(), contract.ApplyRequest{Commit: "b", Back: map[string]string{"u": "a"}})
		if ua := res.Units[0]; ua.OK || !ua.RolledBack || ua.NotTried != not || h.run["u"] != "a" {
			t.Errorf("%v: %+v", err, ua)
		}
	}
}

// releaseHost can release its units.
type releaseHost struct {
	*keepHost
	err error
}

func (h releaseHost) Release(_ context.Context, u string) (Released, error) {
	h.calls = append(h.calls, "release "+u)
	if h.err == nil {
		delete(h.run, u)
	}
	return Released{Values: "x"}, h.err
}

// What became of a release is the unit's last outcome, and a unit in Leave is not stopped by the apply.
func TestRelease(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		err  error
		runs bool
		want contract.UnitApply
	}{
		"released":          {nil, true, contract.UnitApply{Unit: "u", Action: contract.ActionStop, OK: true}},
		"it runs on":        {&NoCopyError{Runs: true, Err: errors.New("full")}, true, contract.UnitApply{Unit: "u", Action: contract.ActionStop, Error: "its saved values can't be copied, so it wasn't stopped and runs on here: full. Once the cause is gone, it takes the builder's next go-ahead to let it go. A restart of reef serve doesn't help: it stops the unit here, which then stays down until its values can be copied", Commit: "a", Untouched: true, RolledBack: true}},
		"down, and no copy": {&NoCopyError{Err: errors.New("full")}, false, contract.UnitApply{Unit: "u", Action: contract.ActionStop, Error: "it was stopped, and its saved values can't be copied: full"}},
	} {
		t.Run(name, func(t *testing.T) {
			run := ""
			if c.runs {
				run = "a"
			}
			k, r := keepRig(run)
			r.Host = releaseHost{k, c.err}
			out, err := r.Release(ctx, "u")
			if err != c.err || out.Values != "x" {
				t.Errorf("%+v %v", out, err)
			}
			got, _ := r.LastApply("u")
			got.At = c.want.At
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("%+v, want %+v", got, c.want)
			}
		})
	}
	k, r := keepRig("a")
	r.Host = releaseHost{k, contract.ErrCutOff}
	if _, err := r.Release(ctx, "u"); !errors.Is(err, contract.ErrCutOff) {
		t.Error(err)
	}
	if ua, ok := r.LastApply("u"); ok {
		t.Errorf("serve ended, and it says %+v", ua)
	}
	r.Instance, k.calls = "another", nil // so that the unit isn't for this one
	res, err := r.Apply(ctx, contract.ApplyRequest{Commit: "b", Leave: map[string]string{"u": "no copy"}})
	if err != nil || res.OK || len(k.calls) != 0 || k.run["u"] != "a" || res.Units[0].Error != "no copy" || !res.Units[0].Untouched || res.Units[0].Commit != "a" {
		t.Errorf("%+v %v, calls %q", res, err, k.calls)
	}
	if res, err = r.Apply(ctx, contract.ApplyRequest{Commit: "b"}); err != nil || !res.OK || k.run["u"] != "" {
		t.Errorf("%+v %v", res, err)
	}
	// One that the version has here gets it, whatever Leave says.
	k, r = keepRig("a")
	if res, err = r.Apply(ctx, contract.ApplyRequest{Commit: "b", Leave: map[string]string{"u": "no copy"}}); err != nil || !res.OK || k.run["u"] != "b" {
		t.Errorf("%+v %v, runs %q", res, err, k.run["u"])
	}
}
