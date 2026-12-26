package store

import (
	"errors"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// Only ApplyNow of an approval that is there can change without a transition: nothing of
// who approved what, and no decision that isn't an approval.
func TestUpdateApplyNowChangesNothingElse(t *testing.T) {
	f, r := open(t), Request{}
	at := time.Now()
	r.Decision = &Decision{Kind: Approve, By: "ana", At: at, Round: 1, Commit: "c", Tree: "t"}
	ahead := func(x *Request) error { x.Decision.ApplyNow = &ApplyNow{By: "ana"}; return nil }
	put := func(d *Decision) string {
		t.Helper()
		x, err := f.CreateNew(Request{Title: "x", Text: "x", By: "ana", State: Queued, RevertOf: "r-20261212-0001"})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []State{Working, Gating, Review, Approved} {
			if _, err = f.Transition(x.ID, s, func(y *Request) error {
				if s == Approved {
					y.Decision = d
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		return x.ID
	}
	id := put(r.Decision)
	if _, err := f.Update(id, ahead); !errors.Is(err, ErrDecisionChange) {
		t.Errorf("by Update: %v", err)
	}
	if got, err := f.UpdateApplyNow(id, ahead); err != nil || got.Decision.ApplyNow == nil || got.Decision.By != "ana" {
		t.Fatalf("%v", err)
	}
	for what, fn := range map[string]func(*Request){
		"who": func(x *Request) { x.Decision.By = "bo" }, "round": func(x *Request) { x.Decision.Round++ }, "commit": func(x *Request) { x.Decision.Commit = "d" },
		"tree": func(x *Request) { x.Decision.Tree = "d" }, "kind": func(x *Request) { x.Decision.Kind = Reject },
		"override": func(x *Request) { x.Decision.Overrode = &Overrode{Hash: "h"} }, "none": func(x *Request) { x.Decision = nil },
	} {
		if _, err := f.UpdateApplyNow(id, func(x *Request) error { fn(x); return nil }); !errors.Is(err, ErrDecisionChange) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := f.UpdateApplyNow(id, func(x *Request) error { x.State = Applying; return nil }); !errors.Is(err, ErrStateChange) {
		t.Errorf("the state: %v", err)
	}
	// Of a decision that isn't an approval, nothing. No request gets there: it is written past the checks.
	no := put(r.Decision)
	if _, err := f.change(no, func(x *Request) error { x.Decision.Kind = Reject; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.UpdateApplyNow(no, ahead); !errors.Is(err, ErrDecisionChange) {
		t.Errorf("a rejection: %v", err)
	}
	// Only a revert, and only while it is approved or applying.
	var wrong *WrongStateError
	if _, err := f.Update(id, func(x *Request) error { x.RevertOf = ""; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.UpdateApplyNow(id, ahead); !errors.As(err, &wrong) {
		t.Errorf("no revert: %v", err)
	}
	id = put(r.Decision)
	for _, c := range []struct {
		to State
		ok bool
	}{{Applying, true}, {Applied, false}} {
		if _, err := f.Transition(id, c.to, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := f.UpdateApplyNow(id, ahead); (err == nil) != c.ok || err != nil && !errors.As(err, &wrong) {
			t.Errorf("%s: %v", c.to, err)
		}
	}
}

// Once more is a state of its own: it changes none of the others, and a push that gets
// through doesn't end it.
func TestOnceMoreIsItsOwnState(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name            string
		change          func(*Request)
		can, again, was bool // was: ahead
	}{
		{name: "some unit didn't take it", can: true, was: true},
		{name: "every unit did", change: func(r *Request) { r.Apply.OK = true }, was: true},
		{name: "no result", change: func(r *Request) { r.Apply = nil }, was: true},
		{name: "not there yet", change: func(r *Request) { r.Decision.ApplyNow.AppliedAt = nil }},
		{name: "pushed", change: func(r *Request) { r.Remote.MainPushed = true }},
		{name: "sent", change: func(r *Request) { r.Decision.ApplyNow.Again = &Again{} }, again: true, was: true},
		{name: "sent, then pushed", change: func(r *Request) { r.Decision.ApplyNow.Again, r.Remote.MainPushed = &Again{}, true }, again: true},
		{name: "ended", change: func(r *Request) { r.Decision.ApplyNow.Again, r.State = &Again{}, ApplyFailed }},
		{name: "no approval", change: func(r *Request) { r.Decision.ApplyNow.Again, r.Decision.Kind = &Again{}, Reject }},
		{name: "never there", change: func(r *Request) { r.Decision.ApplyNow = &ApplyNow{Again: &Again{}} }},
	} {
		r := Request{State: Applying, Remote: &RemoteGate{}, Apply: &contract.ApplyResult{},
			Decision: &Decision{Kind: Approve, ApplyNow: &ApplyNow{AppliedAt: &now}}}
		if c.change != nil {
			c.change(&r)
		}
		if r.CanApplyAgain() != c.can || r.AppliesAgain() != c.again || r.Ahead() != c.was || c.again && (r.GoesNow() || !r.PlantNext()) {
			t.Errorf("%s: can %v, again %v, ahead %v", c.name, r.CanApplyAgain(), r.AppliesAgain(), r.Ahead())
		}
	}
}

// How far a revert is, by what is saved of it.
func TestHowFarARevertIs(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		state               State
		click, on, pushed   bool
		goes, owed, isAhead bool
	}{
		{state: Approved}, {state: Applying},
		{state: Approved, click: true, goes: true},
		{state: Applying, click: true, goes: true, owed: true},
		{state: Applying, click: true, on: true, owed: true, isAhead: true},
		{state: Applying, click: true, on: true, pushed: true},
		{state: Applying, click: true, pushed: true},
		{state: Applied, click: true, on: true},
		{state: Review, click: true},
	} {
		r := Request{State: c.state, Decision: &Decision{Kind: Approve}}
		if c.click {
			r.Decision.ApplyNow = &ApplyNow{}
		}
		if c.on {
			r.Decision.ApplyNow.AppliedAt = &now
		}
		for range 2 { // with no record of the remote, then with one
			if r.GoesNow() != c.goes || r.PushOwed() != c.owed || r.Ahead() != c.isAhead {
				if r.Remote != nil || !c.pushed {
					t.Errorf("%+v: %v %v %v", c, r.GoesNow(), r.PushOwed(), r.Ahead())
				}
			}
			r.Remote = &RemoteGate{MainPushed: c.pushed}
		}
	}
	if (Request{State: Applying}).PushOwed() {
		t.Error("with no decision")
	}
}

// Try again leaves apply-failed for applying, and nothing else does: only with a person's word.
func TestOnlyAPersonsWordLeavesApplyFailed(t *testing.T) {
	f := open(t)
	x, err := f.CreateNew(Request{Title: "x", Text: "x", By: "ana", State: Queued})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []State{Working, Gating, Review, Approved, Applying, ApplyFailed} {
		if _, err := f.Transition(x.ID, s, func(y *Request) error {
			y.Decision = &Decision{Kind: Approve, By: "ana"}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Transition(x.ID, Applying, nil); !errors.Is(err, ErrNoAgain) {
		t.Errorf("without a word: %v", err)
	}
	got, err := f.Transition(x.ID, Applying, func(y *Request) error { y.Again = &Again{By: "ben"}; return nil })
	if err != nil || !got.AppliesAgain() || !got.PlantNext() || got.GoesNow() || got.PushOwed() || got.Ahead() {
		t.Errorf("%v: %+v", err, got)
	}
}

// A result ends the try, wherever its marker is, and each end has another number.
func TestAResultEndsTheTry(t *testing.T) {
	now := time.Now()
	for _, end := range []func(*Request){func(r *Request) { r.SetResult(contract.ApplyResult{OK: true}) }, (*Request).EndAgain} {
		click := &Decision{Kind: Approve, ApplyNow: &ApplyNow{AppliedAt: &now, Again: &Again{By: "ben"}}}
		r := Request{State: Applying, Again: &Again{By: "ben"}, Results: 3, Decision: click, Apply: &contract.ApplyResult{Commit: "old"}}
		if end(&r); r.AppliesAgain() || r.AgainBy() != nil || r.Results != 4 || click.ApplyNow.Again == nil {
			t.Errorf("%+v", r)
		}
	}
}

func TestWhatCanBeTriedAgain(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Request)
		can    bool
	}{
		"failed":      {func(*Request) {}, true},
		"it is OK":    {func(r *Request) { r.Apply.OK = true }, false},
		"no result":   {func(r *Request) { r.Apply = nil }, false},
		"first apply": {func(r *Request) { r.State = Applying }, false},
		"applied":     {func(r *Request) { r.State = Applied }, false},
		"on its way":  {func(r *Request) { r.State, r.Again = Applying, &Again{} }, false},
		"no approval": {func(r *Request) { r.Decision = nil }, false},
	} {
		r := Request{State: ApplyFailed, Apply: &contract.ApplyResult{}, Decision: &Decision{Kind: Approve}}
		if c.change(&r); r.CanApplyAgain() != c.can {
			t.Errorf("%s: %v", name, r.CanApplyAgain())
		}
	}
}
