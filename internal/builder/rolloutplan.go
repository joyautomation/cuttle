package builder

import (
	"context"
	"slices"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

// What the card says before the approval of how a change will go from one instance to the next. It is as live as
// the card is: at the approval the same is worked out again, and that is what counts.

// byHandNamed is how many commits by hand the card names.
const byHandNamed = 10

// RolloutPlan is how r in review would go to the instances, nil when no instance follows this builder. With an error,
// and when r doesn't go together with main, it lacks the instances, and still has the commits by hand: the approval has to name them.
func (b *Builder) RolloutPlan(ctx context.Context, r store.Request) (*api.RolloutPlan, error) {
	commit := lastCommit(r)
	if r.State != store.Review || commit == "" || !b.leads() || b.System == nil {
		return nil, nil
	}
	head, err := b.WS.Head(ctx)
	if err != nil {
		return nil, err
	}
	all, err := b.Store.List()
	if err != nil {
		return nil, err
	}
	t := b.RolloutTimes.withDefaults()
	p := &api.RolloutPlan{Boxes: []api.RolloutPlanBox{}, WindowS: int(t.Window.Seconds()), BackS: int(t.Least.Seconds())}
	if h := endedBy(all, r); h != nil {
		if err := b.planByHand(ctx, p, h, head); err != nil {
			return nil, err
		}
	}
	takes := takesOut(all, r)
	p.BringsBack = takes.again
	p.Boxes, err = b.planBoxes(ctx, r, commit, head, takes)
	if len(p.Boxes) == 0 && p.Ends == "" {
		return nil, err
	}
	return p, err
}

func (b *Builder) planBoxes(ctx context.Context, r store.Request, commit, head string, takes taken) ([]api.RolloutPlanBox, error) {
	out := []api.RolloutPlanBox{}
	commit, err := b.wouldGo(ctx, r, commit, head)
	if err != nil || commit == "" {
		return out, err
	}
	// Without landMu: a card doesn't wait for a push.
	all, err := b.Store.List()
	if err != nil {
		return out, err
	}
	boxes, err := b.boxesOf(ctx, commit, takes, func() (rollout.Landed, error) { return b.Fleet.Landed(ctx) })
	if err != nil { // also a git call that was cut off, which counts as a difference
		return out, err
	}
	for _, x := range boxes {
		y := api.RolloutPlanBox{Name: x.Name, Own: x.Name == b.Instance, Back: x.Back, Runs: x.Runs, Stops: x.Stops}
		if !y.Own && len(x.Runs)+len(x.Stops) > 0 { // nobody waits for the others
			switch s := b.Fleet.Seen(x.Name); {
			case s.HoldUnread && s.Heard:
				y.Trouble = string(rollout.Unread)
			case !s.CanReport:
				y.Trouble = string(rollout.NoToken)
			case s.Twice:
				y.Trouble = string(rollout.Twice)
			case !s.Heard:
				y.Trouble = string(rollout.Silent)
			}
		}
		if !y.Own {
			y.Held = b.planHold(ctx, all, commit, x, b.Fleet.Seen(x.Name))
		}
		out = append(out, y)
	}
	return out, nil
}

// planByHand has p say that its request ends h's way to the instances, and what goes out with that.
func (b *Builder) planByHand(ctx context.Context, p *api.RolloutPlan, h *store.Request, head string) error {
	p.Ends = h.ID
	cs, err := b.byHand(ctx, h, head)
	if err != nil || len(cs) == 0 {
		return err
	}
	p.ByHand, p.ByHandMore = cs[:min(len(cs), byHandNamed)], max(0, len(cs)-byHandNamed)
	paths, err := b.pathsBetween(ctx, h.Rollout.Try().Commit, head)
	if err != nil {
		return err
	}
	p.ByHandShared, p.ByHandUnits = len(ChangedByUnit(paths)[""]) > 0, Units(paths)
	return nil
}

// wouldGo is the version that an approval of r puts on main at head, "" when the two don't go together. It can be a
// tree without a commit.
func (b *Builder) wouldGo(ctx context.Context, r store.Request, commit, head string) (string, error) {
	if on, err := b.after(ctx, commit, head); err != nil || on {
		return commit, err
	}
	key := [3]string{r.ID, commit, head}
	b.mu.Lock()
	tree, ok := b.wouldBe[key]
	b.mu.Unlock()
	if ok {
		return tree, nil
	}
	tree, clash, err := b.wouldMake(ctx, r, head)
	if err != nil {
		return "", err
	}
	if clash {
		tree = ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.wouldBe == nil || len(b.wouldBe) >= 64 {
		b.wouldBe = map[[3]string]string{}
	}
	b.wouldBe[key] = tree
	return tree, nil
}

// endedBy is the request whose way to the instances r, a revert, ends, nil for none.
func endedBy(all []store.Request, r store.Request) *store.Request {
	if r.RevertOf == "" {
		return nil
	}
	for i := range all {
		if all[i].Rollout.Open() && endsRollout(r, all[i]) {
			return &all[i]
		}
	}
	return nil
}

// byHand are the commits on main after h's last try that no instance has and that go out with a revert of h, newest
// first. What they change makes them that, and not what they say of themselves: only Cuttle's own records don't count.
func (b *Builder) byHand(ctx context.Context, h *store.Request, head string) ([]api.HandCommit, error) {
	key := [2]string{h.Rollout.Try().Commit, head}
	b.mu.Lock()
	cs, ok := b.hand[key]
	b.mu.Unlock()
	if ok {
		return cs, nil
	}
	cs, err := b.WS.ByHand(ctx, key[0], key[1])
	if err != nil {
		return nil, err
	}
	for i := range cs {
		cs[i].Author, cs[i].Subject = oneLine(redactOther(cs[i].Author)), oneLine(redactOther(cs[i].Subject))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.hand == nil || len(b.hand) >= 64 {
		b.hand = map[[2]string][]api.HandCommit{}
	}
	b.hand[key] = cs
	return cs, nil
}

// byHandTop is the newest of byHand for r, "" for none, and when r doesn't end the way of a change to the instances.
func (b *Builder) byHandTop(ctx context.Context, r store.Request, head string) (string, error) {
	if r.RevertOf == "" || !b.leads() {
		return "", nil
	}
	all, err := b.Store.List()
	if err != nil {
		return "", err
	}
	h := endedBy(all, r)
	if h == nil {
		return "", nil
	}
	cs, err := b.byHand(ctx, h, head)
	if err != nil || len(cs) == 0 {
		return "", err
	}
	return cs[0].Commit, nil
}

const whyByHand = "somebody put another commit of their own on main meanwhile, and it goes out with this revert. Look at the card again"

// sawByHand refuses the approval of a revert whose card didn't show the last commit by hand.
func (b *Builder) sawByHand(ctx context.Context, r store.Request, saw string) error {
	head, err := b.WS.Head(ctx)
	if err != nil {
		return err
	}
	top, err := b.byHandTop(ctx, r, head)
	if err != nil {
		return err
	}
	if top != saw {
		return &store.WrongStateError{State: r.Shown(), Why: whyByHand}
	}
	return nil
}

// moreByHand goes on a revert that was approved before the last commit by hand was there.
var moreByHand = store.Flag{Kind: store.FlagRebaseMoved, Severity: store.Red,
	Detail: "it was approved, and then somebody put another commit of their own on main, which goes out with this revert. Look at what it is, and decide again."}

// byHandSince sends r, approved, back to review when main has another commit by hand than the approver saw. It looks
// at the head that r is merged onto, and a merge onto any other is refused.
func (b *Builder) byHandSince(ctx context.Context, r store.Request, head string) (back bool, err error) {
	top, err := b.byHandTop(ctx, r, head)
	if err != nil || top == "" || r.Decision == nil || top == r.Decision.ByHand {
		return false, err
	}
	_, err = b.Store.Transition(r.ID, store.Review, store.From(store.Approved, func(x *store.Request) error {
		if err := stillApproved(*x, r); err != nil {
			return err
		}
		x.Decision, x.Stays = nil, nil
		noTrouble(x)
		if !slices.ContainsFunc(x.Flags, func(f store.Flag) bool { return f.Detail == moreByHand.Detail }) {
			x.Flags = addFlag(x.Flags, moreByHand)
		}
		return nil
	}))
	return true, err
}
