// Package reconcile converges the running units to system.yaml at main's
// HEAD.
package reconcile

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/system"
)

// ErrNotActivatable is what Host.Activate returns when no swap was possible:
// the host has no way to do one, or Nautilus answered 404 (it never captured
// the commit) or 409 (topology changed). The reconciler restarts instead, as
// it does after a swap that failed, but doesn't call it a failure.
var ErrNotActivatable = errors.New("commit not activatable")

// ErrNoRoom is in what Keeper.TryKeep returns when nothing more can be written: a unit that is
// stopped then can't come back either.
var ErrNoRoom = errors.New("no room on the disk")

// ErrNotCopied is in what Keeper.StartKeep returns when it needs a copy and can't make one: the
// version wasn't started.
var ErrNotCopied = errors.New("its saved values could not be copied")

// Host is what the reconciler drives: the real implementation supervises
// naut run children, a fake stands in for tests.
type Host interface {
	// System reads system.yaml as of commit.
	System(commit string) (*system.System, error)
	// Running lists the units that run, with the commit each runs.
	Running() map[string]string
	// Start runs unit from commit. Stop stops it.
	Start(ctx context.Context, unit, commit string) error
	Stop(unit string) error
	// Activate warm-swaps the running unit to commit.
	Activate(ctx context.Context, unit, commit string) error
	// Health checks /api/meta answers and the programs run.
	Health(ctx context.Context, unit string) error
}

// Relabeler is an optional Host method: a unit whose running files need no
// change for a commit (nothing it reads changed) is recorded as running that
// commit. Without it the next apply finds the unit behind Prev, and has to
// check its health and compare its commit first.
type Relabeler interface {
	Relabel(unit, commit string)
}

// Ender is an optional Host method: Reef is ending, so no unit runs on or becomes healthy.
type Ender interface {
	Ending() bool
}

// Keeper is an optional part of a Host: it keeps copies of what a unit saved, so that a
// roll-back starts on what the unit had before the version that failed.
type Keeper interface {
	// TryKeep copies the running unit's saved state. An error means that there is no copy,
	// and the unit still runs.
	TryKeep(unit string) error
	// StartKeep is Start, and keeps a copy first if another commit wrote the saved state.
	// With need, no copy means no start.
	StartKeep(ctx context.Context, unit, commit string, need bool) (Kept, error)
	// StartBack starts the unit on commit after a version that failed; k is from that
	// version's own start. It returns what differs, nil for nothing, and whether the unit was started
	// without a copy of what the failed version left.
	StartBack(ctx context.Context, unit, commit string, k Kept) (undone *contract.Undone, noCopy bool, err error)
	// GiveBack is for a unit that has nothing to go back to and was stopped, as its start on commit, which k
	// is from, failed: what an earlier unit of that name had saved is there again as before that start. So
	// it is when whether that is an earlier one couldn't be told. It says whether it put anything back. An
	// error is why that didn't go although it was due.
	GiveBack(unit, commit string, k Kept) (bool, error)
	// Well says that an apply of the unit was OK.
	Well(unit string)
	// Lost is what unit, which runs commit well since the start that k is from, didn't take
	// over of what it had saved: nil for nothing. It never takes long. The one error is
	// contract.ErrCutOff: Reef ended before the answer was there, and the next start gives it.
	// stays is what it goes on with although commit has a new initial value for it.
	Lost(ctx context.Context, unit, commit string, k Kept) (lost, stays *contract.Lost, err error)
}

// Releaser is an optional part of a Host: it stops a unit that goes to another instance.
type Releaser interface {
	// Release stops unit and keeps a copy of what it had saved, also when it has ended already. The error is a *NoCopyError
	// when there is no such copy, and contract.ErrCutOff when Reef ends. Any other one: it may still run here.
	Release(ctx context.Context, unit string) (Released, error)
}

// Released is what a unit left that was stopped for another instance.
type Released struct {
	Values string    // as goahead.Move.Values: the hash of its saved values, or goahead.NoValues
	At     time.Time // when they were saved
	Clean  bool      // its controller ended by itself when it was told to; else they can lack the last seconds
}

// NoCopyError: a unit can't go to another instance, as its saved values can't be copied.
type NoCopyError struct {
	Runs  bool      // the unit wasn't stopped
	First time.Time // when it was: the time of the values in an older copy, zero for none
	Err   error
}

func (e *NoCopyError) Unwrap() error { return e.Err }

func (e *NoCopyError) Error() string {
	switch {
	case e.Runs:
		return "its saved values can't be copied, so it wasn't stopped and runs on here: " + e.Err.Error() + ". Once the cause is gone, it takes the builder's next go-ahead to let it go. A restart of reef serve doesn't help: it stops the unit here, which then stays down until its values can be copied"
	case e.First.IsZero():
		return "it was stopped, and its saved values can't be copied: " + e.Err.Error()
	}
	return "it was stopped, and what it saved last can't be copied. There is an older copy, of " + e.First.UTC().Format("2006-01-02 15:04:05 MST") + ": " + e.Err.Error()
}

// Linker is an optional part of a Host: its units read tags of each other, and a link whose owner has other
// tags than the reader wants is cut when the reader starts.
type Linker interface {
	// Reads gives, by unit, the units that it reads at commit, and those of which it reads something now,
	// over a link that isn't cut, that it doesn't read at commit any more. Nil when nothing is linked here.
	Reads(ctx context.Context, commit string) (reads, drops map[string][]string, err error)
	// Linked are the units that unit, which runs, reads over a link that isn't cut.
	Linked(unit string) []string
	// HoldCut has these links, by reader, cut at each start of it until the next call.
	HoldCut(cuts map[string][]string)
	// LinksMoved says whether unit, which runs, would start with other links cut now. A link to a unit
	// that doesn't run counts as it is. It never takes long.
	LinksMoved(ctx context.Context, unit string) bool
}

// Kept is what a start did about the unit's saved state. The zero value: it ended before
// it came to that, so the state is as the version before left it.
type Kept struct {
	Copy string // the copy that this start made
	Own  bool   // none was due: the version ran on this state before
	None bool   // no copy could be made, and the unit was started
	// Unread: there was a saved state and it can't be read, so the unit started without it.
	Unread bool
	// Remade: what is saved is of a unit that was deleted, so this one, made again, started without it.
	Remade bool
	// Untold: whether that is so couldn't be told, or not be acted on, so it started with what is saved.
	Untold bool
	// NotBack: why a put-back that an earlier Reef began could not be finished, "" when there was none or
	// it was. Set also when the start failed.
	NotBack string
}

// Gap is a time that main was without a unit. Before is the last version of main that still had it, Back
// the first one that has it again, "" for none.
type Gap struct{ Before, Back string }

// Reconciler implements contract.Applier.
type Reconciler struct {
	Host     Host
	Instance string
	// HealthWait is how long a unit gets to become healthy after a change.
	HealthWait time.Duration
	// Changes lists what differs between two commits, as ApplyRequest.Changed does. It is
	// asked for a unit that doesn't run Prev. Without it, or without an answer, such a
	// unit restarts.
	Changes func(ctx context.Context, from, to string) (map[string][]string, error)
	// Cuts gives, by reader, the units whose link to it is broken at to by what was approved between from
	// and to. Those readers start before their owners, with the link cut. Nil, or an error: none does, and
	// each reader finds out at its own start.
	Cuts func(ctx context.Context, from, to string) (map[string][]string, error)

	mu     sync.Mutex      // one apply at a time
	began  map[string]bool // the units that the apply under way started
	lastMu sync.Mutex      // guards last, so /instance never waits on an apply
	last   map[string]contract.UnitApply
	ran    map[string]string // the commit that each unit ran last
}

var _ contract.Applier = (*Reconciler)(nil)

// programExt are the files a warm swap can replace: program sources.
var programExt = map[string]bool{".st": true, ".fbd": true, ".ld": true, ".sfc": true}

// OnlyPrograms reports whether every changed path is something a warm swap
// handles. Nautilus doesn't decide this (it answers 200 for a commit that
// also changed tags: a Nautilus gap), so Reef does. Test files and
// markdown never reach the running controller, so they don't count.
func OnlyPrograms(changed []string) bool {
	for _, p := range changed {
		switch {
		case programExt[strings.ToLower(path.Ext(p))]:
		case strings.HasSuffix(p, "_test.yaml"), strings.HasSuffix(p, ".md"):
		default:
			return false
		}
	}
	return true
}

// rootSafe reports whether every changed file outside the unit dirs (key "")
// is one a running controller can't read. It is an allowlist: system.yaml,
// runner-labels.yaml (Reef's own), AGENTS.md, .gitignore and *.md. In phase 1 naut reads nothing outside its
// own unit dir, which is why relabeling a unit on such a change is safe; any
// other root file (shared/limits.yaml, say) may be read by a later naut, so
// the unit restarts instead.
func rootSafe(changed []string) bool {
	for _, p := range changed {
		switch {
		case p == "system.yaml", p == system.LabelsFile, p == "AGENTS.md", p == ".gitignore":
		case !strings.Contains(p, "/") && strings.HasSuffix(p, ".md"):
		default:
			return false
		}
	}
	return true
}

// TouchesRuntime says whether a change of these files of a unit restarts it.
func TouchesRuntime(changed []string) bool {
	for _, p := range changed {
		if !strings.HasSuffix(p, "_test.yaml") && !strings.HasSuffix(p, ".md") {
			return true
		}
	}
	return false
}

// Touches says what all, the files that differ between what a unit runs and the commit that it
// is brought to (as ApplyRequest.Changed has them), does to it. own: files of its own that it
// runs are among them, so it gets another version. root: files are among them that every unit
// may read, so it restarts, on its own files as they were if not own as well.
func Touches(all map[string][]string, unit string) (own, root bool) {
	return TouchesRuntime(all[unit]), !rootSafe(all[""])
}

// Alters says whether a unit gets another version, or restarts, by all: what differs between what it runs and what
// it is brought to, as Touches has it. The rollout at the builder and the hold of an instance both go by it.
func Alters(all map[string][]string, unit string) bool {
	own, root := Touches(all, unit)
	return own || root
}

// Apply converges this instance to req.Commit, or just the units in req.To to what that has for each. It is
// idempotent: a unit that runs its commit already is reported as ActionNone.
func (r *Reconciler) Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// want are the units to have here, and units those that the apply may touch.
	want, units, running := map[string]bool{}, map[string]bool{}, map[string]string{}
	if req.To != nil {
		req.Prev, req.Changed, req.Stay = "", nil, nil
		for u := range req.To {
			want[u], units[u] = true, true
		}
		running = r.Host.Running()
	} else {
		sys, err := r.Host.System(req.Commit)
		if err != nil && r.ending() {
			return contract.ApplyResult{}, contract.ErrCutOff
		}
		if err != nil {
			return contract.ApplyResult{}, fmt.Errorf("reading system.yaml at %s: %w", req.Commit, err)
		}
		for _, u := range sys.UnitsOn(r.Instance) {
			want[u], units[u] = true, true
		}
		running = r.Host.Running()
		for u := range running {
			units[u] = true
		}
	}
	names := make([]string, 0, len(units))
	for u := range units {
		names = append(names, u)
	}
	sort.Strings(names)

	r.began = map[string]bool{}
	names, first, let := r.linkOrder(ctx, req, names, want, running)
	defer let()
	res := contract.ApplyResult{Commit: req.Commit, OK: true}
	for _, u := range names {
		if r.ending() {
			return contract.ApplyResult{}, contract.ErrCutOff
		}
		one := req
		one.Commit = req.For(u)
		ua := r.applyUnit(ctx, one, u, want[u], running, first[u])
		if !ua.OK && r.ending() {
			return contract.ApplyResult{}, contract.ErrCutOff
		}
		if !ua.OK {
			res.OK = false
		}
		res.Units = append(res.Units, ua)
		r.remember(ua, cmp.Or(req.Stay[u], req.Back[u]))
	}
	let()
	for i := range res.Units {
		ua := &res.Units[i]
		if r.ending() || !r.relink(ctx, ua) {
			continue
		}
		if !ua.OK && r.ending() {
			return contract.ApplyResult{}, contract.ErrCutOff
		}
		res.OK = res.OK && ua.OK
		r.remember(*ua, cmp.Or(req.Stay[ua.Unit], req.Back[ua.Unit]))
	}
	slices.SortFunc(res.Units, func(a, b contract.UnitApply) int { return cmp.Compare(a.Unit, b.Unit) })
	return res, nil
}

// linkOrder gives the order in which the units are brought to the commit: an owner before the units that
// read it, so that each of those is compared with what it will read; units that read each other, and all
// others, by name. But one that stops reading something of an owner comes before that owner, which may not
// have it any more. And the readers whose link the change breaks, as its card said, come before all: first
// has them, and their links are held cut until let is called. Nothing here ever fails an apply.
func (r *Reconciler) linkOrder(ctx context.Context, req contract.ApplyRequest, names []string, want map[string]bool, running map[string]string) (order []string, first map[string]bool, let func()) {
	lk, ok := r.Host.(Linker)
	if !ok {
		return names, nil, func() {}
	}
	reads, drops := readsOf(ctx, lk, req, names)
	cuts := r.cuts(ctx, lk, req, want, running)
	first, seen := map[string]bool{}, map[string]bool{}
	for _, u := range names {
		if len(cuts[u]) > 0 {
			first[u], seen[u] = true, true
			order = append(order, u)
		}
	}
	droppedBy := map[string][]string{}
	for _, u := range names {
		for _, o := range drops[u] {
			droppedBy[o] = append(droppedBy[o], u)
		}
	}
	var visit func(u string)
	visit = func(u string) {
		if seen[u] {
			return
		}
		seen[u] = true
		for _, rd := range droppedBy[u] {
			visit(rd)
		}
		if want[u] {
			owners := slices.Clone(reads[u])
			slices.Sort(owners)
			for _, o := range owners {
				if want[o] && !slices.Contains(drops[u], o) {
					visit(o)
				}
			}
		}
		order = append(order, u)
	}
	for _, u := range names {
		visit(u)
	}
	if len(cuts) == 0 {
		return order, first, func() {}
	}
	lk.HoldCut(cuts)
	return order, first, sync.OnceFunc(func() { lk.HoldCut(nil) })
}

// readsOf is Linker.Reads for these units, each at the commit that it is brought to.
func readsOf(ctx context.Context, lk Linker, req contract.ApplyRequest, names []string) (reads, drops map[string][]string) {
	reads, drops = map[string][]string{}, map[string][]string{}
	type said struct{ reads, drops map[string][]string }
	at := map[string]said{}
	for _, u := range names {
		c := req.For(u)
		s, ok := at[c]
		if !ok {
			var err error
			if s.reads, s.drops, err = lk.Reads(ctx, c); err != nil {
				log.Printf("reef: reconcile: what the units read of each other at %s can't be told, so they go by name: %v", short(c), err)
			}
			at[c] = s
		}
		reads[u], drops[u] = s.reads[u], s.drops[u]
	}
	return reads, drops
}

// cuts are, by reader, the owners whose link the change breaks: both run, the link isn't cut yet, and this apply
// restarts the owner. Any other runs on with what it has.
func (r *Reconciler) cuts(ctx context.Context, lk Linker, req contract.ApplyRequest, want map[string]bool, running map[string]string) map[string][]string {
	if r.Cuts == nil {
		return nil
	}
	said := map[[2]string]map[string][]string{} // by the commit that an owner runs and the one that it gets
	out := map[string][]string{}
	for reader := range running {
		if !want[reader] {
			continue
		}
		for _, o := range lk.Linked(reader) {
			from, to := running[o], req.For(o)
			if from == "" || from == to || from == req.Stay[o] || !want[o] {
				continue
			}
			way := [2]string{from, to}
			if _, ok := said[way]; !ok {
				m, err := r.Cuts(ctx, from, to)
				if err != nil {
					log.Printf("reef: reconcile: which links break between %s and %s can't be told, so each reader finds out when it starts: %v", short(from), short(to), err)
				}
				said[way] = m
			}
			if slices.Contains(said[way][reader], o) && r.restarts(ctx, req, o, from) {
				out[reader] = append(out[reader], o)
			}
		}
	}
	return out
}

// restarts says whether files that the unit, which runs from, reads are others at the commit. When that can't be
// told it is restarted.
func (r *Reconciler) restarts(ctx context.Context, req contract.ApplyRequest, unit, from string) bool {
	all := req.Changed
	if from != req.Prev {
		var err error
		if all, err = r.changes(ctx, from, req.For(unit)); err != nil {
			return true
		}
	}
	own, root := Touches(all, unit)
	return own || root
}

// relink starts a unit that this apply started once more, if it would have other links cut now: the owner
// went back to the version that fits, or came up after its reader. It says whether it changed ua, which it
// does when the unit isn't well on its version after that.
func (r *Reconciler) relink(ctx context.Context, ua *contract.UnitApply) bool {
	lk, ok := r.Host.(Linker)
	if !ok || !r.began[ua.Unit] {
		return false
	}
	cur := r.Host.Running()[ua.Unit]
	if cur == "" || !lk.LinksMoved(ctx, ua.Unit) {
		return false
	}
	log.Printf("reef: reconcile: %s starts once more: what it reads of others fits otherwise now", ua.Unit)
	again := r.restart(ctx, contract.UnitApply{Unit: ua.Unit, OK: true, Commit: cur, At: time.Now()}, ua.Unit, cur, cur)
	if again.OK || again.Untouched {
		return false
	}
	if again.RolledBack && again.Commit == cur {
		log.Printf("reef: WARNING: reconcile: %s runs as before and is well, and its second start for its links went wrong first: %s", ua.Unit, again.Error)
		return false
	}
	why := "it was started once more for its links: " + again.Error
	if ua.Error != "" {
		why = ua.Error + "; " + why
	}
	ua.OK, ua.Error, ua.RolledBack = false, why, false
	return true
}

// Wanted are the units that commit wants here, sorted.
func (r *Reconciler) Wanted(commit string) ([]string, error) {
	sys, err := r.Host.System(commit)
	if err != nil {
		return nil, fmt.Errorf("reading system.yaml at %s: %w", commit, err)
	}
	us := sys.UnitsOn(r.Instance)
	sort.Strings(us)
	return us, nil
}

// Runs gives the commit that each unit runs which commit wants here, or which runs now,
// "" for one that doesn't run. An apply that is under way can change it meanwhile.
func (r *Reconciler) Runs(commit string) (map[string]string, error) {
	sys, err := r.Host.System(commit)
	if err != nil {
		return nil, fmt.Errorf("reading system.yaml at %s: %w", commit, err)
	}
	runs := r.Host.Running()
	for _, u := range sys.UnitsOn(r.Instance) {
		if _, ok := runs[u]; !ok {
			runs[u] = ""
		}
	}
	return runs, nil
}

// remember keeps ua. back is what the unit ran before Reef's start, for one that didn't
// start.
func (r *Reconciler) remember(ua contract.UnitApply, back string) {
	r.lastMu.Lock()
	defer r.lastMu.Unlock()
	if r.last == nil {
		r.last = map[string]contract.UnitApply{}
	}
	r.last[ua.Unit] = ua
	if ua.OK && ua.Action == contract.ActionStop {
		// Taken off this instance. If a change brings it back, it is new there, as after a restart.
		delete(r.ran, ua.Unit)
		return
	}
	if ua.Commit == "" {
		ua.Commit = back
	}
	if ua.Commit != "" {
		if r.ran == nil {
			r.ran = map[string]string{}
		}
		r.ran[ua.Unit] = ua.Commit
	}
}

// Ran is the commit that a unit ran last, also when it doesn't run now: "" when it never ran
// since Reef's start and the start didn't know either, or was taken off this instance since.
func (r *Reconciler) Ran(unit string) string {
	r.lastMu.Lock()
	defer r.lastMu.Unlock()
	return r.ran[unit]
}

// Units lists the units with a last apply outcome, sorted.
func (r *Reconciler) Units() []string {
	r.lastMu.Lock()
	defer r.lastMu.Unlock()
	out := make([]string, 0, len(r.last))
	for u := range r.last {
		out = append(out, u)
	}
	sort.Strings(out)
	return out
}

// LastApply returns a unit's last apply outcome, for /instance.
func (r *Reconciler) LastApply(unit string) (contract.UnitApply, bool) {
	r.lastMu.Lock()
	defer r.lastMu.Unlock()
	ua, ok := r.last[unit]
	return ua, ok
}

func (r *Reconciler) applyUnit(ctx context.Context, req contract.ApplyRequest, unit string, wanted bool, running map[string]string, first bool) contract.UnitApply {
	ua := contract.UnitApply{Unit: unit, Action: contract.ActionNone, OK: true, Commit: running[unit], At: time.Now()}
	cur, isRunning := running[unit]
	fail := func(err error) contract.UnitApply {
		ua.OK, ua.Error = false, err.Error()
		return ua
	}
	switch {
	case !wanted && isRunning && req.Leave[unit] != "":
		ua.Action, ua.RolledBack, ua.Untouched = contract.ActionStop, true, true
		return fail(errors.New(req.Leave[unit]))
	case !wanted && isRunning:
		ua.Action = contract.ActionStop
		if err := r.Host.Stop(unit); err != nil {
			return fail(err)
		}
		ua.Commit = ""
		return ua
	case !wanted:
		return ua
	case !isRunning:
		ua.Action = contract.ActionStart
		if old := req.Stay[unit]; old != "" {
			// The old version wrote what is saved, so this is a start like any other of it. Never
			// OK: the instance would note that every unit runs Commit. No put-back can be under way here,
			// which StartBack would not tell of: Reef was killed in that one, so its apply has no result,
			// and is tried again instead.
			ua.OK, ua.NotTried, ua.Error = false, true, req.NotTried(unit)
			return r.putBack(ctx, ua, old, &Kept{})
		}
		back := req.Back[unit]
		// With something to go back to, no copy means that: it needs none.
		k, err := r.start(ctx, unit, req.Commit, back != "")
		ua.NoCopy = k.None && err == nil
		if err != nil {
			if back != "" {
				ua.NotTried = errors.Is(err, ErrNotCopied)
				return r.rollback(ctx, ua, back, err, &k)
			}
			ua = fail(err)
			r.giveBack(&ua, req.Commit, &k)
			return ua
		}
		return r.settle(ctx, ua, req.Commit, back, &k)
	case first && cur == req.Stay[unit]:
		// It stays on its version, and starts on it with the link cut.
		ua = r.restart(ctx, ua, unit, cur, cur)
		ua.OK, ua.NotTried = false, true
		ua.Error = strings.TrimSuffix(req.NotTried(unit)+"; "+ua.Error, "; ")
		ua.RolledBack = ua.Commit == cur && r.Host.Running()[unit] == cur
		return ua
	case cur == req.Stay[unit]:
		// It runs what it is to stay on. What was said when it didn't take Commit stands.
		if last, ok := r.LastApply(unit); ok && !last.OK {
			return last
		}
		ua.RolledBack, ua.NotTried = true, true
		return fail(errors.New(req.NotTried(unit)))
	case first:
		return r.restart(ctx, ua, unit, req.Commit, cur)
	case cur == req.Commit:
		// Already there. An apply can follow the start that brought it there, as after a
		// Reef that ended in the middle of one. What that start found the version didn't
		// take over, and what it kept, belongs to the change, so what was said of it stands.
		if last, ok := r.LastApply(unit); ok && last.OK && !last.RolledBack && last.Commit == cur && (last.Lost != nil || last.Stays != nil) {
			for _, p := range []**contract.Lost{&last.Lost, &last.Stays} {
				if *p != nil {
					l := **p
					l.Lines = slices.Clone(l.Lines)
					*p = &l
				}
			}
			return last
		}
		return ua // idempotent
	}
	// Changed is relative to Prev, and says what differs from what the unit runs only if
	// the unit runs Prev. It may run an older commit: after a failed apply that rolled
	// back, or when main moved with no apply (the record of a rejection). The changes in
	// between (a tag, say) must not be skipped or half-applied, so then the unit's own
	// commit is compared. It may also be sick since that rollback. No later apply has to
	// touch it then (the revert of the change that failed doesn't), so one that is
	// unhealthy restarts here, and is checked again.
	all := req.Changed
	if cur != req.Prev {
		err := r.Host.Health(ctx, unit)
		if err != nil {
			log.Printf("reef: reconcile: %s runs %s, not Prev %s, and is unhealthy; restarting: %v", unit, short(cur), short(req.Prev), err)
			return r.restart(ctx, ua, unit, req.Commit, cur)
		}
		if all, err = r.changes(ctx, cur, req.Commit); err != nil {
			log.Printf("reef: reconcile: %s runs %s, not Prev %s; restarting: %v", unit, short(cur), short(req.Prev), err)
			return r.restart(ctx, ua, unit, req.Commit, cur)
		}
	}
	changed := all[unit]
	own, root := Touches(all, unit)
	if root {
		return r.restart(ctx, ua, unit, req.Commit, cur)
	}
	if !own {
		// Nothing the running controller reads changed: it keeps running, and
		// the host records it on the new commit, so the next apply finds it
		// on Prev.
		if rl, ok := r.Host.(Relabeler); ok {
			rl.Relabel(unit, req.Commit)
		}
		ua.Commit = req.Commit
		return ua
	}
	if OnlyPrograms(changed) {
		ua.Action = contract.ActionActivate
		err := r.Host.Activate(ctx, unit, req.Commit)
		if err == nil {
			return r.settle(ctx, ua, req.Commit, cur, nil)
		}
		if errors.Is(err, ErrNotActivatable) {
			log.Printf("reef: reconcile: %s: restarting to apply %s: %v", unit, short(req.Commit), err)
		} else {
			log.Printf("reef: reconcile: %s: activate %s failed (%v); restarting instead", unit, short(req.Commit), err)
		}
	}
	return r.restart(ctx, ua, unit, req.Commit, cur)
}

// Release stops unit, which goes to another instance (Releaser). Like an apply, it is the only one at its time.
func (r *Reconciler) Release(ctx context.Context, unit string) (Released, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rl, ok := r.Host.(Releaser)
	if !ok {
		return Released{}, errors.New("nothing here can release a unit")
	}
	was := r.Host.Running()[unit]
	out, err := rl.Release(ctx, unit)
	if errors.Is(err, contract.ErrCutOff) {
		return out, err
	}
	ua := contract.UnitApply{Unit: unit, Action: contract.ActionStop, OK: err == nil, At: time.Now()}
	if err != nil {
		ua.Error, ua.Commit = err.Error(), was
		_, ua.Untouched = r.Host.Running()[unit]
		ua.RolledBack = ua.Untouched
	}
	r.remember(ua, "")
	return out, err
}

func (r *Reconciler) changes(ctx context.Context, from, to string) (map[string][]string, error) {
	if r.Changes == nil {
		return nil, errors.New("nothing here compares commits")
	}
	return r.Changes(ctx, from, to)
}

// start starts the unit, with a copy of its saved state if the host keeps any.
func (r *Reconciler) start(ctx context.Context, unit, commit string, need bool) (Kept, error) {
	r.began[unit] = true
	if kp, ok := r.Host.(Keeper); ok {
		return kp.StartKeep(ctx, unit, commit, need)
	}
	return Kept{}, r.Host.Start(ctx, unit, commit)
}

// Allower is a Host that can say, before a unit is stopped, that its start would be refused.
type Allower interface {
	// Allowed is nil when unit may start at commit.
	Allowed(ctx context.Context, unit, commit string) error
}

// restart replaces the running version cur. Without a copy of what it saved it isn't stopped,
// unless it is sick: the change may be what cures it. With no room it never is.
func (r *Reconciler) restart(ctx context.Context, ua contract.UnitApply, unit, commit, cur string) contract.UnitApply {
	ua.Action = contract.ActionRestart
	if al, ok := r.Host.(Allower); ok {
		if err := al.Allowed(ctx, unit, commit); err != nil { // the way back would be refused too
			ua.OK, ua.Error = false, "not applied, and the unit was not stopped: "+err.Error()
			ua.RolledBack, ua.Untouched, ua.Commit = true, true, cur
			return ua
		}
	}
	if kp, ok := r.Host.(Keeper); ok {
		if err := kp.TryKeep(unit); err != nil && (errors.Is(err, ErrNoRoom) || r.Host.Health(ctx, unit) == nil) {
			// Before the stop: afterwards the old version may not come back either.
			ua.OK, ua.Error = false, "not applied, and the unit was not stopped: "+err.Error()
			ua.RolledBack, ua.Untouched, ua.Commit = true, true, cur
			return ua
		}
	}
	if err := r.Host.Stop(unit); err != nil {
		ua.OK, ua.Error = false, err.Error()
		return ua
	}
	k, err := r.start(ctx, unit, commit, false)
	ua.NoCopy = k.None && err == nil
	if err != nil {
		return r.rollback(ctx, ua, cur, err, &k)
	}
	return r.settle(ctx, ua, commit, cur, &k)
}

// settle checks health after a change and rolls back to prev on failure. k is from the
// start on commit, nil after a warm swap.
func (r *Reconciler) settle(ctx context.Context, ua contract.UnitApply, commit, prev string, k *Kept) contract.UnitApply {
	err := r.waitHealthy(ctx, ua.Unit)
	if err == nil {
		ua.Commit = commit
		if kp, ok := r.Host.(Keeper); ok {
			kp.Well(ua.Unit)
			if k != nil {
				ua.NotBack = k.NotBack != ""
				var cut error
				if ua.Lost, ua.Stays, cut = kp.Lost(ctx, ua.Unit, commit, *k); cut != nil {
					// The version is well. But a result without the list would stay for good.
					ua.OK, ua.Error = false, cut.Error()
				}
			}
		}
		return ua
	}
	if prev == "" {
		// Nothing to go back to. Don't leave the sick child running, or a
		// later apply would see the unit as running and do nothing.
		if serr := r.Host.Stop(ua.Unit); serr != nil {
			log.Printf("reef: reconcile: %s: stopping the unhealthy unit: %v", ua.Unit, serr)
		}
		ua.OK, ua.Error = false, "unhealthy after start: "+err.Error()
		r.giveBack(&ua, commit, k)
		return ua
	}
	if k == nil {
		// Warm swap back; if that fails too, restart on the previous commit.
		if aerr := r.Host.Activate(ctx, ua.Unit, prev); aerr == nil && r.waitHealthy(ctx, ua.Unit) == nil {
			ua.OK, ua.Error, ua.RolledBack, ua.Commit = false, "unhealthy after activate: "+err.Error(), true, prev
			return ua
		}
		r.stop(ua.Unit)
	}
	return r.rollback(ctx, ua, prev, err, k)
}

// rollback restarts the unit on prev and reports the failure. k is from the start that
// failed; nil after a warm swap, which made no copy: the unit then goes on with what it has.
func (r *Reconciler) rollback(ctx context.Context, ua contract.UnitApply, prev string, cause error, k *Kept) contract.UnitApply {
	ua.OK, ua.Error = false, "apply failed: "+cause.Error()
	if prev == "" {
		return ua
	}
	return r.putBack(ctx, ua, prev, k)
}

// putBack starts the unit on prev, and adds to ua, which has failed, what came of it.
func (r *Reconciler) putBack(ctx context.Context, ua contract.UnitApply, prev string, k *Kept) contract.UnitApply {
	// A cancelled request must not leave the unit stopped.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*r.healthWait()+time.Minute)
	defer cancel()
	r.stop(ua.Unit)
	r.began[ua.Unit] = true
	var err error
	if kp, ok := r.Host.(Keeper); ok && k != nil {
		var none bool
		ua.Undone, none, err = kp.StartBack(ctx, ua.Unit, prev, *k)
		ua.NoCopy = ua.NoCopy || none
		// What an earlier failure left was put back if it is another version's.
		ua.NotBack = ua.Undone != nil && (!ua.Undone.Back || k.NotBack != "" && slices.ContainsFunc(ua.Undone.Lines, func(l contract.UndoneLine) bool { return l.Kind == contract.UndoneOthers }))
	} else {
		err = r.Host.Start(ctx, ua.Unit, prev)
	}
	if err != nil {
		ua.Error += "; rollback to " + short(prev) + " also failed: " + err.Error()
		return ua
	}
	if err := r.waitHealthy(ctx, ua.Unit); err != nil {
		ua.Error += "; rolled back to " + short(prev) + " but it is unhealthy: " + err.Error()
		return ua
	}
	ua.RolledBack, ua.Commit = true, prev
	return ua
}

// giveBack ends a start on commit that failed with nothing to go back to. When Reef is ending that says
// nothing of the version: the next start tries it again. It adds to ua what the result says of it.
func (r *Reconciler) giveBack(ua *contract.UnitApply, commit string, k *Kept) {
	kp, ok := r.Host.(Keeper)
	if !ok || k == nil || r.ending() {
		return
	}
	switch back, err := kp.GiveBack(ua.Unit, commit, *k); {
	case back:
		ua.Error += "; the values that were saved before this start are back in their place"
	case err != nil:
		ua.NotBack = true
		ua.Error += "; the values that were saved before this start could not be put back: " + err.Error()
	case k.NotBack != "":
		ua.NotBack = true
		ua.Error += "; the values that were saved before an earlier start that failed could not be put back: " + k.NotBack
	}
}

func (r *Reconciler) stop(unit string) {
	if err := r.Host.Stop(unit); err != nil {
		log.Printf("reef: reconcile: %s: stop: %v", unit, err)
	}
}

func (r *Reconciler) ending() bool {
	e, ok := r.Host.(Ender)
	return ok && e.Ending()
}

func (r *Reconciler) healthWait() time.Duration {
	if r.HealthWait == 0 {
		return 30 * time.Second
	}
	return r.HealthWait
}

func (r *Reconciler) waitHealthy(ctx context.Context, unit string) error {
	wait := r.healthWait()
	deadline := time.Now().Add(wait)
	for {
		err := r.Host.Health(ctx, unit)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil || r.ending() {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func short(c string) string {
	if len(c) > 8 {
		return c[:8]
	}
	return c
}
