package builder

// What a starting Reef puts on the plant. Nothing runs then, so a wrong commit isn't
// noticed as a change: an undone change would come back without a word, and a unit that
// can't run the commit would stay down although it ran before.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
)

// StartProbe bounds the start's questions to the remote, all together: a black-holed
// remote must not hold the plant back for the git timeout.
const StartProbe = 15 * time.Second

// Ending reports whether ctx is over, or is a moment later. A stop can reach git before Reef
// (systemd and Ctrl-C signal both at once), and what git says then is no answer. It takes a
// moment if nothing ends, so ask it once: at every start, and about an error in an apply.
func Ending(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(300 * time.Millisecond):
		return false
	}
}

// Start is what the choice of the start's commit is made from.
type Start struct {
	Remote Remote // nil: none
	Head   string // local main
	// Floor is the oldest version to start on, which the last catch-up set, "" for none. No unit starts below it: the requests here can be
	// from a copy and older than it, and since their versions a unit can have gone to another instance.
	Floor  string
	List   func() ([]store.Request, error)
	Merges func() ([]Merge, error) // main's, newest first (Workspace.Merges); asked only when needed
	Exists func(commit string) bool
	// Holds: commit is old, or comes after it. What can't be read is a no.
	Holds func(commit, old string) bool
	// Wants: system.yaml at commit has unit on this instance.
	Wants func(commit, unit string) bool
	// Units are the units that system.yaml at commit has on this instance.
	Units func(commit string) ([]string, error)
	// Wrote: the unit's saved file is as commit left it. nil: nobody knows.
	Wrote func(unit, commit string) bool
	// Last is the commit of the last apply in which every unit was OK, "" for unknown.
	Last string
	// Forget drops what Last came from; a start whose plan is Below calls it before it applies.
	Forget func() error
	// PutBack has a start on commit put back what was chosen at the approval of request at that
	// time (Builder.UsePutBack). nil: nobody chooses.
	PutBack func(request, commit string, approved time.Time)
	Logf    func(string, ...any)
}

// StartPlan is that choice.
type StartPlan struct {
	Commit string
	// Back is, by unit, the commit that it ran when it couldn't run what Commit brings.
	Back map[string]string
	// Stay is, by unit, the commit that it starts on instead: it didn't take what Commit brings,
	// and that isn't tried again without a person's word.
	Stay map[string]string
	// Unpushed is the revert that the plant runs and the remote lacks, nil for none.
	Unpushed *api.UnpushedRevert
	// Below: the start leaves Last, so that is no longer what ran everywhere last, also when
	// this start isn't OK on every unit.
	Below bool
	why   string // Unpushed.Why in words
	// arrived are requests that the remote turned out to have: their records don't say so yet.
	arrived []string
	newest  *store.Request // of the newest merge that Commit holds
	cut     *store.Request // whose apply Reef's end cut off, and whose merge Commit is, or holds as the newest when it was a click's; nil: none
	since   string         // what a unit's way back is from: "the restart", or "the change" that was cut off
	undone  map[string]string
	failed  *store.Request  // whose result says what the units in Back, Stay and untried ran; nil: none
	untried map[string]bool // the units that failed's merge was never started on, so this start tries it
}

// Request is the start apply of the plan.
func (p StartPlan) Request() contract.ApplyRequest {
	return contract.ApplyRequest{Commit: p.Commit, Back: p.Back, Stay: p.Stay}
}

// Plan chooses. The plant starts on:
//   - without a remote, local main;
//   - the newest revert that a person sent onto the plant and whose push is owed (StartOn);
//   - else, with a revert on the plant that no push is known to have carried (it ended while
//     Reef ran without a remote): the remote's commit if that holds it, the revert's merge
//     if the remote is behind it, and otherwise the last commit that ran everywhere;
//   - else the commit that the remote holds, or fallbackStart's when it can't be asked.
//
// Whatever that gives, it is never below the floor (notBelow), and nor is what a unit goes back to.
//
// With a remote, a store that can't be read is an error: the start doesn't guess.
func (s Start) Plan(ctx context.Context) (StartPlan, error) {
	p := StartPlan{Commit: s.Head, since: "the restart"}
	if s.Floor != "" && !s.Holds(s.Head, s.Floor) {
		return p, fmt.Errorf("main here, %s, doesn't have %s, the oldest version to start on since the last reef builder catch-up. A unit could have gone to another instance since any older one. "+
			"Run reef builder catch-up again, with --server-gone if the git server is gone for good (see \"Put a builder back from a copy\" in docs/Git-server.md)", s.Head, s.Floor)
	}
	all, err := s.List()
	if err != nil {
		if s.Remote != nil {
			return p, fmt.Errorf("the request store can't be read (%v): not guessing which commit to start on", err)
		}
		s.Logf("reef serve: the request store can't be read (%v): a unit that can't run %s has nothing to go back to", err, s.Head)
		return p, nil
	}
	if s.Remote != nil {
		held, err := s.withRemote(ctx, all, &p)
		if err != nil {
			return p, err
		}
		s.notBelow(&p)
		if p.Unpushed != nil {
			if err := s.others(all, held, &p); err != nil {
				return p, err
			}
		}
	}
	p.Below = s.Last != "" && !s.Holds(p.Commit, s.Last)
	s.back(all, &p)
	return p, nil
}

// Follow has the start on p put in the values that were chosen at the approval of a request
// that it brings and that has no result yet: Reef ended before or in the middle of its apply.
func (s Start) Follow(p StartPlan) {
	if s.PutBack == nil {
		return
	}
	all, err := s.List()
	if err != nil {
		return // Plan has said so
	}
	var ms []Merge
	for _, r := range all {
		if !keepsChoice(r) {
			continue
		}
		merge := r.Merge
		if merge == "" { // it can be on main already
			if ms == nil {
				if ms, err = s.Merges(); err != nil {
					s.Logf("reef serve: main can't be read (%v): a value that was ticked at an approval may not go in at this start", err)
					return
				}
			}
			if i := slices.IndexFunc(ms, func(m Merge) bool { return m.ID == r.ID }); i >= 0 {
				merge = ms[i].Commit
			}
		}
		if merge != "" && (merge == p.Commit || s.Holds(p.Commit, merge)) {
			s.PutBack(r.ID, p.Commit, r.Decision.At)
		}
	}
}

// notBelow is the one place that each choice passes: one that doesn't have the floor is replaced by it.
func (s Start) notBelow(p *StartPlan) {
	if s.Floor != "" && !s.Holds(p.Commit, s.Floor) {
		s.Logf("reef serve: %s is older than %s, the oldest version to start on since the last reef builder catch-up: starting on that one", p.Commit, s.Floor)
		p.Commit = s.Floor
	}
}

// withRemote chooses by what the remote has. held is what it holds of local main.
func (s Start) withRemote(ctx context.Context, all []store.Request, p *StartPlan) (held string, err error) {
	ahead, err := StartOn(all, s.Merges)
	if err != nil {
		return "", err
	}
	if ahead != nil {
		p.Commit = ahead.Merge
		s.Logf("reef serve: starting on %s, the revert %s, which went onto the plant before the remote had it", p.Commit, ahead.ID)
		return held, nil
	}
	rv, err := s.unpushed(all)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, StartProbe)
	defer cancel()
	held, err = s.Remote.HeldHead(ctx, s.Head)
	if rv == nil {
		if err != nil {
			var why string
			p.Commit, why = s.fallbackStart(all)
			s.Logf("reef serve: the remote can't be asked (%v): starting on %s, %s; local main is %s", err, p.Commit, why, s.Head)
			return held, nil
		}
		if p.Commit = held; held != s.Head {
			s.Logf("reef serve: local main %s is ahead of the remote's: starting on the remote's %s", s.Head, held)
		}
		return held, nil
	}

	var ref *RefusedError
	why, has := "", false
	switch {
	case err == nil && held == s.Head:
		// It has all of main, or it is empty.
		p.Commit = held
		has, err = s.Remote.MainHolds(ctx, rv.Merge)
		if err != nil {
			has, why = false, api.UnpushedDown
		} else if !has {
			why = api.UnpushedEmpty
		}
	case err == nil && s.Holds(held, rv.Merge):
		p.Commit, has = held, true
	case err == nil:
		p.Commit, why = rv.Merge, api.UnpushedBehind
	case errors.As(err, &ref) && ref.Diverged:
		// Never on a commit that isn't Reef's, also when it has the revert.
		p.Commit, why = s.lastOr(rv.Merge), api.UnpushedDiverged
		if ok, herr := s.Remote.MainHolds(ctx, rv.Merge); herr == nil {
			has = ok
		}
	case ref != nil:
		p.Commit, why = s.lastOr(rv.Merge), api.UnpushedRefused
	default:
		p.Commit, why = s.lastOr(rv.Merge), api.UnpushedDown
	}
	if has {
		// main alone can be there, put by hand: then the other instances haven't heard of it, and
		// its push stays owed.
		if told, err := s.Remote.Announced(ctx, rv.Merge); err != nil || !told {
			s.Logf("reef serve: the remote has the revert %s, and no go-ahead for it that Reef knows of (%v): starting on %s; local main is %s", rv.ID, err, p.Commit, s.Head)
			return held, nil
		}
		// What lies below it is there too: a record that says otherwise would take a later
		// start, one that can't ask, back to before that.
		for _, r := range all {
			if r.Remote != nil && !pushed(r) && (r.State == store.Applied || r.State == store.ApplyFailed) && s.Holds(rv.Merge, r.Merge) {
				p.arrived = append(p.arrived, r.ID)
			}
		}
		s.Logf("reef serve: the remote has the revert %s: starting on %s; local main is %s", rv.ID, p.Commit, s.Head)
		return held, nil
	}
	p.why = map[string]string{
		api.UnpushedBehind: "its main is behind", api.UnpushedEmpty: "it is empty", api.UnpushedDiverged: "its main was changed by hand",
		api.UnpushedRefused: "it can't be asked: it refused Reef", api.UnpushedDown: "it can't be asked: no answer",
	}[why]
	if err != nil {
		s.Logf("reef serve: asking the remote: %v", err)
	}
	s.Logf("reef serve: the remote isn't known to have the revert %s, which is on the plant (%s): starting on %s; local main is %s", rv.ID, p.why, p.Commit, s.Head)
	p.Unpushed = &api.UnpushedRevert{Request: rv.ID, Commit: rv.Merge, Why: why, Along: []string{}, WentBack: []string{}}
	return held, nil
}

// fallbackStart is the commit to start on when the remote can't be asked,
// and why (for the log). Never a merge that isn't known pushed:
//   - a request merged here whose push of main never went through: the
//     commit before the oldest such merge (its Remote.Onto);
//   - else the newest merge recorded as pushed (only a commit the repo holds);
//   - else local head: no request ever went through the remote.
//
// Oldest and newest are by main's order: a request can be saved again at any time later. A
// merge that main doesn't hold (it was changed by hand) has no place in it and doesn't count.
func (s Start) fallbackStart(all []store.Request) (string, string) {
	var unpushed, pushed *store.Request
	through := false
	for i := range all {
		r := &all[i]
		if r.Remote == nil || r.Merge == "" {
			continue
		}
		through = true
		switch {
		case !r.Remote.MainPushed:
			if (unpushed == nil || s.Holds(unpushed.Merge, r.Merge)) && s.Holds(s.Head, r.Merge) {
				unpushed = r
			}
		case s.Exists(r.Merge):
			if (pushed == nil || s.Holds(r.Merge, pushed.Merge)) && s.Holds(s.Head, r.Merge) {
				pushed = r
			}
		}
	}
	if unpushed != nil {
		if on := unpushed.Remote.Onto; on != "" && s.Exists(on) {
			return on, "the commit before " + unpushed.ID + ", the oldest merge whose push of main never went through"
		}
	}
	if pushed != nil {
		return pushed.Merge, "the newest merge recorded as pushed (" + pushed.ID + ")"
	}
	if through {
		return s.Head, "LOCAL HEAD: requests went through the remote but no commit known to be pushed is in the repo"
	}
	return s.Head, "local head: no request ever went through the remote"
}

// lastOr is the last commit that ran everywhere if it is main's and has the revert, else the
// revert's own.
func (s Start) lastOr(revert string) string {
	if s.Last != "" && s.Holds(s.Head, s.Last) && s.Holds(s.Last, revert) {
		return s.Last
	}
	return revert
}

// unpushed is the newest revert on main that some unit took and that no push is known to
// have carried: every merge up to a pushed one is pushed.
func (s Start) unpushed(all []store.Request) (*store.Request, error) {
	if !slices.ContainsFunc(all, func(r store.Request) bool { return r.RevertOf != "" && !pushed(r) && onPlant(r) }) {
		return nil, nil
	}
	ms, err := s.Merges()
	if err != nil {
		return nil, fmt.Errorf("a revert is on the plant that the remote may lack, and main can't be read: %w", err)
	}
	by := byID(all)
	for _, m := range ms {
		r := by[m.ID]
		switch {
		case r == nil:
		case pushed(*r):
			return nil, nil
		case r.RevertOf != "" && onPlant(*r):
			return r, nil
		}
	}
	return nil, nil
}

// others names, beside the revert, the merges that the next push carries, and those that
// the plant ran and that this start takes off it.
func (s Start) others(all []store.Request, held string, p *StartPlan) error {
	ms, err := s.Merges()
	if err != nil {
		return err
	}
	by, there := byID(all), false
	for _, m := range ms {
		r := by[m.ID]
		if r != nil && pushed(*r) || p.Unpushed.Why == api.UnpushedBehind && s.Holds(held, m.Commit) {
			there = true
		}
		if !there && m.ID != p.Unpushed.Request {
			p.Unpushed.Along = append(p.Unpushed.Along, m.ID)
		}
		if r != nil && onPlant(*r) && !s.Holds(p.Commit, m.Commit) {
			p.Unpushed.WentBack = append(p.Unpushed.WentBack, m.ID)
		}
		if there {
			break
		}
	}
	return nil
}

func byID(all []store.Request) map[string]*store.Request {
	by := make(map[string]*store.Request, len(all))
	for i := range all {
		by[all[i].ID] = &all[i]
	}
	return by
}

func pushed(r store.Request) bool { return r.Remote != nil && r.Remote.MainPushed }

// onPlant: r ended with its merge on at least one unit. One that is tried again since is as
// its last result says.
func onPlant(r store.Request) bool {
	if r.State != store.ApplyFailed && !r.AppliesAgain() {
		return r.State == store.Applied
	}
	return r.Apply != nil && slices.ContainsFunc(r.Apply.Units, func(u contract.UnitApply) bool { return u.OK && u.Commit == r.Merge })
}

// back finds what a unit that can't run the start's commit goes back to: the commit that
// the newest apply in it put the unit back on, or that the unit ran before it and couldn't be put
// back on. When that apply tried its merge on the unit, the start doesn't do so again: the unit
// starts on the old commit at once. A merge whose saved result names no unit (its
// push was refused or stopped, or its apply gave up) changed nothing on the plant, and neither
// did one whose push still waits, so the one below it counts. A later apply that was OK everywhere makes the result old.
//
// The newest merge can have no result because Reef ended in the middle of its apply. A unit
// then goes back to what it ran below that merge: Last, if that is the newer word, or what the
// newest apply there left it on.
func (s Start) back(all []store.Request, p *StartPlan) {
	ms, err := s.Merges()
	if err != nil {
		s.Logf("reef serve: main can't be read (%v): a unit that can't run %s has nothing to go back to", err, p.Commit)
		return
	}
	i := slices.IndexFunc(ms, func(m Merge) bool { return s.Holds(p.Commit, m.Commit) })
	if i < 0 {
		return
	}
	by := byID(all)
	in := ms[i:]
	p.newest = by[ms[i].ID]
	var r, cut *store.Request
	if r = p.newest; r != nil && r.State == store.Applying && !pushWaits(*r) && (r.Apply == nil || r.AppliesAgain()) {
		if r.Merge == p.Commit || r.AppliesAgain() { // above the merge that a click is for are only records
			p.cut = r
		}
		if r.Apply == nil {
			cut, p.since = r, "the change"
			i++
		}
	}
	if cut != nil && s.Last != "" && s.Holds(s.Last, p.Commit) {
		// The start's commit itself ran everywhere once, and only its result wasn't saved. That
		// says nothing of what was there before.
		s.Last = ""
	}
	below := cut != nil && s.Last != "" && s.Holds(cut.Merge, s.Last)
	for ; i < len(ms); i++ {
		if below && s.Holds(s.Last, ms[i].Commit) {
			break
		}
		r = by[ms[i].ID]
		if r != nil && r.Apply == nil && pushWaits(*r) {
			continue
		}
		if r == nil || r.Apply == nil {
			return // nobody knows what it did
		}
		if len(r.Apply.Units) > 0 {
			break
		}
	}
	if below && (i == len(ms) || s.Holds(s.Last, ms[i].Commit)) {
		if s.Units != nil {
			units, err := s.Units(s.Last)
			if err != nil {
				s.Logf("reef serve: which units ran %s, the last commit that was well everywhere, can't be read (%v): a unit that can't run %s has nothing to go back to", s.Last, err, p.Commit)
			}
			for _, u := range units {
				s.goesBack(p, u, s.Last, in, by)
			}
		}
		return
	}
	if i == len(ms) {
		return
	}
	if s.Last != "" && s.Holds(p.Commit, s.Last) && s.Holds(s.Last, ms[i].Commit) {
		return
	}
	p.failed = r
	for _, u := range r.Apply.Units {
		if u.OK && cut == nil || u.Commit == "" || !u.OK && u.Commit == r.Merge || !s.goesBack(p, u.Unit, u.Commit, in, by) {
			continue
		}
		switch {
		case u.OK || cut != nil || r.AppliesAgain():
			// What the start brings was never tried to the end, or a person wants it tried again.
		case u.Untouched || u.NotTried:
			if p.untried == nil {
				p.untried = map[string]bool{}
			}
			p.untried[u.Unit] = true
		case s.Wrote != nil && s.Wrote(u.Unit, u.Commit):
			// Else another version ran since, and the old one could start on what that saved. The
			// way back from a try has the copy from before it.
			if p.Stay == nil {
				p.Stay = map[string]string{}
			}
			p.Stay[u.Unit] = u.Commit
			delete(p.Back, u.Unit)
		}
	}
}

// goesBack notes that unit goes back to commit, if that is on main, below the start's commit and
// not below the floor, and has the unit here.
func (s Start) goesBack(p *StartPlan, unit, commit string, in []Merge, by map[string]*store.Request) bool {
	if commit == p.Commit || !s.Holds(s.Head, commit) || !s.Holds(p.Commit, commit) || s.Floor != "" && !s.Holds(commit, s.Floor) || !s.Wants(commit, unit) {
		return false
	}
	if p.Back == nil {
		p.Back, p.undone = map[string]string{}, map[string]string{}
	}
	p.Back[unit] = commit
	p.undone[unit] = s.undoneIn(commit, in, by)
	return true
}

// pushWaits: r is merged and its push of main isn't through, so its apply can't have begun.
// One that a person sent onto the plant before its push is no such request.
func pushWaits(r store.Request) bool {
	return r.State == store.Applying && r.Remote != nil && !r.Remote.MainPushed && (r.Decision == nil || r.Decision.ApplyNow == nil)
}

// undoneIn is the newest request that commit has and that a revert after it undoes, "" for
// none. ms are the merges from the start's commit down. A revert that is undone itself
// doesn't count.
func (s Start) undoneIn(commit string, ms []Merge, by map[string]*store.Request) string {
	off := map[string]bool{}
	for _, m := range ms {
		if s.Holds(commit, m.Commit) {
			break
		}
		r := by[m.ID]
		if r == nil || r.RevertOf == "" || off[r.ID] {
			continue
		}
		for _, id := range r.RevertOf.Words() { // newest first
			off[id] = true
			if bad := by[id]; bad != nil && bad.Merge != "" && s.Holds(commit, bad.Merge) {
				return bad.ID
			}
		}
	}
	return ""
}

// awayOf are the units of the request id that another instance runs. When they can't be
// read again, they are as the last result of the request names them.
func (b *Builder) awayOf(id string) []contract.Elsewhere {
	r, err := b.Store.Get(id)
	if err != nil {
		return nil
	}
	var res contract.ApplyResult
	ctx, cancel := anyway()
	defer cancel()
	name, err := b.elsewhere(ctx, r)
	if err != nil {
		b.Logf("reef serve: %s: %v", id, err)
		if r.Apply != nil {
			return r.Apply.Elsewhere
		}
		return nil
	}
	name(&res)
	return res.Elsewhere
}

// StartedBefore is the plan of a start that this builder didn't make: the units run already, as an instance that
// followed brought them there with req.
func StartedBefore(req contract.ApplyRequest) StartPlan {
	p := StartPlan{Commit: req.Commit, Back: map[string]string{}, since: "that change"}
	maps.Copy(p.Back, req.Back)
	maps.Copy(p.Back, req.Stay) // no request here says why
	return p
}

// Started tells people what the start did: the log, the revert's activity, and, until it
// is out of date, GET /instance. It is called before Run.
func (b *Builder) Started(p StartPlan, res contract.ApplyResult) {
	b.init()
	failed := map[string]startFailed{}
	var runs map[string]string // nil: not known
	if b.Runs != nil {
		var err error
		if runs, err = b.Runs(p.Commit); err != nil {
			b.Logf("reef serve: what the units run now isn't known: %v", err)
			runs = nil
		}
	}
	for _, u := range res.Units {
		if u.OK {
			continue
		}
		stay := p.Stay[u.Unit]
		f := startFailed{at: u.At, back: cmp.Or(stay, p.Back[u.Unit]), undone: p.undone[u.Unit], notTried: u.NotTried}
		if stay != "" {
			f.request = p.failed.ID
		} else if p.newest != nil {
			f.request = p.newest.ID
		}
		failed[u.Unit] = f
		text := u.Unit + " is down"
		switch {
		case !u.RolledBack && f.back != "" && runs != nil && runs[u.Unit] == "":
			text = u.Unit + " is down: it can't run " + f.back + " either, which it ran before " + p.since
		case !u.RolledBack && f.back != "":
			text = u.Unit + " isn't well on " + f.back + " either, which it ran before " + p.since
		case u.RolledBack:
			text = u.Unit + " runs " + u.Commit + ", as before " + p.since
			if f.undone != "" {
				text += ", and still has the change " + f.undone + " that was undone"
			}
		}
		if stay != "" {
			b.Logf("reef serve: %s didn't take the change %s before, so this start, on %s, doesn't try it again (%s): %s", u.Unit, f.request, p.Commit, u.Error, text)
			continue
		}
		b.Logf("reef serve: %s can't run %s, the start's commit (%s): %s", u.Unit, p.Commit, u.Error, text)
	}
	b.keepTried(p, res)
	if v := p.Unpushed; v != nil {
		v.Elsewhere = b.awayOf(v.Request)
	}
	b.mu.Lock()
	b.unpushed, b.startFailed = p.Unpushed, failed
	b.startApply = nil
	if p.cut != nil && covers(res, runs, p.cut.AppliesAgain()) {
		b.startApply = &startApply{id: p.cut.ID, again: againAt(*p.cut), res: asOf(res, p.cut.Merge, p.Back)}
	}
	b.mu.Unlock()

	if v := p.Unpushed; v != nil {
		text := "On the plant"
		if len(v.Elsewhere) > 0 {
			text = "Sent to the plant; " + contract.AwayText(v.Elsewhere)
		}
		if v.Why == api.UnpushedBehind || v.Why == api.UnpushedEmpty {
			text += ". The git server doesn't have it (" + p.why + ")"
		} else {
			text += ". The git server isn't known to have it (" + p.why + ")"
		}
		if len(v.WentBack) > 0 {
			text += ". Not on the plant, because of that: " + strings.Join(v.WentBack, ", ")
		}
		if r, err := b.Store.Get(v.Request); err == nil {
			b.say(r, text)
		}
	}
	for _, id := range p.arrived {
		_, err := b.Store.Update(id, func(x *store.Request) error {
			if x.Remote == nil || x.Remote.MainPushed {
				return errNoChange
			}
			x.Remote.MainPushed = true
			x.Remote.Detail = "the remote has it: it was found there when Reef started"
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			b.Logf("builder: %s: noting that the remote has it: %v", id, err)
		}
	}
}

// startApply is the start's result, for the request whose apply it was too: Reef ended in
// the middle of that, and the start ran the same merge.
type startApply struct {
	id    string
	again time.Time // of the click that the start answered, zero for none
	res   contract.ApplyResult
	told  bool // the request's activity says so
}

// covers: res says of every unit that runs has, which are all that an apply would touch, what
// it runs now. One that is down doesn't count: trying it once more stops nothing. But a click
// is for one try, so with click it does.
func covers(res contract.ApplyResult, runs map[string]string, click bool) bool {
	if runs == nil {
		return false
	}
	seen := map[string]bool{}
	for _, u := range res.Units {
		seen[u.Unit] = u.OK || u.RolledBack || click
	}
	for u := range runs {
		if !seen[u] {
			return false
		}
	}
	return true
}

// keepTried saves what this start came to on the units that the newest result says were never
// started on its merge. They have been now, so the next start doesn't do it again.
func (b *Builder) keepTried(p StartPlan, res contract.ApplyResult) {
	tried := slices.DeleteFunc(slices.Clone(res.Units), func(u contract.UnitApply) bool { return !p.untried[u.Unit] || u.OK || u.NotTried })
	if len(tried) == 0 {
		return
	}
	var names []string
	r, err := b.Store.Update(p.failed.ID, func(x *store.Request) error {
		names = nil
		if x.Apply == nil || x.Results != p.failed.Results {
			return errNoChange
		}
		for _, u := range tried {
			if j := slices.IndexFunc(x.Apply.Units, func(o contract.UnitApply) bool { return o.Unit == u.Unit }); j >= 0 {
				u.PutBack, u.SetInit = x.Apply.Units[j].PutBack, x.Apply.Units[j].SetInit
				x.Apply.Units[j] = lastRan(u, p.Back)
				names = append(names, u.Unit)
			}
		}
		x.Results++ // a card that shows the old one asks again
		return nil
	})
	if err != nil {
		b.Logf("builder: %s: what the start came to can't be saved, so the next one tries it again: %v", p.failed.ID, err)
		return
	}
	b.say(r, "Reef's start tried this on "+strings.Join(names, ", ")+", which it had not been started on before. It failed, and later starts don't try it again")
}

// lastRan is u with what it ran before the start, by back, when it is down now: the next start
// finds that there.
func lastRan(u contract.UnitApply, back map[string]string) contract.UnitApply {
	if !u.OK && u.Commit == "" {
		u.Commit = back[u.Unit]
	}
	return u
}

// asOf is res of a start on a record above merge, as merge's own: a record changes nothing that a
// unit reads.
func asOf(res contract.ApplyResult, merge string, back map[string]string) contract.ApplyResult {
	units := slices.Clone(res.Units)
	for i := range units {
		if units[i].Commit == res.Commit {
			units[i].Commit = merge
		}
		units[i] = lastRan(units[i], back)
	}
	res.Commit, res.Units = merge, units
	return res
}

func againAt(r store.Request) time.Time {
	if r.AppliesAgain() {
		return r.AgainBy().At
	}
	return time.Time{}
}

// startHas: byStart has a result for r.
func (b *Builder) startHas(r store.Request) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.startApply.of(r)
}

func (s *startApply) of(r store.Request) bool {
	return s != nil && s.id == r.ID && s.res.Commit == r.Merge && s.again.Equal(againAt(r))
}

// byStart is the result that the start had for r, nil when r has to be applied. Another
// apply, or a person who sends r onto the plant again, makes it old for good.
func (b *Builder) byStart(r store.Request) (res *contract.ApplyResult, first bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.startApply
	if !s.of(r) {
		b.startApply = nil
		return nil, false
	}
	x := s.res
	x.AtStart = true
	first, s.told = !s.told, true
	return &x, first
}

// startFailed is a unit that couldn't run the start's commit.
type startFailed struct {
	at           time.Time // of its outcome: a later apply has another
	request      string    // of the newest merge in that commit
	back, undone string
	notTried     bool // the unit wasn't started on it
}

// startNews adds to st what the start did, as far as it still holds.
func (b *Builder) startNews(st *api.InstanceStatus) {
	b.mu.Lock()
	defer b.mu.Unlock()
	st.UnpushedRevert = b.unpushed
	for _, u := range st.Units {
		f, ok := b.startFailed[u.Unit]
		if !ok || u.LastApply == nil || !u.LastApply.At.Equal(f.at) {
			continue
		}
		x := api.StartFailed{Unit: u.Unit, Commit: u.Commit, Request: f.request, NotTried: f.notTried}
		if u.Commit == f.back {
			x.StillHas = f.undone
		}
		st.StartFailed = append(st.StartFailed, x)
	}
}

// carried forgets the revert that the remote lacked once a push of main at commit has it.
func (b *Builder) carried(ctx context.Context, commit string) {
	b.mu.Lock()
	v := b.unpushed
	b.mu.Unlock()
	if v == nil {
		return
	}
	left, err := b.WS.Merges(ctx, commit)
	if err != nil || slices.ContainsFunc(left, func(m Merge) bool { return m.ID == v.Request }) {
		return
	}
	b.mu.Lock()
	b.unpushed = nil
	b.mu.Unlock()
}
