package builder

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

// history is main as m0, m1, ... and what a start knows of it.
type history struct {
	t      *testing.T
	n      int // main's head is m<n>
	reqs   []store.Request
	last   string
	floor  string
	remote Remote
	listNo error
	noMain bool
	wants  func(commit, unit string) bool
	wrote  func(unit, commit string) bool // nil: nobody knows, so what failed is tried again
	log    []string
}

func at(i int) string { return fmt.Sprint("m", i) }

func (h *history) holds(c, old string) bool {
	var a, b int
	if n, _ := fmt.Sscanf(c, "m%d", &a); n != 1 || at(a) != c {
		return false
	}
	if n, _ := fmt.Sscanf(old, "m%d", &b); n != 1 || at(b) != old {
		return false
	}
	return b <= a
}

func (h *history) plan() (StartPlan, error) {
	h.log = nil
	wants := h.wants
	if wants == nil {
		wants = func(string, string) bool { return true }
	}
	return Start{Remote: h.remote, Head: at(h.n), Last: h.last, Floor: h.floor, Holds: h.holds, Wants: wants, Wrote: h.wrote,
		Units:  func(string) ([]string, error) { return []string{"lift", "tank"}, nil },
		Exists: func(c string) bool { return h.holds(at(h.n), c) },
		List:   func() ([]store.Request, error) { return h.reqs, h.listNo },
		Merges: func() ([]Merge, error) {
			if h.noMain {
				return nil, errors.New("main can't be read")
			}
			var ms []Merge
			for i := h.n; i > 0; i-- {
				for _, r := range h.reqs {
					if r.Merge == at(i) {
						ms = append(ms, Merge{ID: r.ID, Commit: at(i)})
					}
				}
			}
			return ms, nil
		},
		Logf: func(f string, a ...any) { h.log = append(h.log, fmt.Sprintf(f, a...)) }}.Plan(context.Background())
}

func (h *history) must() StartPlan {
	h.t.Helper()
	p, err := h.plan()
	if err != nil {
		h.t.Fatal(err)
	}
	return p
}

// done is request r-i, merged as m<i>, and applied on lift and tank.
func done(i int, remote *bool) store.Request {
	r := store.Request{ID: fmt.Sprint("r-", i), Merge: at(i), Base: at(i - 1), State: store.Applied, UpdatedAt: time.Unix(int64(i), 0),
		Apply: &contract.ApplyResult{Commit: at(i), OK: true, Units: []contract.UnitApply{{Unit: "lift", OK: true, Commit: at(i)}, {Unit: "tank", OK: true, Commit: at(i)}}}}
	if remote != nil {
		r.Remote = &store.RemoteGate{MainPushed: *remote, Onto: at(i - 1)}
	}
	return r
}

// half is r when tank couldn't run it and was put back on the commit on.
func half(r store.Request, on string) store.Request {
	r.State = store.ApplyFailed
	r.Apply = &contract.ApplyResult{Commit: r.Merge, Units: []contract.UnitApply{{Unit: "lift", OK: true, Commit: r.Merge}, {Unit: "tank", RolledBack: true, Commit: on, Error: "no"}}}
	return r
}

// nothing is request r-i, merged and never applied.
func nothing(i int) store.Request {
	r := done(i, nil)
	r.State, r.Apply = store.ApplyFailed, &contract.ApplyResult{Commit: r.Merge, Units: []contract.UnitApply{}}
	return r
}

// waiting is request r-i, merged, with its push of main still to come.
func waiting(i int) store.Request {
	r := done(i, &no)
	r.State, r.Apply, r.Decision = store.Applying, nil, &store.Decision{Kind: store.Approve}
	return r
}

func undoes(r store.Request, id string) store.Request { r.RevertOf = store.Reverts(id); return r }

var yes, no = true, false

// asked is a remote whose main is at held.
type asked struct {
	Remote
	held     string // "" with no err: empty
	err      error
	has      func(string) bool
	holdsErr error
	asked    *int
	untold   bool // main went there without its go-ahead
}

func (a asked) HeldHead(ctx context.Context, head string) (string, error) {
	if a.err == nil && a.held == "" {
		return head, nil
	}
	return a.held, a.err
}
func (a asked) Announced(context.Context, string) (bool, error) { return !a.untold, nil }
func (a asked) MainHolds(ctx context.Context, c string) (bool, error) {
	if a.asked != nil {
		*a.asked++
	}
	return a.has != nil && a.has(c), a.holdsErr
}

// Main that somebody put on the server by hand, without its go-ahead, is no push that went
// through: the other instances haven't heard of it, so nothing is noted as pushed.
func TestAMainWithoutItsGoAheadIsNoPush(t *testing.T) {
	for _, untold := range []bool{false, true} {
		h := &history{t: t, n: 3, reqs: []store.Request{done(1, &yes), undoes(done(2, &no), "r-1"), done(3, nil)},
			remote: asked{held: "m3", has: func(string) bool { return true }, untold: untold}}
		if p := h.must(); p.Commit != "m3" || slices.Contains(p.arrived, "r-2") == untold {
			t.Errorf("untold %v: starts on %s, noted as pushed: %v", untold, p.Commit, p.arrived)
		}
	}
}

// A revert that ended while Reef ran without a remote is on the plant, and no push
// carried it. Whatever the remote says, a start with one doesn't bring the undone change
// back: r-1 is it, r-2 undoes it, r-3 came after that, without a remote too.
func TestStartKeepsARevertThatTheRemoteLacks(t *testing.T) {
	down, refused := errors.New("no route"), &RefusedError{Why: "401"}
	moved := &RefusedError{Diverged: true, Why: "someone changed it"}
	has := func(string) bool { return true }
	for _, record := range []*bool{nil, &no} { // approved without a remote, or clicked and then restarted without one
		for _, halfway := range []bool{false, true} {
			for _, c := range []struct {
				what     string
				rem      asked
				last     string
				commit   string
				why      string // "": nobody is told
				along    []string
				wentBack []string
			}{
				{"it has all", asked{held: "m3", has: has}, "", "m3", "", nil, nil},
				{"it has the revert", asked{held: "m2", has: has}, "m3", "m2", "", nil, nil},
				{"behind", asked{held: "m1"}, "m3", "m2", "behind", []string{"r-3"}, []string{"r-3"}},
				{"behind, last unknown", asked{held: "m1"}, "", "m2", "behind", []string{"r-3"}, []string{"r-3"}},
				{"empty", asked{}, "", "m3", "empty", []string{"r-3"}, nil},
				{"it stops answering", asked{holdsErr: down, has: has}, "", "m3", "down", []string{"r-3"}, nil},
				{"down", asked{err: down}, "m3", "m3", "down", []string{"r-3"}, nil},
				{"down, last is the revert", asked{err: down}, "m2", "m2", "down", []string{"r-3"}, []string{"r-3"}},
				{"down, last missing", asked{err: down}, "", "m2", "down", []string{"r-3"}, []string{"r-3"}},
				{"down, last damaged", asked{err: down}, "\x00junk", "m2", "down", []string{"r-3"}, []string{"r-3"}},
				{"down, last is older", asked{err: down}, "m1", "m2", "down", []string{"r-3"}, []string{"r-3"}},
				{"down, last isn't on main", asked{err: down}, "m9", "m2", "down", []string{"r-3"}, []string{"r-3"}},
				{"refused", asked{err: refused}, "m3", "m3", "refused", []string{"r-3"}, nil},
				{"moved by hand", asked{err: moved}, "m3", "m3", "diverged", []string{"r-3"}, nil},
				{"moved by hand, last missing", asked{err: moved}, "", "m2", "diverged", []string{"r-3"}, []string{"r-3"}},
				{"moved by hand, not known", asked{err: moved, has: has, holdsErr: down}, "", "m2", "diverged", []string{"r-3"}, []string{"r-3"}},
				{"moved by hand, and it has the revert", asked{err: moved, has: has}, "m3", "m3", "", nil, nil},
			} {
				name := fmt.Sprintf("%s, record %v, half %v", c.what, record != nil, halfway)
				rv := undoes(done(2, record), "r-1")
				if halfway {
					rv = half(rv, "m1")
				}
				h := &history{t: t, n: 3, reqs: []store.Request{done(1, &yes), rv, done(3, nil)}, last: c.last, remote: c.rem}
				p := h.must()
				if p.Commit != c.commit {
					t.Errorf("%s: starts on %s, want %s (%v)", name, p.Commit, c.commit, h.log)
				}
				if c.why == "" {
					if p.Unpushed != nil || slices.Contains(p.arrived, "r-2") != (record != nil) {
						t.Errorf("%s: %+v, arrived %q", name, p.Unpushed, p.arrived)
					}
					continue
				}
				u := p.Unpushed
				if u == nil || p.arrived != nil || p.why == "" {
					t.Fatalf("%s: nobody is told: %+v", name, p)
				}
				if u.Request != "r-2" || u.Commit != "m2" || u.Why != c.why || !slices.Equal(u.Along, c.along) || !slices.Equal(u.WentBack, c.wentBack) {
					t.Errorf("%s: %+v", name, u)
				}
				if !strings.Contains(strings.Join(h.log, "\n"), "r-2, which is on the plant ("+p.why+"): starting on "+c.commit) {
					t.Errorf("%s: the log: %v", name, h.log)
				}
			}
		}
	}
}

// Which revert counts: the newest on main above the newest merge known as pushed, that a
// unit took. Without one the start is as ever.
func TestStartKeepsOnlySuchARevert(t *testing.T) {
	rv := undoes(done(2, nil), "r-1")
	nobody := half(rv, "m1")
	nobody.Apply.Units = nobody.Apply.Units[1:]
	noResult := rv
	noResult.State, noResult.Apply = store.ApplyFailed, nil
	other := half(rv, "m1")
	other.Apply.Units[0].Commit = "m1"
	unended := rv
	unended.State = store.Applying
	notYet := undoes(done(3, nil), "r-2")
	notYet.State = store.Applying
	for name, c := range map[string]struct {
		reqs   []store.Request
		commit string
	}{
		"a revert":            {[]store.Request{done(1, &yes), rv}, "m2"},
		"of a half":           {[]store.Request{done(1, &yes), half(rv, "m1")}, "m2"},
		"no revert":           {[]store.Request{done(1, &yes), done(2, nil)}, "m1"},
		"pushed":              {[]store.Request{done(1, &yes), undoes(done(2, &yes), "r-1")}, "m1"},
		"one above is pushed": {[]store.Request{done(1, &yes), rv, done(3, &yes)}, "m1"},
		"no unit took it":     {[]store.Request{done(1, &yes), nobody}, "m1"},
		"its unit runs older": {[]store.Request{done(1, &yes), other}, "m1"},
		"no result":           {[]store.Request{done(1, &yes), noResult}, "m1"},
		"not ended":           {[]store.Request{done(1, &yes), unended}, "m1"},
		"not on main":         {[]store.Request{done(1, &yes), undoes(done(9, nil), "r-1")}, "m1"},
		"below one not ended": {[]store.Request{done(1, &yes), rv, notYet}, "m2"},
		"the newest of two":   {[]store.Request{done(1, &yes), rv, undoes(done(3, nil), "r-2")}, "m3"},
	} {
		h := &history{t: t, n: 3, reqs: c.reqs, remote: asked{held: "m1"}}
		if p := h.must(); p.Commit != c.commit || (p.Unpushed != nil) != (c.commit != "m1") {
			t.Errorf("%s: %s, %+v", name, p.Commit, p.Unpushed)
		}
	}
	// What lies below it goes along too, down to what the remote has.
	h := &history{t: t, n: 4, remote: asked{held: "m1"}, reqs: []store.Request{done(1, nil), done(2, nil), undoes(done(3, nil), "r-1"), done(4, nil)}}
	if p := h.must(); p.Commit != "m3" || !slices.Equal(p.Unpushed.Along, []string{"r-4", "r-2"}) || !slices.Equal(p.Unpushed.WentBack, []string{"r-4"}) {
		t.Errorf("below: %s %+v", p.Commit, p.Unpushed)
	}
	// One that no unit ran didn't go back.
	h.reqs[3].State, h.reqs[3].Apply = store.ApplyFailed, nil
	if p := h.must(); len(p.Unpushed.WentBack) != 0 || !slices.Equal(p.Unpushed.Along, []string{"r-4", "r-2"}) {
		t.Errorf("never ran: %+v", p.Unpushed)
	}
	// Main can't be read: it isn't guessed at.
	h.noMain = true
	if p, err := h.plan(); err == nil {
		t.Errorf("it starts on %s", p.Commit)
	}
	h.noMain, h.listNo = false, errors.New("closed")
	if p, err := h.plan(); err == nil {
		t.Errorf("no store, and it starts on %s", p.Commit)
	}
	// A revert that a person sent ahead goes first, and nothing is asked.
	clicked := undoes(done(2, &no), "r-1")
	clicked.State, clicked.Decision = store.Applying, &store.Decision{Kind: store.Approve, ApplyNow: &store.ApplyNow{}}
	n := 0
	h = &history{t: t, n: 3, remote: asked{asked: &n, err: errors.New("asked")}, last: "m3", reqs: []store.Request{done(1, &yes), clicked, undoes(done(3, nil), "r-2")}}
	if p := h.must(); p.Commit != "m2" || p.Unpushed != nil || n != 0 {
		t.Errorf("ahead: %+v", p)
	}
}

// A revert was pushed by hand, and the start that found it there noted that. The next start,
// with the remote down, doesn't go back to before an older merge whose push was stopped.
func TestStartAfterAHandPushAndTheRemoteDown(t *testing.T) {
	for _, record := range []*bool{nil, &no} {
		stopped := done(2, &no)
		stopped.State = store.ApplyFailed
		above, open := done(4, &no), done(5, &no)
		open.State, open.Merge = store.Applying, "m2"
		h := &history{t: t, n: 3, last: "m3", remote: asked{held: "m3", has: func(string) bool { return true }},
			reqs: []store.Request{done(1, &yes), stopped, undoes(done(3, record), "r-1"), above, open}}
		p := h.must()
		if slices.Contains(p.arrived, "r-4") || slices.Contains(p.arrived, "r-5") {
			t.Errorf("record %v: one above it, or on its way, counts as pushed: %v", record != nil, p.arrived)
		}
		h.reqs = h.reqs[:3]
		for i, r := range h.reqs {
			if slices.Contains(p.arrived, r.ID) {
				h.reqs[i].Remote = &store.RemoteGate{MainPushed: true, Onto: r.Remote.Onto}
			}
		}
		h.remote = asked{err: errors.New("down")}
		if p := h.must(); p.Commit != "m3" {
			t.Errorf("record %v: it starts on %s: %v", record != nil, p.Commit, h.log)
		}
	}
}

// A start notes several requests as pushed, in the store's order. The next one, with the
// remote down, takes the newest on main, not the one noted last: that can be the undone change.
func TestStartAfterSeveralArrived(t *testing.T) {
	bad := done(2, &no)
	bad.State = store.ApplyFailed
	rv := undoes(done(3, &no), "r-2")
	for _, reqs := range [][]store.Request{{rv, bad, done(1, &yes)}, {done(1, &yes), bad, rv}} {
		h := &history{t: t, n: 3, last: "m3", reqs: reqs, remote: asked{held: "m3", has: func(string) bool { return true }}}
		p := h.must()
		if len(p.arrived) != 2 {
			t.Fatalf("arrived %v", p.arrived)
		}
		for k, id := range p.arrived {
			for i := range h.reqs {
				if h.reqs[i].ID == id {
					h.reqs[i].Remote, h.reqs[i].UpdatedAt = &store.RemoteGate{MainPushed: true}, time.Unix(int64(100+k), 0)
				}
			}
		}
		h.remote = asked{err: errors.New("down")}
		if p := h.must(); p.Commit != "m3" {
			t.Errorf("starts on %s, noted in the order %v", p.Commit, p.arrived)
		}
	}
}

// Two merges wait for their push, and the older one was saved again since: the start is
// before the older one.
func TestStartIsBeforeTheOldestThatWasNotPushed(t *testing.T) {
	a, b := done(2, &no), done(3, &no)
	a.UpdatedAt = time.Unix(100, 0)
	for _, reqs := range [][]store.Request{{done(1, &yes), a, b}, {b, a, done(1, &yes)}} {
		h := &history{t: t, n: 3, reqs: reqs, remote: asked{err: errors.New("down")}}
		if p := h.must(); p.Commit != "m1" {
			t.Errorf("starts on %s", p.Commit)
		}
	}
}

// A merge that main lost isn't one to start on, or before, wherever the store lists it.
func TestStartLeavesOutWhatMainLost(t *testing.T) {
	for name, c := range map[string]struct {
		lost   *bool
		pushed *bool
		want   string
	}{"pushed": {&yes, &yes, "m3"}, "not pushed": {&no, &no, "m2"}, "the only one not pushed": {&no, &yes, "m3"}} {
		x := done(9, c.lost)
		x.Remote.Onto = "m1"
		for _, reqs := range [][]store.Request{{x, done(3, c.pushed), done(1, &yes)}, {done(1, &yes), done(3, c.pushed), x}} {
			h := &history{t: t, n: 4, reqs: reqs, remote: asked{err: errors.New("down")}}
			s := Start{Head: "m4", Holds: h.holds, Exists: func(string) bool { return true }}
			if got, why := s.fallbackStart(reqs); got != c.want {
				t.Errorf("%s: starts on %s, %s", name, got, why)
			}
		}
	}
}

// Below is only a start that leaves a known last commit.
func TestWhenAStartIsBelowTheLast(t *testing.T) {
	for last, below := range map[string]bool{"": false, "m1": false, "m2": false, "m3": true, "junk": true} {
		h := &history{t: t, n: 3, last: last, reqs: []store.Request{done(1, &yes), done(2, &yes), done(3, &no)}, remote: asked{held: "m2"}}
		if p := h.must(); p.Commit != "m2" || p.Below != below {
			t.Errorf("last %q: on %s, below %v", last, p.Commit, p.Below)
		}
	}
}

// The remote's questions share one time limit.
func TestStartAsksForAWhileOnly(t *testing.T) {
	rem := &askedAt{}
	h := &history{t: t, n: 2, remote: rem, reqs: []store.Request{undoes(done(2, nil), "r-1")}}
	h.must()
	if len(rem.at) != 2 || rem.at[0] != rem.at[1] || time.Until(rem.at[0]) > StartProbe || time.Until(rem.at[0]) < StartProbe-5*time.Second {
		t.Errorf("deadlines %v", rem.at)
	}
}

type askedAt struct {
	Remote
	at []time.Time
}

func (d *askedAt) HeldHead(ctx context.Context, head string) (string, error) {
	x, _ := ctx.Deadline()
	d.at = append(d.at, x)
	return head, nil
}
func (d *askedAt) Announced(context.Context, string) (bool, error) { return true, nil }
func (d *askedAt) MainHolds(ctx context.Context, _ string) (bool, error) {
	x, _ := ctx.Deadline()
	d.at = append(d.at, x)
	return true, nil
}

// ----- a unit that can't run the start's commit -----

// The way back is what the newest merge in the start's commit put the unit back on, while
// that still says what it ran.
func TestWhatAUnitGoesBackTo(t *testing.T) {
	ordinary := half(done(2, &yes), "m1")
	sick := half(done(2, &yes), "m1")
	sick.Apply.Units[1].RolledBack = false // the way back failed too
	nowhere := half(done(2, &yes), "")
	odd := half(done(2, &yes), "x1")
	itself := half(done(2, &yes), "m2")
	newer := half(done(2, &yes), "m3")
	unknown := half(done(2, &yes), "")
	unknown.Apply.Units[1].RolledBack = false
	crashed := done(2, &yes)
	crashed.Apply = nil
	crashed3 := done(3, nil)
	crashed3.Apply = nil
	ended := waiting(3) // one that is still applying is TestTheWayBackFromACutApply's
	ended.State = store.ApplyFailed
	for name, c := range map[string]struct {
		h    history
		back string
	}{
		"no remote":                       {history{n: 2, reqs: []store.Request{done(1, nil), half(done(2, nil), "m1")}}, "m1"},
		"pushed, the remote up":           {history{n: 2, reqs: []store.Request{done(1, &yes), ordinary}, remote: asked{held: "m2"}}, "m1"},
		"pushed, the remote down":         {history{n: 2, reqs: []store.Request{done(1, &yes), ordinary}, remote: asked{err: errors.New("down")}}, "m1"},
		"a revert the remote lacks":       {history{n: 2, reqs: []store.Request{done(1, &yes), half(undoes(done(2, nil), "r-1"), "m1")}, remote: asked{held: "m1"}}, "m1"},
		"a rejection's record on top":     {history{n: 3, reqs: []store.Request{done(1, nil), ordinary}}, "m1"},
		"the remote is behind it":         {history{n: 2, reqs: []store.Request{done(1, &yes), half(done(2, &no), "m0")}, remote: asked{held: "m1"}}, ""},
		"one above it ran everywhere":     {history{n: 3, reqs: []store.Request{done(1, nil), ordinary, done(3, nil)}}, ""},
		"one above it changed nothing":    {history{n: 3, reqs: []store.Request{done(1, nil), ordinary, nothing(3)}}, "m1"},
		"two above it changed nothing":    {history{n: 4, reqs: []store.Request{done(1, nil), ordinary, nothing(3), nothing(4)}}, "m1"},
		"and it all ran before those":     {history{n: 3, reqs: []store.Request{done(1, nil), ordinary, nothing(3)}, last: "m2"}, ""},
		"and it all ran since":            {history{n: 3, reqs: []store.Request{done(1, nil), ordinary, nothing(3)}, last: "m3"}, ""},
		"and last is before it":           {history{n: 3, reqs: []store.Request{done(1, nil), ordinary, nothing(3)}, last: "m1"}, "m1"},
		"a good one between":              {history{n: 4, reqs: []store.Request{done(1, nil), ordinary, done(3, nil), nothing(4)}}, ""},
		"no record above it":              {history{n: 3, reqs: []store.Request{done(1, nil), ordinary, crashed3}}, ""},
		"the push of one above it waits":  {history{n: 3, reqs: []store.Request{done(1, nil), ordinary, waiting(3)}}, "m1"},
		"the pushes of two above it wait": {history{n: 4, reqs: []store.Request{done(1, nil), ordinary, waiting(3), waiting(4)}}, "m1"},
		"one waits, one changed nothing":  {history{n: 4, reqs: []store.Request{done(1, nil), ordinary, nothing(3), waiting(4)}}, "m1"},
		"one waits, and it all ran":       {history{n: 3, reqs: []store.Request{done(1, nil), ordinary, waiting(3)}, last: "m2"}, ""},
		"no result, ended":                {history{n: 3, reqs: []store.Request{done(1, nil), ordinary, ended}}, ""},
		"nothing ever changed":            {history{n: 2, reqs: []store.Request{nothing(1), nothing(2)}, last: "m1"}, ""},
		"it all ran later":                {history{n: 2, reqs: []store.Request{ordinary}, last: "m2"}, ""},
		"it all ran, and a record on top": {history{n: 3, reqs: []store.Request{ordinary}, last: "m2"}, ""},
		"last is before it":               {history{n: 2, reqs: []store.Request{ordinary}, last: "m1"}, "m1"},
		"last is after the start":         {history{n: 3, reqs: []store.Request{ordinary, done(3, &no)}, last: "m3", remote: asked{held: "m2"}}, "m1"},
		"last isn't known":                {history{n: 2, reqs: []store.Request{ordinary}, last: "x"}, "m1"},
		"the way back failed too":         {history{n: 2, reqs: []store.Request{sick}}, "m1"},
		"down, nobody knows what it ran":  {history{n: 2, reqs: []store.Request{unknown}}, ""},
		"on the one that failed":          {history{n: 3, reqs: []store.Request{itself, nothing(3)}}, ""},
		"nowhere":                         {history{n: 2, reqs: []store.Request{nowhere}}, ""},
		"not on main":                     {history{n: 2, reqs: []store.Request{odd}}, ""},
		"the start's own commit":          {history{n: 2, reqs: []store.Request{itself}}, ""},
		"newer than the start":            {history{n: 3, reqs: []store.Request{newer}, remote: asked{held: "m2"}}, ""},
		"no record":                       {history{n: 2, reqs: []store.Request{crashed}}, ""},
		"not here then":                   {history{n: 2, reqs: []store.Request{ordinary}, wants: func(c, u string) bool { return c != "m1" || u != "tank" }}, ""},
		"main can't be read":              {history{n: 2, reqs: []store.Request{ordinary}, noMain: true}, ""},
		"no store, no remote":             {history{n: 2, reqs: []store.Request{ordinary}, listNo: errors.New("closed")}, ""},
	} {
		h := c.h
		h.t = t
		p := h.must()
		if p.Back["tank"] != c.back || p.Back["lift"] != "" {
			t.Errorf("%s: %v, want %q", name, p.Back, c.back)
		}
		// The old version wrote what is saved: the unit starts on it at once.
		asked := ""
		h.wrote = func(u, commit string) bool { asked += u + " " + commit; return true }
		if p := h.must(); len(p.Back) != 0 || p.Stay["tank"] != c.back || p.Stay["lift"] != "" || (asked != "") != (c.back != "") || c.back != "" && asked != "tank m1" {
			t.Errorf("%s: stays %v, back %v, want %q; asked %q", name, p.Stay, p.Back, c.back, asked)
		}
		h.wrote = func(string, string) bool { return false }
		if p := h.must(); p.Stay != nil || p.Back["tank"] != c.back {
			t.Errorf("%s: another version ran since: stays %v, back %v, want %q", name, p.Stay, p.Back, c.back)
		}
		if h.noMain || h.listNo != nil {
			if p.Commit != "m2" || !strings.Contains(strings.Join(h.log, ""), "nothing to go back to") {
				t.Errorf("%s: %s, %v", name, p.Commit, h.log)
			}
		}
	}
	// A commit that main lost (it was reset by hand) is not one to go back to, also when
	// the start's own commit is such a one.
	lost := Start{Head: "m0", Last: "", Holds: func(c, old string) bool { return c != "m0" }, Wants: func(string, string) bool { return true },
		Merges: func() ([]Merge, error) { return []Merge{{ID: "r-2", Commit: "m2"}}, nil }}
	p := StartPlan{Commit: "m2"}
	if lost.back([]store.Request{ordinary}, &p); p.Back != nil {
		t.Errorf("main lost it: %v", p.Back)
	}
}

// start starts a plant of lift and tank, with the real reconciler; bad is what tank can't
// run, by commit, and how: "error" or "sick".
func (h *history) start(bad map[string]string) (*halfUnits, *reconcile.Reconciler, *Builder, *api.InstanceStatus) {
	h.t.Helper()
	u := &halfUnits{units: units{runs: map[string]string{}, got: map[string][]string{}}, bad: bad}
	rec := &reconcile.Reconciler{Host: u, Instance: "dev-1", HealthWait: time.Millisecond}
	p := h.must()
	if p.Below {
		h.last = "" // as cmd's startPlant does
	}
	res, err := rec.Apply(context.Background(), p.Request())
	if err != nil {
		h.t.Fatal(err)
	}
	if res.OK {
		h.last = p.Commit
	}
	b := &Builder{Store: noGet{}, Runs: rec.Runs, Logf: func(f string, a ...any) { h.log = append(h.log, fmt.Sprintf(f, a...)) }}
	b.Started(p, res)
	return u, rec, b, u.status(b, rec)
}

type noGet struct{ store.Store }

func (noGet) Get(string) (store.Request, error) { return store.Request{}, errors.New("none here") }

type halfUnits struct {
	units
	bad map[string]string
}

func (u *halfUnits) System(c string) (*system.System, error) { return u.units.System(c) }
func (u *halfUnits) Start(ctx context.Context, unit, c string) error {
	if unit == "tank" && u.bad[c] == "error" {
		return errors.New("it doesn't start")
	}
	return u.units.Start(ctx, unit, c)
}
func (u *halfUnits) Health(_ context.Context, unit string) error {
	if unit == "tank" && u.bad[u.runs[unit]] == "sick" {
		return errors.New("no scans")
	}
	return nil
}

func (u *halfUnits) status(b *Builder, rec *reconcile.Reconciler) *api.InstanceStatus {
	st := &api.InstanceStatus{}
	for _, unit := range rec.Units() {
		ua, _ := rec.LastApply(unit)
		st.Units = append(st.Units, api.UnitStatus{Unit: unit, Commit: u.runs[unit], LastApply: &ua})
	}
	b.startNews(st)
	return st
}

// A start leaves no unit down that ran before it, and says what runs instead.
func TestAUnitThatCantRunTheStartRunsWhatItRan(t *testing.T) {
	for name, c := range map[string]struct {
		rv     store.Request
		remote Remote
	}{
		"no remote":              {half(undoes(done(2, nil), "r-1"), "m1"), nil},
		"the remote lacks it":    {half(undoes(done(2, nil), "r-1"), "m1"), asked{held: "m1"}},
		"an ordinary one pushed": {half(done(2, &yes), "m1"), asked{held: "m2"}},
	} {
		undone := string(c.rv.RevertOf)
		for _, how := range []string{"error", "sick"} {
			h := &history{t: t, n: 2, reqs: []store.Request{done(1, &yes), c.rv}, remote: c.remote}
			for range 2 { // the second start is as the first
				u, rec, b, st := h.start(map[string]string{"m2": how})
				if !maps.Equal(u.runs, map[string]string{"lift": "m2", "tank": "m1"}) || h.last != "" {
					t.Fatalf("%s, %s: runs %v, last %q", name, how, u.runs, h.last)
				}
				if want := []api.StartFailed{{Unit: "tank", Commit: "m1", Request: "r-2", StillHas: undone}}; !slices.Equal(st.StartFailed, want) {
					t.Errorf("%s, %s: %+v", name, how, st.StartFailed)
				}
				log := strings.Join(h.log, "\n")
				if !strings.Contains(log, "tank can't run m2") || !strings.Contains(log, "tank runs m1, as before the restart") ||
					strings.Contains(log, "still has the change r-1") != (undone != "") {
					t.Errorf("%s, %s: the log: %s", name, how, log)
				}
				// The next change brings it forward, and the start's word is over. It is
				// put back as ever if it can't, and never with what the start had.
				q := contract.ApplyRequest{Commit: "m3", Prev: "m2"}
				if res, _ := rec.Apply(context.Background(), q); !res.OK || u.runs["tank"] != "m3" || u.status(b, rec).StartFailed != nil {
					t.Errorf("%s, %s: then %+v, runs %v", name, how, res, u.runs)
				}
			}
			// It can run it this time.
			u, _, _, st := h.start(nil)
			if u.runs["tank"] != "m2" || slices.Contains(u.got["tank"], "stopped") || h.last != "m2" || st.StartFailed != nil {
				t.Errorf("%s, %s: well again: %v %v", name, how, u.runs, u.got)
			}
			// After that the old result is out of date.
			if u, _, _, st = h.start(map[string]string{"m2": how}); u.runs["tank"] != "" || len(st.StartFailed) != 1 || st.StartFailed[0].Commit != "" || st.StartFailed[0].StillHas != "" {
				t.Errorf("%s, %s: out of date: %v %+v", name, how, u.runs, st.StartFailed)
			}
			if !strings.Contains(strings.Join(h.log, "\n"), "tank is down") {
				t.Errorf("%s, %s: the log: %v", name, how, h.log)
			}
			// The way back fails too.
			h.last = ""
			if u, _, _, st = h.start(map[string]string{"m2": how, "m1": "error"}); u.runs["tank"] != "" || st.StartFailed[0].Commit != "" || st.StartFailed[0].StillHas != "" {
				t.Errorf("%s, %s: neither runs: %v %+v", name, how, u.runs, st.StartFailed)
			}
			if log := strings.Join(h.log, "\n"); !strings.Contains(log, "tank is down: it can't run m1 either") {
				t.Errorf("%s, %s: neither runs, the log: %s", name, how, log)
			}
			// It starts there and isn't well: it is left running and shown as unhealthy, as
			// after any apply that couldn't put a unit back.
			if u, _, _, _ = h.start(map[string]string{"m2": how, "m1": "sick"}); u.runs["tank"] != "m1" || h.last != "" ||
				!strings.Contains(strings.Join(h.log, "\n"), "tank isn't well on m1 either") {
				t.Errorf("%s, %s: sick there too: %v", name, how, u.runs)
			}
		}
	}
	// It runs an older commit than the undone change: it doesn't have that.
	h := &history{t: t, n: 2, reqs: []store.Request{done(1, nil), half(undoes(done(2, nil), "r-1"), "m0")}}
	if _, _, _, st := h.start(map[string]string{"m2": "error"}); len(st.StartFailed) != 1 || st.StartFailed[0].Commit != "m0" || st.StartFailed[0].StillHas != "" {
		t.Errorf("older: %+v", st.StartFailed)
	}
}

// A unit that didn't take a change stays on what it ran, at every start, until a person or the
// next change says otherwise. Not a moment is the failed version on the plant.
func TestAStartDoesNotTryAFailedChangeAgain(t *testing.T) {
	down := half(done(2, nil), "m1")
	down.Apply.Units[1].RolledBack = false
	for name, c := range map[string]struct {
		n    int
		x    store.Request
		more []store.Request
	}{
		"put back":                      {2, half(done(2, nil), "m1"), nil},
		"left down":                     {2, down, nil},
		"a revert":                      {2, half(undoes(done(2, nil), "r-1"), "m1"), nil},
		"one above it changed nothing":  {3, half(done(2, nil), "m1"), []store.Request{nothing(3)}},
		"one above it waits":            {3, half(done(2, nil), "m1"), []store.Request{waiting(3)}},
		"a rejection's record above it": {3, half(done(2, nil), "m1"), nil},
	} {
		h := &history{t: t, n: c.n, reqs: append([]store.Request{done(1, nil), c.x}, c.more...), last: "m1", wrote: func(u, commit string) bool { return u == "tank" && commit == "m1" }}
		head := at(c.n)
		for range 3 {
			u, rec, _, st := h.start(map[string]string{"m2": "error", "m3": "error"})
			if !maps.Equal(u.runs, map[string]string{"lift": head, "tank": "m1"}) || !slices.Equal(u.got["tank"], []string{"stopped", "started"}) || h.last != "m1" {
				t.Errorf("%s: runs %v, tank %v, last %q", name, u.runs, u.got["tank"], h.last)
			}
			ua, _ := rec.LastApply("tank")
			if ua.OK || !ua.NotTried || !ua.RolledBack || ua.Commit != "m1" || rec.Ran("tank") != "m1" {
				t.Errorf("%s: %+v", name, ua)
			}
			if want := []api.StartFailed{{Unit: "tank", Commit: "m1", Request: "r-2", StillHas: string(c.x.RevertOf), NotTried: true}}; !slices.Equal(st.StartFailed, want) {
				t.Errorf("%s: %+v", name, st.StartFailed)
			}
			if log := strings.Join(h.log, "\n"); !strings.Contains(log, "tank didn't take the change r-2 before") || !strings.Contains(log, "tank runs m1, as before the restart") {
				t.Errorf("%s: the log: %s", name, log)
			}
		}
		// The old version doesn't run either: nothing newer is tried instead.
		u, rec, _, st := h.start(map[string]string{"m1": "error"})
		if u.runs["tank"] != "" || h.last != "m1" || len(st.StartFailed) != 1 || st.StartFailed[0].Commit != "" || rec.Ran("tank") != "m1" ||
			!strings.Contains(strings.Join(h.log, "\n"), "tank is down: it can't run m1 either") {
			t.Errorf("%s: neither: runs %v, last %q, %+v, %v", name, u.runs, h.last, st.StartFailed, h.log)
		}
		// Nor when it isn't well there. It is left running, as after any roll-back.
		if u, _, _, _ := h.start(map[string]string{"m1": "sick"}); u.runs["tank"] != "m1" || h.last != "m1" {
			t.Errorf("%s: sick there: runs %v, last %q", name, u.runs, h.last)
		}
	}
	// A unit that is new in the change has no old version: it is tried.
	first := half(done(2, nil), "")
	first.Apply.Units[1].RolledBack = false
	h := &history{t: t, n: 2, reqs: []store.Request{done(1, nil), first}, wrote: func(string, string) bool { return true }}
	if u, _, _, _ := h.start(nil); u.runs["tank"] != "m2" {
		t.Errorf("a new unit: runs %v", u.runs)
	}
	// Above the failed one is one whose apply was cut off: that one is tried.
	cut := done(3, nil)
	cut.State, cut.Apply = store.Applying, nil
	h = &history{t: t, n: 3, reqs: []store.Request{done(1, nil), half(done(2, nil), "m1"), cut}, wrote: func(string, string) bool { return true }}
	if p := h.must(); p.Stay != nil || p.Back["tank"] != "m1" {
		t.Errorf("a newer one was cut off: stays %v, back %v", p.Stay, p.Back)
	}
}

// Whatever ended a request with nothing applied, the unit goes back to what the apply before
// it says: r-2 can't run on the lift, and x comes after it.
func TestAStartGoesBackPastWhatWasNeverApplied(t *testing.T) {
	refuse := &RefusedError{Why: "protected branch"}
	for name, end := range map[string]func(e *orderEnv, fr *fakeRemote, x string){
		"its push is refused": func(e *orderEnv, fr *fakeRemote, x string) { fr.pushMain = refuse },
		"its push is stopped": func(e *orderEnv, fr *fakeRemote, x string) {
			fr.pushMain = errors.New("no network")
			for i := 0; i < 6 && e.get(x).State != store.Applying; i++ {
				e.b.Step(e.ctx)
				e.b.ciDue = map[string]time.Time{}
			}
			e.b.Step(e.ctx)
			_, err := e.b.Stop(e.ctx, x, "ana", api.StopBody{Phase: api.StopPush})
			e.ok(err)
		},
		"it gives up before the apply": func(e *orderEnv, fr *fakeRemote, x string) {
			e.b.Remote, e.b.Store = nil, &failApplying{Store: e.st, n: MaxErrors}
		},
		"it gives up at the apply": func(e *orderEnv, fr *fakeRemote, x string) {
			e.b.Remote = nil
			e.b.Applier = applyFunc(func(contract.ApplyRequest) (contract.ApplyResult, error) { panic("applied") })
			e.b.WS = noDiffAfterMerge{e.ws, x, e}
		},
		"the apply is an error": func(e *orderEnv, fr *fakeRemote, x string) {
			e.b.Remote = nil
			e.b.Applier = applyFunc(func(contract.ApplyRequest) (contract.ApplyResult, error) {
				return contract.ApplyResult{}, errors.New("no system.yaml")
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, fr, _, target := remoteOrder(t)
			good := e.get(target).Merge
			fr.ci = []CIResult{{State: CIPass, Seen: true}}
			e.b.Remote = nil
			e.b.Applier = applyFunc(func(q contract.ApplyRequest) (contract.ApplyResult, error) {
				return contract.ApplyResult{Commit: q.Commit, Units: []contract.UnitApply{{Unit: "lift", RolledBack: true, Commit: good, Error: "sick"}}}, nil
			})
			sick := e.inReview(lift("sick"))
			e.ok(e.approve(sick))
			e.one()
			e.want(sick, store.ApplyFailed)
			fr.remoteMain, _ = e.ws.Head(e.ctx)
			e.b.Remote = fr
			x := e.inReview(map[string]string{"units/lift/programs/x.st": "x"})
			e.ok(e.approve(x))
			end(e, fr, x)
			for i := 0; i < 12 && !e.get(x).State.Terminal(); i++ {
				e.b.Step(e.ctx)
				e.b.mu.Lock()
				e.b.ciDue = map[string]time.Time{}
				e.b.mu.Unlock()
			}
			r := e.want(x, store.ApplyFailed)
			head, _ := e.ws.Head(e.ctx)
			if r.Merge != head || r.Apply == nil || len(r.Apply.Units) != 0 {
				t.Fatalf("%s on %s: %+v", r.Merge, head, r.Apply)
			}
			p, err := Start{Head: head, List: e.st.List, Merges: func() ([]Merge, error) { return e.ws.Merges(e.ctx, "") },
				Holds: e.ws.holds, Wants: func(string, string) bool { return true }, Logf: t.Logf}.Plan(e.ctx)
			e.ok(err)
			if p.Commit != head || !maps.Equal(p.Back, map[string]string{"lift": good}) {
				t.Errorf("starts on %s, back %v, want %s", p.Commit, p.Back, good)
			}
		})
	}
}

type applyFunc func(contract.ApplyRequest) (contract.ApplyResult, error)

func (f applyFunc) Apply(_ context.Context, q contract.ApplyRequest) (contract.ApplyResult, error) {
	return f(q)
}

// noDiffAfterMerge is a git that can't compare commits once id is merged.
type noDiffAfterMerge struct {
	*memWS
	id string
	e  *orderEnv
}

func (w noDiffAfterMerge) Diff(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	if w.e.get(w.id).State == store.Applying {
		return nil, errors.New("git busy")
	}
	return w.memWS.Diff(ctx, from, to)
}

// A unit that goes back to a commit with an undone change says so, whichever request is the
// newest on main, and only while the undoing stands.
func TestWhichUndoneChangeAUnitStillHas(t *testing.T) {
	for name, c := range map[string]struct {
		reqs []store.Request
		want string
	}{
		"an ordinary one on top":   {[]store.Request{done(1, nil), undoes(done(2, nil), "r-1"), half(done(3, nil), "m1")}, "r-1"},
		"one that changed nothing": {[]store.Request{done(1, nil), half(undoes(done(2, nil), "r-1"), "m1"), nothing(3)}, "r-1"},
		"the undoing is undone":    {[]store.Request{done(1, nil), undoes(done(2, nil), "r-1"), half(undoes(done(3, nil), "r-2"), "m1")}, ""},
		"and that is undone too":   {[]store.Request{done(1, nil), undoes(done(2, nil), "r-1"), undoes(done(3, nil), "r-2"), half(undoes(done(4, nil), "r-3"), "m1")}, "r-1"},
		"it has the undoing":       {[]store.Request{done(1, nil), undoes(done(2, nil), "r-1"), half(done(3, nil), "m2")}, ""},
		"it never had the change":  {[]store.Request{done(1, nil), done(2, nil), half(undoes(done(3, nil), "r-2"), "m1")}, ""},
		"only the older of two":    {[]store.Request{done(1, nil), done(2, nil), half(undoes(done(3, nil), "r-2 r-1"), "m1")}, "r-1"},
		"nothing was undone":       {[]store.Request{done(1, nil), half(done(2, nil), "m1")}, ""},
	} {
		n := len(c.reqs)
		h := &history{t: t, n: n, reqs: c.reqs}
		bad := map[string]string{}
		for i := 2; i <= n; i++ {
			bad[at(i)] = "error"
		}
		if name == "it has the undoing" {
			delete(bad, "m2")
		}
		_, _, _, st := h.start(bad)
		if len(st.StartFailed) != 1 || st.StartFailed[0].Commit == "" || st.StartFailed[0].StillHas != c.want {
			t.Errorf("%s: %+v, want %q", name, st.StartFailed, c.want)
		}
		if strings.Contains(strings.Join(h.log, "\n"), "still has the change r-1") != (c.want != "") {
			t.Errorf("%s: the log: %v", name, h.log)
		}
	}
}

// What the units run can't be read: the log doesn't say that one is down.
func TestStartedDoesNotGuessThatAUnitIsDown(t *testing.T) {
	var log []string
	b := &Builder{Store: noGet{}, Logf: func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) },
		Runs: func(string) (map[string]string, error) { return map[string]string{}, errors.New("no system.yaml") }}
	b.Started(StartPlan{Commit: "m2", Back: map[string]string{"tank": "m1"}, since: "the restart"},
		contract.ApplyResult{Commit: "m2", Units: []contract.UnitApply{{Unit: "tank", Error: "no"}}})
	if s := strings.Join(log, "\n"); strings.Contains(s, "down") || !strings.Contains(s, "tank isn't well on m1 either") || !strings.Contains(s, "no system.yaml") {
		t.Errorf("the log: %s", s)
	}
}

// A start that went below the last commit that ran everywhere, with a unit that couldn't
// follow: the next one, with no answer from the remote, doesn't bring back what went off.
func TestTheNextStartDoesNotGoBackUp(t *testing.T) {
	h := &history{t: t, n: 3, last: "m3", remote: asked{held: "m1"},
		reqs: []store.Request{done(1, &yes), half(undoes(done(2, nil), "r-1"), "m1"), done(3, nil)}}
	u, _, _, _ := h.start(map[string]string{"m2": "error"})
	if !maps.Equal(u.runs, map[string]string{"lift": "m2", "tank": "m1"}) || h.last != "" {
		t.Fatalf("runs %v, last %q", u.runs, h.last)
	}
	h.remote = asked{err: errors.New("down")}
	if p := h.must(); p.Commit != "m2" || p.Back["tank"] != "m1" || !slices.Equal(p.Unpushed.WentBack, []string{"r-3"}) {
		t.Errorf("starts on %s, back %v, %+v", p.Commit, p.Back, p.Unpushed)
	}
}

// ----- what people are told -----

// The revert says where it is once per start, GET /instance as long as it holds, and the
// push that takes it to the remote ends that, with a push record on it or without one.
func TestStartedTellsOfTheRevertUntilAPushCarriesIt(t *testing.T) {
	e, fr, ck, target := remoteOrder(t)
	e.b.Remote = nil
	fr.remoteMain, _ = e.ws.Head(e.ctx)
	rv := e.revert(target)
	e.one()
	e.ok(e.approve(rv))
	e.one()
	r := e.want(rv, store.Applied)
	e.b.Remote = fr
	var said []string
	sink := e.b.Sink
	e.b.Sink = sinkFunc(func(id string, n int, ev Event) {
		if id == rv {
			said = append(said, ev.Text)
		}
	})
	s := Start{Remote: fr, List: e.st.List, Merges: func() ([]Merge, error) { return e.ws.Merges(e.ctx, "") },
		Holds: e.ws.holds, Exists: func(string) bool { return true }, Wants: func(string, string) bool { return true }, Logf: t.Logf}
	s.Head, _ = e.ws.Head(e.ctx)
	p, err := s.Plan(e.ctx)
	e.ok(err)
	if p.Commit != r.Merge || p.Unpushed == nil {
		t.Fatalf("%+v", p)
	}
	e.b.Started(p, contract.ApplyResult{OK: true})
	if len(said) != 1 || !strings.Contains(said[0], "The git server doesn't have it (its main is behind)") {
		t.Errorf("said %q", said)
	}
	e.b.Sink = sink
	news := func() *api.UnpushedRevert {
		var st api.InstanceStatus
		e.b.startNews(&st)
		return st.UnpushedRevert
	}
	if v := news(); v == nil || v.Request != rv {
		t.Fatalf("instance: %+v", v)
	}
	// A push of what lies below it isn't it.
	e.b.carried(e.ctx, e.get(target).Merge)
	if news() == nil {
		t.Fatal("a push without it ended the word")
	}
	fr.ci = []CIResult{{State: CIPass, Seen: true}}
	x := e.inReview(map[string]string{"units/lift/programs/x.st": "x"})
	e.ok(e.approve(x))
	for i := 0; i < 8 && !e.get(x).State.Terminal(); i++ {
		if news() == nil {
			t.Fatal("the word ended before the push")
		}
		e.b.Step(e.ctx)
		ck.add(11 * time.Second)
	}
	e.want(x, store.Applied)
	if v := news(); v != nil {
		t.Errorf("after the push: %+v", v)
	}
}

type sinkFunc func(string, int, Event)

func (f sinkFunc) Event(id string, n int, e Event) { f(id, n, e) }

// A revert with a push record that the remote turns out to have is noted as pushed.
func TestStartedNotesARevertThatArrived(t *testing.T) {
	e := aheadCase(t, "checkmain")
	e.ok(e.click(e.rv))
	e.one()
	e.restart(false)
	e.one()
	r := e.want(e.rv, store.Applied)
	if r.Remote == nil || r.Remote.MainPushed {
		t.Fatalf("%+v", r.Remote)
	}
	e.fr.down(nil)
	e.fr.remoteMain = r.Merge // pushed by hand
	e.restart(true)
	if r = e.get(e.rv); !r.Remote.MainPushed || !strings.Contains(r.Remote.Detail, "found there when Reef started") || e.b.unpushed != nil {
		t.Errorf("%+v, %+v", r.Remote, e.b.unpushed)
	}
}

// Units that were running before there was a builder: one that refused the version is told of as at any start, and no
// request is named for it, since none here brought it.
func TestStartedBefore(t *testing.T) {
	var log []string
	b := &Builder{Store: noGet{}, Logf: func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) },
		Runs: func(string) (map[string]string, error) {
			return map[string]string{"tank": "m1", "lift": "m1", "pump": "m2"}, nil
		}}
	at := time.Now()
	req := contract.ApplyRequest{Commit: "m2", Back: map[string]string{"lift": "m1"}, Stay: map[string]string{"tank": "m1"}}
	b.Started(StartedBefore(req), contract.ApplyResult{Commit: "m2", Units: []contract.UnitApply{{Unit: "pump", OK: true, Commit: "m2", At: at},
		{Unit: "tank", Error: "no", Commit: "m1", RolledBack: true, NotTried: true, At: at}, {Unit: "lift", Error: "no", Commit: "m1", RolledBack: true, At: at}}})
	st := api.InstanceStatus{Units: []api.UnitStatus{{Unit: "pump", Commit: "m2", LastApply: &contract.UnitApply{At: at}},
		{Unit: "tank", Commit: "m1", LastApply: &contract.UnitApply{At: at}}, {Unit: "lift", Commit: "m1", LastApply: &contract.UnitApply{At: at}}}}
	b.startNews(&st)
	if len(st.StartFailed) != 2 || st.StartFailed[0].Unit != "tank" || !st.StartFailed[0].NotTried || st.StartFailed[0].Request != "" || st.StartFailed[1].Unit != "lift" {
		t.Errorf("%+v", st.StartFailed)
	}
	if s := strings.Join(log, "\n"); !strings.Contains(s, "tank runs m1, as before that change") {
		t.Errorf("the log: %s", s)
	}
}

// The requests here are from a copy, and a catch-up set m3 since. Whatever the choice goes by, nothing starts below that.
func TestNoStartGoesBelowTheFloor(t *testing.T) {
	away := asked{err: errors.New("no answer")}
	now := undoes(waiting(2), "r-1") // sent onto the plant before its push
	now.Decision.ApplyNow = &store.ApplyNow{}
	for name, c := range map[string]struct {
		reqs   []store.Request
		last   string
		remote Remote
		was    string // without the floor
	}{
		"the newest one known as pushed":     {[]store.Request{done(1, &yes)}, "", away, "m1"},
		"before the oldest that isn't":       {[]store.Request{done(1, &yes), waiting(2)}, "", away, "m1"},
		"a revert on the plant, server away": {[]store.Request{done(1, &yes), undoes(done(2, nil), "r-1")}, "", away, "m2"},
		"the last one that was well":         {[]store.Request{undoes(done(1, nil), "r-0")}, "m2", away, "m2"},
		"a revert sent onto the plant":       {[]store.Request{done(1, &yes), now}, "", away, "m2"},
		"a server that is behind":            {nil, "", asked{held: "m1"}, "m1"},
	} {
		t.Run(name, func(t *testing.T) {
			h := &history{t: t, n: 4, reqs: c.reqs, last: c.last, remote: c.remote}
			if p := h.must(); p.Commit != c.was {
				t.Fatalf("%s without a floor: this isn't the case that it is for", p.Commit)
			}
			h.floor = "m3"
			p := h.must()
			if p.Commit != "m3" {
				t.Errorf("it starts on %s: %q", p.Commit, h.log)
			}
			if p.Unpushed != nil && len(p.Unpushed.WentBack) > 0 {
				t.Errorf("it says that %v went back, and m3 has them", p.Unpushed.WentBack)
			}
		})
	}

	// A version above it is left as it is, and a unit that can't run it goes back no further than the floor.
	h := &history{t: t, n: 4, reqs: []store.Request{done(1, &yes), half(done(4, &yes), "m2")}, remote: asked{held: "m4"}}
	if p := h.must(); p.Commit != "m4" || p.Back["tank"] != "m2" {
		t.Fatalf("%+v: this isn't the case that it is for", p)
	}
	h.floor = "m3"
	if p := h.must(); p.Commit != "m4" || len(p.Back)+len(p.Stay) != 0 {
		t.Errorf("%+v", p)
	}
	h.floor = "m2"
	if p := h.must(); p.Back["tank"] != "m2" {
		t.Errorf("the floor itself: %+v", p)
	}

	// A floor that main hasn't: no start, with a remote and without one.
	for _, r := range []Remote{nil, asked{held: "m4"}, away} {
		h := &history{t: t, n: 4, remote: r, floor: "m5"}
		if p, err := h.plan(); err == nil || !strings.Contains(err.Error(), "Run reef builder catch-up again, with --server-gone if") {
			t.Errorf("%+v %v", p, err)
		}
	}
}
