package follow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/system"
)

// "Go back" at the box: a person leaves the newest change here, without the builder and the git server, and
// the units stay on what they ran before it until the person lets go or a go-ahead has other files for this
// box. Go-aheads are fetched, checked and saved all the while.
//
// What that needs is in a file of its own, backFile, because follow.json is read strictly: a Reef from before
// this, put back, would else start no unit. It knows nothing of the hold and runs the newest approved version.
//
// The order of the files. After an apply backFile is written first. Killed before follow.json is, the
// units count as being on the version before, and the next start brings them to it once more; step.Of says which version
// the way back is from, so one that doesn't go with what runs is never offered. A click writes backFile, and then
// the units are moved, and then follow.json is written. Killed after the first, the next start brings them to the
// held versions. Whether a hold has ended is worked out from the two files each time, so it is the same after a kill.

const backFile = "back.json"

// signed is a version and the hash of its files that was signed.
type signed struct {
	Commit string `json:"commit"`
	Files  string `json:"files"`
}

// step is the newest version that gave a unit here other files.
type step struct {
	Of signed `json:"of"`
	// Units are those that it gave other files and that took them, with what each ran before.
	Units map[string]signed `json:"units"`
}

// held is a person's "Go back".
type held struct {
	By    string            `json:"by"`
	At    time.Time         `json:"at"`
	Left  signed            `json:"left"`           // the version that was obeyed then
	Units map[string]signed `json:"units"`          // what these stay on
	Down  []string          `json:"down,omitempty"` // those that Left changed too, and that weren't running
}

// way is what backFile has.
type way struct {
	V      int    `json:"v"`
	Joined string `json:"joined"` // as in state
	Step   *step  `json:"step,omitempty"`
	Held   *held  `json:"held,omitempty"`
	LetGo  *word  `json:"let_go,omitempty"` // the last time that somebody did
}

var (
	oidRE = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	sumRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (s signed) whole() bool { return oidRE.MatchString(s.Commit) && sumRE.MatchString(s.Files) }

func (w way) whole() bool {
	all := []signed{}
	if w.Step != nil {
		all = append(append(all, w.Step.Of), slices.Collect(maps.Values(w.Step.Units))...)
	}
	if w.Held != nil {
		if len(w.Held.Units) == 0 {
			return false
		}
		all = append(append(all, w.Held.Left), slices.Collect(maps.Values(w.Held.Units))...)
	}
	return !slices.ContainsFunc(all, func(s signed) bool { return !s.whole() })
}

// way reads backFile. None is no error: this box never had a version after its first one.
func (d *Dir) way(joined ...string) (way, error) {
	b, err := readSmall(d.file(backFile), maxState)
	if errors.Is(err, fs.ErrNotExist) {
		return way{}, nil
	}
	if err != nil {
		return way{}, err
	}
	var w way
	switch err := strictJSON(b, &w); {
	case err != nil:
		return way{}, errors.New("it is damaged")
	case w.V != format:
		return way{}, fmt.Errorf("its format is version %d, and this Reef knows version %d", w.V, format)
	case !slices.Contains(joined, w.Joined):
		return way{}, errors.New("it doesn't belong to the keys here")
	case !w.whole():
		return way{}, errors.New("it isn't whole")
	}
	return w, nil
}

func (d *Dir) saveWay(w way) error {
	w.V = format
	b, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	return d.replace(backFile, b)
}

// rejoin has backFile go with the identity next. One that can't be used stays as it is: a person lets go of it.
func (d *Dir) rejoin(old, next string) error {
	w, err := d.way(old, next)
	if err != nil || w.Joined == "" {
		return nil
	}
	w.Joined = next
	return d.saveWay(w)
}

// openWay reads what Start needs of backFile.
func (f *Follower) openWay() {
	w, err := f.Dir.way(f.id.hash)
	if err != nil {
		f.wayBad = err.Error()
		f.Logf("reef serve: WARNING: whether a person holds the units here on an older version can't be read (%s: %v). Each starts on the version that it ran last, and new versions wait until a person lets go on this instance's page", f.Dir.file(backFile), err)
	}
	f.setWay(w)
}

func (f *Follower) setWay(w way) {
	f.fmu.Lock()
	f.way = w
	f.fmu.Unlock()
}

func (f *Follower) putWay(w way) error {
	w.Joined = f.id.hash
	if err := f.Dir.saveWay(w); err != nil {
		return err
	}
	f.setWay(w)
	return nil
}

// hashOf is the signed hash of a version that a unit here may need. f.fmu is held.
func (f *Follower) hashOf(commit string) (string, bool) {
	if h, ok := f.st.Files[commit]; ok {
		return h, true
	}
	var all []map[string]signed
	if f.way.Step != nil {
		all = append(all, f.way.Step.Units)
	}
	if f.way.Held != nil {
		all = append(all, f.way.Held.Units)
	}
	for _, m := range all {
		for _, s := range m {
			if s.Commit == commit {
				return s.Files, true
			}
		}
	}
	return "", false
}

// unitsOf are the units that the version s has on this box.
func (f *Follower) unitsOf(ctx context.Context, s signed) (units []string, err error) {
	err = f.version(ctx, s.Commit, s.Files, func(_ string, sys *system.System) error {
		units = sys.UnitsOn(f.id.instance)
		return nil
	})
	return units, err
}

// differ says what to, in the place of from, does to this box: the units that it starts or gives other files, by
// what the rollout at the builder goes by too, and whether it takes one away.
func (f *Follower) differ(ctx context.Context, from, to signed) (gets []string, loses bool, err error) {
	if from.Commit == to.Commit {
		return nil, false, nil
	}
	had, err := f.unitsOf(ctx, from)
	if err != nil {
		return nil, false, err
	}
	has, err := f.unitsOf(ctx, to)
	if err != nil {
		return nil, false, err
	}
	paths, err := f.Repo.Changes(ctx, from.Commit, to.Commit)
	if err != nil {
		return nil, false, err
	}
	for _, u := range has {
		if !slices.Contains(had, u) || reconcile.Alters(paths, u) {
			gets = append(gets, u)
		}
	}
	return gets, slices.ContainsFunc(had, func(u string) bool { return !slices.Contains(has, u) }), nil
}

// obeyed is the version that the go-ahead has for this box.
func (f *Follower) obeyed() (s signed, named bool) {
	s.Commit, s.Files, named = target(f.st.rec, f.id.instance)
	return s, named
}

// endHold ends the hold if the go-ahead that is obeyed has other files for this box than the version that the
// person left. An error means that nobody can say, and then it stands.
func (f *Follower) endHold(ctx context.Context) error {
	h := f.way.Held
	if h == nil || !f.st.obeys() {
		return nil
	}
	now, named := f.obeyed()
	if named {
		gets, loses, err := f.differ(ctx, h.Left, now)
		if err != nil {
			return fmt.Errorf("whether the version %s ends what %s holds here can't be told, so it stays held: %w", now.Commit, h.By, err)
		}
		if len(gets) == 0 && !loses {
			return nil
		}
	}
	w := f.way
	w.Held = nil
	if err := f.putWay(w); err != nil {
		return fmt.Errorf("that the hold here has ended can't be saved, so it stands: %w", err)
	}
	f.Logf("reef serve: the hold of %s, since %s, has ended: the go-ahead number %d has other files for this instance", h.By, h.At.Format(time.RFC3339), f.st.rec.Number)
	return nil
}

// heldTo is what the units of this box start on while new versions wait, and what each goes back to if it can't.
func (f *Follower) heldTo(ctx context.Context) (to, back map[string]string, err error) {
	to, back = map[string]string{}, map[string]string{}
	now, _ := f.obeyed()
	units, err := f.unitsOf(ctx, now)
	if f.wayBad != "" {
		for n, u := range f.st.Units {
			// One that the go-ahead has taken away may run on another box by now.
			if u.Good != "" && (err != nil || slices.Contains(units, n)) {
				to[n] = u.Good
			}
		}
		return to, back, nil
	}
	if err != nil {
		return nil, nil, err
	}
	keeps := f.keeps()
	for _, n := range units {
		u := f.st.Units[n]
		switch s, ok := f.way.Held.Units[n]; {
		case ok:
			to[n] = s.Commit
		case keeps && u.Good != "" && !f.same(ctx, u.Good, now.Commit, n):
			to[n] = u.Good
		case u.Refused == now.Commit && u.Good != "":
			to[n] = u.Good
		default:
			to[n] = now.Commit
		}
		if u.Good != "" && u.Good != to[n] {
			back[n] = u.Good
		}
	}
	return to, back, nil
}

// noteStep has the way back from now, which the units in took have taken: was has what they ran before.
func (f *Follower) noteStep(ctx context.Context, now signed, was state, took []string) error {
	w := f.way
	next := step{Of: now, Units: map[string]signed{}}
	if w.Step != nil {
		gets, loses, err := f.differ(ctx, w.Step.Of, now)
		if err != nil {
			return err
		}
		if len(gets) == 0 && !loses { // "Try again", or a change to another box
			next.Of = w.Step.Of
			maps.Copy(next.Units, w.Step.Units)
		}
	}
	for _, n := range took {
		old := was.Units[n].Good
		if old == "" || old == now.Commit {
			continue
		}
		paths, err := f.Repo.Changes(ctx, old, now.Commit)
		if err != nil {
			return err
		}
		// Without its hash it could not be run, and no start could read the file.
		if s := (signed{old, was.Files[old]}); reconcile.Alters(paths, n) && s.whole() {
			next.Units[n] = s
		}
	}
	if w.Step != nil && w.Step.Of == next.Of && maps.Equal(w.Step.Units, next.Units) {
		return nil
	}
	w.Step = &next
	return f.putWay(w)
}

// offer is the "Go back" that a person can click now, nil for none.
func (f *Follower) offer(ctx context.Context) *api.GoBackOffer {
	s := f.way.Step
	if s == nil || len(s.Units) == 0 || f.way.Held != nil || f.wayBad != "" || f.hold != free || !f.applied || !f.st.obeys() {
		return nil
	}
	now, named := f.obeyed()
	if !named {
		return nil
	}
	if gets, loses, err := f.differ(ctx, s.Of, now); err != nil || len(gets) > 0 || loses {
		return nil
	}
	o := &api.GoBackOffer{Leaves: now.Commit}
	for _, n := range slices.Sorted(maps.Keys(s.Units)) {
		// One that didn't take the newest version has left it already.
		if !f.same(ctx, f.st.Units[n].Good, now.Commit, n) {
			continue
		}
		o.Units = append(o.Units, api.GoBackUnit{Unit: n, To: s.Units[n].Commit})
		ts, err := f.Repo.Titles(ctx, s.Units[n].Commit, now.Commit, n, api.MaxChanges+1)
		if err != nil { // the page says that it isn't known
			f.Logf("reef serve: the changes of %s can't be listed: %v", n, err)
		}
		// A change to files that every unit reads is in no unit's list.
		paths, perr := f.Repo.Changes(ctx, s.Units[n].Commit, now.Commit)
		_, root := reconcile.Touches(paths, n)
		o.More = o.More || err != nil || perr != nil || root
		for _, t := range ts {
			switch {
			case slices.Contains(o.Changes, t):
			case len(o.Changes) < api.MaxChanges:
				o.Changes = append(o.Changes, t)
			default:
				o.More = true
			}
		}
	}
	if len(o.Units) == 0 {
		return nil
	}
	return o
}

// same reports whether the unit has the same files in both versions.
func (f *Follower) same(ctx context.Context, a, b, unit string) bool {
	if a == b {
		return true
	}
	if a == "" || b == "" {
		return false
	}
	paths, err := f.Repo.Changes(ctx, a, b)
	return err == nil && !reconcile.Alters(paths, unit)
}

// showWay has the page say what can be left, and what is held.
func (f *Follower) showWay(ctx context.Context) {
	o := f.offer(ctx)
	var h *api.HeldHere
	if x := f.way.Held; x != nil {
		h = &api.HeldHere{By: x.By, At: x.At, Left: x.Left.Commit, Down: x.Down}
		for _, n := range slices.Sorted(maps.Keys(x.Units)) {
			h.Units = append(h.Units, api.GoBackUnit{Unit: n, To: x.Units[n].Commit})
		}
	}
	f.tell(func(n *api.Follows) { n.GoBack, n.Held, n.HoldUnread = o, h, f.wayBad })
}

// click is a person's word, which the follower's loop carries out.
type click struct {
	do   func(ctx context.Context) error
	done chan error
}

// person hands do to the loop, which drops a question to the git server for it. It returns once do has, and the
// units are moved after that. When ctx ends before the loop took it, nothing happens.
func (f *Follower) person(ctx context.Context, do func(ctx context.Context) error) error {
	f.cmu.Lock()
	f.waiting++
	if f.cutAsk != nil {
		f.cutAsk()
	}
	f.cmu.Unlock()
	defer func() {
		f.cmu.Lock()
		f.waiting--
		f.cmu.Unlock()
	}()
	c := click{do, make(chan error, 1)}
	select {
	case f.clicks <- c:
	case <-f.over:
		return wrongState("this instance doesn't follow a builder any more: look at the page again")
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-c.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// askUnlessClicked is ask, cut off when a person clicks: their word doesn't wait for a git server.
func (f *Follower) askUnlessClicked(ctx context.Context) (heard bool) {
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	f.cmu.Lock()
	if f.waiting > 0 {
		cancel()
	}
	f.cutAsk = cancel
	f.cmu.Unlock()
	defer func() {
		f.cmu.Lock()
		f.cutAsk = nil
		f.cmu.Unlock()
	}()
	if c.Err() != nil {
		return false
	}
	return f.ask(c)
}

func (f *Follower) clicked(ctx context.Context, c click) {
	c.done <- c.do(ctx)
	if !f.ended {
		f.apply(ctx)
	}
}

// Between has the loop run do between two rounds: no version is brought to a unit meanwhile. With end the loop
// has done its last: Run returns, the units stay as they are, and a later click is refused. do gets the loop's
// context, so it goes on when the one who asks is gone. It runs whatever state the instance is in, also while a person
// holds its units or none may start, so it looks at that itself. end counts with an error too: what do began by then
// can't be taken back, and no loop may be left beside it.
func (f *Follower) Between(ctx context.Context, do func(ctx context.Context) (end bool, err error)) error {
	return f.person(ctx, func(ctx context.Context) error {
		end, err := do(ctx)
		if end {
			f.ended = true
			close(f.over)
		}
		return err
	})
}

func wrongState(format string, a ...any) error {
	return &api.Error{Code: api.CodeWrongState, Message: fmt.Sprintf(format, a...)}
}

// GoBack has the units that the version leaves changed stay on what they ran before it. leaves is what the
// person's page showed.
func (f *Follower) GoBack(ctx context.Context, by, leaves string) error {
	return f.person(ctx, func(ctx context.Context) error {
		if h := f.way.Held; h != nil {
			return wrongState("the units here are held already, by %s", h.By)
		}
		o := f.offer(ctx)
		if o == nil {
			return wrongState("there is no version to go back to now")
		}
		if o.Leaves != leaves {
			return wrongState("this instance has another version now: look at the page again")
		}
		now, _ := f.obeyed()
		h := &held{By: by, At: time.Now().UTC().Truncate(time.Second), Left: now, Units: map[string]signed{}}
		runs := f.Plant.Running()
		for _, u := range o.Units {
			if !f.same(ctx, runs[u.Unit], now.Commit, u.Unit) {
				h.Down = append(h.Down, u.Unit)
				continue
			}
			s := f.way.Step.Units[u.Unit]
			if err := f.version(ctx, s.Commit, s.Files, func(string, *system.System) error { return nil }); err != nil {
				return wrongState("%s can't go back, so nothing was changed: %v", u.Unit, err)
			}
			h.Units[u.Unit] = s
		}
		if len(h.Units) == 0 {
			return wrongState("none of the units that the newest version changed runs it now, so nothing was changed")
		}
		w := f.way
		w.Held = h
		if err := f.putWay(w); err != nil {
			return fmt.Errorf("it can't be saved, so nothing was changed: %w", err)
		}
		f.Logf("reef serve: %s went back from the version %s: the units it changed stay on what they ran before", by, now.Commit)
		f.applied, f.moved = false, false
		f.showWay(ctx)
		return nil
	})
}

// LetGo ends the hold: the units get what is approved. left is what the person's page showed, "" when the
// hold couldn't be read.
func (f *Follower) LetGo(ctx context.Context, by, left string) error {
	return f.person(ctx, func(ctx context.Context) error { return f.letGo(ctx, by, left) })
}

func (f *Follower) letGo(ctx context.Context, by, left string) error {
	if f.hold != free {
		return wrongState("no unit may start here yet: the page says why")
	}
	h, did := f.way.Held, &word{by, time.Now().UTC().Truncate(time.Second), left}
	switch {
	case f.wayBad != "" && left == "":
		// Kept for somebody who wants to know what was in it.
		if err := os.Rename(f.Dir.file(backFile), f.Dir.file(backFile+".unread")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("it can't be moved away, so nothing was changed: %w", err)
		}
		f.wayBad = ""
		if err := f.putWay(way{LetGo: did}); err != nil {
			f.Logf("reef serve: %s: %v", f.Dir.file(backFile), err)
		}
	case h == nil || h.Left.Commit != left:
		return wrongState("the hold that the page showed isn't there any more")
	default:
		w := f.way
		w.Held, w.LetGo = nil, did
		if err := f.putWay(w); err != nil {
			return fmt.Errorf("it can't be saved, so nothing was changed: %w", err)
		}
	}
	f.Logf("reef serve: %s let go: the units here follow what is approved again", by)
	f.applied = false
	f.showWay(ctx)
	return nil
}

// stay is apply while new versions wait: it brings the units to what they are held on, once for each click and at
// a start, and touches nothing else.
func (f *Follower) stay(ctx context.Context) {
	now, _ := f.obeyed()
	if f.began && f.moved {
		f.applied = true
		return
	}
	var to, back map[string]string
	var err error
	if f.began { // the click: just what it named
		to = map[string]string{}
		for n, s := range f.way.Held.Units {
			to[n] = s.Commit
		}
	} else if to, back, err = f.heldTo(ctx); err != nil {
		f.trouble(f.noStart(fmt.Errorf("what the units here are held on can't be read, so none is started: %w", err)))
		return
	} else {
		f.Plant.EndLeftovers(ctx)
	}
	res, err := f.Plant.Apply(ctx, contract.ApplyRequest{Commit: now.Commit, To: to, Back: back})
	if errors.Is(err, contract.ErrCutOff) || ctx.Err() != nil {
		return
	}
	if err != nil {
		f.trouble(fmt.Errorf("bringing the units to what they are held on: %w", err))
		return
	}
	f.began, f.applied, f.moved, f.last = true, true, true, now.Commit
	f.took(ctx, res, now, func(n string) string { return to[n] }, nil)
}
