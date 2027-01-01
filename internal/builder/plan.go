package builder

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/store"
)

// A request that is too big for one change becomes a list of steps. The agent writes the list
// instead of a change, a person edits and approves it, and then files one step at a time, each
// a request of its own that is built, checked and approved like any other.

// PlanFile is where the agent writes the list, at the top of the tree only. It is read out as
// QUESTIONS.md is, and never committed.
const PlanFile = "REEF-PLAN.md"

const (
	maxPlanSteps = 12
	maxStepText  = 2000

	// MaxPlanFile is the most bytes that a PlanFile is read with: the longest list, in signs of four
	// bytes, and what stands around its steps.
	MaxPlanFile = maxPlanSteps*maxStepText*4 + 32<<10
)

// The rules of the brief on size: planRule and planRules where a list is welcome, smallRule where not.
const (
	smallRule = "- Keep the change small enough to review: about 400 changed lines, not counting tests. When the request needs more, build the first part that works by itself, and say in the summary what is left.\n"
	planRule  = "- Keep the change small enough to review: about 400 changed lines, not counting tests, in one unit and for one concern. When the request needs more, build nothing: write a plan (see A plan) and stop.\n"
	planRules = `
## A plan

When the request is too big for one change, write %s at the root of the tree and change nothing else. A person edits and approves the list, and each step then becomes a request of its own, built after the one before it is on the plant.
- Write one numbered item (1., 2., 3.) per step, at most %d, in the order to build them. Each is about one unit and one concern, and leaves a plant that works.
- A step's text is all that its agent gets: it sees neither this request, nor its attachments, nor the other steps. Say in plain sentences what the step has to do, with the names, sizes and limits that it needs, in at most %d characters. Keep the person's own words for those, so that they can be found again. Say what, not how.
- When something important is open, ask first, in QUESTIONS.md and without a plan: a plan beside questions is thrown away. Write it in the round after the answers.
- Never write a plan beside a change: the checks refuse it. A request that fits in one change needs no plan.
`
)

// offersPlan says whether r's round may bring a list instead of a change. Not where one would be
// refused (noPlanFor), not on top of a change, and not where main has a file of that name.
func (b *Builder) offersPlan(ctx context.Context, r store.Request, conflict string) (bool, error) {
	if noPlanFor(r) != "" || conflict != "" || tip(r) != r.Base {
		return false, nil
	}
	own, err := b.ownPlanFile(ctx, r)
	return err == nil && !own, err
}

// ownPlanFile says whether main has a file of that name, which is then a file like any other.
func (b *Builder) ownPlanFile(ctx context.Context, r store.Request) (bool, error) {
	_, err := b.WS.File(ctx, r.Base, PlanFile, maxKeyFile)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if errors.Is(err, ErrNotFile) {
		err = nil
	}
	return true, err
}

// noPlanFor is why no list is taken for r, "" when one is. A program that files requests waits
// for an end that it knows, and nobody may ever look at the list. A step is small already.
func noPlanFor(r store.Request) string {
	switch {
	case r.Service != "":
		return "A program filed this request, so it can't become a plan."
	case r.OfPlan != nil:
		return "This request is a step of a plan already, so it can't become a plan."
	}
	return ""
}

// planRead is what a round's PlanFile comes to: steps, or why it is refused, or neither.
type planRead struct {
	steps         []string
	note, refused string
}

// readPlan reads the list that a round brought. Beside a change it is refused, whichever round made
// the change; beside questions it is dropped, as the brief says, and so it is in a round
// for the drawing, whose change is there to be seen.
func (b *Builder) readPlan(ctx context.Context, r store.Request, ing Ingested, asks bool) (planRead, error) {
	unread := ""
	if i := slices.IndexFunc(ing.Refused, func(x Refusal) bool { return x.Path == PlanFile }); i >= 0 {
		if own, err := b.ownPlanFile(ctx, r); err != nil {
			return planRead{}, err
		} else if !own {
			unread = ing.Refused[i].Why
		}
	}
	if strings.TrimSpace(ing.Plan) == "" && unread == "" {
		return planRead{}, nil
	}
	if openDrawing(&r) != nil {
		b.Logf("builder: %s: a plan in the round for the drawing: dropped", r.ID)
		return planRead{}, nil
	}
	const first = " Leave the plan out, build the first part that works by itself, and say in the summary what is left."
	diffs, err := b.diffSince(ctx, r.Base, ing.Commit)
	if err != nil {
		return planRead{}, err
	}
	if len(diffs) > 0 {
		return planRead{refused: "A plan goes alone, and there is a change beside this one." + first}, nil
	}
	if asks {
		b.Logf("builder: %s: a plan beside questions: dropped", r.ID)
		return planRead{}, nil
	}
	if why := noPlanFor(r); why != "" {
		return planRead{refused: why + first}, nil
	}
	if l := r.Latest(); l.TimedOut || l.OverBudget {
		return planRead{refused: "The round ran out of time or budget, so the plan may not be whole."}, nil
	}
	if unread != "" {
		return planRead{refused: fmt.Sprintf("%s wasn't read: %s. Write the whole plan again, as a plain file of at most %d steps of %d characters.", PlanFile, unread, maxPlanSteps, maxStepText)}, nil
	}
	steps, note, why := splitPlan(ing.Plan)
	if why != "" {
		return planRead{refused: why + " Write the whole plan again."}, nil
	}
	return planRead{steps: steps, note: note}, nil
}

// planRefused is the failed check of a round whose list wasn't taken. So the agent hears of it
// like of any other, and the round can't be approved.
func planRefused(why string) store.GateStep {
	return store.GateStep{Step: store.StepReefCheck, ReqIDs: []string{}, Finished: true,
		Diagnostics: []store.Diagnostic{{Severity: store.SevError, ID: "reef/plan", File: PlanFile, Message: why}}}
}

var stepLine = regexp.MustCompile(`^( {0,3})[0-9]{1,3}[.)][ \t]+(.*)$`)

// splitPlan is the steps of a PlanFile, cleaned, and what stands above them. Nothing is cut: a
// list that can't be shown whole as it will be filed is refused, with why.
func splitPlan(text string) (steps []string, note, why string) {
	var above []string
	in := 3 // how far in the first item stands: one further in belongs to the item above it
	for _, l := range strings.Split(lineBreaks.Replace(strings.TrimPrefix(text, "\ufeff")), "\n") {
		if m := stepLine.FindStringSubmatch(l); m != nil && len(m[1]) <= in {
			in = len(m[1])
			steps = append(steps, m[2])
		} else if len(steps) == 0 {
			above = append(above, l)
		} else {
			for range 3 { // as far as the text of "1. " stands in
				l = strings.TrimPrefix(l, " ")
			}
			steps[len(steps)-1] += "\n" + l
		}
	}
	if len(steps) == 0 {
		return nil, "", PlanFile + " has no numbered item."
	}
	for i, s := range steps {
		steps[i] = blankLines.ReplaceAllString(cleanStep(s), "\n\n")
	}
	if why := badSteps(steps, 1); why != "" {
		return nil, "", why
	}
	return steps, cap(redact(cleanText(visible(strings.Join(above, "\n")), maxItem, true)), maxItem), ""
}

// cleanStep is s without what a person can't see. It cuts nothing.
func cleanStep(s string) string {
	return cleanText(visible(s), utf8.RuneCountInString(s)+1, true)
}

// badSteps is why Reef doesn't take a list, "" when it does. It never repeats a key.
func badSteps(steps []string, first int) string {
	if n := len(steps); n < 1 || n > maxPlanSteps {
		return fmt.Sprintf("The plan has %d steps: it needs 1 to %d.", n, maxPlanSteps)
	}
	for i, s := range steps {
		n := utf8.RuneCountInString(s)
		switch {
		case s == "":
			return fmt.Sprintf("Step %d has no text.", first+i)
		case n > maxStepText:
			return fmt.Sprintf("Step %d has %d characters: at most %d are taken.", first+i, n, maxStepText)
		case holdsKey(s):
			return fmt.Sprintf("Step %d holds something shaped like a key or token. Say where the key is kept, not what it is.", first+i)
		}
	}
	return ""
}

// checkSteps refuses steps that couldn't be saved as they were sent. first is the number of the first.
func checkSteps(steps []string, first int) error {
	for i, t := range steps {
		if c := cleanStep(t); c != t {
			why := "an emoji or a hidden character that Reef doesn't keep: take it out"
			if c == strings.TrimSpace(t) {
				why = "space at an end: take it out"
			}
			return verr(fmt.Sprintf("step %d has %s. Nothing was saved", first+i, why))
		}
	}
	if why := badSteps(steps, first); why != "" {
		return verr(why)
	}
	return nil
}

func hasPlan(r store.Request) bool {
	l := r.Latest()
	return r.State == store.Questions && l != nil && len(l.Plan) > 0
}

// ApprovePlan implements api.Service. What the person sent is stored to the byte, or refused:
// they never approve a text that they didn't see.
func (s *Service) ApprovePlan(ctx context.Context, c api.Caller, id string, b api.PlanBody) (api.Detail, error) {
	if err := only(c, onCard...); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	if err := checkSteps(b.Steps, 1); err != nil {
		return api.Detail{}, err
	}
	d, err := s.act(ctx, c, decides, id, store.Planned, store.From(store.Questions, func(r *store.Request) error {
		// Its steps run on the approver's own account, so the same people as for its questions.
		if err := ownerOnly(c, r, "approve its plan", "approve its plan"); err != nil {
			return err
		}
		if !hasPlan(*r) {
			return &store.WrongStateError{State: r.Shown(), Why: "the latest round brought no plan"}
		}
		if l := r.Latest(); b.Round != l.N {
			return &store.StaleError{Round: l.N, Commit: l.Commit, Tree: l.Tree}
		}
		p := &store.Plan{Now: store.PlanRuns, By: c.User, At: s.Now().UTC(), Round: b.Round}
		for _, t := range b.Steps {
			p.Steps = append(p.Steps, store.PlanStep{Text: t})
		}
		r.Plan = p
		return nil
	}))
	if err != nil {
		return d, err
	}
	s.Builder.dropFiles(id)
	s.createMu.Lock()
	s.runPlan(id)
	s.createMu.Unlock()
	// The builder's loop may have filed step 1 first: d is from before that, too.
	if now, err := s.Get(ctx, c, id); err == nil {
		d = now
	}
	return d, nil
}

// dropFiles removes what the rounds of an ended request left. The loop does it for a request
// that ends in one of its steps, and a planned one has none.
func (b *Builder) dropFiles(id string) {
	b.stopTwin(id) // of a change that a later round took back
	if err := os.RemoveAll(filepath.Join(b.State, "agent", id)); err != nil {
		b.Logf("builder: %s: removing its rounds' files: %v", id, err)
	}
}

// planNext is where a plan stands: i is the step that it is at (len(Steps) when all are done).
// file: that step can be filed, and again: once more, as its request ended without it on main.
// stop: a plan that runs stops here, for a person to say how it goes on.
// renew: the id that was saved for it went to another request. why is for the card.
type planNext struct {
	i                  int
	file, again, renew bool
	stop, done         bool
	why                string
}

// nextOf is where wish's plan stands. While the request of any step is open nothing is filed: a
// later one may stand on the very step that would be filed again.
func nextOf(wish store.Request, all []store.Request) planNext {
	n, by := firstLeft(wish, all), byID(all)
	if !n.file {
		return n
	}
	for i, st := range wish.Plan.Steps {
		x := by[st.Request]
		if i == n.i || st.Skipped || x == nil || stepIs(wish, i, *x) == notIts {
			continue
		}
		if openRevert(all, x.ID) != "" {
			return planNext{i: n.i, stop: n.again, why: fmt.Sprintf("A revert of step %d is open. Decide it first.", i+1)}
		}
		if x.State.Terminal() && !x.Rollout.Open() {
			continue
		}
		if x.State.Terminal() { // and its rollout hasn't ended
			return planNext{i: n.i, stop: n.again, why: fmt.Sprintf("Step %d hasn't got to every instance yet. See its card.", i+1)}
		}
		why := fmt.Sprintf("Step %d is still open.", i+1)
		if n.again {
			why = fmt.Sprintf("Step %d is still open, and step %d, which it may stand on, was reverted.", i+1, n.i+1)
		}
		return planNext{i: n.i, stop: n.again, why: why + fmt.Sprintf(" Finish or reject step %d first.", i+1)}
	}
	return n
}

// firstLeft reads the requests of wish's steps, in order. It goes past a step only when that is on the plant.
func firstLeft(wish store.Request, all []store.Request) planNext {
	by := byID(all)
	for i, st := range wish.Plan.Steps {
		if st.Skipped {
			continue
		}
		if st.Request == "" {
			return planNext{i: i, file: true}
		}
		x := by[st.Request]
		if x == nil { // Reef ended between the saved id and the request
			return planNext{i: i, file: true}
		}
		switch stepIs(wish, i, *x) {
		case notIts:
			return planNext{i: i, file: true, renew: true}
		case unsure:
			return planNext{i: i, stop: true, why: fmt.Sprintf("Reef can't tell whether request %s is step %d, so it files nothing.", x.ID, i+1)}
		}
		switch {
		case openRevert(all, x.ID) != "":
			return planNext{i: i, why: fmt.Sprintf("A revert of step %d is open. Decide it first.", i+1)}
		case x.State == store.Rejected || x.State == store.Failed || x.Merge != "" && !onMain(all, *x, 20):
			return planNext{i: i, file: true, again: true}
		case x.State == store.Applied && x.Rollout.Stopped():
			return planNext{i: i, stop: true, why: fmt.Sprintf("Step %d didn't get to every instance. See its card.", i+1)}
		case x.State == store.Applied && x.Rollout.Open():
			return planNext{i: i, why: fmt.Sprintf("Step %d is on its way from one instance to the next.", i+1)}
		case x.State == store.Applied:
		case x.State == store.ApplyFailed, x.State == store.Applying && x.AgainBy() != nil: // Try again: whoever pressed it may not want the rest
			return planNext{i: i, stop: true, why: fmt.Sprintf("Step %d is on main, and the plant didn't take it. Try it again on its card, or revert it.", i+1)}
		case i == len(wish.Plan.Steps)-1:
			return planNext{i: i, why: fmt.Sprintf("Step %d is the last one: the plan is done when it is applied.", i+1)}
		default:
			return planNext{i: i, why: fmt.Sprintf("Step %d comes first: the next one can be filed when it is applied.", i+1)}
		}
	}
	return planNext{i: len(wish.Plan.Steps), done: true, why: "Nothing is left to file."}
}

// underWay: Reef still does something for r by itself.
func underWay(r store.Request) bool {
	return !r.State.Terminal() || r.State == store.Applied && r.Rollout.Open() && !r.Rollout.Stopped()
}

// onMain: main has the change of r, as far as the requests tell. A revert that was itself taken
// out counts for nothing. deep only ends it for files that name each other, which Reef never writes.
func onMain(all []store.Request, r store.Request, deep int) bool {
	return r.Merge != "" && !slices.ContainsFunc(all, func(x store.Request) bool {
		return deep > 0 && x.RevertOf.Names(r.ID) && onMain(all, x, deep-1)
	})
}

type whose int

const (
	its whose = iota
	notIts
	unsure
)

// stepIs says whether x is step i of wish. An older Reef drops the mark of a request that it
// writes; then the text and the person tell. Anything between is for a person.
func stepIs(wish store.Request, i int, x store.Request) whose {
	switch m := x.OfPlan; {
	case m != nil && m.Wish == wish.ID && m.Step == i+1:
		return its
	case m != nil, x.Service != "", x.FromInstance != "", x.Via != "", x.RevertOf != "":
		return notIts
	case x.Text == wish.Plan.Steps[i].Text && x.By == wish.Plan.By:
		return its
	}
	return unsure
}

// reworded are the steps of r's plan, from 1, that don't have the agent's words. The round keeps the
// list as the agent wrote it, so a step that was only moved, or has its old words again, is none.
func reworded(r store.Request) (out []int) {
	i := slices.IndexFunc(r.Rounds, func(x store.Round) bool { return x.N == r.Plan.Round })
	if i < 0 {
		return nil
	}
	for k, st := range r.Plan.Steps {
		if !slices.Contains(r.Rounds[i].Plan, st.Text) {
			out = append(out, k+1)
		}
	}
	return out
}

// planView fills d's PlanView.
func (s *Service) planView(ctx context.Context, d *api.Detail, c api.Caller, r store.Request) error {
	if !hasPlan(r) && (r.State != store.Planned || r.Plan == nil) {
		return nil
	}
	v := &api.PlanView{BudgetUSD: s.Builder.MaxRequestUSD}
	d.PlanView = v
	if r.Plan == nil {
		return nil
	}
	v.Reworded = reworded(r)
	all, err := s.Store.List()
	if err != nil {
		return err
	}
	by := byID(all)
	for i, st := range r.Plan.Steps {
		var state store.State
		filed := ""
		if x := by[st.Request]; x != nil && !st.Skipped {
			switch stepIs(r, i, *x) {
			case its:
				state, filed = x.Shown(), x.CreatedAt.UTC().Format(time.RFC3339)
			case unsure:
				v.Unsure = append(v.Unsure, i+1)
			}
		}
		v.States, v.Filed = append(v.States, state), append(v.Filed, filed)
		if state == store.Queued {
			view, err := s.Builder.waitView(ctx)
			if err != nil {
				s.Logf("service: %s: why step %d waits is unread: %v", r.ID, i+1, err)
			} else if w := s.Builder.waiting(view, *by[st.Request], c.User); w != nil {
				v.Waiting, v.WaitingStep = w.Why, i+1
			}
		}
	}
	if r.Plan.Now == store.PlanEnded {
		return nil
	}
	if only(c, onCard...) == nil && person(c) == nil {
		n := nextOf(r, all)
		v.Why = n.why
		waits := !n.stop && !n.done && v.States[n.i] != "" && underWay(*by[r.Plan.Steps[n.i].Request]) // for that step's own end
		switch _, bad := s.troubles.Load(r.ID); {
		case r.Plan.Now == store.PlanDone: // it offers nothing: when a step was taken out, the loop stops it first
			v.Why = ""
			if bad && moves(r, all) {
				v.Why = notSaved
			}
		case r.Plan.Now == store.PlanRuns && bad && n.file && !n.again:
			v.Why = fmt.Sprintf("Reef couldn't file step %d, and its log says why. It tries again every minute.", n.i+1)
		case r.Plan.Now == store.PlanRuns && bad && moves(r, all):
			v.Why = notSaved
		case r.Plan.Now == store.PlanRuns && n.again:
			v.Why = endedHow(n.i, *by[r.Plan.Steps[n.i].Request]) + " Reef is about to stop the plan."
		case r.Plan.Now == store.PlanRuns && n.file:
			v.Why = fmt.Sprintf("Reef is about to file step %d.", n.i+1)
		case r.Plan.Now == store.PlanRuns:
			if waits { // as it should
				v.Why = ""
			}
		case c.User != r.Plan.By:
			if !n.done {
				v.Why = r.Plan.By + " approved this plan: only they file its steps."
			}
		default:
			if slices.Contains(v.Unsure, n.i+1) && n.stop {
				if v.Why = settle(n.i, *by[r.Plan.Steps[n.i].Request], all); r.Plan.Why != n.why {
					v.Why = n.why + " " + v.Why
				}
			}
			v.End = !n.done // the loop is about to say that it is done
			if n.file {
				v.Next, v.Again = n.i+1, n.again
			} else if waits {
				v.Resume = n.i + 1
			}
			for i := range r.Plan.Steps {
				if fixed(r, all, i) == "" {
					v.Edit = append(v.Edit, i+1)
				}
			}
		}
	}
	return nil
}

const notSaved = "Reef couldn't save how the plan stands, and its log says why. It tries again every minute."

// settle is what a person does about x, which may be step i or not. fixed holds the step to it.
func settle(i int, x store.Request, all []store.Request) string {
	switch {
	case !x.State.Terminal():
		return "Finish or reject that request first."
	case untaken(x, all):
		return "The plant didn't take that request's change. Try it again on its card, or revert it."
	}
	return fmt.Sprintf("Reword step %d to have it filed, or leave it out.", i+1)
}

// untaken: main has the change of x and the plant doesn't, so that Try again can still run it.
func untaken(x store.Request, all []store.Request) bool {
	return x.State == store.ApplyFailed && onMain(all, x, 20)
}

// planNow is Plan.Now for the list, which also shows a plan that never ran as stopped.
func planNow(r store.Request) store.PlanNow {
	switch {
	case r.State != store.Planned || r.Plan == nil:
		return ""
	case r.Plan.Now == "":
		return store.PlanStopped
	}
	return r.Plan.Now
}

// fixed is why step i can't be skipped or reworded, "" when it can: its request is under way, or on main.
func fixed(wish store.Request, all []store.Request, i int) string {
	st := wish.Plan.Steps[i]
	x := byID(all)[st.Request]
	switch {
	case st.Skipped:
		return "it is left out already"
	case x == nil:
		return ""
	case stepIs(wish, i, *x) != its:
		if !x.State.Terminal() { // it may be the step after all, and then two would be open
			return "request " + x.ID + ", which is saved for it, is still open: finish or withdraw that first"
		}
		if stepIs(wish, i, *x) == unsure && untaken(*x, all) {
			return "request " + x.ID + ", which is saved for it, is on main: revert it first"
		}
		return ""
	case !x.State.Terminal():
		return "its request is still open: finish or withdraw that first"
	case openRevert(all, x.ID) != "":
		return "a revert of it is open: decide that first"
	case onMain(all, *x, 20):
		return "it is on main: revert it first"
	}
	return ""
}

// SteerPlan implements api.Service. steer holds createMu as every filing does: when it has stopped a
// plan, no step is on its way.
func (s *Service) SteerPlan(ctx context.Context, c api.Caller, id string, b api.PlanSteerBody) (api.Detail, error) {
	if err := only(c, onCard...); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	if err := only(c, decides...); err != nil { // the second wall, as act is for a decision
		return api.Detail{}, err
	}
	if b.Do == api.PlanReword { // the text goes through what the list went through
		if err := checkSteps([]string{b.Text}, b.Step); err != nil {
			return api.Detail{}, err
		}
	}
	if !store.ValidID(id) {
		return api.Detail{}, store.ErrNotFound
	}
	r, err := s.steer(c, id, b)
	if err != nil {
		return api.Detail{}, err
	}
	return s.detail(ctx, c, r)
}

func (s *Service) steer(c api.Caller, id string, b api.PlanSteerBody) (store.Request, error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()
	all, err := s.Store.List()
	if err != nil {
		return store.Request{}, err
	}
	r, err := s.Store.Update(id, func(r *store.Request) error {
		no := func(why string) error { return &store.WrongStateError{State: r.Shown(), Why: why} }
		p := r.Plan
		switch {
		case r.State != store.Planned || p == nil:
			return no("it has no approved plan")
		case b.Do == api.PlanStop: // anybody may, as anybody may reject
			if p.Now == store.PlanRuns {
				p.Now, p.Why = store.PlanStopped, "Stopped by "+c.User+"."
			}
			return nil
		case c.User != p.By:
			return &api.Error{Code: api.CodeForbidden, Message: "only " + p.By + ", who approved the plan, changes it"}
		case p.Now == store.PlanRuns:
			return no("the plan is running: stop it first")
		case p.Now == store.PlanEnded:
			return no("the plan was ended")
		case p.Now == store.PlanDone && b.Do == api.PlanEnd: // ended, it wouldn't stop and ask when a revert takes a step out
			return no("the plan is done")
		case b.Do == api.PlanEnd:
			p.Now = store.PlanEnded
			return nil
		case b.Do != api.PlanSkip && b.Do != api.PlanReword:
			return verr("do is stop, skip, reword or end")
		case b.Step < 1 || b.Step > len(p.Steps):
			return no("the plan has no such step")
		}
		st := &p.Steps[b.Step-1]
		if why := fixed(*r, all, b.Step-1); why != "" {
			return no(fmt.Sprintf("step %d stays as it is: %s", b.Step, why))
		}
		if b.Last != st.Request {
			return no(fmt.Sprintf("step %d was filed since the card was read. Look at it again", b.Step))
		}
		if b.Do == api.PlanSkip {
			st.Skipped = true
			return nil
		}
		if x := byID(all)[st.Request]; x != nil && stepIs(*r, b.Step-1, *x) == its {
			st.Earlier = append(st.Earlier, st.Request)
		}
		st.Text, st.Request = b.Text, "" // another text is another request
		return nil
	})
	if err == nil && s.runPlan(id) { // the last step that was left may be the one skipped
		return s.Store.Get(id)
	}
	return r, err
}

// planPause is how long Reef waits before it tries again to file a step that it couldn't file.
const planPause = time.Minute

// runPlans moves each plan on that can move. The builder's loop calls it before every step, so what
// happened while Reef was off is no special case.
func (s *Service) runPlans(all []store.Request) (did bool) {
	for _, r := range all {
		if r.State == store.Planned && r.Plan != nil && moves(r, all) {
			s.createMu.Lock()
			did = s.runPlan(r.ID) || did
			s.createMu.Unlock()
		}
	}
	return did
}

func moves(r store.Request, all []store.Request) bool {
	switch n := nextOf(r, all); r.Plan.Now {
	case store.PlanRuns:
		return n.file || n.stop || n.done
	case store.PlanStopped, "":
		return n.done
	case store.PlanDone: // a revert took a step out since
		return n.file || n.stop || unfiled(r) >= 0
	}
	return false
}

// unfiled is the first step of r's plan that was reworded or never filed, -1 for none.
func unfiled(r store.Request) int {
	return slices.IndexFunc(r.Plan.Steps, func(st store.PlanStep) bool { return !st.Skipped && st.Request == "" })
}

// runPlan does the next thing that wish id's plan has to do by itself, and says whether it did: file
// a step that was never tried, stop, or be done. It never files a step a second time: that is a
// person's word. The caller holds createMu, and everything is read under it. An error is on the
// card and in the log, and a later call tries again.
func (s *Service) runPlan(id string) bool {
	if at, bad := s.troubles.Load(id); bad && s.Now().Sub(at.(time.Time)).Abs() < planPause {
		return false
	}
	did, err := func() (bool, error) {
		wish, err := s.Store.Get(id)
		if err != nil {
			return false, err
		}
		all, err := s.Store.List()
		if err != nil {
			return false, err
		}
		if wish.State != store.Planned || wish.Plan == nil || !moves(wish, all) {
			return false, nil
		}
		n := nextOf(wish, all)
		if n.file && !n.again && wish.Plan.Now == store.PlanRuns {
			_, err := s.file(wish, n)
			return err == nil, err
		}
		_, err = s.Store.Update(id, func(r *store.Request) error {
			if n.done {
				r.Plan.Now, r.Plan.Why = store.PlanDone, ""
				return nil
			}
			why := n.why
			if !n.again && !n.stop { // a done plan: one that runs would have filed it
				i := n.i
				if u := unfiled(wish); u >= 0 {
					i = u
				}
				why = fmt.Sprintf("Step %d isn't filed.", i+1)
			} else if why == "" {
				why = endedHow(n.i, *byID(all)[wish.Plan.Steps[n.i].Request])
			}
			r.Plan.Now, r.Plan.Why = store.PlanStopped, why
			return nil
		})
		return err == nil, err
	}()
	if err != nil {
		s.Logf("service: %s: its plan can't go on, and is tried again in %v: %v", id, planPause, err)
		s.troubles.Store(id, s.Now())
		s.twinChanged(id) // an open card reads it
		return false
	}
	s.troubles.Delete(id)
	return did
}

// endedHow is how step i's request x ended without the step on main.
func endedHow(i int, x store.Request) string {
	how := "was taken out by a revert"
	switch {
	case x.State == store.Failed:
		how = "failed"
	case x.State == store.Rejected && x.Decision != nil && x.Decision.Withdrawn != "":
		how = "was withdrawn"
	case x.State == store.Rejected:
		how = "was rejected"
	}
	return fmt.Sprintf("Step %d %s.", i+1, how)
}

// FileStep implements api.Service: the step that is next, and from then on the plan runs. createMu is
// held over all of it, so two clicks, or a click and a revert, don't cross.
func (s *Service) FileStep(ctx context.Context, c api.Caller, id string, b api.PlanStepBody) (api.CreateResponse, error) {
	if err := only(c, onCard...); err != nil {
		return api.CreateResponse{}, err
	}
	if err := person(c); err != nil {
		return api.CreateResponse{}, err
	}
	s.createMu.Lock()
	defer s.createMu.Unlock()
	wish, err := s.get(id)
	if err != nil {
		return api.CreateResponse{}, err
	}
	no := func(why string) (api.CreateResponse, error) {
		return api.CreateResponse{}, &store.WrongStateError{State: wish.Shown(), Why: why}
	}
	if wish.State != store.Planned || wish.Plan == nil {
		return no("it has no approved plan")
	}
	if wish.Plan.Now == store.PlanEnded {
		return no("the plan was ended")
	}
	// Every step spends on somebody's token, and it is never another's than the approver's.
	// TODO(W4): with rights per user, By must still have the right to file, too.
	if c.User != wish.Plan.By {
		return api.CreateResponse{}, &api.Error{Code: api.CodeForbidden, Message: "only " + wish.Plan.By + ", who approved the plan, files its steps"}
	}
	if err := only(c, decides...); err != nil { // the second wall, as act is for a decision
		return api.CreateResponse{}, err
	}
	all, err := s.Store.List()
	if err != nil {
		return api.CreateResponse{}, err
	}
	if b.Step < 1 || b.Step > len(wish.Plan.Steps) {
		return no("the plan has no such step")
	}
	n, st, by := nextOf(wish, all), wish.Plan.Steps[b.Step-1], byID(all)
	was := by[st.Request]
	if was != nil && stepIs(wish, b.Step-1, *was) == its && !was.State.Terminal() {
		// A click that comes twice was meant for a card without this request: it doesn't undo a stop.
		if wish.Plan.Now != store.PlanRuns && b.Last == was.ID {
			if _, err := s.Store.Update(id, func(r *store.Request) error { r.Plan.Now, r.Plan.Why = store.PlanRuns, ""; return nil }); err != nil {
				return api.CreateResponse{}, err
			}
			s.Builder.Wake()
		}
		return api.CreateResponse{ID: was.ID, Already: was.Shown()}, nil
	}
	if n.i != b.Step-1 || !n.file {
		if n.why == "" {
			n.why = fmt.Sprintf("Step %d comes first.", n.i+1)
		}
		return no(n.why)
	}
	if was != nil && b.Last != st.Request {
		return no("step " + strconv.Itoa(b.Step) + " was filed since the card was read. Look at it again")
	}
	nid, err := s.file(wish, n)
	if err != nil {
		return api.CreateResponse{}, err
	}
	s.troubles.Delete(id)
	return api.CreateResponse{ID: nid}, nil
}

// file files step n.i of wish. The request is the approver's, with the text that they approved. Its
// id is saved on the plan first, so a crash between the two writes leaves a plan whose next
// look makes that very request. The caller holds createMu, and read wish and n under it.
func (s *Service) file(wish store.Request, n planNext) (string, error) {
	st, err := wish.Plan.Steps[n.i], error(nil)
	nid := st.Request
	if fresh := n.again || n.renew || nid == ""; fresh || wish.Plan.Now != store.PlanRuns {
		if fresh {
			if nid, err = s.newID(); err != nil {
				return "", err
			}
		}
		if wish, err = s.Store.Update(wish.ID, func(r *store.Request) error {
			p := &r.Plan.Steps[n.i]
			if n.again {
				p.Earlier = append(p.Earlier, p.Request)
			}
			p.Request, r.Plan.Now, r.Plan.Why = nid, store.PlanRuns, ""
			return nil
		}); err != nil {
			return "", err
		}
		if fresh {
			s.promised[nid] = true
		}
	}
	of := &store.OfPlan{Wish: wish.ID, Step: n.i + 1, Of: len(wish.Plan.Steps)}
	for i, x := range wish.Plan.Steps[:n.i] {
		if x.Skipped {
			of.Skipped = append(of.Skipped, i+1)
		}
	}
	// Of where the wish was filed only the unit goes along: the page, and the element on it, were
	// about the whole. Work that ran on one person's runner stays there.
	err = s.Store.Create(store.Request{ID: nid, Title: title(st.Text), Text: st.Text, By: wish.Plan.By, State: store.Queued,
		Where:    store.Where{Instance: wish.Where.Instance, Unit: wish.Where.Unit},
		Personal: wish.Personal || wish.PickedBy != "",
		OfPlan:   of})
	if err != nil {
		return "", err
	}
	s.Builder.Wake()
	return nid, nil
}

// newID is a free id that isn't promised to a step either: one whose request a crash kept from
// being made. Nor is it one that main has a change of: a store from a copy doesn't know that request, and
// a new one with its id would count as merged. The caller holds createMu.
func (s *Service) newID() (string, error) {
	if s.promised == nil {
		all, err := s.Store.List()
		if err != nil {
			return "", err
		}
		ctx, cancel := anyway()
		defer cancel()
		ms, err := s.Builder.WS.Merges(ctx, "")
		if err != nil {
			return "", fmt.Errorf("main can't be read, and a new request could get the id of an old one: %w", err)
		}
		s.promised = map[string]bool{}
		for _, m := range ms { // once: what this process merges is in its store
			s.promised[m.ID] = true
		}
		for _, r := range all {
			if r.Plan != nil {
				for _, st := range r.Plan.Steps {
					s.promised[st.Request] = true
				}
			}
		}
	}
	id, err := s.Store.NewID()
	for err == nil && s.promised[id] {
		n, _ := strconv.Atoi(id[len(id)-4:]) // NewID's form
		if n >= 9999 {
			return "", errors.New("service: no ids left for today")
		}
		id = fmt.Sprintf("%s%04d", id[:len(id)-4], n+1)
	}
	return id, err
}
