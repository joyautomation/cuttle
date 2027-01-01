package builder

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// runEnv has a plan of three steps that runs: step 1 is filed.
func runEnv(t *testing.T) (e *env, s *Service, wish, one string) {
	t.Helper()
	e, s, wish = planEnv(t)
	d, err := s.ApprovePlan(e.ctx, front, wish, api.PlanBody{Round: 1, Steps: threeSteps})
	if err != nil || d.Plan.Now != store.PlanRuns || d.PlanView.States[0] != store.Queued || d.PlanView.Filed[0] == "" || d.PlanView.Filed[1] != "" || d.PlanView.Next != 0 {
		t.Fatalf("%v %+v %+v", err, d.Plan, d.PlanView)
	}
	return e, s, wish, d.Plan.Steps[0].Request
}

// put writes a request as it is, past the store's rules.
func (e *env) put(r store.Request) {
	e.t.Helper()
	r.Normalize()
	b, err := json.Marshal(r)
	if err == nil {
		err = os.WriteFile(filepath.Join(e.b.State, "requests", r.ID+".json"), b, 0o600)
	}
	if err != nil {
		e.t.Fatal(err)
	}
}

// ends puts request id in a state, with f's changes.
func (e *env) ends(id string, st store.State, f func(*store.Request)) {
	r := e.get(id)
	r.State = st
	if f != nil {
		f(&r)
	}
	e.put(r)
}

// look is what the builder's loop does with plans.
func (e *env) look() bool {
	e.t.Helper()
	return e.b.plans(e.all())
}

func (e *env) all() []store.Request {
	e.t.Helper()
	all, err := e.st.List()
	if err != nil {
		e.t.Fatal(err)
	}
	return all
}

func (e *env) steer(s *Service, id string, b api.PlanSteerBody) (api.Detail, error) {
	return s.SteerPlan(e.ctx, front, id, b)
}

func TestAPlanFilesItsStepsByItself(t *testing.T) {
	e, s, id, one := runEnv(t)
	for i := range threeSteps {
		p := e.get(id).Plan
		step := p.Steps[i].Request
		if step == "" || p.Now != store.PlanRuns || len(e.all()) != i+2 {
			t.Fatalf("step %d: %+v, %d requests", i+1, p, len(e.all()))
		}
		for e.step() {
		}
		// It waits for its person, also over another round.
		e.want(step, store.Review)
		if i == 1 {
			e.comment(step, "one more thing")
			for e.step() {
			}
		}
		if len(e.all()) != i+2 {
			t.Fatalf("step %d waits for its approval, and there are %d requests", i+1, len(e.all()))
		}
		e.apply(step)
	}
	d, err := s.Get(e.ctx, front, id)
	if err != nil || d.Plan.Now != store.PlanDone || d.Plan.Why != "" || d.PlanView.Next != 0 || len(e.all()) != 4 {
		t.Errorf("%v %+v %+v", err, d.Plan, d.PlanView)
	}
	// Days later a revert takes step 2 out: the plan isn't done any more, and asks.
	e.put(store.Request{ID: "r-20200101-0001", State: store.Review, RevertOf: store.Reverts(d.Plan.Steps[1].Request), By: "admin"})
	if e.look() || e.get(id).Plan.Now != store.PlanDone {
		t.Errorf("a revert that is only open: %+v", e.get(id).Plan)
	}
	e.put(store.Request{ID: "r-20200101-0001", State: store.Applied, Merge: "n", RevertOf: store.Reverts(d.Plan.Steps[1].Request), By: "admin"})
	if n := len(e.all()); !e.look() || e.look() || len(e.all()) != n || e.get(id).Plan.Now != store.PlanStopped || e.get(id).Plan.Why != "Step 2 was taken out by a revert." {
		t.Errorf("after the revert: %+v", e.get(id).Plan)
	}
	if e.get(one).By != "admin" || e.get(d.Plan.Steps[2].Request).Text != threeSteps[2] {
		t.Error("who filed what")
	}
}

// Each row is an end of step 1, and what a plan that runs does then: nothing by itself.
func TestWhereAPlanStops(t *testing.T) {
	reverted := func(st store.State) func(*env, string) {
		return func(e *env, one string) {
			e.ends(one, store.Applied, func(r *store.Request) { r.Merge = "m" })
			e.put(store.Request{ID: "r-20200101-0001", State: st, Merge: map[bool]string{true: "n"}[st == store.Applied], RevertOf: store.Reverts(one), By: "admin"})
		}
	}
	rolls := func(o store.Rollout) func(*env, string) {
		o.Tries = []store.RolloutTry{{Commit: "m", Boxes: []rollout.Box{{Name: "a"}, {Name: "b"}}}}
		return func(e *env, one string) {
			e.ends(one, store.Applied, func(r *store.Request) { r.Merge, r.Rollout = "m", &o })
		}
	}
	for name, c := range map[string]struct {
		do    func(e *env, one string)
		now   store.PlanNow
		why   string // on the card
		next  int
		again bool
	}{
		"rejected": {func(e *env, one string) { e.ends(one, store.Rejected, nil) }, store.PlanStopped, "Step 1 was rejected.", 1, true},
		"withdrawn": {func(e *env, one string) {
			e.ends(one, store.Rejected, func(r *store.Request) { r.Decision = &store.Decision{Kind: store.Reject, Withdrawn: "x"} })
		}, store.PlanStopped, "Step 1 was withdrawn.", 1, true},
		"failed":       {func(e *env, one string) { e.ends(one, store.Failed, nil) }, store.PlanStopped, "Step 1 failed.", 1, true},
		"apply failed": {func(e *env, one string) { e.ends(one, store.ApplyFailed, func(r *store.Request) { r.Merge = "m" }) }, store.PlanStopped, "Step 1 is on main, and the plant didn't take it.", 0, false},
		"tried again": {func(e *env, one string) {
			e.ends(one, store.Applying, func(r *store.Request) { r.Merge, r.Again = "m", &store.Again{By: "bob"} })
		}, store.PlanStopped, "Step 1 is on main, and the plant didn't take it.", 0, false},
		"reverted":             {reverted(store.Applied), store.PlanStopped, "Step 1 was taken out by a revert.", 1, true},
		"on its way to others": {rolls(store.Rollout{}), store.PlanRuns, "", 0, false},
		"stopped on its way":   {rolls(store.Rollout{Stop: &store.RolloutStop{}}), store.PlanStopped, "Step 1 didn't get to every instance.", 0, false},
		"a revert is open":     {reverted(store.Review), store.PlanRuns, "A revert of step 1 is open. Decide it first.", 0, false},
		"nobody knows whose": {func(e *env, one string) {
			e.ends(one, store.Applied, func(r *store.Request) { r.OfPlan, r.Text = nil, "other words" })
		},
			store.PlanStopped, "Cuttle can't tell whether", 0, false},
	} {
		e, s, id, one := runEnv(t)
		c.do(e, one)
		n := len(e.all())
		if did := e.look(); did != (c.now == store.PlanStopped) || e.look() {
			t.Errorf("%s: did %v, or something twice", name, did)
		}
		d, err := s.Get(e.ctx, front, id)
		if err != nil {
			t.Fatal(err)
		}
		if d.Plan.Now != c.now || len(e.all()) != n || d.PlanView.Next != c.next || d.PlanView.Again != c.again {
			t.Errorf("%s: %+v %+v, %d requests", name, d.Plan, d.PlanView, len(e.all())-n)
		}
		if why := d.Plan.Why + d.PlanView.Why; !strings.Contains(why, c.why) {
			t.Errorf("%s: %q", name, why)
		}
		if ls, _ := s.List(e.ctx, front, api.ListQuery{}); !slices.ContainsFunc(ls.Requests, func(r api.Summary) bool { return r.ID == id && r.PlanNow == c.now }) {
			t.Errorf("%s: the list doesn't say that it's %s", name, c.now)
		}
	}
	// When it has got to all of them, the next step is filed.
	ro, _, wish, first := runEnv(t)
	rolls(store.Rollout{})(ro, first)
	if ro.look() || ro.get(wish).Plan.Steps[1].Request != "" {
		t.Error("a step was filed while the one before was on its way")
	}
	rolls(store.Rollout{End: store.RolloutDone})(ro, first)
	if !ro.look() || ro.get(wish).Plan.Steps[1].Request == "" {
		t.Error("nothing was filed after the last instance had it")
	}
	// The plant takes it at the second try: the plan still waits for a click, and then goes on.
	e, s, id, one := runEnv(t)
	e.ends(one, store.ApplyFailed, func(r *store.Request) { r.Merge = "m" })
	e.look()
	e.ends(one, store.Applied, nil)
	if e.look() || e.get(id).Plan.Steps[1].Request != "" {
		t.Error("it went on by itself")
	}
	if res, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 2}); err != nil || res.Already != "" || e.get(id).Plan.Now != store.PlanRuns || e.get(id).Plan.Why != "" {
		t.Errorf("%v %+v", err, e.get(id).Plan)
	}
	e.ends(e.get(id).Plan.Steps[1].Request, store.Applied, nil)
	if !e.look() || e.get(id).Plan.Steps[2].Request == "" {
		t.Error("after the click it doesn't go on")
	}
}

// A plan that was approved when Cuttle filed nothing by itself waits for its person, and runs from their click on.
func TestAPlanFromBeforeWaitsForAClick(t *testing.T) {
	e, s, id := planEnv(t)
	e.approved(s, id)
	for e.step() {
	}
	if d, _ := s.Get(e.ctx, front, id); e.look() || len(e.all()) != 1 || d.Plan.Now != "" || d.PlanView.Next != 1 {
		t.Fatalf("%d requests, %+v %+v", len(e.all()), d.Plan, d.PlanView)
	}
	if ls, _ := s.List(e.ctx, front, api.ListQuery{}); ls.Requests[0].PlanNow != store.PlanStopped {
		t.Errorf("the list: %q", ls.Requests[0].PlanNow)
	}
	one, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 1})
	if err != nil {
		t.Fatal(err)
	}
	e.ends(one.ID, store.Applied, nil)
	if !e.look() || e.get(id).Plan.Steps[1].Request == "" {
		t.Error("it doesn't run after the click")
	}
}

// Cuttle ends at each point of a filing, and starts again days later.
func TestAPlanOverARestart(t *testing.T) {
	for _, at := range []string{"before the id is saved", "before the request is made", "after it"} {
		e, s, id, one := runEnv(t)
		e.ends(one, store.Applied, nil)
		var want string
		if at != "before the id is saved" {
			want, _ = e.st.NewID()
			if _, err := e.st.Update(id, func(r *store.Request) error { r.Plan.Steps[1].Request = want; return nil }); err != nil {
				t.Fatal(err)
			}
		}
		if at == "after it" {
			if err := e.st.Create(store.Request{ID: want, State: store.Queued, Text: threeSteps[1], By: "admin", OfPlan: &store.OfPlan{Wish: id, Step: 2, Of: 3}}); err != nil {
				t.Fatal(err)
			}
		}
		s, err := NewService(e.st, e.b, "dev-1", nil)
		if err != nil {
			t.Fatal(err)
		}
		late := time.Now().Add(72 * time.Hour)
		s.Now = func() time.Time { return late }
		e.st.Now = s.Now
		if did := e.look(); did != (at != "after it") || e.look() {
			t.Errorf("%s: did %v, or something twice", at, did)
		}
		st := e.get(id).Plan.Steps[1]
		if len(e.all()) != 3 || st.Request == "" || want != "" && st.Request != want || len(st.Earlier) != 0 {
			t.Fatalf("%s: %d requests, %+v", at, len(e.all()), st)
		}
		d, err := s.Get(e.ctx, front, id)
		if filed := late.UTC().Format(time.RFC3339); err != nil || (d.PlanView.Filed[1] == filed) != (at != "after it") {
			t.Errorf("%s: filed at %q", at, d.PlanView.Filed[1])
		}
	}
	// Stopped between the saved id and the request: that is not made.
	e, s, id, one := runEnv(t)
	e.ends(one, store.Applied, nil)
	if _, err := e.st.Update(id, func(r *store.Request) error { r.Plan.Steps[1].Request = "r-20990101-0001"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil {
		t.Fatal(err)
	}
	if e.look() || len(e.all()) != 2 {
		t.Error("a stopped plan filed a step")
	}
	if res, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 2}); err != nil || res.ID != "r-20990101-0001" || e.get(id).Plan.Now != store.PlanRuns {
		t.Errorf("%+v %v", res, err)
	}
}

// After Stop has answered no step is filed, whatever was on its way.
func TestStopAgainstAFiling(t *testing.T) {
	stoppedFirst, filedFirst := 0, 0
	for i := range 40 {
		e, s, id, one := runEnv(t)
		e.ends(one, store.Applied, nil)
		all := e.all()
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 3 {
			wg.Go(func() {
				<-start
				if i%2 == 0 {
					time.Sleep(time.Duration(i) * 20 * time.Microsecond)
				}
				e.b.plans(all)
			})
		}
		close(start)
		if i%2 == 1 {
			time.Sleep(time.Duration(i) * 20 * time.Microsecond)
		}
		if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil {
			t.Fatal(err)
		}
		n := len(e.all())
		wg.Wait()
		e.look()
		if len(e.all()) != n || n > 3 || e.get(id).Plan.Now != store.PlanStopped {
			t.Fatalf("%d requests when the stop had answered, then %d", n, len(e.all()))
		}
		if n == 3 {
			filedFirst++
		} else {
			stoppedFirst++
		}
	}
	t.Logf("stopped first %d times, filed first %d times", stoppedFirst, filedFirst)
}

// The walls of a decision, and an open card hears of each change.
func TestWhoSteersAPlan(t *testing.T) {
	e, s, id, one := runEnv(t)
	stop := api.PlanSteerBody{Do: api.PlanStop}
	saved := [2][]authz.Kind{onCard, decides}
	t.Cleanup(func() { onCard, decides = saved[0], saved[1] })
	open := []authz.Kind{authz.Front, authz.Unit, authz.Agent, authz.Service, authz.Twin}
	for _, w := range [][2][]authz.Kind{saved, {open, saved[1]}, {saved[0], open}} {
		onCard, decides = w[0], w[1]
		for _, c := range []api.Caller{unitPage, agentOf("admin", "laptop"), {From: authz.Service, Service: "reef"}, {From: authz.Twin, User: "admin"}} {
			if _, err := s.SteerPlan(e.ctx, c, id, stop); err == nil {
				t.Errorf("%s got through", c.From)
			}
		}
	}
	onCard, decides = saved[0], saved[1]
	if _, err := s.SteerPlan(e.ctx, api.Caller{From: authz.Front}, id, stop); code(err) != api.CodeUnauthenticated {
		t.Errorf("nobody: %v", err)
	}
	if _, err := s.SteerPlan(e.ctx, front, one, stop); code(err) != api.CodeWrongState {
		t.Errorf("a request without a plan: %v", err)
	}
	if _, err := s.SteerPlan(e.ctx, front, "../x", stop); err == nil {
		t.Error("a bad id")
	}
	if e.get(id).Plan.Now != store.PlanRuns {
		t.Fatal("a refused stop stopped it")
	}
	was := len(s.hub.hist)
	if _, err := s.SteerPlan(e.ctx, front, id, stop); err != nil {
		t.Fatal(err)
	}
	if h := s.hub.hist[was:]; len(h) != 1 || h[0].State == nil || h[0].State.ID != id || h[0].State.State != store.Planned {
		t.Errorf("events %+v", h)
	}
}

func TestStoppedPlanGoesOn(t *testing.T) {
	e, s, id, one := runEnv(t)
	bob := api.Caller{User: "bob", From: authz.Front}
	if _, err := s.SteerPlan(e.ctx, bob, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil { // anybody may stop it
		t.Fatal(err)
	}
	if d, _ := s.Get(e.ctx, front, id); d.PlanView.Why != "Step 1 comes first: the next one can be filed when it is applied." || !d.PlanView.End {
		t.Errorf("a stopped plan doesn't say what is open: %+v", d.PlanView)
	}
	d, _ := s.Get(e.ctx, front, id)
	if d.Plan.Now != store.PlanStopped || d.Plan.Why != "Stopped by bob." || d.PlanView.Resume != 1 || d.PlanView.Next != 0 || e.get(one).State != store.Queued {
		t.Fatalf("%+v %+v", d.Plan, d.PlanView)
	}
	if d, _ := s.Get(e.ctx, bob, id); d.PlanView.Resume != 0 || len(d.PlanView.Edit) != 0 || d.PlanView.End {
		t.Errorf("bob is offered: %+v", d.PlanView)
	}
	// The second half of a double click on the first filing doesn't undo the stop; a click on this card does.
	for _, last := range []string{"", one} {
		now := map[bool]store.PlanNow{false: store.PlanStopped, true: store.PlanRuns}[last == one]
		if res, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 1, Last: last}); err != nil || res.ID != one || res.Already == "" || e.get(id).Plan.Now != now {
			t.Errorf("last %q: %+v %v, %s", last, res, err, e.get(id).Plan.Now)
		}
		if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SteerPlan(e.ctx, bob, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil || e.get(id).Plan.Why != "Stopped by admin." {
		t.Errorf("a stop of a stopped plan: %v %q", err, e.get(id).Plan.Why)
	}
	if len(e.all()) != 2 {
		t.Errorf("%d requests", len(e.all()))
	}
}

func TestStepsAreSkippedAndReworded(t *testing.T) {
	e, s, id, one := runEnv(t)
	do := func(what string, n int, last, text string) error {
		t.Helper()
		before := e.get(id).Plan
		_, err := e.steer(s, id, api.PlanSteerBody{Do: what, Step: n, Last: last, Text: text})
		if err != nil && !reflect.DeepEqual(before, e.get(id).Plan) {
			t.Errorf("%s step %d was refused, and changed the plan", what, n)
		}
		return err
	}
	refused := func(why string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("want %q, got %v", why, err)
		}
	}
	for _, what := range []string{api.PlanSkip, api.PlanReword, api.PlanEnd} {
		refused("stop it first", do(what, 2, "", "x"))
	}
	if err := do(api.PlanStop, 0, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SteerPlan(e.ctx, api.Caller{User: "bob", From: authz.Front}, id, api.PlanSteerBody{Do: api.PlanSkip, Step: 2}); code(err) != api.CodeForbidden {
		t.Errorf("bob: %v", err)
	}
	refused("still open", do(api.PlanSkip, 1, one, ""))
	refused("no such step", do(api.PlanSkip, 0, "", ""))
	refused("no such step", do(api.PlanSkip, 4, "", ""))
	refused("do is stop", do("file", 2, "", ""))
	if d, _ := s.Get(e.ctx, front, id); !slices.Equal(d.PlanView.Edit, []int{2, 3}) {
		t.Errorf("step 1 is open: %v", d.PlanView.Edit)
	}
	e.ends(one, store.Applied, func(r *store.Request) { r.Merge = "m" })
	refused("it is on main", do(api.PlanReword, 1, one, "x"))
	e.put(store.Request{ID: "r-20200101-0001", State: store.Review, RevertOf: store.Reverts(one), By: "admin"})
	refused("a revert of it is open", do(api.PlanSkip, 1, one, ""))
	e.put(store.Request{ID: "r-20200101-0001", State: store.Applied, Merge: "n", RevertOf: store.Reverts(one), By: "admin"})
	refused("filed since the card was read", do(api.PlanReword, 1, "", "x"))
	// What the list went through.
	refused("step 1 has space at an end", do(api.PlanReword, 1, one, "x "))
	refused("step 1 has an emoji or a hidden", do(api.PlanReword, 1, one, "a\u202eb"))
	refused("Step 1 has no text", do(api.PlanReword, 1, one, ""))
	refused("Step 1 has 2001 characters", do(api.PlanReword, 1, one, strings.Repeat("x", maxStepText+1)))
	refused("shaped like a key", do(api.PlanReword, 1, one, "use sk-ant-api03-abcdefghijklmnop0123456789"))
	if err := do(api.PlanReword, 1, one, "Add a tank of 60 m3."); err != nil {
		t.Fatal(err)
	}
	if st := e.get(id).Plan.Steps[0]; st.Text != "Add a tank of 60 m3." || st.Request != "" || !slices.Equal(st.Earlier, []string{one}) {
		t.Errorf("%+v", st)
	}
	if err := do(api.PlanSkip, 2, "", ""); err != nil {
		t.Fatal(err)
	}
	refused("left out already", do(api.PlanSkip, 2, "", ""))
	refused("left out already", do(api.PlanReword, 2, "", "x"))
	if e.look() || len(e.all()) != 3 {
		t.Error("a stopped plan filed a step")
	}
	b, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 1})
	if err != nil || b.ID == one || e.get(b.ID).Text != "Add a tank of 60 m3." || e.get(b.ID).OfPlan.Skipped != nil {
		t.Fatalf("%+v %v", b, err)
	}
	e.ends(b.ID, store.Applied, func(r *store.Request) { r.Merge = "o" })
	e.look()
	p := e.get(id).Plan
	r := e.get(p.Steps[2].Request)
	if p.Steps[1].Request != "" || !p.Steps[1].Skipped || !reflect.DeepEqual(r.OfPlan, &store.OfPlan{Wish: id, Step: 3, Of: 3, Skipped: []int{2}}) {
		t.Fatalf("%+v %+v", p, r.OfPlan)
	}
	if brief := Brief(r, store.Round{N: 1}, "", "", false, false, false, true); !strings.Contains(brief, "were left out, and nobody built them: 2.") {
		t.Error("the brief of step 3 doesn't say that step 2 isn't there")
	}
	// The last one that was left is skipped: that is the end of it.
	e.ends(r.ID, store.Rejected, nil)
	e.look()
	if d, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanSkip, Step: 3, Last: r.ID}); err != nil || d.Plan.Now != store.PlanDone {
		t.Errorf("%v %+v", err, d.Plan)
	}
}

func TestAnEndedPlanFilesNothing(t *testing.T) {
	e, s, id, one := runEnv(t)
	e.ends(one, store.Rejected, nil)
	e.look()
	if d, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanEnd}); err != nil || d.Plan.Now != store.PlanEnded || d.PlanView.Next != 0 || len(d.PlanView.Edit) != 0 {
		t.Fatalf("%v %+v", err, d.PlanView)
	}
	if _, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 1, Last: one}); code(err) != api.CodeWrongState {
		t.Errorf("filed: %v", err)
	}
	for _, do := range []string{api.PlanSkip, api.PlanReword, api.PlanEnd} {
		if _, err := e.steer(s, id, api.PlanSteerBody{Do: do, Step: 2, Text: "x"}); code(err) != api.CodeWrongState {
			t.Errorf("%s: %v", do, err)
		}
	}
	if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil || e.get(id).Plan.Now != store.PlanEnded || e.look() || len(e.all()) != 2 {
		t.Errorf("%v %+v", err, e.get(id).Plan)
	}
}

// A step that can't be filed is on the card and in the log, and is tried once a minute.
func TestAPlanThatCannotFile(t *testing.T) {
	e, s, id, one := runEnv(t)
	c := fileClock(e, s)
	c.at = time.Now()
	e.ends(one, store.Applied, nil)
	var logs []string
	s.Logf = func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	all := e.all()
	nid, _ := e.st.NewID()
	in, reads := filepath.Join(e.b.State, "requests", nid+".json"), 0
	e.st.Now = func() time.Time { // read for the id, and then for the plan's save: from there on the create fails
		if reads++; reads == 2 {
			os.MkdirAll(filepath.Join(in, "x"), 0o700)
		}
		return c.now()
	}
	for range 5 {
		if e.b.plans(all) {
			t.Fatal("it says that it filed")
		}
	}
	if len(logs) != 1 || !strings.Contains(logs[0], store.ErrExists.Error()) || !strings.Contains(logs[0], "tried again in 1m0s") {
		t.Errorf("%d tries: %q", len(logs), logs)
	}
	if err := os.RemoveAll(in); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Get(e.ctx, front, id); d.Plan.Now != store.PlanRuns || !strings.Contains(d.PlanView.Why, "couldn't file step 2") {
		t.Errorf("the card: %+v", d.PlanView)
	}
	c.add(planPause - time.Second)
	if e.look() {
		t.Error("tried before the pause was over")
	}
	c.add(time.Second)
	if !e.look() || len(e.all()) != 3 || e.get(id).Plan.Steps[1].Request != nid {
		t.Error("not tried again")
	}
	if d, _ := s.Get(e.ctx, front, id); strings.Contains(d.PlanView.Why, "couldn't") {
		t.Errorf("the card still says so: %+v", d.PlanView)
	}
}

// The builder's loop files step 1 before the approval has its answer: the card shows it all the same.
func TestApprovalShowsWhatTheLoopFiled(t *testing.T) {
	e, s, id := planEnv(t)
	was, once := e.st.OnChange, sync.Once{}
	e.st.OnChange = func(c store.Change) {
		was(c)
		if c.New.ID == id && c.New.State == store.Planned {
			once.Do(func() {
				s.createMu.Lock() // ApprovePlan waits for it
				go func() { defer s.createMu.Unlock(); s.runPlan(id) }()
			})
		}
	}
	d, err := s.ApprovePlan(e.ctx, front, id, api.PlanBody{Round: 1, Steps: threeSteps})
	if err != nil || d.PlanView.States[0] != store.Queued || d.Plan.Steps[0].Request == "" || d.PlanView.Why != "" || len(e.all()) != 2 {
		t.Errorf("%v %+v %+v", err, d.Plan, d.PlanView)
	}
}

// A request that may be the step, or took its id, holds the step as long as it is open.
func TestAnOpenRequestInAStepsPlaceHoldsIt(t *testing.T) {
	for name, f := range map[string]func(*store.Request){
		"unsure":  func(r *store.Request) { r.OfPlan, r.Text = nil, "other words" },
		"not its": func(r *store.Request) { r.OfPlan, r.Via = nil, "laptop" },
	} {
		e, s, id, one := runEnv(t)
		if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil {
			t.Fatal(err)
		}
		e.ends(one, store.Review, f)
		for _, do := range []string{api.PlanSkip, api.PlanReword} {
			if _, err := e.steer(s, id, api.PlanSteerBody{Do: do, Step: 1, Last: one, Text: "x"}); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), one+", which is saved for it, is still open") {
				t.Errorf("%s, %s: %v", name, do, err)
			}
		}
		if d, _ := s.Get(e.ctx, front, id); !slices.Equal(d.PlanView.Edit, []int{2, 3}) || d.Plan.Steps[0].Request != one {
			t.Errorf("%s: %+v %+v", name, d.Plan, d.PlanView)
		}
		e.ends(one, store.Rejected, nil)
		if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanReword, Step: 1, Last: one, Text: "x"}); err != nil {
			t.Errorf("%s, when it has ended: %v", name, err)
		}
	}
}

// How the card says to get on with a request that may be the step.
func TestAnUnsureStep(t *testing.T) {
	e, s, id, one := runEnv(t)
	e.ends(one, store.Review, func(r *store.Request) { r.OfPlan, r.Text = nil, "other words" })
	if !e.look() {
		t.Fatal("the plan goes on")
	}
	is := func(name, why string, edit ...int) {
		t.Helper()
		d, err := s.Get(e.ctx, front, id)
		if err != nil {
			t.Fatal(err)
		}
		if v := d.PlanView; v.Why != why || !slices.Equal(v.Edit, edit) || !v.End || !slices.Equal(v.Unsure, []int{1}) || v.States[0] != "" || !strings.HasPrefix(d.Plan.Why, "Cuttle can't tell whether request "+one+" is step 1") {
			t.Errorf("%s: %+v %+v", name, d.Plan, v)
		}
	}
	is("open", "Finish or reject that request first.", 2, 3)
	for _, n := range []int{2, 3} {
		if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanSkip, Step: n}); err != nil {
			t.Fatal(err)
		}
	}
	is("open, and nothing else is left", "Finish or reject that request first.")
	e.ends(one, store.ApplyFailed, func(r *store.Request) { r.Merge = "m" })
	is("not taken by the plant", "The plant didn't take that request's change. Try it again on its card, or revert it.")
	if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanReword, Step: 1, Last: one, Text: "x"}); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "revert it first") {
		t.Errorf("reworded while it can be tried again: %v", err)
	}
	const settled = "Reword step 1 to have it filed, or leave it out."
	e.ends(one, store.Applied, nil)
	is("applied", settled, 1)
	e.ends(one, store.ApplyFailed, nil)
	e.put(store.Request{ID: "r-20200101-0001", State: store.Applied, Merge: "n", RevertOf: store.Reverts(one), By: "admin"})
	is("reverted", settled, 1)
	// Stopped by a person, the plan's own line doesn't name the request: this one does.
	if _, err := e.st.Update(id, func(r *store.Request) error { r.Plan.Why = "Stopped by admin."; return nil }); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Get(e.ctx, front, id); d.PlanView.Why != "Cuttle can't tell whether request "+one+" is step 1, so it files nothing. "+settled {
		t.Errorf("stopped by a person: %q", d.PlanView.Why)
	}
	if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanEnd}); err != nil || e.get(id).Plan.Now != store.PlanEnded {
		t.Errorf("ended: %v", err)
	}
}

func TestADonePlanStaysTrue(t *testing.T) {
	e, s, id, one := runEnv(t)
	e.ends(one, store.Applied, func(r *store.Request) { r.Merge = "m" })
	if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{2, 3} {
		if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanSkip, Step: n}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanEnd}); code(err) != api.CodeWrongState || e.get(id).Plan.Now != store.PlanDone {
		t.Fatalf("ended: %v %+v", err, e.get(id).Plan)
	}
	if d, _ := s.Get(e.ctx, front, id); d.PlanView.Why != "" || d.PlanView.End {
		t.Errorf("a done plan: %+v", d.PlanView)
	}
	now := func(n store.PlanNow) {
		if _, err := e.st.Update(id, func(r *store.Request) error { r.Plan.Now = n; return nil }); err != nil {
			t.Fatal(err)
		}
	}
	now(store.PlanStopped) // as it is until the loop looks
	if d, _ := s.Get(e.ctx, front, id); d.PlanView.End {
		t.Errorf("a plan that is about to be done can be ended: %+v", d.PlanView)
	}
	now(store.PlanDone)
	// A revert takes step 1 out, and before the loop looks the step is reworded: nothing is filed for it by itself.
	e.put(store.Request{ID: "r-20200101-0001", State: store.Applied, Merge: "n", RevertOf: store.Reverts(one), By: "admin"})
	if d, _ := s.Get(e.ctx, front, id); d.Plan.Now != store.PlanDone || d.PlanView.Next != 0 || len(d.PlanView.Edit) != 0 || d.PlanView.Why != "" {
		t.Errorf("a done plan offers %+v", d.PlanView)
	}
	s.troubles.Store(id, s.Now())
	if d, _ := s.Get(e.ctx, front, id); !strings.HasPrefix(d.PlanView.Why, "Cuttle couldn't save how the plan stands") {
		t.Errorf("its stop can't be saved: %q", d.PlanView.Why)
	}
	s.troubles.Delete(id)
	n := len(e.all())
	d, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanReword, Step: 1, Last: one, Text: "x"})
	if err != nil || d.Plan.Now != store.PlanStopped || d.Plan.Why != "Step 1 isn't filed." || d.PlanView.Next != 1 || e.look() || len(e.all()) != n {
		t.Errorf("%v %+v %+v, %d requests more", err, d.Plan, d.PlanView, len(e.all())-n)
	}
	// So too while a revert of a step before it hides that.
	if _, err := e.st.Update(id, func(r *store.Request) error {
		r.Plan.Now, r.Plan.Steps[0].Request, r.Plan.Steps[2].Skipped = store.PlanDone, one, false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.put(store.Request{ID: "r-20200101-0001", State: store.Review, RevertOf: store.Reverts(one), By: "admin"})
	if p := e.get(id).Plan; !e.look() || len(e.all()) != n || e.get(id).Plan.Why != "Step 3 isn't filed." {
		t.Errorf("%+v, then %+v", p, e.get(id).Plan)
	}
}

// Between a step's end and the loop's look, and when the write of a stop fails, the card doesn't speak of a filing.
func TestWhatAPlansCardSaysBeforeAStop(t *testing.T) {
	e, s, id, one := runEnv(t)
	e.ends(one, store.Rejected, nil)
	why := func() string {
		d, err := s.Get(e.ctx, front, id)
		if err != nil {
			t.Fatal(err)
		}
		return d.PlanView.Why
	}
	if got := why(); got != "Step 1 was rejected. Cuttle is about to stop the plan." {
		t.Errorf("before the look: %q", got)
	}
	s.troubles.Store(id, s.Now())
	if got := why(); !strings.HasPrefix(got, "Cuttle couldn't save how the plan stands") {
		t.Errorf("after a failed stop: %q", got)
	}
	e.ends(one, store.Review, nil) // nothing is left to try
	if got := why(); got != "" {
		t.Errorf("a trouble that is over: %q", got)
	}
}

// The plan's card and the row of its step have the same reason.
func TestAStepThatWaitsForARunner(t *testing.T) {
	e, s, id, one := runEnv(t)
	tok := &fakeTokens{revoked: map[string]bool{}, callers: []runnerapi.Caller{e.run.c}}
	e.b.Tokens = tok
	ck := e.clock()
	ck.add(e.b.Times.TTL + time.Second)
	see := func(want string, step int) {
		t.Helper()
		d, err := s.Get(e.ctx, front, id)
		if err != nil || d.PlanView.Waiting != want || d.PlanView.WaitingStep != step {
			t.Errorf("%v %+v, want %q", err, d.PlanView, want)
		}
		l, err := s.List(e.ctx, front, api.ListQuery{})
		if i := slices.IndexFunc(l.Requests, func(x api.Summary) bool { return x.ID == one }); err != nil || i < 0 || l.Requests[i].Waiting != want {
			t.Errorf("the row: %v %+v", err, l.Requests)
		}
	}
	see(api.WaitRunner, 1)
	e.ends(one, store.Review, nil)
	see("", 0)
}

// The card marks a step whose words a person changed, whenever that was: what the agent assumed is older.
func TestAPlanSaysWhichStepsWereReworded(t *testing.T) {
	e, s, id := planEnv(t)
	// Changed as the list was approved: the first two change places, and the third gets other words.
	d, err := s.ApprovePlan(e.ctx, front, id, api.PlanBody{Round: 1, Steps: []string{threeSteps[1], threeSteps[0], "Other words."}})
	if err != nil || !slices.Equal(d.PlanView.Reworded, []int{3}) {
		t.Fatalf("%v %+v", err, d.PlanView)
	}
	if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil {
		t.Fatal(err)
	}
	reword := func(n int, text string, want ...int) {
		t.Helper()
		if d, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanReword, Step: n, Text: text}); err != nil || !slices.Equal(d.PlanView.Reworded, want) {
			t.Errorf("%v %+v", err, d.PlanView)
		}
	}
	reword(2, "New words.", 2, 3)
	reword(3, threeSteps[2], 2) // the agent's again
	// Left out, it still is one: the assumptions were written before that.
	if d, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanSkip, Step: 2}); err != nil || !d.Plan.Steps[1].Skipped || !slices.Equal(d.PlanView.Reworded, []int{2}) {
		t.Errorf("%v %+v", err, d.PlanView)
	}
	if _, err := e.steer(s, id, api.PlanSteerBody{Do: api.PlanEnd}); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Get(e.ctx, front, id); err != nil || !slices.Equal(d.PlanView.Reworded, []int{2}) {
		t.Errorf("an ended plan: %v %+v", err, d.PlanView)
	}
	// Without the round that proposed the list, nobody knows.
	r := e.get(id)
	r.Plan.Round = 9
	e.put(r)
	if d, err := s.Get(e.ctx, front, id); err != nil || d.PlanView.Reworded != nil {
		t.Errorf("%v %+v", err, d.PlanView)
	}
}
