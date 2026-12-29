package report

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
)

// Changes gives what the instances say of a change that is on main as merge, of the units away
// that others than the builder run. on are the instances that say they run all of it well now;
// nil when one of them doesn't, when the newest go-ahead has a unit no more on its instance, or
// when anything else speaks against it. That a later change took this one back isn't known here. The reports are those of
// this moment, for as many changes as are asked for.
func (b *Book) Changes(ctx context.Context) func(merge string, away []contract.Elsewhere) (said []api.ReportedChange, on []string) {
	sg, ok := b.signed(ctx)
	b.mu.Lock()
	now, last := b.now(), maps.Clone(b.last)
	b.mu.Unlock()
	return func(merge string, away []contract.Elsewhere) (said []api.ReportedChange, on []string) {
		all := ok
		for _, x := range away {
			r := api.ReportedChange{Unit: x.Unit, On: x.On, Removed: x.Removed, Heard: api.HeardNever}
			e, had := last[x.On]
			if e.newer { // what it said before that is no longer what it says
				r.Newer = true
				if e.Report.V != 0 {
					r.Heard, r.At = e.heard(now)
				}
				said, all = append(said, r), false
				continue
			}
			if !had || e.Report.V == 0 {
				said, all = append(said, r), false
				continue
			}
			p := e.Report
			commit, named := sg.Commits[x.On]
			r.Heard, r.At = e.heard(now)
			r.Twice = e.isTwice(now)
			if p.State != OK {
				r.Held = p.State
			}
			var homes map[string]string
			if ok {
				homes = b.homes(ctx, commit, sg)
			}
			gone := homes != nil && homes[x.Unit] != x.On // the newest go-ahead has it no more
			r.State, r.Commit = b.has(ctx, merge, x, p, gone, ok && p.Obeys.Number < sg.Number)
			// Trouble is only that nothing newer comes: it says nothing against what runs.
			all = all && named && r.State == api.ChangeRuns && r.Heard == api.HeardNow && !r.Twice && !gone &&
				(p.State == OK || p.State == Trouble)
			if !slices.Contains(on, x.On) {
				on = append(on, x.On)
			}
			said = append(said, r)
		}
		if !all {
			on = nil
		}
		slices.Sort(on)
		return said, on
	}
}

// has is what p says of the unit x and the change merge, and the version that runs.
func (b *Book) has(ctx context.Context, merge string, x contract.Elsewhere, p Report, gone, behind bool) (state, commit string) {
	var u Unit
	if i := slices.IndexFunc(p.Units, func(u Unit) bool { return u.Unit == x.Unit }); i >= 0 {
		u = p.Units[i]
	}
	if x.Removed && u.Commit != "" {
		return api.ChangeStill, u.Commit
	}
	if u.Commit != "" {
		switch yes, known := b.after(ctx, u.Commit, merge); {
		case !known:
			return api.ChangeUnknown, u.Commit
		case yes && u.Healthy:
			return api.ChangeRuns, u.Commit
		case yes:
			return api.ChangeUnhealthy, u.Commit
		}
	}
	if u.Refused != "" && !x.Removed {
		if yes, _ := b.after(ctx, u.Refused, merge); yes {
			return api.ChangeRefused, u.Commit
		}
	}
	switch {
	case u.Commit != "" || behind:
		return api.ChangeWithout, u.Commit
	case gone:
		return api.ChangeGone, ""
	}
	return api.ChangeDown, ""
}

// after says whether commit is old or comes after it. Not known: this builder doesn't have the
// commit, or git can't look.
func (b *Book) after(ctx context.Context, commit, old string) (yes, known bool) {
	key := [2]string{commit, old}
	b.mu.Lock()
	yes, known = b.afterOf[key]
	b.mu.Unlock()
	if known {
		return yes, true
	}
	yes, err := b.After(ctx, commit, old)
	if err != nil {
		return false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.afterOf == nil || len(b.afterOf) >= 1024 {
		b.afterOf = map[[2]string]bool{}
	}
	b.afterOf[key] = yes // it never changes
	return yes, true
}

// TooOld are the instances, of names and of those that the newest go-ahead names, that haven't
// said that they can read this version of system.yaml. The last report counts, however old it
// is: an instance whose Cuttle was put back since refuses the version by itself.
func (b *Book) TooOld(ctx context.Context, version int, names []string) ([]string, error) {
	sg, err := b.Signed(ctx)
	if err != nil {
		return nil, err
	}
	all := slices.Concat(names, slices.Collect(maps.Keys(sg.Commits)))
	slices.Sort(all)
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.DeleteFunc(slices.Compact(all), func(n string) bool {
		// A report without the field is from a Cuttle that reads version 1.
		return n == sg.Builder || max(1, b.last[n].Report.Reads) >= version
	}), nil
}

// heard is when e's report came, and whether that counts as now.
func (e entry) heard(now time.Time) (string, *time.Time) {
	how, at := api.HeardOnce, e.At
	if e.fresh {
		at = heardAt(now, at)
		if gap(now, e.At) < silentAfter {
			how = api.HeardNow
		}
	}
	if at = at.Round(0).UTC().Truncate(time.Second); at.After(now) {
		return how, nil
	}
	return how, &at
}

// warnFor is how long a warning stays about what may be over by the next report.
const warnFor = 10 * time.Minute

// run is one run of an instance's serve.
type run struct {
	id  string
	seq uint64
	at  time.Time
}

func recent(now, t time.Time) bool { return !t.IsZero() && gap(now, t) < warnFor }

// isTwice: two programs report as this instance. One that is started again never comes back
// with the run before.
func (e entry) isTwice(now time.Time) bool { return recent(now, e.twice) }

// isBack: it obeys an older go-ahead than it did before, or did so a moment ago.
func (e entry) isBack(now time.Time) bool {
	return e.Report.Obeys.Number > 0 && e.Report.Obeys.before(e.High) || recent(now, e.back)
}

// clockOff is how many minutes the instance's clock was ahead when the report came, 0 for less
// than two either way.
func (e entry) clockOff() int {
	if m := int(e.Skew.Round(time.Minute) / time.Minute); m >= 2 || m <= -2 {
		return m
	}
	return 0
}

// before says whether o is an older go-ahead than p. A term belongs to one key of the builder.
func (o Obeys) before(p Obeys) bool {
	return o.Term < p.Term || o.Term == p.Term && o.Number < p.Number
}

// next is the entry after e for the report p, which is taken at at.
func (e entry) next(p Report, at time.Time, sg Signed) entry {
	n := entry{Report: p, At: at, fresh: true, saved: e.saved, Skew: p.Sent.Sub(at.Round(0)), High: e.High, prev: e.prev, twice: e.twice, back: e.back}
	if e.Report.V != 0 && e.Report.Boot != p.Boot {
		if e.prev.id == p.Boot && recent(at, e.prev.at) {
			n.twice = at
		}
		n.prev = run{e.Report.Boot, e.Report.Seq, e.At}
	}
	switch o := p.Obeys; {
	case o.Number == 0: // none yet: no older one either
	case o.before(e.High):
		n.back = at
	case !(Obeys{Term: sg.Term, Number: sg.Number}).before(o): // a number that was never signed isn't kept
		n.High = o
	}
	return n
}

// late: p is from before what is known already.
func (e entry) late(p Report) bool {
	return e.Report.Boot == p.Boot && p.Seq <= e.Report.Seq || e.prev.id == p.Boot && p.Seq <= e.prev.seq
}

// unknownTo marks the versions that this builder doesn't have.
func (b *Book) unknownTo(ctx context.Context, signed string, us []api.ReportedUnit) {
	for i, u := range us {
		if u.Commit != "" && u.Commit != signed {
			_, known := b.after(ctx, u.Commit, u.Commit)
			us[i].Unknown = !known
		}
	}
}
