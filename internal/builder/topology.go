package builder

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

// What a change of system.yaml means for the other instances.

// signs: other instances can follow this one.
func (b *Builder) signs() bool { return b.Remote != nil && b.Remote.Signs() }

// othersMayRun reports whether another instance may run units of this system: one can follow this builder, or could
// before this start, which has no key or no git server, or has units by a system.yaml up to commit. A unit that it had
// may run there still, whatever this builder can send it.
func (b *Builder) othersMayRun(ctx context.Context, commit string) (bool, error) {
	if b.signs() {
		return true, nil
	}
	return b.WS.OthersMayRun(ctx, commit)
}

// systems are system.yaml at base and at commit. prev is nil when base's is one that this
// Reef refuses: the change may be what repairs it.
func (b *Builder) systems(base, commit string) (prev, next *system.System, err error) {
	if next, err = b.System(commit); err != nil {
		return nil, nil, err
	}
	prev, err = b.System(base)
	var refused system.Refused
	if errors.As(err, &refused) {
		return nil, next, nil
	}
	return prev, next, err
}

// cantFollow is why the change from base to commit must not reach main: it gives an instance a
// unit that another one had, or has a system.yaml that an instance may be too old for. "" for no
// reason, or while no other instance may run anything.
func (b *Builder) cantFollow(ctx context.Context, base, commit string) (string, error) {
	if b.System == nil || base == commit {
		return "", nil
	}
	if others, err := b.othersMayRun(ctx, commit); err != nil || !others {
		return "", err
	}
	prev, next, err := b.systems(base, commit)
	if err != nil {
		return "", err
	}
	if b.signs() { // else none hears of the change
		if why, err := b.tooNew(ctx, prev, next); err != nil || why != "" {
			return why, err
		}
	}
	homes, err := b.WS.Homes(ctx, commit)
	if err != nil {
		return "", err
	}
	ms := system.Moves(prev, next, homes)
	if len(ms) == 0 {
		return "", nil
	}
	m := ms[0]
	why := fmt.Sprintf("%s goes to %s, and it was on %s, which may be cut off and run it still: Reef can't move a unit between instances yet, nor rename an instance that has units. "+
		"If it was put on %s by mistake, or must move, %s", m.Unit, m.To, strings.Join(m.From, " and "), m.From[0], goahead.ByNewName(m.Unit, strings.Join(m.From, " and "), m.To))
	if len(ms) > 1 {
		why += fmt.Sprintf(" (the same for %d more)", len(ms)-1)
	}
	return why, nil
}

// cantMerge is cantFollow for the request r, whose change goes from base to commit. A revert that would put a unit back on
// the instance that it came from is refused whatever else allows a unit to move: it would start there first and stop on the
// other one later.
func (b *Builder) cantMerge(ctx context.Context, r store.Request, base, commit string) (string, error) {
	if b.System == nil || r.RevertOf == "" || base == commit {
		return b.cantFollow(ctx, base, commit)
	}
	if others, err := b.othersMayRun(ctx, commit); err != nil || !others {
		return "", err
	}
	prev, next, err := b.systems(base, commit)
	if err != nil {
		return "", err
	}
	for _, a := range next.Assign {
		if was := prev.On(a.Unit); was != "" && was != a.On {
			return fmt.Sprintf("it puts %[1]s back on %[2]s, and %[3]s has it now and would still run it: a revert can't move a unit between instances. "+
				"If it must run on %[2]s, %[4]s", a.Unit, a.On, was, goahead.ByNewName(a.Unit, was, a.On)), nil
		}
	}
	return b.cantFollow(ctx, base, commit)
}

// tooNew is why a change to a newer version of system.yaml must wait: an instance that can't read
// it would run on without any later change. Only the step to the version is held back, not what
// comes after it: an instance that is added then can't have reported yet, and runs nothing that
// it could miss a change of.
func (b *Builder) tooNew(ctx context.Context, prev, next *system.System) (string, error) {
	was := 1
	if prev != nil {
		was = prev.Version
	}
	if next.Version <= was {
		return "", nil
	}
	var old []string
	for _, i := range next.Instances {
		if i.Name != b.Instance {
			old = append(old, i.Name)
		}
	}
	if b.TooOld != nil {
		var err error
		if old, err = b.TooOld(ctx, next.Version, old); err != nil {
			return "", err
		}
	}
	if len(old) == 0 {
		return "", nil
	}
	return fmt.Sprintf("system.yaml goes to version %d, and it isn't known that Reef on %s can read that: it would take no change any more. "+
		"Update Reef there and let it report to this builder, or take the instance out of the system first, in a change of its own", next.Version, strings.Join(old, " and ")), nil
}

// topology is what the change of r, from base to commit, does to the units of the instances, for
// the person who decides. "" when no unit stops anywhere and none is put on one, or it can't be read (the checks
// say that).
func (b *Builder) topology(ctx context.Context, r store.Request, base, commit string, changed []string) (string, error) {
	if b.System == nil || !slices.Contains(changed, "system.yaml") {
		return "", nil
	}
	prev, next, err := b.systems(base, commit)
	if Ending(ctx) {
		return "", ctx.Err()
	}
	if err != nil || prev == nil {
		return "", nil
	}
	var say []string
	if stops := system.Stops(prev, next); len(stops) > 0 {
		say = append(say, "THESE UNITS STOP: "+strings.Join(stops[:min(len(stops), 20)], ", "))
		if len(stops) > 20 {
			say[0] += fmt.Sprintf(" and %d more", len(stops)-20)
		}
	}
	why, err := b.cantMerge(ctx, r, base, commit)
	if err != nil {
		return "", err
	}
	if why != "" {
		say = append(say, "This can't be merged: "+why)
	}
	// Last, as it can be long, and who reads the flag cut short must have the others.
	if puts := newlyOn(prev, next); len(puts) > 0 {
		some := strings.Join(puts[:min(len(puts), 20)], ", ")
		if len(puts) > 20 {
			some += fmt.Sprintf(" and %d more", len(puts)-20)
		}
		say = append(say, "New in it: "+some)
	}
	return strings.Join(say, ". "), nil
}

// newlyOn are the units that next puts on an instance and prev has on none, each with its instance.
func newlyOn(prev, next *system.System) (out []string) {
	for _, a := range next.Assign {
		if prev.On(a.Unit) == "" {
			out = append(out, inQuotes(a.Unit)+" on "+inQuotes(a.On))
		}
	}
	return out
}

// withTopology adds what topology says to the flag on system.yaml.
func withTopology(flags []store.Flag, topology string) []store.Flag {
	for i := range flags {
		if flags[i].Kind == store.FlagSystem && topology != "" {
			flags[i].Detail += ". " + topology
		}
	}
	return flags
}

// staysHere refuses r, a revert that a person would put on the plant before its push is
// through, when it reaches a unit of another instance or changes which instance has a unit:
// the others hear of it only with the push, and would run something else until then.
func (b *Builder) staysHere(ctx context.Context, r store.Request) (string, error) {
	l := r.Latest()
	if b.System == nil {
		return "", nil
	}
	if others, err := b.othersMayRun(ctx, l.Commit); err != nil || !others {
		return "", err
	}
	prev, next, err := b.systems(r.Base, l.Commit)
	if err != nil {
		return "", err
	}
	if prev == nil || !slices.Equal(prev.Assign, next.Assign) {
		return "it changes which instance runs which unit, so it goes to the git server first", nil
	}
	changed, err := b.changedSince(ctx, r.Base, l.Commit)
	if err != nil {
		return "", err
	}
	if away, _ := system.Elsewhere(prev, next, b.Instance, touches(changed)); len(away) > 0 {
		return fmt.Sprintf("it changes %s, which %s runs and gets only from the git server", away[0].Unit, away[0].On), nil
	}
	return "", nil
}
