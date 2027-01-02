package main

// What the units of an instance ask about versions, as its role now answers it: a builder from its own repo,
// an instance that follows only for what was signed. The role can change while units run.

import (
	"context"
	"sync/atomic"

	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/unitmoves"
)

// versions answers for one role.
type versions struct {
	Export serve.ExportFunc
	Repo   history
	// Held is the newest go-ahead that the instance holds in this role.
	Held func(ctx context.Context) (unitmoves.Held, error)
}

// ofBuilder are those of an instance that builds: the go-ahead that landed last, or the one of who took over since.
func ofBuilder(d *deps) versions {
	return versions{d.Export, d.Repo, func(ctx context.Context) (unitmoves.Held, error) {
		r, mine, err := remote.Landed(ctx, d.Repo)
		return unitmoves.Held{Record: r, Mine: mine}, err
	}}
}

// history is what is asked of a gitws.Repo.
type history interface {
	Changes(ctx context.Context, from, to string) (map[string][]string, error)
	Gaps(ctx context.Context, from, to, unit string) ([]reconcile.Gap, error)
	LinkCuts(ctx context.Context, from, to string) (map[string][]string, error)
	UnitTree(ctx context.Context, commit, unit string) (string, error)
	UnitsAt(ctx context.Context, commit string) (map[string]map[string]bool, error)
	Homes(ctx context.Context, commit string) (map[string]map[string]bool, error)
}

// roleVersions are the versions of the role that an instance has now. Each call asks once, so it ends with the
// role that it began with.
type roleVersions struct{ now atomic.Pointer[versions] }

func newRoleVersions(v versions) *roleVersions {
	r := &roleVersions{}
	r.now.Store(&v)
	return r
}

// turn has every call from here on answered by v, and gives what answered before.
func (r *roleVersions) turn(v versions) (was versions) { return *r.now.Swap(&v) }

func (r *roleVersions) Export(ctx context.Context, commit, dst string) error {
	return r.now.Load().Export(ctx, commit, dst)
}

func (r *roleVersions) Changes(ctx context.Context, from, to string) (map[string][]string, error) {
	return r.now.Load().Repo.Changes(ctx, from, to)
}

func (r *roleVersions) Gaps(ctx context.Context, from, to, unit string) ([]reconcile.Gap, error) {
	return r.now.Load().Repo.Gaps(ctx, from, to, unit)
}

func (r *roleVersions) Cuts(ctx context.Context, from, to string) (map[string][]string, error) {
	return r.now.Load().Repo.LinkCuts(ctx, from, to)
}

func (r *roleVersions) UnitTree(ctx context.Context, commit, unit string) (string, error) {
	return r.now.Load().Repo.UnitTree(ctx, commit, unit)
}

// mayStart is NautHost.MayStart for the instance name with the state folder state.
func (r *roleVersions) mayStart(name, state string) func(ctx context.Context, unit, commit string) error {
	return func(ctx context.Context, unit, commit string) error {
		v := r.now.Load()
		return unitmoves.Check{State: state, Instance: name, Held: v.Held, At: v.Repo.UnitsAt, Homes: v.Repo.Homes}.MayStart(ctx, unit, commit)
	}
}

// give has nauts and inst ask r, and gives it. Before either is used.
func (r *roleVersions) give(nauts *serve.NautHost, inst *instance.Instance) *roleVersions {
	nauts.Export, nauts.Changes, nauts.Gaps = r.Export, r.Changes, r.Gaps
	nauts.MayStart = r.mayStart(inst.Name, inst.StateDir)
	inst.Rec.Changes, inst.Rec.Cuts, inst.UnitTree = r.Changes, r.Cuts, r.UnitTree
	return r
}
