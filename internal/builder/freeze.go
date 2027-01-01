package builder

import (
	"context"
	"fmt"
	"slices"

	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// Fleet is what a change that goes from one instance to the next needs to know of them.
type Fleet interface {
	// Landed is the go-ahead that the git server took last, the zero value for none. It asks no server.
	Landed(ctx context.Context) (rollout.Landed, error)
	// Seen is what an instance that follows this builder says of itself.
	Seen(instance string) rollout.Seen
	// Own is what each unit here runs, and whether it is healthy.
	Own(ctx context.Context) map[string]rollout.Unit
}

// freezeFor is freeze for r. While r, a revert, takes out a change that is on its way, those that have that one go first.
// When that change is out everywhere, those go first that get the files again that they ran well before it.
func (b *Builder) freezeFor(ctx context.Context, r store.Request, commit string) ([]rollout.Box, error) {
	if !b.leads() {
		return nil, nil
	}
	all, err := b.Store.List()
	if err != nil {
		return nil, err
	}
	return b.freeze(ctx, commit, takesOut(all, r))
}

// taken is what a revert takes out.
type taken struct {
	bad []string // the versions of the changes on their way
	// ran is what the units of each instance ran well before the changes that have been everywhere, by
	// instance and unit. Empty with bad: who never got the newest one waits for the whole window then.
	ran map[string]map[string][]string
	// again: a revert is among it, so a version comes back that somebody took out. That it ran well says nothing
	// then, as a person judged it after that, and nobody is Back.
	again bool
}

func takesOut(all []store.Request, r store.Request) (x taken) {
	if r.RevertOf == "" {
		return x
	}
	x.ran = map[string]map[string][]string{}
	for _, h := range all {
		if !endsRollout(r, h) {
			continue
		}
		x.again = x.again || h.RevertOf != ""
		if h.Rollout == nil {
			continue
		}
		for _, t := range h.Rollout.Tries {
			if h.Rollout.Open() {
				x.bad = append(x.bad, t.Commit)
			}
			for _, b := range t.Boxes {
				for u, c := range b.Ran {
					if x.ran[b.Name] == nil {
						x.ran[b.Name] = map[string][]string{}
					}
					if !slices.Contains(x.ran[b.Name][u], c) {
						x.ran[b.Name][u] = append(x.ran[b.Name][u], c)
					}
				}
			}
		}
	}
	if len(x.bad) > 0 {
		x.ran = nil
	}
	return x
}

// goesBack reports whether commit gives each unit of x that it touches files that the unit ran well before. One that
// loses a unit doesn't count: nobody ever said how it does without.
func (b *Builder) goesBack(ctx context.Context, x rollout.Box, commit string, ran map[string][]string) bool {
	return len(x.Runs) > 0 && len(x.Stops) == 0 && !slices.ContainsFunc(x.Runs, func(u string) bool {
		return !slices.ContainsFunc(ran[u], func(c string) bool { return !b.alters(ctx, c, commit, u) })
	})
}

// ranWell is the version of each of units that the instance says it runs, and is healthy with. None while a person holds
// it: it isn't on what was approved then.
func (b *Builder) ranWell(ctx context.Context, instance string, units []string) map[string]string {
	var now map[string]rollout.Unit
	if instance == b.Instance {
		now = b.Fleet.Own(ctx)
	} else if s := b.Fleet.Seen(instance); s.Heard && !s.Twice && s.Held == nil && !s.HoldUnread {
		now = s.Units
	}
	var ran map[string]string
	for _, u := range units {
		if x := now[u]; x.Commit != "" && x.Healthy {
			if ran == nil {
				ran = map[string]string{}
			}
			ran[u] = x.Commit
		}
	}
	return ran
}

// freeze works out what commit does to each instance that it declares, for the try of a rollout that begins
// now. What goes to the instances can be a merge that isn't made yet, so commit need only have its files. nil: no
// instance follows this builder in it, or nobody can say who gets what, and it goes out as it always did.
//
// It compares with what each instance runs, and not with the version before the change: one can be behind
// that, or ahead of it with a change that a revert took out before it got to the others.
//
// out is what this one takes out, the zero value for no revert.
func (b *Builder) freeze(ctx context.Context, commit string, out taken) ([]rollout.Box, error) {
	if !b.leads() || b.System == nil {
		return nil, nil
	}
	return b.boxesOf(ctx, commit, out, func() (rollout.Landed, error) {
		// A push that brings the bad change to one more can be under way. Since this revert is approved none begins.
		b.landMu.Lock()
		defer b.landMu.Unlock()
		return b.Fleet.Landed(ctx)
	})
}

// boxesOf is freeze with last as the way to read the last go-ahead. commit can be a tree.
func (b *Builder) boxesOf(ctx context.Context, commit string, takes taken, last func() (rollout.Landed, error)) ([]rollout.Box, error) {
	next, err := b.System(commit)
	if err != nil {
		return nil, fmt.Errorf("reading system.yaml of the change: %w", err)
	}
	if !slices.ContainsFunc(next.Instances, func(i system.Instance) bool { return i.Name != b.Instance }) {
		return nil, nil
	}
	landed, err := last()
	if err != nil {
		return nil, fmt.Errorf("reading the last go-ahead: %w", err)
	}
	var own, back, out []rollout.Box
	for _, i := range next.Instances {
		x := rollout.Box{Name: i.Name}
		signed, named := landed.Commits[i.Name]
		x.New = !named
		runs, err := b.runsOn(i.Name, commit, signed)
		if err != nil {
			return nil, err
		}
		wanted := next.UnitsOn(i.Name)
		// One that is on its way to the bad change says that it runs the version before it still.
		toBad := named && slices.Contains(takes.bad, signed)
		// One that is held gets what was signed for it as soon as somebody lets go there, so that counts too.
		held, stays := false, false
		if i.Name != b.Instance {
			if h := b.Fleet.Seen(i.Name).Held; h != nil {
				held, stays = true, !b.endsHold(ctx, i.Name, h.Left, commit)
			}
		}
		for _, u := range wanted {
			if b.alters(ctx, runs[u], commit, u) || (toBad || held && named) && b.alters(ctx, signed, commit, u) {
				x.Runs = append(x.Runs, u)
			}
		}
		for u, c := range runs {
			if c != "" && !slices.Contains(wanted, u) {
				x.Stops = append(x.Stops, u)
			}
		}
		if toBad {
			sys, err := b.System(signed)
			if err != nil {
				return nil, fmt.Errorf("reading system.yaml of the version that %s has: %w", i.Name, err)
			}
			for _, u := range sys.UnitsOn(i.Name) {
				if !slices.Contains(wanted, u) && !slices.Contains(x.Stops, u) {
					x.Stops = append(x.Stops, u)
				}
			}
		}
		if stays { // it never runs commit, so nobody waits for it
			x.Runs, x.Stops = nil, nil
		}
		slices.Sort(x.Runs)
		slices.Sort(x.Stops)
		x.Ran = b.ranWell(ctx, i.Name, x.Runs)
		x.Back = !takes.again && (toBad && len(x.Runs)+len(x.Stops) > 0 || b.goesBack(ctx, x, commit, takes.ran[i.Name]))
		switch {
		case i.Name == b.Instance: // it has the change before anybody is told of it
			own = append(own, x)
		case x.Back:
			back = append(back, x)
		default:
			out = append(out, x)
		}
	}
	// A git call that was cut off counts as a difference above.
	return slices.Concat(own, back, out), ctx.Err()
}

// runsOn is the version that each unit of an instance runs, "" for one that is down. Of one that isn't heard,
// or as which two report, it is what was signed for it last, and with that every other unit
// that it was running when it was heard.
func (b *Builder) runsOn(instance, commit, signed string) (map[string]string, error) {
	runs := map[string]string{}
	if instance == b.Instance {
		if b.Runs != nil {
			now, err := b.Runs(commit)
			if err == nil {
				return now, nil
			}
			b.Logf("builder: what the units here run can't be read, so the last go-ahead counts: %v", err)
		}
	} else {
		s := b.Fleet.Seen(instance)
		for u, x := range s.Units {
			runs[u] = x.Commit
		}
		if s.Heard && !s.Twice && s.Units != nil {
			return runs, nil
		}
	}
	if signed == "" {
		return runs, nil
	}
	// This Cuttle read it when it signed it. If it can't now, its own repo or an older cuttle is what is wrong, and
	// nobody could say which units the instance loses: that is no reason to let the change go.
	sys, err := b.System(signed)
	if err != nil {
		return nil, fmt.Errorf("reading system.yaml of the version that %s has: %w", instance, err)
	}
	for _, u := range sys.UnitsOn(instance) {
		runs[u] = signed
	}
	return runs, nil
}

// alters says whether a unit that runs from, "" for down, is started or altered by to. When the two can't be
// compared it is: a report can name a version that isn't in this repo.
func (b *Builder) alters(ctx context.Context, from, to, unit string) bool {
	if from == "" {
		return true
	}
	paths, err := b.pathsBetween(ctx, from, to)
	if err != nil {
		return true
	}
	return reconcile.Alters(ChangedByUnit(paths), unit)
}

// newRollout is the rollout of a request whose merge begins its way to the instances, nil without boxes.
func (b *Builder) newRollout(merge string, boxes []rollout.Box, d *store.Decision) *store.Rollout {
	if len(boxes) == 0 {
		return nil
	}
	if d != nil {
		withKnown(boxes, d.Holds)
	}
	return &store.Rollout{Tries: []store.RolloutTry{{Commit: merge, Boxes: boxes, At: b.now().UTC()}}}
}
