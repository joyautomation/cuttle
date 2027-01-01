package builder

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/joyautomation/reef/internal/rollout"
	"github.com/joyautomation/reef/internal/store"
)

// The loop lands a change, pushes it for the first instance and applies it here. From then on this file's own
// loop brings it to the others, one after the other, as package rollout says. It is apart from Step, which can
// take many minutes. It touches no unit here, and what it goes on from is what is saved with the request and the
// go-ahead that landed, so a start of Reef goes on where the last one ended.

// DefaultWindow is RolloutTimes.Window when nobody says another one.
const DefaultWindow = 5 * time.Minute

// RolloutTimes are the times of a change that goes from one instance to the next; zero values take the defaults.
type RolloutTimes struct {
	Window time.Duration // an instance has to be well with the change for this long (5 min)
	Least  time.Duration // the same for one that goes back to what it ran before (1 min)
	Grace  time.Duration // it may take this long to get well, or be silent (10 min)
	Look   time.Duration // between two looks (5 s)
}

func (t RolloutTimes) withDefaults() RolloutTimes {
	for _, x := range []struct {
		v   *time.Duration
		def time.Duration
	}{{&t.Window, DefaultWindow}, {&t.Least, time.Minute}, {&t.Grace, 10 * time.Minute}, {&t.Look, 5 * time.Second}} {
		if *x.v == 0 {
			*x.v = x.def
		}
	}
	return t
}

// bringLimit is how long the push of one go-ahead may take. Less than rollout.Unwatched: after that the
// windows would begin again. Variable for tests.
var bringLimit = 50 * time.Second

// grant is what one push may do: bring these instances to commit, in a go-ahead that follows landed. It lives as
// long as that push, under landMu, and is never saved.
type grant struct {
	commit string
	landed rollout.Landed
	to     []string
}

func (b *Builder) setGrant(g *grant) {
	b.mu.Lock()
	b.granted = g
	b.mu.Unlock()
}

func everyone(string) bool { return true }
func nobody(string) bool   { return false }

// MayHave says which instances a go-ahead that follows last may bring to commit (remote.Who). While a change is on
// its way or stopped that is nobody, but for the push that this Reef makes for it just now. It reads the store each
// time, so a stop that was saved counts at once. The remote asks it under its own lock: it takes no lock that is held
// during a call of the remote's.
func (b *Builder) MayHave(ctx context.Context, commit string, last rollout.Landed) (func(instance string) bool, error) {
	all, err := b.Store.List()
	if err != nil {
		return nil, err
	}
	var on *store.Request
	open := false
	for i, r := range all {
		if r.Rollout.Open() {
			open = true
			if r.Rollout.Try().Commit == commit {
				on = &all[i]
			}
		}
	}
	switch {
	case !open:
		if out, err := b.neverOut(ctx, all, commit, last); err != nil {
			return nil, err
		} else if out != "" {
			return nobody, nil
		}
		return everyone, nil
	case on == nil && endsAll(all, commit):
		return everyone, nil
	case on == nil || on.Rollout.Stopped():
		return nobody, nil
	}
	b.mu.Lock()
	g := b.granted
	b.mu.Unlock()
	switch {
	case g == nil || g.commit != commit:
		return nobody, nil
	case !sameLanded(g.landed, last):
		// "Nobody" would be a refusal, which ends the request. Asked again, it is worked out from last.
		return nil, errors.New("builder: another go-ahead landed meanwhile, so who may have this version is worked out again")
	}
	return func(n string) bool { return slices.Contains(g.to, n) }, nil
}

// neverOut is a request whose change commit has, that was to go from one instance to the next, and that no instance was ever
// told of, "" for none. The git server's main can hold it all the same, by somebody's hand. It goes out one after the other, with
// the next change that is approved, and never to all at once.
func (b *Builder) neverOut(ctx context.Context, all []store.Request, commit string, last rollout.Landed) (string, error) {
	if len(last.Commits) == 0 || slices.ContainsFunc(all, func(r store.Request) bool { return r.Merge == commit && r.Rollout == nil }) {
		return "", nil // nobody has a version to stay on, or no instance follows this builder with it
	}
	for _, r := range all {
		if r.Rollout == nil || r.Rollout.End != store.RolloutNever || r.Merge == "" {
			continue
		}
		in, err := b.after(ctx, commit, r.Merge)
		if err != nil {
			return "", err
		}
		for _, c := range last.Commits {
			if !in {
				break
			}
			told, err := b.after(ctx, c, r.Merge)
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			// A version that isn't here any more says nothing of the change. An error would hold up every push.
			in = err != nil || !told
		}
		if in {
			return r.ID, nil
		}
	}
	return "", nil
}

// endsAll: commit is a revert that has no rollout of its own, as no instance follows this builder with it, and
// it takes out what is on its way.
func endsAll(all []store.Request, commit string) bool {
	h := rolling(all)
	return h != nil && slices.ContainsFunc(all, func(r store.Request) bool {
		return commit != "" && r.Merge == commit && r.Rollout == nil && endsRollout(r, *h)
	})
}

func sameLanded(a, b rollout.Landed) bool {
	return a.Term == b.Term && a.Number == b.Number && a.Hash == b.Hash
}

// goingOut: a person approved what takes h's change out, or that is on main. It goes to nobody any more.
func goingOut(all []store.Request, h store.Request) bool {
	return slices.ContainsFunc(all, func(r store.Request) bool {
		return endsRollout(r, h) && (r.Merge != "" || r.State == store.Approved)
	})
}

// onTheWay is the request whose change goes to the instances now, or stands still on its way, nil for none. While
// a revert goes round, that is the revert.
func onTheWay(all []store.Request) *store.Request {
	for i := range all {
		if all[i].Rollout.Open() && !goingOut(all, all[i]) {
			return &all[i]
		}
	}
	return nil
}

// canBring: the builder's own units are through with r, and nothing stopped it.
func canBring(r store.Request) bool {
	return r.Rollout.Open() && !r.Rollout.Stopped() && (r.State == store.Applied || r.State == store.ApplyFailed) &&
		len(r.Rollout.Try().Boxes) > 0 // without them nobody knows who comes first
}

func (b *Builder) planOf(r store.Request) rollout.Plan {
	t, times := r.Rollout.Try(), b.RolloutTimes.withDefaults()
	return rollout.Plan{Commit: t.Commit, Boxes: t.Boxes, Window: times.Window, Grace: times.Grace, Least: times.Least}
}

func haveIt(l rollout.Landed, commit string) (out []string) {
	for _, n := range slices.Sorted(maps.Keys(l.Commits)) {
		if l.Commits[n] == commit {
			out = append(out, n)
		}
	}
	return out
}

// firstPush gives the push of main that begins r's way what it may do, and the func that takes that away again. A
// push that is made again brings it to nobody else.
func (b *Builder) firstPush(ctx context.Context, r store.Request) (func(), error) {
	done := func() { b.setGrant(nil) }
	if !r.Rollout.Open() || b.Fleet == nil {
		return done, nil
	}
	landed, err := b.Fleet.Landed(ctx)
	if err != nil {
		return done, fmt.Errorf("reading the last go-ahead: %w", err)
	}
	p := b.planOf(r)
	g := &grant{commit: p.Commit, landed: landed}
	if len(p.Boxes) > 0 && len(haveIt(landed, p.Commit)) == 0 {
		seen := map[string]rollout.Seen{} // nobody has it, so nobody is looked at, but for who may not be told
		for _, x := range p.Boxes {
			seen[x.Name] = b.lookAt(ctx, p.Commit, x)
		}
		if ctx.Err() != nil {
			return done, ctx.Err()
		}
		var w rollout.Watch
		switch s := w.Next(b.now(), p, landed, seen); s.Do {
		case rollout.Bring:
			g.to = s.Boxes
		case rollout.Halt: // the builder itself has nothing to do for it, and without anybody the push would be refused
			g.to = []string{b.Instance}
		}
	}
	b.setGrant(g)
	return done, nil
}

// goRound looks at the change that is on its way until ctx ends.
func (b *Builder) goRound(ctx context.Context) {
	if !b.leads() {
		if all, err := b.Store.List(); err == nil {
			if r := rolling(all); r != nil {
				b.Logf("builder: WARNING: %s is on its way from one instance to the next, and this start has no git server or no signing key: it goes no further, and nothing else lands. Start Reef with them again", r.ID)
			}
		}
		return
	}
	t := time.NewTicker(b.RolloutTimes.withDefaults().Look)
	defer t.Stop()
	for {
		if err := b.bringOn(ctx); err != nil && ctx.Err() == nil {
			b.roundTrouble(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// leads: other instances can follow this Reef.
func (b *Builder) leads() bool { return b.Fleet != nil && b.Remote != nil && b.Remote.Signs() }

// roundTrouble logs an error of goRound's, once while it is the same.
func (b *Builder) roundTrouble(err error) {
	if s := err.Error(); s != b.roundSaid {
		b.roundSaid = s
		b.Logf("builder: %s", s)
	}
}

// bringOn does what comes next for the change that is on its way. Only goRound calls it.
func (b *Builder) bringOn(ctx context.Context) error {
	all, err := b.Store.List()
	if err != nil {
		return err
	}
	r := onTheWay(all)
	if r == nil {
		b.roundSaid, b.bringTries, b.bringDue = "", 0, time.Time{}
		return nil
	}
	landed, err := b.Fleet.Landed(ctx)
	if err != nil {
		return fmt.Errorf("%s: reading the last go-ahead: %w", r.ID, err)
	}
	p := b.planOf(*r)
	if err := b.saveHas(*r, landed); err != nil {
		return err
	}
	if !canBring(*r) {
		b.watched = rollout.Watch{}
		return nil
	}
	if r.State == store.ApplyFailed && !slices.ContainsFunc(p.Boxes, func(x rollout.Box) bool { return x.Back && landed.Commits[x.Name] != p.Commit }) {
		// A revert that the units here didn't take. Nobody runs what it takes out for want of a go-ahead now.
		return b.endTry(*r, func(o *store.Rollout, now time.Time) {
			o.Stop = &store.RolloutStop{Stop: rollout.Stop{Box: b.Instance, Why: rollout.OwnFailed}, At: now}
		})
	}
	if on, err := b.furtherOn(ctx, p.Commit, landed); err != nil {
		return fmt.Errorf("%s: whether an instance is further on: %w", r.ID, err)
	} else if on != "" {
		b.watched = rollout.Watch{}
		said := FurtherOn(on, landed.Commits[on])
		b.Logf("builder: %s: it stops: %s", r.ID, said)
		return b.endTry(*r, func(o *store.Rollout, now time.Time) {
			o.Stop = &store.RolloutStop{Stop: rollout.Stop{Box: on, Why: rollout.NotSigned}, At: now, Said: said}
		})
	}
	seen := map[string]rollout.Seen{}
	for _, x := range p.Boxes {
		if x.Name == b.Instance {
			seen[x.Name] = b.ownSeen(ctx, *r, x, landed)
		} else {
			seen[x.Name] = b.lookAt(ctx, p.Commit, x)
		}
	}
	if ctx.Err() != nil { // a git call that was cut off counts as a difference
		return ctx.Err()
	}
	switch s := b.watched.Next(b.now(), p, landed, seen); s.Do {
	case rollout.Halt:
		if x := seen[s.Stop.Box]; s.Stop.Why == rollout.WentBack && (x.Term > landed.Term || x.Term == landed.Term && x.Number > landed.Number) {
			if wait, err := b.landedSince(ctx, landed); wait || err != nil {
				return err
			}
		}
		b.newerSince = time.Time{}
		// A person who has it go on right away has it waited for anew.
		b.watched = rollout.Watch{}
		return b.endTry(*r, func(o *store.Rollout, now time.Time) {
			o.Stop = &store.RolloutStop{Stop: s.Stop, At: now}
			if s.Stop.Why == rollout.HeldThere {
				o.Stop.Hold = seen[s.Stop.Box].Held
			}
		})
	case rollout.Done:
		return b.endTry(*r, func(o *store.Rollout, _ time.Time) {
			o.End, o.Unwell = store.RolloutDone, s.Unwell
			o.Held = heldAtEnd(p.Boxes, seen, s.Unheard)
			for _, n := range s.Unheard {
				u := store.RolloutUnheard{Name: n}
				if at := seen[n].At; !at.IsZero() {
					at = at.UTC()
					u.Since = &at
				}
				o.Unheard = append(o.Unheard, u)
			}
		})
	case rollout.Bring:
		if b.now().Before(b.bringDue) {
			return nil
		}
		at := whoseGoAhead(p, landed, s.Boxes)
		err := b.bringTo(ctx, *r, landed, s.Boxes)
		if no := (*RefusedError)(nil); errors.As(err, &no) { // asked again it would say the same
			b.Logf("builder: %s: it stops before %s: %v", r.ID, at, err)
			return b.endTry(*r, func(o *store.Rollout, now time.Time) {
				o.Stop = &store.RolloutStop{Stop: rollout.Stop{Box: at, Why: rollout.NotSigned}, At: now, Said: CutText(no.Why)}
			})
		}
		if err != nil {
			b.bringTries++
			poll := b.RemoteTimes.withDefaults().Poll
			b.bringDue = b.now().Add(min(poll<<min(b.bringTries-1, 5), 30*poll))
			return fmt.Errorf("%s: bringing it to the next instance: %w", r.ID, err)
		}
		b.roundSaid, b.bringTries, b.bringDue = "", 0, time.Time{}
	}
	return nil
}

// furtherOn is the first instance that was signed a version which holds commit and is newer, "" for none. While a change is on
// its way no newer one is signed, so the card is older than the go-ahead: it is from a copy. Going on would take that one back.
func (b *Builder) furtherOn(ctx context.Context, commit string, landed rollout.Landed) (string, error) {
	for _, n := range slices.Sorted(maps.Keys(landed.Commits)) {
		if c := landed.Commits[n]; c != commit {
			if newer, err := b.after(ctx, c, commit); err != nil || newer {
				return n, err
			}
		}
	}
	return "", nil
}

// FurtherOn is why an instance that may run version isn't brought to an older one.
func FurtherOn(instance, version string) string {
	return fmt.Sprintf("%s may run %s already, which is newer and has this change, so nothing takes it back to this version", instance, version)
}

// whoseGoAhead is the instance that a go-ahead for these is about: the last one names all, also those that have the change.
func whoseGoAhead(p rollout.Plan, landed rollout.Landed, to []string) string {
	first := ""
	for _, x := range p.Boxes {
		if !slices.Contains(to, x.Name) || landed.Commits[x.Name] == p.Commit {
			continue
		}
		if len(x.Runs)+len(x.Stops) > 0 {
			return x.Name
		}
		if first == "" {
			first = x.Name
		}
	}
	return first
}

// landedSince looks at the git server once, for an instance that obeys a newer go-ahead than the last one that is known to have
// landed: the answer to that push can have been lost. wait: it had landed, so the instance is judged anew. While the server
// can't be asked it is an error, for as long as an instance may be silent.
func (b *Builder) landedSince(ctx context.Context, was rollout.Landed) (wait bool, err error) {
	b.landMu.Lock()
	defer b.landMu.Unlock()
	head, err := b.WS.Head(ctx)
	if err != nil {
		return true, err
	}
	short, cancel := context.WithTimeout(ctx, bringLimit)
	defer cancel()
	asked := b.Remote.CheckMain(short, head)
	now, err := b.Fleet.Landed(ctx)
	if err != nil {
		return true, err
	}
	if !sameLanded(now, was) {
		b.newerSince = time.Time{}
		return true, nil
	}
	if no := (*RefusedError)(nil); asked == nil || errors.As(asked, &no) {
		return false, nil
	}
	if b.newerSince.IsZero() {
		b.newerSince = b.now()
	}
	if b.now().Sub(b.newerSince) >= b.RolloutTimes.withDefaults().Grace {
		return false, nil
	}
	return true, fmt.Errorf("an instance obeys a go-ahead that isn't known here, and the git server can't be asked: %w", asked)
}

// stopFor stops h's way to the instances as by approves r, which takes h's change out: nobody gets it from then on,
// whatever becomes of the approval. It is saved before the approval is: a Reef that ends between the two leaves a change
// that stands still. undo takes it away again, when the approval came to nothing.
func (b *Builder) stopFor(r store.Request, by string) (undo func(), err error) {
	undo = func() {}
	all, err := b.Store.List()
	if err != nil {
		return undo, err
	}
	h := endedBy(all, r)
	if h == nil || h.Rollout.Stopped() || !canStop(*h) {
		return undo, nil // before its push is through h has no revert that could be approved
	}
	at := b.now().UTC()
	_, err = b.Store.Update(h.ID, func(x *store.Request) error {
		if !x.Rollout.Open() || x.Rollout.Stopped() {
			return errNoChange
		}
		x.Rollout.Stop = &store.RolloutStop{Stop: rollout.Stop{Why: rollout.ByHand}, By: by, At: at, Next: whoseTurn(x.Rollout), Revert: r.ID}
		return nil
	})
	if errors.Is(err, errNoChange) {
		return undo, nil
	}
	return func() {
		_, err := b.Store.Update(h.ID, func(x *store.Request) error {
			if s := x.Rollout; !s.Stopped() || s.Stop.Revert != r.ID || !s.Stop.At.Equal(at) {
				return errNoChange
			}
			x.Rollout.Stop = nil
			return nil
		})
		if err != nil && !errors.Is(err, errNoChange) {
			b.Logf("builder: %s: it stays stopped, though %s was not approved: %v", h.ID, r.ID, err)
		}
	}, err
}

// ownSeen is what the units here say, as a report that obeys the last go-ahead.
func (b *Builder) ownSeen(ctx context.Context, r store.Request, x rollout.Box, landed rollout.Landed) rollout.Seen {
	s := rollout.Seen{CanReport: true, Heard: true, OK: true, Term: landed.Term, Number: landed.Number, Hash: landed.Hash,
		Units: maps.Clone(b.Fleet.Own(ctx))}
	if r.State == store.ApplyFailed {
		if s.Units == nil {
			s.Units = map[string]rollout.Unit{}
		}
		for _, u := range x.Runs {
			y := s.Units[u]
			y.Refused = r.Rollout.Try().Commit
			s.Units[u] = y
		}
	}
	return s
}

// bringTo signs a go-ahead that brings r's change to these instances too.
func (b *Builder) bringTo(ctx context.Context, r store.Request, landed rollout.Landed, to []string) error {
	b.landMu.Lock()
	defer b.landMu.Unlock()
	all, err := b.Store.List()
	if err != nil {
		return err
	}
	commit := r.Rollout.Try().Commit
	if cur := onTheWay(all); cur == nil || cur.ID != r.ID || !canBring(*cur) || cur.Rollout.Try().Commit != commit {
		return nil // stopped, taken out or tried again meanwhile
	}
	b.setGrant(&grant{commit: commit, landed: landed, to: to})
	defer b.setGrant(nil)
	ctx, cancel := context.WithTimeout(ctx, bringLimit)
	defer cancel()
	return b.Remote.PushMain(ctx, commit)
}

// endTry saves a stop or an end of the try that r is in, unless a person was faster.
func (b *Builder) endTry(r store.Request, how func(o *store.Rollout, now time.Time)) error {
	_, err := b.Store.Update(r.ID, func(x *store.Request) error {
		if !canBring(*x) || x.Rollout.Try().Commit != r.Rollout.Try().Commit {
			return errNoChange
		}
		how(x.Rollout, b.now().UTC())
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	if err == nil {
		b.Wake() // what waited for it can go on, or its card says why not
	}
	return err
}

// saveHas keeps for the cards who has r's change.
func (b *Builder) saveHas(r store.Request, landed rollout.Landed) error {
	commit := r.Rollout.Try().Commit
	now := haveIt(landed, commit)
	if slices.Equal(now, r.Rollout.Has) {
		return nil
	}
	_, err := b.Store.Update(r.ID, func(x *store.Request) error {
		if !x.Rollout.Open() || x.Rollout.Try().Commit != commit {
			return errNoChange
		}
		x.Rollout.Has = now
		return nil
	})
	if errors.Is(err, errNoChange) {
		return nil
	}
	return err
}

// WhoAtStart is MayHave before there is a Builder: the first look at the git server signs too.
func WhoAtStart(s store.Store, ws Workspace) func(context.Context, string, rollout.Landed) (func(string) bool, error) {
	return (&Builder{Store: s, WS: ws}).MayHave
}
