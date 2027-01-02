package follow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/unitmoves"
)

// leaving is how far a unit is that the go-ahead tells this instance to let go of.
type leaving struct {
	done  bool
	runs  bool   // it wasn't stopped, as there can be no copy
	why   string // why it isn't
	tried string // the hash of the go-ahead by which that was tried last
	at    time.Time
}

// tryAgain is how long a unit that is down and can't be released waits for the next try by the same go-ahead.
const tryAgain = time.Minute

// release stops the units that the go-ahead orders away from here. It goes by the order alone, whatever keeps this instance
// from bringing the other units to their version. Before the first apply it does nothing: no unit runs under this serve then,
// and what an earlier one left is ended by that. That holds for a start that waits (hold) too, whose go-ahead may be an old one.
//
// One that runs on, as its values can't be copied, is tried once for each go-ahead: it isn't stopped at a later moment that
// nobody expects. One that is down already is tried again each minute, since the other instance waits for it.
func (f *Follower) release(ctx context.Context) {
	if !f.began {
		return
	}
	hash, ordered, moves := f.st.Seen.Hash, map[string]bool{}, []goahead.Move(nil)
	for _, m := range f.st.rec.Moves {
		if m.From != f.id.instance || m.State != goahead.Ordered {
			continue
		}
		u := m.Unit
		ordered[u], moves = true, append(moves, m)
		was := f.leaves[u]
		_, runs := f.Plant.Running()[u]
		if was.done || was.tried == hash && (runs || time.Since(was.at) < tryAgain) {
			continue
		}
		_, err := f.Plant.Release(ctx, u)
		if errors.Is(err, contract.ErrCutOff) || ctx.Err() != nil {
			return // the next start does it again
		}
		now := leaving{done: err == nil, tried: hash, at: time.Now()}
		if err != nil {
			var no *reconcile.NoCopyError
			now.why, now.runs = err.Error(), errors.As(err, &no) && no.Runs
			if was.why != now.why {
				f.Logf("reef serve: WARNING: %s is to go to %s, and isn't released: %s", u, m.To, now.why)
			}
		} else {
			if here, err := unitmoves.WasHere(f.Dir.state(), u); err != nil || !here {
				// Nothing of it runs now, but that says nothing of another machine with this name.
				f.Logf("reef serve: WARNING: %s is to go to %s. It doesn't run here, but it isn't released: by this state folder it didn't run here when that was ordered", u, m.To)
			} else {
				f.Logf("reef serve: %s is released: it goes to %s", u, m.To)
			}
			f.forget(u)
		}
		if f.leaves == nil {
			f.leaves = map[string]leaving{}
		}
		f.leaves[u] = now
	}
	maps.DeleteFunc(f.leaves, func(u string, _ leaving) bool { return !ordered[u] })
	f.turned(hash, moves)
}

// unreleased goes with the reason why the units here have had no start yet: nothing is released before that. It is "" when none
// of them is to go.
func (f *Follower) unreleased() string {
	var out []string
	for _, m := range f.st.rec.Moves {
		if m.From == f.id.instance && m.State == goahead.Ordered {
			out = append(out, m.Unit+" is to go to "+m.To+", and isn't released before the units here have had their start")
		}
	}
	return strings.Join(out, ". ")
}

// noStart is err with unreleased.
func (f *Follower) noStart(err error) error {
	if u := f.unreleased(); u != "" {
		return fmt.Errorf("%w. %s", err, u)
	}
	return err
}

// forget takes the unit, which doesn't run here any more, off what is known of the units.
func (f *Follower) forget(unit string) {
	if _, ok := f.st.Units[unit]; !ok {
		return
	}
	s := f.st.clone()
	delete(s.Units, unit)
	if err := f.Dir.save(&s); err != nil { // the next save has it
		f.trouble(fmt.Errorf("that %s went from here can't be saved: %w", unit, err))
	}
	f.setState(s)
}

// stuck are the units that are to go from here and weren't stopped, each with the reason.
func (f *Follower) stuck() map[string]string {
	out := map[string]string{}
	for u, l := range f.leaves {
		if !l.done {
			out[u] = l.why
		}
	}
	return out
}

// Releaser is the part of a Plant that lets go of a unit (reconcile.Reconciler.Release).
type Releaser interface {
	Release(ctx context.Context, unit string) (reconcile.Released, error)
}
