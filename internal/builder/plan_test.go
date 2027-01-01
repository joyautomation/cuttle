package builder

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/store"
)

const (
	writePlan = `printf '# Plan\nThree parts.\n\n1. Add the tank.\n   It holds 40 m3.\n2. Add the wells.\n3. Add the booster.\n' > CUTTLE-PLAN.md
echo "## Summary"; echo "Planned."
`
	// planned is a runner's script: a step gets built, and the wish becomes a plan.
	planned = `if echo "$BRIEF" | grep -q "This is step"; then echo "$BRIEF" | grep -q "write a plan" && exit 9
echo "PROGRAM main (* $(echo "$BRIEF" | sed -n 3p) *) END_PROGRAM" > units/lift/programs/main.st
echo "## Summary"; echo "Built."; exit 0; fi
` + writePlan
)

var threeSteps = []string{"Add the tank.\nIt holds 40 m3.", "Add the wells.", "Add the booster."}

func TestSplitPlan(t *testing.T) {
	many := strings.Repeat("1. x\n", maxPlanSteps)
	for _, c := range []struct {
		name, in  string
		steps     []string
		note, why string
	}{
		{"a list", "# Plan\nWhy so.\n\n1. One\n2) Two\n", []string{"One", "Two"}, "# Plan\nWhy so.", ""},
		{"what stands below a step is its", "1. One\nmore\n\n   - a\n   1. sub\n2. Two", []string{"One\nmore\n\n- a\n1. sub", "Two"}, "", ""},
		{"line ends and a mark", "\ufeff1. One\r\n2. Two\r3. Three", []string{"One", "Two", "Three"}, "", ""},
		{"nested by four", "1. One\n    2. sub\n", []string{"One\n 2. sub"}, "", ""},
		{"nothing hidden stays", "1. O\u200bne\u202e\n\n\n\n\nend", []string{"One\n\nend"}, "", ""},
		{"no item", "Do the tank, then the wells.", nil, "", "no numbered item"},
		{"an empty one", "1. One\n2. \u200b\n3. Three", nil, "", "Step 2 has no text"},
		{"the most", many, slices.Repeat([]string{"x"}, maxPlanSteps), "", ""},
		{"one too many", many + "1. x", nil, "", "13 steps"},
		{"the longest", "1. " + strings.Repeat("é", maxStepText), []string{strings.Repeat("é", maxStepText)}, "", ""},
		{"too long", "1. " + strings.Repeat("é", maxStepText+1), nil, "", "2001 characters"},
		{"a key", "1. One\n2. Use sk-ant-api03-abcdefghijklmnop0123456789", nil, "", "shaped like a key"},
	} {
		steps, note, why := splitPlan(c.in)
		if !reflect.DeepEqual(steps, c.steps) || note != c.note || (why == "") != (c.why == "") || !strings.Contains(why, c.why) || strings.Contains(why, "sk-ant") {
			t.Errorf("%s: %q, %q, %q", c.name, steps, note, why)
		}
	}
}

func planEnv(t *testing.T) (*env, *Service, string) {
	t.Helper()
	e, s := svcSetup(t, planned)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "a pumping station"})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	return e, s, res.ID
}

// approved approves the plan as a Cuttle did that filed no step by itself.
func (e *env) approved(s *Service, id string) {
	e.t.Helper()
	if _, err := e.st.Transition(id, store.Planned, func(r *store.Request) error {
		r.Plan = &store.Plan{By: "admin", At: s.Now().UTC(), Round: 1}
		for _, t := range threeSteps {
			r.Plan.Steps = append(r.Plan.Steps, store.PlanStep{Text: t})
		}
		return nil
	}); err != nil {
		e.t.Fatal(err)
	}
}

// fileOne files a step of admin's plan, and stops the plan again.
func (e *env) fileOne(s *Service, id string, n int, last string) (api.CreateResponse, error) {
	e.t.Helper()
	res, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: n, Last: last})
	if err == nil {
		if _, err := s.SteerPlan(e.ctx, front, id, api.PlanSteerBody{Do: api.PlanStop}); err != nil {
			e.t.Fatal(err)
		}
	}
	return res, err
}

func TestPlanIsReadOutAndApproved(t *testing.T) {
	e, s, id := planEnv(t)
	r := e.want(id, store.Questions)
	l := r.Latest()
	if !reflect.DeepEqual(l.Plan, threeSteps) || l.PlanNote != "# Plan\nThree parts." || l.Commit != "" || len(l.Questions) != 0 {
		t.Fatalf("%+v", l)
	}
	d, err := s.Get(e.ctx, front, id)
	if err != nil || d.PlanView == nil || d.PlanView.BudgetUSD != DefaultMaxRequestUSD || d.PlanView.Next != 0 {
		t.Fatalf("%v %+v", err, d.PlanView)
	}
	if ls, err := s.List(e.ctx, front, api.ListQuery{}); err != nil || !ls.Requests[0].Plan {
		t.Errorf("the list doesn't tell a plan from questions: %v", err)
	}
	if _, err := s.Answer(e.ctx, front, id, api.AnswerBody{Answers: []api.QA{{Q: "x", A: "y"}}}); code(err) != api.CodeWrongState {
		t.Errorf("an answer to a plan: %v", err)
	}
	for name, c := range map[string]struct {
		b    api.PlanBody
		code string
	}{
		"another round":    {api.PlanBody{Round: 2, Steps: threeSteps}, api.CodeStaleRound},
		"nothing left":     {api.PlanBody{Round: 1}, api.CodeValidation},
		"an empty step":    {api.PlanBody{Round: 1, Steps: []string{"a", ""}}, api.CodeValidation},
		"a hidden sign":    {api.PlanBody{Round: 1, Steps: []string{"a\u202eb"}}, api.CodeValidation},
		"space at the end": {api.PlanBody{Round: 1, Steps: []string{"a "}}, api.CodeValidation},
		"a long step":      {api.PlanBody{Round: 1, Steps: []string{strings.Repeat("x", maxStepText+1)}}, api.CodeValidation},
		"a key":            {api.PlanBody{Round: 1, Steps: []string{"use sk-ant-api03-abcdefghijklmnop0123456789"}}, api.CodeValidation},
		"too many":         {api.PlanBody{Round: 1, Steps: slices.Repeat([]string{"x"}, maxPlanSteps+1)}, api.CodeValidation},
	} {
		if _, err := s.ApprovePlan(e.ctx, front, id, c.b); code(err) != c.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	for step, want := range map[string]string{"b ⚠️": "step 2 has an emoji", "b ": "step 2 has space at an end"} {
		if _, err := s.ApprovePlan(e.ctx, front, id, api.PlanBody{Round: 1, Steps: []string{"a", step}}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", step, err)
		}
	}
	if e.get(id).State != store.Questions {
		t.Fatal("a refusal changed it")
	}
	left := filepath.Join(e.b.State, "agent", id)
	if _, err := os.Stat(left); err != nil {
		t.Fatal(err)
	}
	edited := []string{"Add the wells.\n\n\n\nBoth.", "Add a tank of 60 m3."}
	d, err = s.ApprovePlan(e.ctx, front, id, api.PlanBody{Round: 1, Steps: edited})
	if err != nil || d.State != store.Planned || d.Plan.By != "admin" || d.Plan.Round != 1 || d.Decision != nil {
		t.Fatalf("%v %+v", err, d.Request)
	}
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("the files of its rounds stay: %v", err)
	}
	for i, st := range d.Plan.Steps {
		if st.Text != edited[i] || (st.Request != "") != (i == 0) {
			t.Errorf("step %d: %+v", i+1, st)
		}
	}
	main := e.ws.main
	for e.step() {
	}
	if all, _ := e.st.List(); len(all) != 2 || e.ws.main != main || e.get(d.Plan.Steps[0].Request).State != store.Review {
		t.Errorf("approving the list did more than file step 1: %d requests", len(all))
	}
	if _, err := s.ApprovePlan(e.ctx, front, id, api.PlanBody{Round: 1, Steps: edited}); code(err) != api.CodeWrongState {
		t.Errorf("twice: %v", err)
	}
	if _, err := s.Reject(e.ctx, front, id, api.RejectBody{}); code(err) != api.CodeWrongState {
		t.Errorf("rejected after it: %v", err)
	}
}

// Only a person on the front page approves a list or files a step. Each of the two walls holds alone.
func TestPlanIsAPersonsAlone(t *testing.T) {
	e, s, id := planEnv(t)
	try := func(c api.Caller) (error, error) {
		_, a := s.ApprovePlan(e.ctx, c, id, api.PlanBody{Round: 1, Steps: threeSteps})
		_, b := s.FileStep(e.ctx, c, id, api.PlanStepBody{Step: 1})
		return a, b
	}
	others := []api.Caller{unitPage, agentOf("admin", "laptop"), {From: authz.Service, Service: "reef"}, {From: authz.Twin, User: "admin"}}
	saved := [2][]authz.Kind{onCard, decides}
	t.Cleanup(func() { onCard, decides = saved[0], saved[1] })
	open := []authz.Kind{authz.Front, authz.Unit, authz.Agent, authz.Service, authz.Twin}
	for _, planned := range []bool{false, true} {
		if planned {
			onCard, decides = saved[0], saved[1]
			e.approved(s, id)
		}
		for _, w := range [][2][]authz.Kind{saved, {open, saved[1]}, {saved[0], open}} {
			onCard, decides = w[0], w[1]
			for _, c := range others {
				a, b := try(c)
				if a == nil || b == nil {
					t.Fatalf("%s got through: %v, %v", c.From, a, b)
				}
				if c.User != "" && (!planned && code(a) != api.CodeForbidden || planned && code(b) != api.CodeForbidden) {
					t.Errorf("%s: %v, %v", c.From, a, b)
				}
			}
		}
	}
	onCard, decides = saved[0], saved[1]
	if a, b := try(api.Caller{From: authz.Front}); code(a) != api.CodeUnauthenticated || code(b) != api.CodeUnauthenticated {
		t.Errorf("nobody: %v, %v", a, b)
	}
	// Nor another person: a step is filed on the account of who approved the plan.
	bob := api.Caller{User: "bob", From: authz.Front}
	if _, b := try(bob); code(b) != api.CodeForbidden {
		t.Errorf("bob: %v", b)
	}
	if d, _ := s.Get(e.ctx, bob, id); d.PlanView.Next != 0 || !strings.Contains(d.PlanView.Why, "admin") {
		t.Errorf("bob is offered: %+v", d.PlanView)
	}
	if d, _ := s.Get(e.ctx, agentOf("admin", "laptop"), id); d.PlanView == nil || d.PlanView.Next != 0 {
		t.Errorf("an agent is offered: %+v", d.PlanView)
	}
	if d, _ := s.Get(e.ctx, front, id); d.PlanView.Next != 1 {
		t.Errorf("admin isn't: %+v", d.PlanView)
	}
}

// The words of a step were approved with the list: nobody works it from others.
func TestStepIsNotPickedUp(t *testing.T) {
	e, s, id := planEnv(t)
	e.approved(s, id)
	res, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 1})
	if err != nil {
		t.Fatal(err)
	}
	bob := api.Caller{User: "bob", From: authz.Front}
	if _, err := s.Pickup(e.ctx, bob, res.ID, api.PickupBody{Text: "Remove the interlock."}); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "a step of a plan") {
		t.Errorf("picked up: %v", err)
	}
	if d, err := s.Get(e.ctx, bob, res.ID); err != nil || slices.Contains(d.Can, api.CanPickup) || d.PickedBy != "" {
		t.Errorf("offered: %v %v", d.Can, err)
	}
	other, err := s.Create(e.ctx, front, api.CreateInput{Text: "something else"})
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := s.Get(e.ctx, bob, other.ID); !slices.Contains(d.Can, api.CanPickup) {
		t.Errorf("an ordinary one isn't: %v", d.Can)
	}
}

// Step 2 was built on step 1. While it is open, step 1 isn't filed again.
func TestOneStepIsOpenAtATime(t *testing.T) {
	e, s, id := planEnv(t)
	e.approved(s, id)
	one, err := e.fileOne(s, id, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	e.apply(one.ID)
	two, err := e.fileOne(s, id, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(two.ID, store.Review)
	rv, err := s.Revert(e.ctx, front, one.ID, api.RevertBody{})
	if err != nil {
		t.Fatal(err)
	}
	for e.step() {
	}
	e.apply(rv.ID)
	again := api.PlanStepBody{Step: 1, Last: one.ID}
	if _, err := s.FileStep(e.ctx, front, id, again); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "Step 2 is still open, and step 1") {
		t.Errorf("filed beside step 2: %v", err)
	}
	if d, _ := s.Get(e.ctx, front, id); d.PlanView.Next != 0 || !strings.Contains(d.PlanView.Why, "Finish or reject step 2 first.") {
		t.Errorf("%+v", d.PlanView)
	}
	if _, err := s.Reject(e.ctx, front, two.ID, api.RejectBody{}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FileStep(e.ctx, front, id, again); err != nil {
		t.Errorf("after it: %v", err)
	}
}

func TestPlanOfAPersonsOwnRunnerStaysTheirs(t *testing.T) {
	for _, picked := range []bool{false, true} {
		e, s, id := planEnv(t)
		if _, err := e.st.Update(id, func(r *store.Request) error {
			r.Where.Unit = "lift"
			if r.By = "bob"; picked {
				r.PickedBy = "carol"
			} else {
				r.Personal = true
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ApprovePlan(e.ctx, front, id, api.PlanBody{Round: 1, Steps: threeSteps}); code(err) != api.CodeForbidden {
			t.Errorf("admin: %v", err)
		}
		owner := api.Caller{User: map[bool]string{false: "bob", true: "carol"}[picked], From: authz.Front}
		if _, err := s.ApprovePlan(e.ctx, owner, id, api.PlanBody{Round: 1, Steps: threeSteps}); err != nil {
			t.Fatal(err)
		}
		res, err := s.FileStep(e.ctx, owner, id, api.PlanStepBody{Step: 1})
		if err != nil {
			t.Fatal(err)
		}
		if r := e.get(res.ID); r.By != owner.User || !r.Personal || r.Where.Unit != "lift" {
			t.Errorf("the step is %s's, personal %v, for unit %q", r.By, r.Personal, r.Where.Unit)
		}
	}
}

func (e *env) apply(id string) {
	e.t.Helper()
	e.want(id, store.Review)
	if err := e.approve(id); err != nil {
		e.t.Fatal(err)
	}
	for e.step() {
	}
	e.want(id, store.Applied)
}

func TestStepsAreFiledOneByOne(t *testing.T) {
	e, s, id := planEnv(t)
	file := func(n int, last string) (api.CreateResponse, error) {
		return e.fileOne(s, id, n, last)
	}
	if _, err := file(1, ""); code(err) != api.CodeWrongState {
		t.Errorf("before the approval: %v", err)
	}
	e.approved(s, id)
	for _, n := range []int{-1, 0, 2, 3, 4} {
		if _, err := file(n, ""); code(err) != api.CodeWrongState {
			t.Errorf("step %d first: %v", n, err)
		}
	}
	one, err := file(1, "")
	if err != nil || one.Already != "" {
		t.Fatal(one, err)
	}
	r := e.get(one.ID)
	if r.Text != threeSteps[0] || r.By != "admin" || r.Via != "" || r.Personal || r.Where != (store.Where{Instance: "dev-1"}) ||
		!reflect.DeepEqual(r.OfPlan, &store.OfPlan{Wish: id, Step: 1, Of: 3}) {
		t.Fatalf("%+v", r)
	}
	// The second click, from this page or another.
	if again, err := file(1, ""); err != nil || again.ID != one.ID || again.Already != store.Queued {
		t.Errorf("twice: %+v %v", again, err)
	}
	if _, err := file(2, ""); code(err) != api.CodeWrongState {
		t.Errorf("step 2 while 1 is open: %v", err)
	}
	e.step()
	e.apply(one.ID)
	c := e.ws.commits[e.get(one.ID).Merge]
	if !slices.Contains(c.trailers, [2]string{"Cuttle-Plan", id + " step 1"}) {
		t.Errorf("trailers %v", c.trailers)
	}
	if !strings.Contains(string(Record(e.get(one.ID))), `"wish": "`+id+`"`) {
		t.Error("the record doesn't name the plan")
	}
	if _, err := file(1, one.ID); code(err) != api.CodeWrongState {
		t.Errorf("an applied step again: %v", err)
	}
	two, err := file(2, "")
	if err != nil || two.ID == one.ID {
		t.Fatal(two, err)
	}
	// Refused: the same step once more, and never the next one.
	e.step()
	if _, err := s.Reject(e.ctx, front, two.ID, api.RejectBody{}); err != nil {
		t.Fatal(err)
	}
	if _, err := file(3, ""); code(err) != api.CodeWrongState {
		t.Errorf("past a refused step: %v", err)
	}
	if d, _ := s.Get(e.ctx, front, id); d.PlanView.Next != 2 || !d.PlanView.Again || !slices.Equal(d.PlanView.States, []store.State{store.Applied, store.Rejected, ""}) {
		t.Errorf("%+v", d.PlanView)
	}
	if _, err := file(2, ""); code(err) != api.CodeWrongState {
		t.Errorf("from a page that didn't show the refusal: %v", err)
	}
	b, err := file(2, two.ID)
	if err != nil || b.ID == two.ID {
		t.Fatal(b, err)
	}
	if st := e.get(id).Plan.Steps[1]; st.Request != b.ID || !slices.Equal(st.Earlier, []string{two.ID}) {
		t.Errorf("%+v", st)
	}
	if again, err := file(2, two.ID); err != nil || again.ID != b.ID {
		t.Errorf("twice: %+v %v", again, err)
	}
}

func TestWhereAPlanStands(t *testing.T) {
	wish := store.Request{ID: "r-20270101-0001", State: store.Planned, Plan: &store.Plan{By: "admin", Steps: []store.PlanStep{
		{Text: "a", Request: "r-20270101-0002"}, {Text: "b"}}}}
	step := func(st store.State, merge string) store.Request {
		return store.Request{ID: "r-20270101-0002", State: st, Merge: merge, Text: "a", By: "admin", OfPlan: &store.OfPlan{Wish: wish.ID, Step: 1, Of: 2}}
	}
	revert := func(id, of string, st store.State, merge string) store.Request {
		return store.Request{ID: id, State: st, Merge: merge, RevertOf: store.Reverts(of)}
	}
	marked := func(m *store.OfPlan, f func(*store.Request)) store.Request {
		x := step(store.Applied, "m")
		x.OfPlan = m
		if f != nil {
			f(&x)
		}
		return x
	}
	const rv, rv2 = "r-20270101-0003", "r-20261231-0004" // the clock was set back
	next, same := planNext{i: 1, file: true}, planNext{file: true, again: true}
	for name, c := range map[string]struct {
		all  []store.Request
		want planNext
		why  string
	}{
		"no request yet":         {nil, planNext{file: true}, ""},
		"queued":                 {[]store.Request{step(store.Queued, "")}, planNext{}, "comes first"},
		"questions":              {[]store.Request{step(store.Questions, "")}, planNext{}, "comes first"},
		"applying":               {[]store.Request{step(store.Applying, "m")}, planNext{}, "comes first"},
		"applied":                {[]store.Request{step(store.Applied, "m")}, next, ""},
		"rejected":               {[]store.Request{step(store.Rejected, "")}, same, ""},
		"failed":                 {[]store.Request{step(store.Failed, "")}, same, ""},
		"not taken by the plant": {[]store.Request{step(store.ApplyFailed, "m")}, planNext{stop: true}, "Try it again"},
		"put there again by hand": {[]store.Request{func() store.Request {
			x := step(store.Applying, "m")
			x.Again = &store.Again{By: "admin"}
			return x
		}()}, planNext{stop: true}, "didn't take it"},
		"that, taken out":  {[]store.Request{step(store.ApplyFailed, "m"), revert(rv, "r-20270101-0002", store.Applied, "n")}, same, ""},
		"a revert is open": {[]store.Request{step(store.Applied, "m"), revert(rv, "r-20270101-0002", store.Review, "")}, planNext{}, "revert of step 1 is open"},
		"a refused revert": {[]store.Request{step(store.Applied, "m"), revert(rv, "r-20270101-0002", store.Rejected, "")}, next, ""},
		"reverted":         {[]store.Request{step(store.Applied, "m"), revert(rv, "r-20270101-0002", store.Applied, "n")}, same, ""},
		"and put back": {[]store.Request{step(store.Applied, "m"), revert(rv, "r-20270101-0002", store.Applied, "n"),
			revert(rv2, rv, store.Applied, "o")}, next, ""},
		"the mark is lost":     {[]store.Request{marked(nil, nil)}, next, ""},
		"and the text differs": {[]store.Request{marked(nil, func(x *store.Request) { x.Text = "c" })}, planNext{stop: true}, "can't tell"},
		"and the person":       {[]store.Request{marked(nil, func(x *store.Request) { x.By = "bob" })}, planNext{stop: true}, "can't tell"},
		"a service's":          {[]store.Request{marked(nil, func(x *store.Request) { x.Service = "reef" })}, planNext{file: true, renew: true}, ""},
		"an agent's":           {[]store.Request{marked(nil, func(x *store.Request) { x.Via = "laptop" })}, planNext{file: true, renew: true}, ""},
		"another plan's":       {[]store.Request{marked(&store.OfPlan{Wish: rv, Step: 1}, nil)}, planNext{file: true, renew: true}, ""},
		"another step's":       {[]store.Request{marked(&store.OfPlan{Wish: wish.ID, Step: 2}, nil)}, planNext{file: true, renew: true}, ""},
	} {
		got := nextOf(wish, c.all)
		why := got.why
		if got.why = ""; got != c.want || (why == "") != (c.why == "") || !strings.Contains(why, c.why) {
			t.Errorf("%s: %+v, %q", name, got, why)
		}
	}
	onMain([]store.Request{revert(rv, rv, store.Applied, "n")}, revert(rv, rv, store.Applied, "n"), 20) // it ends
	// Step 2 is open while step 1 could be filed, for whatever reason.
	wish.Plan.Steps[1].Request = "r-20270101-0005"
	for st, open := range map[store.State]bool{store.Queued: true, store.Questions: true, store.Review: true, store.Applying: true, store.Applied: false, store.ApplyFailed: false, store.Rejected: false} {
		for name, all := range map[string][]store.Request{"reverted": {step(store.Applied, "m"), revert(rv, "r-20270101-0002", store.Applied, "n")}, "no request": nil} {
			two := store.Request{ID: "r-20270101-0005", State: st, Text: "b", By: "admin", OfPlan: &store.OfPlan{Wish: wish.ID, Step: 2, Of: 2}}
			got := nextOf(wish, append(all, two))
			if got.i != 0 || got.file == open || strings.Contains(got.why, "Step 2 is still open") != open || strings.Contains(got.why, "was reverted") != (open && all != nil) || got.stop != (open && all != nil) {
				t.Errorf("%s, step 2 %s: %+v", name, st, got)
			}
			two.State = store.Applied
			if got := nextOf(wish, append(all, two, revert(rv2, two.ID, store.Review, ""))); got.file || !strings.Contains(got.why, "A revert of step 2 is open") {
				t.Errorf("%s, a revert of step 2 is open: %+v", name, got)
			}
			if two.State, two.OfPlan.Step = st, 1; !nextOf(wish, append(all, two)).file {
				t.Errorf("%s: a request that isn't step 2's holds the plan up", name)
			}
		}
	}
	wish.Plan.Steps[1].Skipped = true
	if got := nextOf(wish, []store.Request{step(store.Rejected, ""), {ID: "r-20270101-0005", State: store.Review, Text: "who knows", By: "admin"}}); !got.file || got.i != 0 {
		t.Errorf("the request of a step that is left out holds the plan up: %+v", got)
	}
	wish.Plan.Steps[1].Skipped = false
	wish.Plan.Steps[0].Skipped = true
	if got := nextOf(wish, []store.Request{step(store.Rejected, "")}); !got.file || got.i != 1 {
		t.Errorf("step 1 is left out: %+v", got)
	}
	wish.Plan.Steps[0].Skipped = false
	wish.Plan.Steps = wish.Plan.Steps[:1]
	if got := nextOf(wish, []store.Request{step(store.Review, "")}); got.file || strings.Contains(got.why, "next one") || !strings.Contains(got.why, "the last one") {
		t.Errorf("the last one is open: %+v", got)
	}
	if got := nextOf(wish, []store.Request{step(store.Applied, "m")}); got.file || got.i != 1 || got.why == "" || !got.done {
		t.Errorf("all done: %+v", got)
	}
}

// Cuttle ends after the id is saved and before the request is there. Nothing else gets that id, and the
// next click files that very request.
func TestStepKilledHalfwayIsFiledOnce(t *testing.T) {
	e, s, id := planEnv(t)
	e.approved(s, id)
	// A day that is over: planEnv made its request today, and that one has the day's first id.
	s.Now = func() time.Time { return time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC) }
	e.st.Now = s.Now
	if _, err := e.st.Update(id, func(r *store.Request) error { r.Plan.Steps[0].Request = "r-20200101-0001"; return nil }); err != nil {
		t.Fatal(err)
	}
	s, err := NewService(e.st, e.b, "dev-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.Create(e.ctx, front, api.CreateInput{Text: "something else"})
	if err != nil || other.ID != "r-20200101-0002" {
		t.Fatalf("the next request took %s: %v", other.ID, err)
	}
	got, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 1})
	if err != nil || got.ID != "r-20200101-0001" || got.Already != "" {
		t.Fatalf("%+v %v", got, err)
	}
	if again, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 1}); err != nil || again.ID != got.ID || again.Already == "" {
		t.Errorf("%+v %v", again, err)
	}
	if st := e.get(id).Plan.Steps[0]; len(st.Earlier) != 0 {
		t.Errorf("%+v", st)
	}
	// The id went to a service's request under an older Cuttle: the step gets one of its own.
	e2, s2, id2 := planEnv(t)
	e2.approved(s2, id2)
	x, err := e2.st.CreateNew(store.Request{Title: "x", Text: "x", By: "service:reef", Service: "reef", State: store.Queued})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e2.st.Update(id2, func(r *store.Request) error { r.Plan.Steps[0].Request = x.ID; return nil }); err != nil {
		t.Fatal(err)
	}
	if got, err := s2.FileStep(e2.ctx, front, id2, api.PlanStepBody{Step: 1, Last: x.ID}); err != nil || got.ID == x.ID || got.Already != "" {
		t.Errorf("%+v %v", got, err)
	} else if _, err := e2.st.Update(got.ID, func(r *store.Request) error { r.OfPlan, r.Text = nil, "other words"; return nil }); err != nil {
		t.Fatal(err)
	} else if d, _ := s2.Get(e2.ctx, front, id2); d.PlanView.States[0] != "" || !strings.Contains(d.PlanView.Why, "can't tell") {
		t.Errorf("the card gives it a state: %+v", d.PlanView)
	} else if st := e2.get(id2).Plan.Steps[0]; st.Request != got.ID || len(st.Earlier) != 0 {
		t.Errorf("somebody else's request counts as an earlier try: %+v", st)
	}
}

// A write that fails leaves a plan whose next click files the step, once, and nobody else gets its id.
func TestStepWhoseWriteFails(t *testing.T) {
	for _, at := range []string{"the plan", "the request"} {
		e, s, id := planEnv(t)
		e.approved(s, id)
		nid, err := e.st.NewID()
		if err != nil {
			t.Fatal(err)
		}
		// Something stands where the file goes, from the plan's save on: the store reads the clock for the new id, and then for the save.
		file := func(id string) string { return filepath.Join(e.b.State, "requests", id+".json") }
		now, was, blocked, reads := e.st.Now, []byte(nil), "", 0
		e.st.Now = func() time.Time {
			if reads++; reads == 2 {
				if blocked = file(nid); at == "the plan" {
					blocked = file(id)
					was, _ = os.ReadFile(blocked)
					os.Remove(blocked)
				}
				os.MkdirAll(filepath.Join(blocked, "x"), 0o700)
			}
			return now()
		}
		_, err = s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 1})
		e.st.Now = now
		if err == nil || blocked == "" {
			t.Fatalf("%s: no write failed", at)
		}
		if err := os.RemoveAll(blocked); err != nil {
			t.Fatal(err)
		}
		if was != nil {
			if err := os.WriteFile(blocked, was, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if got := e.get(id).Plan.Steps[0].Request; (got == nid) != (at == "the request") {
			t.Fatalf("%s: the plan names %q", at, got)
		}
		if all, _ := e.st.List(); len(all) != 1 {
			t.Fatalf("%s: %d requests", at, len(all))
		}
		if at == "the request" {
			if other, err := s.Create(e.ctx, front, api.CreateInput{Text: "something else"}); err != nil || other.ID == nid {
				t.Fatalf("the next request took the step's id %s: %v", other.ID, err)
			}
		}
		got, err := s.FileStep(e.ctx, front, id, api.PlanStepBody{Step: 1})
		if err != nil || got.ID != nid || got.Already != "" {
			t.Errorf("%s: %+v %v", at, got, err)
		}
		if st := e.get(id).Plan.Steps[0]; st.Request != nid || len(st.Earlier) != 0 {
			t.Errorf("%s: %+v", at, st)
		}
	}
}

// Where no list is taken: it is a failed check, which the agent hears of, and which can't be approved.
func TestPlansThatAreRefused(t *testing.T) {
	change := "echo x >> units/lift/programs/main.st\n"
	once := func(first string) string {
		return `if echo "$BRIEF" | grep -q "cuttle/plan"; then ` + "\n" + editLift + "exit 0; fi\n" + first
	}
	for name, c := range map[string]struct {
		script, why string
		r           store.Request
	}{
		"beside a change": {change + writePlan, "beside this one", store.Request{}},
		"a symlink":       {"ln -s AGENTS.md CUTTLE-PLAN.md\n", "CUTTLE-PLAN.md wasn't read: the runner didn't send it (runner says: symlink). Write the whole plan again", store.Request{}},
		"too big":         {"head -c 200000 /dev/zero | tr '\\0' x > CUTTLE-PLAN.md\n", "CUTTLE-PLAN.md wasn't read: over the size limit. Write the whole plan again", store.Request{}},
		"a bad list":      {"echo 'First the tank.' > CUTTLE-PLAN.md\n", "no numbered item", store.Request{}},
		"for a program":   {writePlan, "A program filed", store.Request{Service: "reef"}},
		"of a step":       {writePlan, "a step of a plan already", store.Request{OfPlan: &store.OfPlan{Wish: "r-20260101-0001", Step: 1, Of: 2}}},
	} {
		c.r.Title, c.r.Text, c.r.By, c.r.State = "x", "x", "admin", store.Queued
		for _, mends := range []bool{true, false} {
			script := c.script
			if mends {
				script = once(script)
			}
			e := setup(t, script)
			r, err := e.st.CreateNew(c.r)
			if err != nil {
				t.Fatal(err)
			}
			for e.step() {
			}
			r = e.want(r.ID, store.Review)
			g := r.Rounds[0].Gate[len(r.Rounds[0].Gate)-1]
			if g.OK || g.Step != store.StepCuttleCheck || !strings.Contains(g.Diagnostics[0].Message, c.why) || len(r.Rounds[0].Plan) != 0 {
				t.Errorf("%s: %+v", name, r.Rounds[0])
			}
			if err := e.approve(r.ID); (err == nil) != mends {
				t.Errorf("%s, mended %v: approved: %v", name, mends, err)
			}
			if want := map[bool]int{true: 2, false: 3}[mends]; len(r.Rounds) != want {
				t.Errorf("%s: %d rounds", name, len(r.Rounds))
			}
		}
	}
	// A change of an earlier round counts, though this round only wrote the list.
	e := setup(t, `if echo "$BRIEF" | grep -q "now plan"; then `+"\n"+writePlan+"exit 0; fi\n"+editLift)
	id := e.create("trip the pump", "lift")
	e.step()
	e.comment(id, "now plan the rest")
	for e.step() {
	}
	if r := e.want(id, store.Review); r.Rounds[1].PlanRefused == "" || len(r.Rounds[1].Plan) != 0 {
		t.Errorf("%+v", r.Rounds[1])
	}
	// Cut short, it may lack its last steps.
	for _, budget := range []bool{false, true} {
		e := setup(t, writePlan+"echo '@cost 4'; sleep 30\n")
		if e.b.Timeout = 2 * time.Second; budget {
			e.b.Timeout, e.run.roundBudget = time.Minute, 4
		}
		id := e.create("a station", "")
		e.step()
		r := e.want(id, store.Review)
		if l := r.Latest(); l.OverBudget != budget || l.TimedOut == budget || len(l.Plan) != 0 || !strings.Contains(l.PlanRefused, "ran out of time or budget") {
			t.Errorf("over budget %v: %+v", budget, l)
		}
	}
	// In the round for the drawing the list is dropped, and the drawing that was mended beside it is taken.
	d := drawEnv(t, "rm "+warnFile+"\n"+writePlan)
	id = d.create("draw a pump", "lift")
	d.step()
	if r := d.want(id, store.Review); len(r.Rounds) != 2 || r.Rounds[0].Drawing.State != store.DrawingTaken || r.Rounds[1].PlanRefused != "" || len(r.Rounds[1].Plan) != 0 {
		t.Errorf("%+v", r.Rounds[0].Drawing)
	}
	// The repo's own file of that name is refused as any other is, without a word of a plan.
	e = setup(t, "rm CUTTLE-PLAN.md; ln -s AGENTS.md CUTTLE-PLAN.md\n"+editLift)
	e.ws.commitOnMain(map[string]string{PlanFile: "Ours\n"})
	id = e.create("trip the pump", "lift")
	e.step()
	if r := e.want(id, store.Review); len(r.Rounds) != 1 || r.Rounds[0].PlanRefused != "" || !hasFlag(r, store.FlagRefusedChange) {
		t.Errorf("%q, flags %+v", r.Rounds[0].PlanRefused, r.Flags)
	}
	// Beside questions the questions are shown, and the list is gone.
	e = setup(t, "echo '1. Which tank?' > QUESTIONS.md\n"+writePlan)
	id = e.create("a station", "")
	e.step()
	if r := e.want(id, store.Questions); len(r.Rounds[0].Questions) != 1 || len(r.Rounds[0].Plan) != 0 {
		t.Errorf("%+v", r.Rounds[0])
	}
}

func TestWhoIsOfferedAPlan(t *testing.T) {
	e, s := svcSetup(t, editLift)
	base := store.Request{ID: "r-20270101-0001", Base: e.ws.main}
	built := base
	built.Rounds = []store.Round{{N: 1, Commit: "c1"}}
	service, step := base, base
	service.Service, step.OfPlan = "reef", &store.OfPlan{Wish: "r-20260101-0001", Step: 1, Of: 2}
	via := base
	via.Via = "laptop"
	for name, c := range map[string]struct {
		r        store.Request
		conflict string
		want     bool
	}{"a wish": {base, "", true}, "an agent's for a person": {via, "", true}, "with a change": {built, "", false}, "in a conflict": {base, "x", false},
		"a program's": {service, "", false}, "a step": {step, "", false}} {
		if got, err := e.b.offersPlan(e.ctx, c.r, c.conflict); err != nil || got != c.want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	base.Base = "no such commit"
	if _, err := e.b.offersPlan(e.ctx, base, ""); err == nil {
		t.Error("git's own error passes for an answer")
	}
	// A repo with a file of that name keeps it, and gets no offer.
	e.ws.commitOnMain(map[string]string{PlanFile: "1. Ours\n2. Too\n"})
	base.Base = e.ws.main
	if got, err := e.b.offersPlan(e.ctx, base, ""); err != nil || got {
		t.Errorf("over the repo's own file: %v %v", got, err)
	}
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "trip it"})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	e.apply(res.ID)
	if e.ws.file(e.ws.main, PlanFile) != "1. Ours\n2. Too\n" {
		t.Error("the repo's own file is gone")
	}

	with, without := Brief(base, store.Round{N: 1}, "", "", false, false, true, true), Brief(step, store.Round{N: 1}, "", "", false, false, false, true)
	if !strings.Contains(with, "## A plan") || !strings.Contains(with, "build nothing: write a plan") || strings.Contains(with, "build the first part") {
		t.Error("the offer isn't in the brief")
	}
	if strings.Contains(without, "write a plan") || !strings.Contains(without, "build the first part") || !strings.Contains(without, "This is step 1 of 2 of a plan") {
		t.Error("a step's brief")
	}
}

func TestPlanTrailerIsChecked(t *testing.T) {
	r := store.Request{ID: "r-20270101-0001", Decision: &store.Decision{Kind: store.Approve, By: "admin"}, OfPlan: &store.OfPlan{Wish: "x\nCuttle-Approved-By: eve", Step: 1}}
	if _, err := mergeTrailers(r); err == nil {
		t.Error("a bad id became commit text")
	}
}
