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
}

// freeze works out what commit does to each instance that it declares, for the try of a rollout that begins
// now. What goes to the instances can be a merge that isn't made yet, so commit need only have its files. nil: no
// instance follows this builder in it, or nobody can say who gets what, and it goes out as it always did.
//
// It compares with what each instance runs, and not with the version before the change: one can be behind
// that, or ahead of it with a change that a revert took out before it got to the others.
func (b *Builder) freeze(ctx context.Context, commit string) ([]rollout.Box, error) {
	if b.Fleet == nil || b.System == nil || b.Remote == nil || !b.Remote.Signs() {
		return nil, nil
	}
	next, err := b.System(commit)
	if err != nil {
		return nil, fmt.Errorf("reading system.yaml of the change: %w", err)
	}
	if !slices.ContainsFunc(next.Instances, func(i system.Instance) bool { return i.Name != b.Instance }) {
		return nil, nil
	}
	landed, err := b.Fleet.Landed(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the last go-ahead: %w", err)
	}
	var out []rollout.Box
	for _, i := range next.Instances {
		x := rollout.Box{Name: i.Name}
		signed, named := landed.Commits[i.Name]
		x.New = !named
		runs, err := b.runsOn(i.Name, commit, signed)
		if err != nil {
			return nil, err
		}
		wanted := next.UnitsOn(i.Name)
		for _, u := range wanted {
			if b.alters(ctx, runs[u], commit, u) {
				x.Runs = append(x.Runs, u)
			}
		}
		for u, c := range runs {
			if c != "" && !slices.Contains(wanted, u) {
				x.Stops = append(x.Stops, u)
			}
		}
		slices.Sort(x.Runs)
		slices.Sort(x.Stops)
		if i.Name == b.Instance { // it has the change before anybody is told of it
			out = slices.Insert(out, 0, x)
		} else {
			out = append(out, x)
		}
	}
	// A git call that was cut off counts as a difference above.
	return out, ctx.Err()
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
	own, root := reconcile.Touches(ChangedByUnit(paths), unit)
	return own || root
}

// newRollout is the rollout of a request whose merge begins its way to the instances, nil without boxes.
func (b *Builder) newRollout(merge string, boxes []rollout.Box) *store.Rollout {
	if len(boxes) == 0 {
		return nil
	}
	return &store.Rollout{Tries: []store.RolloutTry{{Commit: merge, Boxes: boxes, At: b.now().UTC()}}}
}
