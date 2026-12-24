package builder

// What a starting Cuttle puts on the plant. Nothing runs then, so a wrong commit isn't
// noticed as a change: an undone change would come back without a word, and a unit that
// can't run the commit would stay down although it ran before.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// StartProbe bounds the start's questions to the remote, all together: a black-holed
// remote must not hold the plant back for the git timeout.
const StartProbe = 15 * time.Second

// Start is what the choice of the start's commit is made from.
type Start struct {
	Remote Remote // nil: none
	Head   string // local main
	List   func() ([]store.Request, error)
	Merges func() ([]Merge, error) // main's, newest first (Workspace.Merges); asked only when needed
	Exists func(commit string) bool
	// Holds: commit is old, or comes after it. What can't be read is a no.
	Holds func(commit, old string) bool
	// Wants: system.yaml at commit has unit on this instance.
	Wants func(commit, unit string) bool
	// Last is the commit of the last apply in which every unit was OK, "" for unknown.
	Last string
	Logf func(string, ...any)
}

// StartPlan is that choice.
type StartPlan struct {
	Commit string
	// Back is, by unit, the commit that it ran when it couldn't run what Commit brings.
	Back map[string]string
	// Unpushed is the revert that the plant runs and the remote lacks, nil for none.
	Unpushed *api.UnpushedRevert
	why      string // Unpushed.Why in words
	// arrived are requests that the remote turned out to have: their records don't say so yet.
	arrived []string
	newest  *store.Request // of the newest merge that Commit holds
	undone  map[string]string
}

// Request is the start apply of the plan.
func (p StartPlan) Request() contract.ApplyRequest {
	return contract.ApplyRequest{Commit: p.Commit, Back: p.Back}
}

// Plan chooses. The plant starts on:
//   - without a remote, local main;
//   - the newest revert that a person sent onto the plant and whose push is owed (StartOn);
//   - else, with a revert on the plant that no push is known to have carried (it ended while
//     Cuttle ran without a remote): the remote's commit if that holds it, the revert's merge
//     if the remote is behind it, and otherwise the last commit that ran everywhere;
//   - else the commit that the remote holds, or fallbackStart's when it can't be asked.
//
// With a remote, a store that can't be read is an error: the start doesn't guess.
func (s Start) Plan(ctx context.Context) (StartPlan, error) {
	p := StartPlan{Commit: s.Head}
	all, err := s.List()
	if err != nil {
		if s.Remote != nil {
			return p, fmt.Errorf("the request store can't be read (%v): not guessing which commit to start on", err)
		}
		s.Logf("cuttle serve: the request store can't be read (%v): a unit that can't run %s has nothing to go back to", err, s.Head)
		return p, nil
	}
	if s.Remote != nil {
		if err := s.withRemote(ctx, all, &p); err != nil {
			return p, err
		}
	}
	s.back(all, &p)
	return p, nil
}

func (s Start) withRemote(ctx context.Context, all []store.Request, p *StartPlan) error {
	ahead, err := StartOn(all, s.Merges)
	if err != nil {
		return err
	}
	if ahead != nil {
		p.Commit = ahead.Merge
		s.Logf("cuttle serve: starting on %s, the revert %s, which went onto the plant before the remote had it", p.Commit, ahead.ID)
		return nil
	}
	rv, err := s.unpushed(all)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, StartProbe)
	defer cancel()
	held, err := s.Remote.HeldHead(ctx, s.Head)
	if rv == nil {
		if err != nil {
			var why string
			p.Commit, why = fallbackStart(all, s.Head, s.Exists)
			s.Logf("cuttle serve: the remote can't be asked (%v): starting on %s, %s; local main is %s", err, p.Commit, why, s.Head)
			return nil
		}
		if p.Commit = held; held != s.Head {
			s.Logf("cuttle serve: local main %s is ahead of the remote's: starting on the remote's %s", s.Head, held)
		}
		return nil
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
		// Never on a commit that isn't Cuttle's, also when it has the revert.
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
		// What lies below it is there too: a record that says otherwise would take a later
		// start, one that can't ask, back to before that.
		for _, r := range all {
			if r.Remote != nil && !pushed(r) && (r.State == store.Applied || r.State == store.ApplyFailed) && s.Holds(rv.Merge, r.Merge) {
				p.arrived = append(p.arrived, r.ID)
			}
		}
		s.Logf("cuttle serve: the remote has the revert %s: starting on %s; local main is %s", rv.ID, p.Commit, s.Head)
		return nil
	}
	p.why = map[string]string{
		api.UnpushedBehind: "its main is behind", api.UnpushedEmpty: "it is empty", api.UnpushedDiverged: "its main was changed by hand",
		api.UnpushedRefused: "it can't be asked: it refused Cuttle", api.UnpushedDown: "it can't be asked: no answer",
	}[why]
	if err != nil {
		s.Logf("cuttle serve: asking the remote: %v", err)
	}
	s.Logf("cuttle serve: the remote isn't known to have the revert %s, which is on the plant (%s): starting on %s; local main is %s", rv.ID, p.why, p.Commit, s.Head)
	p.Unpushed = &api.UnpushedRevert{Request: rv.ID, Commit: rv.Merge, Why: why, Along: []string{}, WentBack: []string{}}
	return s.others(all, rv, held, p)
}

// fallbackStart is the commit to start on when the remote can't be asked,
// and why (for the log). Never a merge that isn't known pushed:
//   - a request merged here whose push of main never went through: the
//     commit before the oldest such merge (its Remote.Onto);
//   - else the newest merge recorded as pushed (by the store's order, and
//     only a commit the repo holds);
//   - else local head: no request ever went through the remote.
func fallbackStart(all []store.Request, head string, exists func(string) bool) (string, string) {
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
			if unpushed == nil || r.UpdatedAt.Before(unpushed.UpdatedAt) {
				unpushed = r
			}
		case exists(r.Merge):
			if pushed == nil || r.UpdatedAt.After(pushed.UpdatedAt) {
				pushed = r
			}
		}
	}
	if unpushed != nil {
		if on := unpushed.Remote.Onto; on != "" && exists(on) {
			return on, "the commit before " + unpushed.ID + ", the oldest merge whose push of main never went through"
		}
	}
	if pushed != nil {
		return pushed.Merge, "the newest merge recorded as pushed (" + pushed.ID + ")"
	}
	if through {
		return head, "LOCAL HEAD: requests went through the remote but no commit known to be pushed is in the repo"
	}
	return head, "local head: no request ever went through the remote"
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
func (s Start) others(all []store.Request, rv *store.Request, held string, p *StartPlan) error {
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
		if !there && m.ID != rv.ID {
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

// onPlant: r ended with its merge on at least one unit.
func onPlant(r store.Request) bool {
	if r.State != store.ApplyFailed {
		return r.State == store.Applied
	}
	return r.Apply != nil && slices.ContainsFunc(r.Apply.Units, func(u contract.UnitApply) bool { return u.OK && u.Commit == r.Merge })
}

// back finds what a unit that can't run the start's commit goes back to: the commit that
// the apply of the newest merge in it put the unit back on. A later apply that was OK
// everywhere makes that result old.
func (s Start) back(all []store.Request, p *StartPlan) {
	ms, err := s.Merges()
	if err != nil {
		s.Logf("cuttle serve: main can't be read (%v): a unit that can't run %s has nothing to go back to", err, p.Commit)
		return
	}
	i := slices.IndexFunc(ms, func(m Merge) bool { return s.Holds(p.Commit, m.Commit) })
	if i < 0 {
		return
	}
	by := byID(all)
	r := by[ms[i].ID]
	if p.newest = r; r == nil || r.Apply == nil {
		return
	}
	if s.Last != "" && s.Holds(p.Commit, s.Last) && s.Holds(s.Last, ms[i].Commit) {
		return
	}
	for _, u := range r.Apply.Units {
		if !u.RolledBack || u.Commit == p.Commit ||
			!s.Holds(s.Head, u.Commit) || !s.Holds(p.Commit, u.Commit) || !s.Wants(u.Commit, u.Unit) {
			continue
		}
		if p.Back == nil {
			p.Back, p.undone = map[string]string{}, map[string]string{}
		}
		p.Back[u.Unit] = u.Commit
		if bad := by[r.RevertOf]; bad != nil && bad.Merge != "" && s.Holds(u.Commit, bad.Merge) {
			p.undone[u.Unit] = bad.ID
		}
	}
}

// Started tells people what the start did: the log, the revert's activity, and, until it
// is out of date, GET /instance. It is called before Run.
func (b *Builder) Started(p StartPlan, res contract.ApplyResult) {
	b.init()
	failed := map[string]startFailed{}
	for _, u := range res.Units {
		if u.OK {
			continue
		}
		f := startFailed{at: u.At, back: p.Back[u.Unit], undone: p.undone[u.Unit]}
		if p.newest != nil {
			f.request = p.newest.ID
		}
		failed[u.Unit] = f
		text := u.Unit + " is down"
		switch {
		case !u.RolledBack && f.back != "":
			text = u.Unit + " isn't well on " + f.back + " either, which it ran before the restart"
		case u.RolledBack:
			text = u.Unit + " runs " + u.Commit + ", as before the restart"
			if f.undone != "" {
				text += ", and still has the change " + f.undone + " that was undone"
			}
		}
		b.Logf("cuttle serve: %s can't run %s, the start's commit (%s): %s", u.Unit, p.Commit, u.Error, text)
	}
	b.mu.Lock()
	b.unpushed, b.startFailed = p.Unpushed, failed
	b.mu.Unlock()

	if v := p.Unpushed; v != nil {
		text := "On the plant. The git server doesn't have it (" + p.why + ")"
		if v.Why != api.UnpushedBehind && v.Why != api.UnpushedEmpty {
			text = "On the plant. The git server isn't known to have it (" + p.why + ")"
		}
		if len(v.WentBack) > 0 {
			text += ". Not on the plant since this start: " + strings.Join(v.WentBack, ", ")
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
			x.Remote.Detail = "the remote has it: it was found there when Cuttle started"
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			b.Logf("builder: %s: noting that the remote has it: %v", id, err)
		}
	}
}

// startFailed is a unit that couldn't run the start's commit.
type startFailed struct {
	at           time.Time // of its outcome: a later apply has another
	request      string    // of the newest merge in that commit
	back, undone string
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
		x := api.StartFailed{Unit: u.Unit, Commit: u.Commit, Request: f.request}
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
