package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/rollout"
)

const (
	twoBoxes = `"tries":[{"commit":"c","boxes":[{"name":"a","runs":["u"]},{"name":"b"}],"at":"2026-12-31T00:00:00Z"}]`
	atA      = `"stop":{"box":"a","why":"silent","at":"2026-12-31T00:00:00Z"}`
)

// No request is "applied" while its change is on its way from one instance to the next, whatever its result says.
func TestARolloutIsNotApplied(t *testing.T) {
	for name, c := range map[string]struct {
		state, rollout string
		want, service  State
	}{
		"on its way":            {"applied", twoBoxes, RollingOut, Applying},
		"stopped":               {"applied", twoBoxes + "," + atA, Stopped, ApplyFailed},
		"done":                  {"applied", twoBoxes + `,"end":"done"`, Applied, Applied},
		"reverted after a stop": {"applied", twoBoxes + "," + atA + `,"end":"reverted"`, Applied, Applied},
		"the builder's failed":  {"apply-failed", twoBoxes + "," + atA, ApplyFailed, ApplyFailed},
		"not begun":             {"applying", twoBoxes, Applying, Applying},
	} {
		for what, apply := range map[string]string{"all here": `{"ok":true}`, "none here": `{"ok":true,"none_here":true}`, "elsewhere": `{"ok":true,"elsewhere":[{"unit":"u","on":"b"}]}`} {
			var r Request
			if err := json.Unmarshal([]byte(`{"state":"`+c.state+`","apply":`+apply+`,"rollout":{`+c.rollout+`}}`), &r); err != nil {
				t.Fatal(err)
			}
			want, service := c.want, c.service
			if !r.Rollout.Open() { // then the result says it, as without a rollout
				x := r
				x.Rollout = nil
				want, service = x.Shown(), x.ShownV1()
			}
			if r.Shown() != want || r.ShownV1() != service {
				t.Errorf("%s, %s: %s and %s for a service, want %s and %s", name, what, r.Shown(), r.ShownV1(), want, service)
			}
		}
	}
	var none *Rollout
	if none.Open() || none.Stopped() {
		t.Error("a request without one")
	}
}

// Each way to apply-failed stops an open rollout in the same write, and none changes a stop or an end that is there.
func TestAFailedApplyStopsTheRollout(t *testing.T) {
	byHand := &RolloutStop{Stop: rollout.Stop{Box: "b", Why: rollout.ByHand}, By: "ana"}
	for name, c := range map[string]struct {
		to   State
		have *Rollout
		want rollout.Why
		box  string
	}{
		"failed":             {ApplyFailed, &Rollout{}, rollout.OwnFailed, "a"},
		"failed, stopped":    {ApplyFailed, &Rollout{Stop: byHand}, rollout.ByHand, "b"},
		"failed, never sent": {ApplyFailed, &Rollout{End: RolloutNever}, "", ""},
		"went well":          {Applied, &Rollout{}, "", ""},
		"went well, stopped": {Applied, &Rollout{Stop: byHand}, rollout.ByHand, "b"},
		"without one":        {ApplyFailed, nil, "", ""},
		// b has what this one takes out, and the git server has it.
		"failed, goes back": {ApplyFailed, &Rollout{Tries: []RolloutTry{{Commit: "c", Boxes: []rollout.Box{{Name: "a"}, {Name: "b", Back: true}}}}}, "", ""},
	} {
		f := open(t)
		r, err := f.CreateNew(Request{Title: "x", Text: "x", By: "ana", State: Queued})
		if err != nil {
			t.Fatal(err)
		}
		if c.have != nil && c.have.Tries == nil {
			c.have.Tries = []RolloutTry{{Commit: "c", Boxes: []rollout.Box{{Name: "a"}, {Name: "b"}}}}
		}
		for _, s := range []State{Working, Gating, Review, Approved, Applying, c.to} {
			if r, err = f.Transition(r.ID, s, func(x *Request) error {
				switch s {
				case Approved:
					x.Decision = &Decision{Kind: Approve, By: "ana"}
				case Applying:
					x.Rollout, x.Remote = c.have, &RemoteGate{MainPushed: true}
				case c.to:
					x.SetResult(contract.ApplyResult{OK: c.to == Applied})
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		if r, err = f.Get(r.ID); err != nil { // as it is on disk
			t.Fatal(err)
		}
		var why rollout.Why
		box := ""
		if r.Rollout != nil && r.Rollout.Stop != nil {
			why, box = r.Rollout.Stop.Why, r.Rollout.Stop.Box
			if r.Rollout.Stop.At.IsZero() && why == rollout.OwnFailed {
				t.Errorf("%s: no time", name)
			}
		}
		if why != c.want || box != c.box || (r.Rollout == nil) != (c.have == nil) {
			t.Errorf("%s: %+v", name, r.Rollout)
		}
	}
	var damaged = &Rollout{}
	damaged.failed(open(t).Now(), true)
	if !damaged.Stopped() {
		t.Error("one without a try isn't stopped")
	}
}

// Only the instances of the current try count: another try begins at none.
func TestRolloutCount(t *testing.T) {
	o := &Rollout{Has: []string{"a", "gone"}, Tries: []RolloutTry{{Boxes: []rollout.Box{{Name: "old"}}}, {Boxes: []rollout.Box{{Name: "a"}, {Name: "b"}, {Name: "c"}}}}}
	if has, of := o.Count(); has != 1 || of != 3 {
		t.Errorf("%d of %d", has, of)
	}
}

// A revert that was pushed goes on to those that have what it takes out, whatever the builder's own units do.
func TestAFailedRevertGoesOn(t *testing.T) {
	for name, c := range map[string]struct {
		boxes  []rollout.Box
		pushed bool
		stops  bool
	}{
		"another one has it":            {[]rollout.Box{{Name: "a", Back: true}, {Name: "b", Back: true}, {Name: "c"}}, true, false},
		"another one alone":             {[]rollout.Box{{Name: "a"}, {Name: "b", Back: true}}, true, false},
		"its push was stopped":          {[]rollout.Box{{Name: "a", Back: true}, {Name: "b", Back: true}}, false, true},
		"only the builder's own had it": {[]rollout.Box{{Name: "a", Back: true}, {Name: "b"}}, true, true},
		"one instance":                  {[]rollout.Box{{Name: "a", Back: true}}, true, true},
	} {
		o := &Rollout{Tries: []RolloutTry{{Commit: "c", Boxes: c.boxes}}}
		if o.failed(time.Now(), c.pushed); o.Stopped() != c.stops {
			t.Errorf("%s: %+v", name, o.Stop)
		}
	}
}

// Apart from a person's Try again only a push that is made again leaves apply-failed: one that main waits for.
func TestOnlyAnOwedPushLeavesApplyFailed(t *testing.T) {
	for name, c := range map[string]struct {
		spoil func(r *Request)
		ok    bool
	}{
		"pushed again":           {func(*Request) {}, true},
		"it has its result":      {func(r *Request) { r.Apply = &contract.ApplyResult{} }, false},
		"the server has it":      {func(r *Request) { r.Remote.MainPushed = true }, false},
		"without a remote":       {func(r *Request) { r.Remote = nil }, false},
		"its rollout has ended":  {func(r *Request) { r.Rollout.End = RolloutDone }, false},
		"its rollout stands yet": {func(r *Request) { r.Rollout.Stop = &RolloutStop{} }, false},
		"no rollout":             {func(r *Request) { r.Rollout = nil }, false},
	} {
		r := Request{State: ApplyFailed, Apply: &contract.ApplyResult{}, Remote: &RemoteGate{Trouble: "x", Detail: "x"},
			Rollout: &Rollout{Tries: []RolloutTry{{Commit: "c"}}, Stop: &RolloutStop{}}}
		r.PushAgain()
		if r.Remote.Trouble != "" || r.Remote.Detail != "" {
			t.Errorf("%s: %+v", name, r.Remote)
		}
		c.spoil(&r)
		if r.pushedAgain() != c.ok {
			t.Errorf("%s: %v", name, !c.ok)
		}
	}
}
