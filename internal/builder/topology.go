package builder

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// What a change of system.yaml means for the other instances.

// signs: other instances can follow this one.
func (b *Builder) signs() bool { return b.Remote != nil && b.Remote.Signs() }

// systems are system.yaml at base and at commit. prev is nil when base's is one that this
// Cuttle refuses: the change may be what repairs it.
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

// movesUnit is why the change from base to commit must not reach main: it gives an instance a
// unit that another one had. "" for no reason, or while no other instance can follow.
func (b *Builder) movesUnit(ctx context.Context, base, commit string) (string, error) {
	if b.System == nil || !b.signs() || base == commit {
		return "", nil
	}
	prev, next, err := b.systems(base, commit)
	if err != nil {
		return "", err
	}
	homes, err := b.WS.Homes(ctx, commit, "")
	if err != nil {
		return "", err
	}
	ms := system.Moves(prev, next, homes)
	if len(ms) == 0 {
		return "", nil
	}
	m := ms[0]
	why := fmt.Sprintf("%s goes to %s, and it was on %s, which may be cut off and run it still: Cuttle can't move a unit between instances yet, nor rename an instance that has units. "+
		"If it was put on %s by mistake, or must move, give it a new name on %s, and take the old one out", m.Unit, m.To, strings.Join(m.From, " and "), m.From[0], m.To)
	if len(ms) > 1 {
		why += fmt.Sprintf(" (the same for %d more)", len(ms)-1)
	}
	return why, nil
}

// topology is what the change from base to commit does to the units of the instances, for
// the person who decides. "" when no unit stops anywhere, or it can't be read (the checks
// say that).
func (b *Builder) topology(ctx context.Context, base, commit string, changed []string) (string, error) {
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
	why, err := b.movesUnit(ctx, base, commit)
	if err != nil {
		return "", err
	}
	if why != "" {
		say = append(say, "This can't be merged: "+why)
	}
	return strings.Join(say, ". "), nil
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
	if b.System == nil || !b.signs() {
		return "", nil
	}
	l := r.Latest()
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
