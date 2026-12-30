package builder

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// fakePutBack is a plant's side of the choices.
type fakePutBack struct {
	tick     string // SecretName's
	fits     map[string]contract.PutFit
	kept     map[string]PutBack // by unit and request
	used     []string
	became   string // the kind of what became of it
	keepErr  error
	dropErr  error
	onKeep   func()
	initTick string // SecretName's, for its new initial value
}

func (f *fakePutBack) Fits(context.Context, string, string, string, func([]contract.LostList) (int, error)) map[string]contract.PutFit {
	return f.fits
}

func (f *fakePutBack) KeepPutBack(_ context.Context, unit, id string, at time.Time, _ []func([]contract.LostList) (int, error), stays Stays, ticks []string) error {
	if f.keepErr != nil {
		return f.keepErr
	}
	set := f.initTick != "" && stays != nil && reflect.DeepEqual(ticks, []string{f.initTick})
	if !set && !reflect.DeepEqual(ticks, []string{f.tick}) {
		return ErrPutChanged
	}
	if f.kept == nil {
		f.kept = map[string]PutBack{}
	}
	if f.onKeep != nil {
		f.onKeep()
	}
	f.kept[unit+" "+id] = PutBack{Request: id, Approved: at, Unit: unit, Names: []string{"SecretName"}}
	if set {
		f.kept[unit+" "+id] = PutBack{Request: id, Approved: at, Unit: unit, Inits: []string{"SecretName"}}
	}
	return nil
}

func (f *fakePutBack) PutBacks() []PutBack { return slices.Collect(maps.Values(f.kept)) }

func (f *fakePutBack) UsePutBack(unit, id, commit string, _ time.Time) {
	f.used = append(f.used, unit+" "+id+" "+commit)
}

func (f *fakePutBack) PutBackDone(unit, id string, at time.Time) (back, inits map[string][]string, ok bool) {
	p, ok := f.kept[unit+" "+id]
	if !ok || !p.Approved.Equal(at) {
		return nil, nil, false
	}
	return map[string][]string{f.became: slices.Clone(p.Names)}, map[string][]string{f.became: slices.Clone(p.Inits)}, true
}

func (f *fakePutBack) PutBackLines(by map[string][]string) (out []contract.UndoneLine) {
	for _, k := range slices.Sorted(maps.Keys(by)) {
		if len(by[k]) > 0 {
			out = append(out, contract.UndoneLine{Kind: k, Names: by[k]})
		}
	}
	return out
}

func (f *fakePutBack) DropPutBack(unit, id string) error {
	if f.dropErr == nil {
		delete(f.kept, unit+" "+id)
	}
	return f.dropErr
}

// putSetup has a revert in review whose target lost SecretName, which can be put back.
func putSetup(t *testing.T) (e *savedEnv, revert string) {
	e = savedSetup(t)
	e.f.fakePutBack = fakePutBack{tick: "t1", fits: map[string]contract.PutFit{"fit": {Takes: true}}, became: contract.PutDone}
	base, _ := e.ws.Head(e.ctx)
	x := e.onPlant(lift("x"))
	e.result(x, contract.UnitApply{})
	e.f.lists = []contract.LostList{{From: base, To: e.get(x).Merge}}
	e.f.starts("lift", "run-2", e.get(x).Merge)
	revert = e.revert(x)
	for range 4 { // its round, its checks and its saved values
		e.b.Step(e.ctx)
	}
	e.want(revert, store.Review)
	return e, revert
}

func (e *savedEnv) approves(id string, ticks ...string) error {
	r := e.get(id)
	l := r.Latest()
	_, err := e.s.Approve(e.ctx, front, id, api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree, PutBack: ticks})
	return err
}

func TestATickedValueGoesWithTheApproval(t *testing.T) {
	e, r := putSetup(t)
	e.ok(e.approves(r, "t1"))
	k := e.f.kept["lift "+r]
	if d := e.get(r).Decision; !k.Approved.Equal(d.At) || d.At.IsZero() {
		t.Fatalf("kept for %v, approved at %v", k.Approved, d.At)
	}
	other := PutBack{Request: "r-20261225-9999", Approved: k.Approved, Unit: "tank", Names: []string{"Another"}}
	e.f.kept["tank another"] = other
	res, err := e.s.Lost(e.ctx, front, r)
	e.ok(err)
	delete(e.f.kept, "tank another")
	e.b.UsePutBack(r, "c", k.Approved.Add(1))
	if !reflect.DeepEqual(res.Chosen, map[string][]string{"lift": {"SecretName"}}) {
		t.Errorf("the card gets %v", res.Chosen)
	}
	if _, err := e.s.Lost(e.ctx, agent, r); err == nil {
		t.Error("an agent gets it")
	}
	e.one()
	x := e.want(r, store.Applied)
	if want := []string{"lift " + r + " " + x.Merge}; !reflect.DeepEqual(e.f.used, want) {
		t.Errorf("the start follows %v, want %v", e.f.used, want)
	}
	i := slices.IndexFunc(x.Apply.Units, func(u contract.UnitApply) bool { return u.Unit == "lift" })
	if i < 0 {
		t.Fatalf("lift isn't in %+v", x.Apply)
	}
	if want := []contract.UndoneLine{{Kind: contract.PutDone, Names: []string{"SecretName"}}}; !reflect.DeepEqual(x.Apply.Units[i].PutBack, want) {
		t.Errorf("the result says %+v", x.Apply.Units[i])
	}
	e.b.Step(e.ctx)
	if len(e.f.kept) != 0 {
		t.Error("the choice is still there after the result")
	}
	filepath.WalkDir(e.b.State, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), "71.0") {
				t.Errorf("the value is in %s", p)
			}
		}
		return nil
	})
	b, _ := json.Marshal(x)
	head, _ := e.ws.Head(e.ctx)
	for p, f := range e.ws.commits[head].files {
		if strings.Contains(f, "SecretName") || strings.Contains(f, "71.0") {
			t.Errorf("main has it in %s", p)
		}
	}
	if strings.Contains(string(b), "71.0") {
		t.Error("the request has the value")
	}
}

func TestWhatRefusesAnApprovalWithTicks(t *testing.T) {
	for name, c := range map[string]struct {
		do    func(e *savedEnv, r string)
		ticks []string
		says  string
	}{
		"the value changed":      {func(e *savedEnv, r string) { e.f.tick = "t2" }, []string{"t1"}, whyPutChanged},
		"one of two is unknown":  {func(e *savedEnv, r string) {}, []string{"t1", "t0"}, whyPutChanged},
		"an empty one":           {func(e *savedEnv, r string) {}, []string{""}, whyPutChanged},
		"a value without a tick": {func(e *savedEnv, r string) { e.f.tick = "" }, []string{""}, whyPutChanged},
		"it changes in between":  {func(e *savedEnv, r string) { e.f.keepErr = ErrPutChanged }, []string{"t1"}, whyPutChanged},
		"a full disk":            {func(e *savedEnv, r string) { e.f.keepErr = errors.New("no space at /srv") }, []string{"t1"}, whyNotKept},
		"it doesn't fit":         {func(e *savedEnv, r string) { e.fit(r, map[string]contract.PutFit{"fit": {}}) }, []string{"t1"}, whyPutChanged},
		"it is outside its range": {func(e *savedEnv, r string) {
			most := 40.0
			e.fit(r, map[string]contract.PutFit{"fit": {Range: &contract.Range{Max: &most}}})
		}, []string{"t1"}, "the old value of SecretName is outside the range that this revert gives it (at most 40), so it can't be put back. Nothing was approved"},
		"nobody knows if it fits":  {func(e *savedEnv, r string) { e.fit(r, nil) }, []string{"t1"}, whyPutUnknown},
		"the unit runs since then": {func(e *savedEnv, r string) { e.f.starts("lift", "run-3", "c") }, []string{"t1"}, whyPutUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			e, r := putSetup(t)
			c.do(e, r)
			err := e.approves(r, c.ticks...)
			var w *store.WrongStateError
			if !errors.As(err, &w) || w.Why != c.says {
				t.Fatalf("it says %v", err)
			}
			if !e.b.putMu.TryLock() {
				t.Fatal("the lock is still held")
			}
			e.b.putMu.Unlock()
			if x := e.want(r, store.Review); x.Decision != nil || len(e.f.kept) != 0 {
				t.Errorf("something is left: %+v, %v", x.Decision, e.f.kept)
			}
			e.ok(e.approves(r)) // without a tick it works
			e.one()
			if x := e.want(r, store.Applied); len(e.f.used) != 0 || x.Apply.Units[0].PutBack != nil {
				t.Errorf("nothing was ticked, and %v", e.f.used)
			}
		})
	}
}

// fit has the last look at r say so.
func (e *savedEnv) fit(r string, fits map[string]contract.PutFit) {
	e.b.mu.Lock()
	defer e.b.mu.Unlock()
	x := e.b.savedBy[r].units["lift"]
	x.fits = fits
	e.b.savedBy[r].units["lift"] = x
}

func TestWhichValuesHaveATick(t *testing.T) {
	e, r := putSetup(t)
	card := func() string {
		res, err := e.s.Lost(e.ctx, front, r)
		e.ok(err)
		l := res.Reverted["lift"]
		return fmt.Sprintf("%s %v %s", l.Values[0].Tick, l.Values[0].Unfit, l.PutWhy)
	}
	if s := card(); s != "t1 false " {
		t.Errorf("one that fits: %q", s)
	}
	e.fit(r, map[string]contract.PutFit{"fit": {}})
	if s := card(); s != " true " {
		t.Errorf("one that doesn't: %q", s)
	}
	e.fit(r, nil)
	if s := card(); s != " false "+api.PutUnchecked {
		t.Errorf("nobody knows: %q", s)
	}
	e.fit(r, map[string]contract.PutFit{"another": {Takes: true}})
	if s := card(); s != " false "+api.PutUnchecked {
		t.Errorf("nobody knows about this one: %q", s)
	}
	most := 40.0
	outside := map[string]contract.PutFit{"fit": {Range: &contract.Range{Max: &most}}}
	e.fit(r, outside)
	res, err := e.s.Lost(e.ctx, front, r)
	e.ok(err)
	if v := res.Reverted["lift"].Values[0]; v.Tick != "" || v.Unfit || v.Range == nil || v.Range.String() != "at most 40" || res.Reverted["lift"].PutWhy != "" {
		t.Errorf("one outside its range: %+v", v)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), `"t1"`) {
		t.Errorf("its tick is on the card: %s", b)
	}
	e.f.starts("lift", "run-3", "c")
	if s := card(); s != " false "+api.PutChecking {
		t.Errorf("a new run: %q", s)
	}
	e.f.tick = ""
	if s := card(); s != " false " {
		t.Errorf("one that never had one: %q", s)
	}
}

// The old values stand beside what the unit starts from, as long as the look that says so holds.
func TestARevertSaysThatTheUnitStartsFresh(t *testing.T) {
	e, r := putSetup(t)
	fresh := func() bool {
		res, err := e.s.Lost(e.ctx, front, r)
		e.ok(err)
		l := res.Reverted["lift"]
		if len(l.Values) != 1 {
			t.Fatalf("the old value is not there: %+v", l)
		}
		return l.Fresh
	}
	if fresh() {
		t.Error("said of a unit that has something saved")
	}
	e.b.mu.Lock()
	x := e.b.savedBy[r].units["lift"]
	x.check.Fresh = true
	e.b.savedBy[r].units["lift"] = x
	e.b.mu.Unlock()
	if !fresh() {
		t.Error("not said of a unit that has nothing saved")
	}
	e.f.starts("lift", "run-3", "c")
	if fresh() {
		t.Error("said after another run began")
	}
}

func TestOnlyWhatIsOfferedGoesIn(t *testing.T) {
	e := savedSetup(t)
	x := e.inReview(lift("x"))
	var w *store.WrongStateError
	for _, why := range []string{whyPutUnknown, whyPutChanged} { // before its saved values are checked, and after
		if err := e.approves(x, "t1"); !errors.As(err, &w) || w.Why != why || len(e.f.kept) != 0 {
			t.Errorf("a tick that a change doesn't offer: %v, want %q", err, why)
		}
		e.want(x, store.Review)
		e.b.Step(e.ctx)
	}
	if _, err := e.s.Approve(e.ctx, front, "../x", api.ApproveBody{PutBack: []string{"t1"}}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("%v", err)
	}
	e2, r := putSetup(t)
	var stale *store.StaleError
	if _, err := e2.s.Approve(e2.ctx, front, r, api.ApproveBody{Round: 9, PutBack: []string{"t0"}}); !errors.As(err, &stale) {
		t.Errorf("a stale round: %v", err)
	}
	x2 := e2.get(r)
	l := x2.Latest()
	if _, err := e2.s.Approve(e2.ctx, agent, r, api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree, PutBack: []string{"t1"}}); err == nil || len(e2.f.kept) != 0 {
		t.Errorf("an agent: %v", err)
	}
	// Whether a tick is right is no answer to one who gets no values either.
	e2.f.onKeep = func() { t.Error("an agent's choice was kept") }
	said := map[string]bool{}
	for _, tick := range []string{"t1", "t0"} {
		_, err := e2.s.Approve(e2.ctx, agent, r, api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree, PutBack: []string{tick}})
		said[fmt.Sprint(err)] = true
	}
	if len(said) != 1 || said[whyPutChanged] {
		t.Errorf("an agent is told %v", said)
	}
	e2.ok(e2.approves(r)) // no lock is left
}

// The approval itself is refused after its choice was kept: that goes too.
func TestAnApprovalThatFailsKeepsNoChoice(t *testing.T) {
	e, r := putSetup(t)
	e.f.onKeep = func() { e.comment(r, "once more") }
	if err := e.approves(r, "t1"); err == nil || len(e.f.kept) != 0 {
		t.Errorf("%v, kept %v", err, e.f.kept)
	}
	e.want(r, store.Queued)
}

// Its result names no unit, so its activity has the word on what wasn't put back.
func TestAPutBackOfAUnitWithoutAResult(t *testing.T) {
	e, r := putSetup(t)
	e.ok(e.approves(r, "t1"))
	said := ""
	e.b.Sink = sinkFunc(func(_ string, _ int, ev Event) { said += ev.Text })
	e.b.tellPutBack(e.get(r), &contract.ApplyResult{})
	if !strings.Contains(said, "ticked for lift are not in it") || strings.Contains(said, "71.0") {
		t.Errorf("it says %q", said)
	}
}

// Its apply gave up before any unit was tried: the choice goes, and the activity says so once. A
// later try puts nothing back.
func TestAPutBackOfARevertThatGaveUp(t *testing.T) {
	for _, units := range [][]contract.UnitApply{{}, {{Unit: "lift", OK: true}}} {
		e, r := putSetup(t)
		e.ok(e.approves(r, "t1"))
		_, err := e.st.Transition(r, store.Applying, func(x *store.Request) error { x.Merge = "m"; return nil })
		e.ok(err)
		_, err = e.st.Transition(r, store.ApplyFailed, func(x *store.Request) error {
			x.SetResult(contract.ApplyResult{Commit: "m", Units: units})
			return nil
		})
		e.ok(err)
		said := 0
		e.b.Sink = sinkFunc(func(id string, _ int, ev Event) {
			if id == r && strings.Contains(ev.Text, "ticked for lift are not in it") {
				said++
			}
		})
		e.f.dropErr = errors.New("busy")
		e.b.sweepPutBacks()
		if e.f.dropErr = nil; said != 0 {
			t.Error("it says so of a choice that is still there")
		}
		e.b.sweepPutBacks()
		e.b.sweepPutBacks()
		if want := 1 - len(units); said != want || len(e.f.kept) != 0 {
			t.Errorf("%d units in its result: said %d times, kept %v", len(units), said, e.f.kept)
		}
	}
}

// A choice is kept for one approval that has no result yet, however a request left that.
func TestAChoiceGoesWithItsApproval(t *testing.T) {
	at := time.Date(2026, 12, 25, 9, 0, 0, 5, time.UTC)
	yes := func(t time.Time) *store.Decision { return &store.Decision{Kind: store.Approve, At: t} }
	res := &contract.ApplyResult{}
	for name, c := range map[string]struct {
		r    store.Request
		stay bool
	}{
		"approved":                     {store.Request{State: store.Approved, Decision: yes(at)}, true},
		"applying":                     {store.Request{State: store.Applying, Decision: yes(at)}, true},
		"on the plant before a push":   {store.Request{State: store.Applying, Decision: yes(at), Apply: res}, false},
		"applied":                      {store.Request{State: store.Applied, Decision: yes(at), Apply: res}, false},
		"failed":                       {store.Request{State: store.ApplyFailed, Decision: yes(at), Apply: res}, false},
		"back in review":               {store.Request{State: store.Review}, false},
		"back in review, decided":      {store.Request{State: store.Review, Decision: yes(at)}, false},
		"queued again":                 {store.Request{State: store.Queued, Decision: yes(at)}, false},
		"approved once more, unticked": {store.Request{State: store.Approved, Decision: yes(at.Add(time.Nanosecond))}, false},
		"withdrawn":                    {store.Request{State: store.Rejected, Decision: &store.Decision{Kind: store.Reject, At: at}}, false},
		"the approval wasn't saved":    {store.Request{State: store.Review}, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := holdsChoice(c.r, at); got != c.stay {
				t.Errorf("it stays: %v", got)
			}
		})
	}
	e := savedSetup(t)
	e.f.kept = map[string]PutBack{"lift r-20261225-9999": {Request: "r-20261225-9999", Unit: "lift", Approved: at}}
	e.f.dropErr = errors.New("busy")
	e.b.sweepPutBacks()
	if len(e.f.kept) != 1 {
		t.Fatal("this shows nothing")
	}
	e.f.dropErr = nil
	e.b.sweepPutBacks()
	if len(e.f.kept) != 0 {
		t.Error("one of no request stays")
	}
}

func TestWithdrawingOrRejectingDropsTheChoice(t *testing.T) {
	e, r := putSetup(t)
	e.ok(e.approves(r, "t1"))
	if len(e.f.kept) != 1 {
		t.Fatal("nothing is kept, so this shows nothing")
	}
	e.ok(e.click(r, "merge", 1))
	e.want(r, store.Rejected)
	e.one()
	if len(e.f.kept) != 0 || len(e.f.used) != 0 {
		t.Errorf("after the withdrawal: %v, used %v", e.f.kept, e.f.used)
	}
}

func TestWhatTheResultSaysOfAPutBack(t *testing.T) {
	line := func(kind string) []contract.UndoneLine {
		return []contract.UndoneLine{{Kind: kind, Names: []string{"SecretName"}}}
	}
	for name, c := range map[string]struct {
		became string
		u      contract.UnitApply
		want   string
	}{
		"it is in":                    {contract.PutDone, contract.UnitApply{OK: true}, contract.PutDone},
		"rolled back":                 {contract.PutDone, contract.UnitApply{RolledBack: true}, contract.PutUndone},
		"rolled back with the copy":   {contract.PutDone, contract.UnitApply{RolledBack: true, Undone: &contract.Undone{Back: true}}, contract.PutUndone},
		"rolled back without it":      {contract.PutDone, contract.UnitApply{RolledBack: true, Undone: &contract.Undone{}}, contract.PutLeft},
		"taken out without it":        {contract.PutUndone, contract.UnitApply{RolledBack: true, Undone: &contract.Undone{}}, contract.PutUndone},
		"it stays, and no list":       {contract.PutLeft, contract.UnitApply{RolledBack: true}, contract.PutLeft},
		"it changed, and rolled back": {contract.PutChanged, contract.UnitApply{RolledBack: true}, contract.PutChanged},
		"naut refused it":             {contract.PutDone, contract.UnitApply{OK: true, Lost: &contract.Lost{Lines: line(contract.LostType)}}, contract.PutRefused},
		"naut refused another":        {contract.PutDone, contract.UnitApply{OK: true, Lost: &contract.Lost{Lines: []contract.UndoneLine{{Kind: contract.LostType, Names: []string{"SecretName2"}}}}}, contract.PutDone},
		"naut refused a part of it":   {contract.PutDone, contract.UnitApply{OK: true, Lost: &contract.Lost{Lines: []contract.UndoneLine{{Kind: contract.LostGone, Names: []string{"SecretName[2].x"}}}}}, contract.PutRefused},
		"it didn't start":             {contract.PutNoStart, contract.UnitApply{OK: true, Action: contract.ActionNone}, contract.PutNoStart},
	} {
		t.Run(name, func(t *testing.T) {
			e, r := putSetup(t)
			e.f.became = c.became
			e.ok(e.approves(r, "t1"))
			c.u.Unit = "lift"
			units := []contract.UnitApply{{Unit: "tank"}, c.u}
			res := contract.ApplyResult{Units: units}
			e.b.tellPutBack(e.get(r), &res)
			if got := res.Units[1].PutBack; !reflect.DeepEqual(got, line(c.want)) || res.Units[0].PutBack != nil {
				t.Errorf("it says %+v, want %s", res.Units, c.want)
			}
			if units[1].PutBack != nil {
				t.Error("the start's own result changed")
			}
		})
	}
}

// A revert that is put on the plant once more puts nothing back again: its first result has the word.
func TestWhatWasPutBackIsStillSaidAfterAnotherTry(t *testing.T) {
	e, r := putSetup(t)
	e.ok(e.approves(r, "t1"))
	x := e.get(r)
	old := []contract.UndoneLine{{Kind: contract.PutUndone, Names: []string{"SecretName"}}}
	x.State, x.Apply = store.Applying, &contract.ApplyResult{Units: []contract.UnitApply{{Unit: "lift", PutBack: old}}}
	res := contract.ApplyResult{Units: []contract.UnitApply{{Unit: "tank"}, {Unit: "lift", OK: true}}}
	e.b.tellPutBack(x, &res)
	if res.Units[0].PutBack != nil || !reflect.DeepEqual(res.Units[1].PutBack, old) {
		t.Errorf("%+v", res.Units)
	}
}

// The start of Cuttle itself brings an approved revert, or goes on with one it was cut off in.
func TestCuttlesOwnStartFollowsTheChoice(t *testing.T) {
	at := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	yes := &store.Decision{Kind: store.Approve, At: at}
	r := func(id string, s store.State, merge string) store.Request {
		return store.Request{ID: id, State: s, Merge: merge, RevertOf: "x", Decision: yes}
	}
	done := r("done", store.Applying, "m2")
	done.Apply = &contract.ApplyResult{}
	plain := r("plain", store.Applying, "m2") // a new initial value can go in with it
	plain.RevertOf = ""
	var got []string
	s := Start{
		List: func() ([]store.Request, error) {
			return []store.Request{r("same", store.Applying, "m3"), r("within", store.Applying, "m2"), r("later", store.Applying, "m4"),
				r("main", store.Approved, ""), r("waits", store.Approved, ""), r("review", store.Review, "m2"), done, plain}, nil
		},
		Merges:  func() ([]Merge, error) { return []Merge{{ID: "main", Commit: "m1"}}, nil },
		Holds:   func(c, old string) bool { return old <= c },
		PutBack: func(id, commit string, a time.Time) { got = append(got, id+" "+commit+" "+fmt.Sprint(a.Equal(at))) },
		Logf:    func(string, ...any) {},
	}
	s.Follow(StartPlan{Commit: "m3"})
	if want := []string{"same m3 true", "within m3 true", "main m3 true", "plain m3 true"}; !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	s.PutBack = nil
	s.Follow(StartPlan{Commit: "m3"})
}
