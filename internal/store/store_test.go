package store

import (
	"errors"
	"testing"
	"time"
)

func reviewed() Request {
	return Request{
		State: Review,
		Rounds: []Round{
			{N: 1, Questions: []string{"which tag?"}},
			{N: 2, Commit: "c2", Tree: "t2", Gate: []GateStep{{Unit: "u", Step: StepTest, OK: true}}},
		},
	}
}

func TestCheckApprove(t *testing.T) {
	var wrong *WrongStateError
	var stale *StaleError

	r := reviewed()
	if err := r.CheckApprove(2, "c2", "t2", ""); err != nil {
		t.Fatalf("current round refused: %v", err)
	}
	for _, c := range []struct {
		round        int
		commit, tree string
	}{{1, "c2", "t2"}, {2, "c1", "t2"}, {2, "c2", "t1"}, {3, "c2", "t2"}} {
		err := r.CheckApprove(c.round, c.commit, c.tree, "")
		if !errors.As(err, &stale) || stale.Round != 2 || stale.Commit != "c2" || stale.Tree != "t2" {
			t.Errorf("%+v: got %v, want stale with the current round", c, err)
		}
	}

	// A round with no commit, tree or gate can't be approved, even when the
	// reviewer names it exactly.
	for name, mutate := range map[string]func(*Round){
		"no commit": func(l *Round) { l.Commit = "" },
		"no tree":   func(l *Round) { l.Tree = "" },
		"no gate":   func(l *Round) { l.Gate = nil },
	} {
		r := reviewed()
		mutate(r.Latest())
		l := r.Latest()
		if err := r.CheckApprove(l.N, l.Commit, l.Tree, ""); !errors.As(err, &wrong) {
			t.Errorf("%s: got %v, want wrong state", name, err)
		}
	}
	r = reviewed()
	r.Latest().Gate = append(r.Latest().Gate, GateStep{Unit: "u", Step: StepCheck, OK: false})
	if err := r.CheckApprove(2, "c2", "t2", ""); !errors.As(err, &wrong) {
		t.Errorf("failing gate: got %v, want wrong state", err)
	}
	r = reviewed()
	r.Flags = []Flag{{Kind: FlagNoChange, Severity: Red}}
	if err := r.CheckApprove(2, "c2", "t2", ""); !errors.As(err, &wrong) {
		t.Errorf("no-change round: got %v, want wrong state", err)
	}
	if err := (&Request{State: Review}).CheckApprove(0, "", "", ""); !errors.As(err, &wrong) {
		t.Errorf("no rounds: got %v, want wrong state", err)
	}

	// wrong_state wins over stale_round.
	for _, s := range States {
		if s == Review {
			continue
		}
		r := reviewed()
		r.State = s
		if err := r.CheckApprove(1, "old", "old", ""); !errors.As(err, &wrong) {
			t.Errorf("state %s with a stale ref: got %v, want wrong state", s, err)
		}
	}
}

// A revert that breaks links is approved only with the hash of the checks that say so.
func TestCheckApproveOfBrokenLinks(t *testing.T) {
	var wrong *WrongStateError
	var stale *StaleError
	with := func(id string, revert bool) (Request, string) {
		r := reviewed()
		if revert {
			r.RevertOf = Reverts("r-20261209-0001")
		}
		r.Latest().Gate[0].Diagnostics = []Diagnostic{{Severity: SevWarning, ID: id, Message: "scada reads Level"}}
		return r, r.Latest().GateHash()
	}
	r, hash := with(LinksCut, true)
	if err := r.CheckApprove(2, "c2", "t2", hash); err != nil {
		t.Errorf("refused: %v", err)
	}
	if err := r.CheckApprove(2, "c2", "t2", ""); !errors.As(err, &wrong) {
		t.Errorf("without a word about it: %v", err)
	}
	if err := r.CheckApprove(2, "c2", "t2", hash[1:]+"0"); !errors.As(err, &stale) {
		t.Errorf("another hash: %v", err)
	}
	r.Latest().Gate[0].Diagnostics[0].Message += " and Flow"
	if err := r.CheckApprove(2, "c2", "t2", hash); !errors.As(err, &stale) {
		t.Errorf("the hash of the checks before: %v", err)
	}
	for name, c := range map[string]struct {
		id     string
		revert bool
	}{"broken before": {LinksBroken, true}, "no revert": {LinksCut, false}} {
		r, hash := with(c.id, c.revert)
		if err := r.CheckApprove(2, "c2", "t2", ""); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if err := r.CheckApprove(2, "c2", "t2", hash); !errors.As(err, &stale) {
			t.Errorf("%s, accepted although there is nothing to accept: %v", name, err)
		}
	}
}

func TestApprovalRecordsTheDecision(t *testing.T) {
	r := reviewed()
	at := time.Date(2026, 12, 9, 18, 0, 0, 0, time.UTC)
	if err := Approval("admin", at, 2, "c2", "t2", "")(&r); err != nil {
		t.Fatal(err)
	}
	d := r.Decision
	if d == nil || d.Kind != Approve || d.By != "admin" || d.Round != 2 || d.Commit != "c2" || d.Tree != "t2" || !d.At.Equal(at) {
		t.Fatalf("decision %+v", d)
	}
	r = reviewed()
	if err := Approval("admin", at, 1, "c2", "t2", "")(&r); err == nil || r.Decision != nil {
		t.Fatalf("stale approval recorded: %v %+v", err, r.Decision)
	}
}

// Leaving working and gating ends the lease, whichever way it goes.
func TestTransitionEndsLease(t *testing.T) {
	st, err := OpenState(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	r, err := st.CreateNew(Request{Title: "x", Text: "x", By: "admin", State: Queued})
	if err != nil {
		t.Fatal(err)
	}
	lease := func(x *Request) error { x.Lease = &Lease{ID: "l-x", Round: 1}; return nil }
	if r, _ = st.Transition(r.ID, Working, lease); r.Lease == nil {
		t.Fatal("working dropped the lease")
	}
	if r, _ = st.Transition(r.ID, Gating, nil); r.Lease == nil {
		t.Fatal("gating dropped the lease")
	}
	if r, _ = st.Transition(r.ID, Review, nil); r.Lease != nil {
		t.Error("review kept the lease")
	}
}
