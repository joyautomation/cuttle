package follow

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/system"
	"github.com/joyautomation/reef/internal/unitmoves"
)

const (
	// StartWait is how long a start waits for the git server, for everything from the first
	// question to the check of the files. Then the units start on what is saved.
	StartWait = 15 * time.Second
	// longest is the most time between two tries of what was refused or has failed.
	longest = 5 * time.Minute
)

// Server is the git server: remote.Reader.
type Server interface {
	Tip(ctx context.Context) (string, error)
	Look(ctx context.Context) (commit string, record, signature []byte, err error)
	Fetch(ctx context.Context) error
}

// Repo is the instance's own copy of the system repo: gitws.Repo.
type Repo interface {
	SweepFetch(ctx context.Context) error
	Fetched(ctx context.Context) (string, error)
	KeepFetched(ctx context.Context, commit string) error
	ReadGoAhead(ctx context.Context, commit string) (record, signature []byte, err error)
	Parents(ctx context.Context, commit string) ([]string, error)
	HasCommit(ctx context.Context, commit string) bool
	// UnitsAt is who has which unit by system.yaml at commit, and Homes who had it by any version up to commit.
	UnitsAt(ctx context.Context, commit string) (map[string]map[string]bool, error)
	Homes(ctx context.Context, commit string) (map[string]map[string]bool, error)
	Export(ctx context.Context, commit, dst string) error
	// Changes lists the paths that differ between two versions, by unit.
	Changes(ctx context.Context, from, to string) (map[string][]string, error)
	// Titles are those of the changes to a unit that to has and from hasn't, the newest first, at most most.
	Titles(ctx context.Context, from, to, unit string, most int) ([]string, error)
}

// Plant is what the follower drives.
type Plant interface {
	Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error)
	// EndLeftovers ends the controllers that a killed serve left running.
	EndLeftovers(ctx context.Context)
	// Running are the units that run, each with its version.
	Running() map[string]string
	Releaser
}

// Follower keeps the units of one instance on what the builder has signed for it. Set all
// fields before Start.
type Follower struct {
	Dir    *Dir
	Server Server
	Repo   Repo
	Plant  Plant
	Own    Own           // nil: this instance never builds
	Poll   time.Duration // between two questions to the server
	Logf   func(format string, a ...any)

	id      identity
	hold    hold                  // why no unit may start
	applied bool                  // the units had an apply of what st obeys, since this start
	last    string                // the version of the last apply that came to its end
	tried   contract.ApplyRequest // that apply, and what came of it (Took)
	came    contract.ApplyResult
	lacks   bool               // that one left a unit down, or didn't try the version on it
	began   bool               // the first apply has come: nothing of an earlier serve runs
	leaves  map[string]leaving // the units that go to another instance

	fmu   sync.Mutex // an export asks st and way for a hash at any time; only this package's loop changes them, and asked
	st    state
	way   way
	asked Leaving // the units that go to another instance, for a report

	wayBad string // why backFile can't be used: new versions wait then
	moved  bool   // the units had their turn for the hold, since this start and since the click

	clicks  chan click
	over    chan struct{} // closed when the loop has done its last (Between)
	ended   bool          // the same, for the loop itself
	cmu     sync.Mutex
	waiting int    // clicks that the loop hasn't done
	cutAsk  func() // ends the question to the server that is under way

	tipDone string // the server's go-ahead that is the one obeyed
	tipBad  string // the one that was refused, or failed
	tries   int
	due     time.Time
	proved  map[string]proved // the versions of the last go-ahead that was looked at, by commit
	wary    bool              // the wait until due is for whatever the server names, not for tipBad alone
	said    string            // the trouble that was logged last

	mu   sync.Mutex
	news api.Follows
}

// hold is why no unit may start.
type hold int

const (
	free     hold = iota
	joinHold      // the keys or the state can't be used: only a join helps
	copyHold      // the state is from a copy: a person's confirm helps
	hearHold      // the server wasn't heard (startsWithoutServer): it helps, and so does a confirm
)

// startsWithoutServer is the one place that says whether the units start on the saved
// go-ahead when the git server doesn't answer at a start. A box that was put back from a
// disk image can't tell that it was (marker.go), so it then runs an older approved version.
var startsWithoutServer = func() bool { return true }

// refusedError is a go-ahead, or a version, that must not be obeyed. Trying it again
// changes nothing by itself.
type refusedError struct{ why string }

func (e *refusedError) Error() string { return e.why }

// errBehind is no refusal: the next try can get what the server named.
var errBehind = errors.New("the git server names one go-ahead and gives another: a copy of it may be behind")

func refuse(format string, a ...any) error { return &refusedError{fmt.Sprintf(format, a...)} }

// Name is the instance's, once Open has run.
func (f *Follower) Name() string { return f.id.instance }

// Open reads who this instance is. An error means that it never joined, or that its keys
// can't be read: serve can't run then.
func (f *Follower) Open() error {
	id, err := f.Dir.identity()
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("this instance hasn't joined yet: make a file on the builder with reef instance add, carry it here, and run reef instance join")
	}
	if err != nil {
		return fmt.Errorf("%s: %w. Run reef instance join again", f.Dir.file(identityFile), err)
	}
	f.id, f.clicks, f.over = id, make(chan click), make(chan struct{})
	return nil
}

// News is what the instance's page says of it.
func (f *Follower) News() api.Follows {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.news
	if n.NextTry != nil && !n.NextTry.After(time.Now()) {
		n.NextTry = nil
	}
	return n
}

// Obeys is the go-ahead that this instance obeys, zero for none, and the version that each unit
// refused, for the report to the builder.
func (f *Follower) Obeys() (seen goahead.State, refused map[string]string) {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	refused = map[string]string{}
	for n, u := range f.st.Units {
		if u.Refused != "" {
			refused[n] = u.Refused
		}
	}
	if !f.st.obeys() {
		return goahead.State{}, refused
	}
	return goahead.State{Term: f.st.Seen.Term, Number: f.st.Seen.Number, Hash: f.st.Seen.Hash}, refused
}

// Obeyed is the go-ahead that this instance obeys, for the check at each start of a unit: without an
// instance when it obeys none.
func (f *Follower) Obeyed(context.Context) (unitmoves.Held, error) {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	return unitmoves.Held{Record: f.st.rec}, nil
}

// System is the id of the system, once Open has run.
func (f *Follower) System() string { return f.id.system }

func (f *Follower) tell(change func(n *api.Follows)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.news)
}

// Start brings the units up: on the newest go-ahead if the server gives it in time, else on
// the saved one. It returns once they had their turn, or when none may start.
func (f *Follower) Start(ctx context.Context) {
	if word, ok := f.ready(ctx); ok {
		f.begin(ctx, word)
	}
}

// Ready reads what is saved, and says whether units may start on this machine: not on a state from a copy, until a
// person confirms it. News says why not. For a start that is the builder's: it starts the units itself, and asks again.
func (f *Follower) Ready(ctx context.Context) bool {
	_, ok := f.ready(ctx)
	if ok {
		f.hold = free
	}
	return ok
}

// ready is that. word: a person has just said that they may.
func (f *Follower) ready(ctx context.Context) (word, ok bool) {
	f.Dir.each(trialPrefix, func(name string) { os.RemoveAll(f.Dir.file(name)) })
	if err := f.Repo.SweepFetch(ctx); err != nil {
		f.Logf("reef serve: what an earlier fetch left can't all be removed: %v", err)
	}
	st, err := f.Dir.load(f.id)
	if err != nil {
		why := err.Error()
		if errors.Is(err, os.ErrNotExist) {
			why = "it is gone"
		}
		f.holds(joinHold, "The saved go-ahead can't be used: "+why+". Stop reef serve, make a new file on the builder with reef instance add, run reef instance join here, and start it again. "+OwnFile)
		return word, false
	}
	f.setState(st)
	f.openWay()
	f.showWay(ctx)
	if st.Marker.blind() || f.Dir.look(f.Dir.file(st.Marker.Name)).blind() {
		f.Logf("reef serve: WARNING: this file system doesn't show whether the state folder was put back from a copy. Before you put one back, read \"Put an instance back from a copy\" in docs/Git-server.md")
	}
	word = f.Dir.isConfirmed(st)
	why := f.Dir.restored(st)
	if why != "" && !word {
		f.holds(copyHold, "The state folder is from a copy: "+why+". If no other copy of "+f.id.instance+" runs, confirm it on this machine: reef instance confirm --state "+quote(f.Dir))
		return word, false
	}
	if word && !f.confirmed() {
		return word, false
	}
	if why == "" {
		f.Dir.sweepMarkers(f.st.Marker.Name) // one that a save which was cut off left
	}
	return word, true
}

func quote(d *Dir) string { return strings.TrimSuffix(d.path, "/follow") }

func (f *Follower) holds(h hold, text string) {
	if u := f.unreleased(); u != "" {
		text = u + ". " + text // a command can be at the end of it
	}
	if f.hold != h {
		f.Logf("reef serve: NO UNIT IS STARTED. %s", text)
	}
	f.hold = h
	f.tell(func(n *api.Follows) { n.Waiting = text })
}

// confirmed takes up a person's word: the state gets a marker of its own.
func (f *Follower) confirmed() bool {
	s := f.st.clone()
	if err := f.Dir.save(&s); err != nil {
		f.trouble(fmt.Errorf("the confirmation can't be saved: %w", err))
		return false
	}
	f.setState(s)
	f.Dir.dropConfirm()
	f.Logf("reef serve: confirmed by a person: no other copy of %s runs", f.id.instance)
	return true
}

// begin is the start once the state may be used. word: a person has just said that it may.
func (f *Follower) begin(ctx context.Context, word bool) {
	f.hold = free
	f.adopted(ctx)
	c, cancel := context.WithTimeout(ctx, StartWait)
	heard := f.ask(c) // a click waits for it: cut off, it would start the units on a version that isn't the newest
	cancel()
	if ctx.Err() != nil {
		return
	}
	if !heard {
		// What was cut off by the wait isn't a failure: Run goes on with it at once.
		f.due = time.Time{}
		f.tell(func(n *api.Follows) { n.NextTry = nil })
		if !word && !startsWithoutServer() {
			f.holds(hearHold, "The git server doesn't answer, and this instance waits for it. To start the units on the saved version without it: reef instance confirm --state "+quote(f.Dir))
			return
		}
		if f.st.obeys() {
			f.Logf("reef serve: starting on the saved go-ahead number %d of %s: the git server has given nothing newer", f.st.rec.Number, f.st.rec.At)
			f.tell(func(n *api.Follows) { n.WithoutServer = true })
		}
	}
	f.heedLetGo(ctx)
	f.apply(ctx)
}

// Run goes on after Start until ctx ends.
func (f *Follower) Run(ctx context.Context) {
	t := time.NewTicker(f.Poll)
	defer t.Stop()
	for !f.ended {
		f.turn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case c := <-f.clicks:
			f.clicked(ctx, c)
		}
	}
}

func (f *Follower) turn(ctx context.Context) {
	switch f.hold {
	case joinHold:
		return
	case copyHold:
		if f.Dir.isConfirmed(f.st) && f.confirmed() {
			f.begin(ctx, true)
		}
		return
	case hearHold:
		if f.askUnlessClicked(ctx) || f.Dir.isConfirmed(f.st) && f.confirmed() {
			f.hold = free
			f.heedLetGo(ctx)
		} else {
			return
		}
	default:
		f.heedLetGo(ctx)
		f.askUnlessClicked(ctx)
	}
	f.apply(ctx)
}

// trouble says once, until something else goes wrong or all is well, what goes wrong.
func (f *Follower) trouble(err error) {
	f.tell(func(n *api.Follows) { n.Trouble = err.Error() })
	if f.said != err.Error() {
		f.said = err.Error()
		f.Logf("reef serve: following: %v", err)
	}
}

// ask asks the server for its go-ahead, and takes a new one. heard: the server gave one, and
// whatever this instance obeys now is no older than it, or it was refused.
func (f *Follower) ask(ctx context.Context) (heard bool) {
	tip, err := f.Server.Tip(ctx)
	if err == nil && tip == "" {
		err = errors.New("the git server has no go-ahead")
	}
	if err != nil {
		if ctx.Err() == nil {
			f.trouble(err)
		}
		return false
	}
	if tip == f.tipDone {
		f.heard("")
		return true
	}
	if (f.wary || tip == f.tipBad) && time.Now().Before(f.due) {
		f.tell(func(n *api.Follows) { // the server is heard, whatever it has
			if n.Refused != "" {
				n.HeardAt = now()
			}
		})
		return f.News().Refused != ""
	}
	if tip != f.tipBad && !f.wary {
		f.tries = 0
	}
	err = f.take(ctx, tip)
	var no *refusedError
	var bad *goahead.Refused
	switch {
	case err == nil:
		f.tipDone, f.tipBad = tip, ""
		f.tell(func(n *api.Follows) { n.NextTry = nil })
		f.heard("")
		return true
	case errors.As(err, &no), errors.As(err, &bad):
		f.wary = true
		f.again(tip)
		if f.News().Refused != err.Error() {
			f.Logf("reef serve: WARNING: the git server's go-ahead is not obeyed, and the units run on: %v", err)
		}
		f.heard(err.Error())
		return true
	case ctx.Err() == nil:
		f.again(tip)
		f.trouble(err)
	}
	return false
}

// again sets when the go-ahead at tip is tried next. Once something was refused, or came to a fetch of
// all that is below it and wasn't obeyed, that holds for any other tip too (wary): only the go-ahead is signed, not
// the commit that it is in, so a server can name a new one at each question. It ends when a go-ahead is obeyed.
func (f *Follower) again(tip string) {
	f.tipBad = tip
	f.due = time.Now().Add(min(f.Poll<<min(f.tries, 10), longest))
	f.tries++
	due := f.due.UTC().Truncate(time.Second)
	f.tell(func(n *api.Follows) { n.NextTry = &due })
}

func now() *time.Time { t := time.Now().UTC().Truncate(time.Second); return &t }

func (f *Follower) heard(refused string) {
	if f.applied {
		f.said = ""
	}
	f.tell(func(n *api.Follows) {
		n.HeardAt, n.Refused, n.Trouble = now(), refused, ""
		if refused == "" {
			n.WithoutServer = false
		}
	})
}

// take looks at the server's go-ahead, and obeys it if it is a newer one that holds in every
// way. tip is the commit that the server named: only what a fetch gave of just that one counts,
// since a server can name a new go-ahead and still give the old one. nil: it is obeyed, or was before.
func (f *Follower) take(ctx context.Context, tip string) (err error) {
	at, rec, sig, err := f.Server.Look(ctx)
	if err != nil {
		return err
	}
	if at != tip {
		return errBehind
	}
	if rec == nil || sig == nil {
		return refuse("what the git server has there isn't in the form of a go-ahead")
	}
	r, err := f.id.keys.Open(rec, sig)
	if err != nil {
		return err
	}
	hash := goahead.Hash(rec)
	if f.st.obeys() && f.st.Floor == nil && hash == f.st.Seen.Hash {
		return nil
	}
	base := f.st.base()
	next, err := base.Next(r, hash)
	if err != nil {
		return err
	}
	if err := f.Repo.SweepFetch(ctx); err != nil {
		return err
	}
	defer func() {
		f.wary = err != nil
		if err == nil {
			f.tries = 0
		}
		// At once, and also when ctx has ended: until the next try it would lie there. The version that is obeyed
		// has its place by now.
		if err := f.Repo.SweepFetch(context.WithoutCancel(ctx)); err != nil {
			f.Logf("reef serve: what was fetched and isn't needed can't all be removed: %v", err)
		}
	}()
	if err := f.Server.Fetch(ctx); err != nil {
		return err
	}
	if at, err = f.Repo.Fetched(ctx); err != nil {
		return err
	}
	if at != tip {
		return errBehind
	}
	// Only the two files are signed, not the commit that holds them: so they are compared, and
	// what the commit's parents are is believed of no one.
	if rec2, sig2, err := f.Repo.ReadGoAhead(ctx, tip); err != nil {
		return err
	} else if !bytes.Equal(rec, rec2) || !bytes.Equal(sig, sig2) {
		return errors.New("the git server's go-ahead changed while it was fetched")
	}
	var between []goahead.Record
	if hash != base.Hash {
		if next, between, err = f.follows(ctx, tip, r, hash, base); err != nil {
			return err
		}
	}
	if f.st.Floor != nil { // what came before that one wasn't seen here
		between = append([]goahead.Record{{}}, between...)
	}
	files, err := f.check(ctx, r)
	if err != nil {
		return err
	}
	return f.obey(ctx, rec, sig, r, between, next, files)
}

// follows refuses r, at commit tip and with the hash hash, unless the hashes in it and in the go-ahead
// records before it lead back to base. The numbers alone say nothing: one that was given up is left out,
// and two builders that sign with one key both count on. Each record on the way is held to what an instance
// that saw it come would have held it to, so that a term has one key. It gives the state after r, and the ones between, oldest first.
func (f *Follower) follows(ctx context.Context, tip string, r goahead.Record, hash string, base goahead.State) (goahead.State, []goahead.Record, error) {
	type link struct {
		goahead.Record
		hash string
	}
	way := []link{{r, hash}} // the newest first
	for r.Prev != base.Hash {
		broken := refuse("the go-ahead number %d doesn't follow number %d, the newest one here: the ones before it lead elsewhere", r.Number, base.Number)
		if r.Prev == "" {
			return base, nil, broken
		}
		parents, err := f.Repo.Parents(ctx, tip)
		if err != nil {
			return base, nil, err
		}
		found := false
		// The builder gives it a parent for the one before it and one for each version that it names. More is
		// a server's, and none is looked at.
		for _, p := range parents[:min(len(parents), 1+len(r.Instances))] {
			rec, sig, err := f.Repo.ReadGoAhead(ctx, p)
			if ctx.Err() != nil {
				return base, nil, ctx.Err()
			}
			if errors.Is(err, gitws.ErrNotRun) {
				return base, nil, err
			}
			if err != nil || goahead.Hash(rec) != r.Prev {
				continue // the version, or not the one that is meant
			}
			b, err := f.id.keys.Open(rec, sig)
			if err != nil {
				return base, nil, err
			}
			if b.Number >= r.Number || b.Number <= base.Number {
				return base, nil, broken
			}
			way = append(way, link{b, r.Prev})
			tip, r, found = p, b, true
			break
		}
		if !found {
			return base, nil, broken
		}
	}
	s := base
	var before *goahead.Record // the one before, when it is known here
	if f.st.obeys() && f.st.Floor == nil {
		before = &f.st.rec
	}
	var no *goahead.Refused
	var between []goahead.Record
	look := f.look(ctx)
	for i, l := range slices.Backward(way) {
		next, err := s.Next(l.Record, l.hash)
		if err == nil && before != nil {
			err = l.Steps(*before, s.Hash, look)
		}
		if i > 0 && errors.As(err, &no) {
			return base, nil, refuse("the go-ahead number %d, which came before it, doesn't hold: %s", l.Number, no.Why)
		} else if err != nil {
			return base, nil, err
		}
		s, before = next, &l.Record
		if i > 0 {
			between = append(between, l.Record)
		}
	}
	return s, between, nil
}

// look is what the rules on moves ask, for one go-ahead: of the files that were held to their signed hash, and of the repo
// here for a version whose files weren't yet.
func (f *Follower) look(ctx context.Context) goahead.Look {
	return goahead.Once(goahead.Look{
		At: func(c string) (goahead.Places, error) {
			if p, ok := f.proved[c]; ok {
				return p.units, nil
			}
			return f.Repo.UnitsAt(ctx, c)
		},
		Homes: func(c string) (goahead.Places, error) { return f.Repo.Homes(ctx, c) },
	})
}

// proved is a version whose files had the hash files.
type proved struct {
	files string
	units goahead.Places
}

// prove keeps who has which unit by system.yaml in dir, which has the files of c. What can't be read there the repo is asked
// for, and it says why.
func (f *Follower) prove(c, files, dir string) {
	p := filepath.Join(dir, "system.yaml")
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	if units, ok := gitws.UnitsIn(data); ok {
		if f.proved == nil {
			f.proved = map[string]proved{}
		}
		f.proved[c] = proved{files, units}
	}
}

// check exports each version that r names, and refuses r unless the one for this instance may run here, and no two of them
// have a unit on two instances. It gives the hashes of what this instance needs.
func (f *Follower) check(ctx context.Context, r goahead.Record) (map[string]string, error) {
	me := f.id.instance
	files, others := map[string]string{}, map[string]string{}
	mine, named := r.For(me)
	for _, i := range r.Instances {
		if was, ok := others[i.Commit]; ok && was != i.Files {
			return nil, refuse("it has two different hashes for the files of %s", i.Commit)
		}
		others[i.Commit] = i.Files
		// One that doesn't name this instance stops its units. So all that it names must agree.
		if !named || i.Name == me {
			files[i.Commit] = i.Files
		}
	}
	for c, h := range files {
		if err := f.version(ctx, c, h, func(dir string, sys *system.System) error {
			has := slices.ContainsFunc(sys.Instances, func(i system.Instance) bool { return i.Name == me })
			switch {
			case has && !named:
				return refuse("it doesn't name %s, and system.yaml of the version %s does", me, c)
			case !named:
				return nil
			case !has:
				return refuse("it names %s, and system.yaml of the version %s doesn't", me, c)
			}
			// The builder has checked it, and a person may have approved a revert whose checks
			// failed. These rules are what keeps a unit off this machine's own files.
			// A link that doesn't work after a revert is one that a person accepted.
			found, err := system.CheckChange(dir, system.Change{Revert: true})
			if err != nil {
				return err
			}
			// A fault in a drawing keeps no unit off anything, so it stops no version here.
			for _, x := range found {
				if !x.Warning && x.ID != system.IDScreenCanvas && x.ID != system.IDScreenPort {
					return refuse("reef check refuses the version %s: %s", c, x)
				}
			}
			return f.moves(ctx, r, c, sys)
		}); err != nil {
			return nil, err
		}
		delete(others, c)
	}
	// Of a version that only others run, it counts who has which unit. Whether they can run it is for them to say.
	for c, h := range others {
		if p, ok := f.proved[c]; ok && p.files == h {
			continue
		}
		if err := f.exported(ctx, c, h, func(string) error { return nil }); err != nil {
			return nil, err
		}
	}
	if err := r.Fits(f.look(ctx)); err != nil {
		return nil, err
	}
	maps.DeleteFunc(f.proved, func(c string, _ proved) bool {
		return !slices.ContainsFunc(r.Instances, func(i goahead.Instance) bool { return i.Commit == c })
	})
	if named && !f.Repo.HasCommit(ctx, mine.Commit) {
		return nil, refuse("the version %s didn't come with it", mine.Commit)
	}
	return files, nil
}

// version exports the commit c, refuses it unless its files have the hash h, and hands it to look.
func (f *Follower) version(ctx context.Context, c, h string, look func(dir string, sys *system.System) error) error {
	return f.exported(ctx, c, h, func(dir string) error {
		sys, err := system.Load(dir + "/system.yaml")
		var no system.Refused
		if errors.As(err, &no) {
			return refuse("the version %s can't be used here: %v", c, err)
		}
		if err != nil {
			return err
		}
		return look(dir, sys)
	})
}

// exported is version, whatever is in system.yaml.
func (f *Follower) exported(ctx context.Context, c, h string, look func(dir string) error) error {
	if !f.Repo.HasCommit(ctx, c) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return refuse("the version %s didn't come with it", c)
	}
	dir, err := os.MkdirTemp(f.Dir.path, trialPrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := f.Repo.Export(ctx, c, dir); err != nil {
		return err
	}
	if err := sameFiles(dir, c, h); err != nil {
		return err
	}
	f.prove(c, h, dir)
	return look(dir)
}

func sameFiles(dir, commit, want string) error {
	got, err := goahead.SumDir(dir)
	if err != nil {
		return err
	}
	if got != want {
		return refuse("the files of the version %s aren't the ones that were signed", commit)
	}
	return nil
}

// moves refuses r when its version c puts a unit here that another instance ever had, and r doesn't say why that one
// doesn't run it: it may be cut off, and then it runs the unit still. All of the history counts, also for a unit that is
// here already: the version obeyed now has passed the same look.
func (f *Follower) moves(ctx context.Context, r goahead.Record, c string, sys *system.System) error {
	me := f.id.instance
	homes, err := f.Repo.Homes(ctx, c)
	if err != nil {
		return err
	}
	for _, m := range system.Moves(nil, sys, homes) {
		if m.To != me {
			continue
		}
		if left := r.Unfinished(m.Unit, me, homes[m.Unit]); len(left) > 0 {
			return refuse("it moves the unit %s here, which was on %s: that one may run it still, so Reef can't move a unit yet. Give the unit another name on %s", m.Unit, strings.Join(left, " and "), me)
		}
	}
	return nil
}

// obey saves that r is the go-ahead obeyed. From then on nothing older is, whatever happens
// to this process before a unit has it. between are those since the last one that were never obeyed here.
func (f *Follower) obey(ctx context.Context, rec, sig []byte, r goahead.Record, between []goahead.Record, next goahead.State, files map[string]string) error {
	// A hold that the go-ahead before this one ended goes first: a later one can have the files again that the
	// person left.
	if err := f.endHold(ctx); err != nil {
		return err
	}
	s := f.st.clone()
	s.Seen, s.Floor, s.Record, s.Signature, s.rec = next, nil, rec, sig, r
	need := map[string]string{}
	c, h, _ := target(r, f.id.instance)
	for n, u := range s.Units {
		if u.Refused != c { // another version is tried
			u.Refused = ""
		}
		s.Units[n] = u
		if h, ok := s.Files[u.Good]; ok {
			need[u.Good] = h
		}
	}
	if was, ok := need[c]; ok && was != h {
		return refuse("it has another hash for the files of %s than the go-ahead before it", c)
	}
	need[c] = h
	s.Files = need
	if err := f.Repo.KeepFetched(ctx, c); err != nil {
		return err
	}
	if err := unitmoves.MarkFor(f.Dir.state(), f.box(), append(between, r)...); err != nil {
		return err
	}
	if err := f.Dir.save(&s); err != nil {
		return fmt.Errorf("the go-ahead number %d can't be saved, so it isn't obeyed: %w", r.Number, err)
	}
	// A go-ahead with the version that the units had already is news for other instances. No unit
	// that runs is touched for it, but one that is down gets another try.
	if !f.st.obeys() || f.lacks {
		f.applied = false
	} else if was, _, _ := target(f.st.rec, f.id.instance); was != c {
		f.applied = false
	}
	f.setState(s)
	f.Logf("reef serve: obeying the go-ahead number %d of %s, by %s: version %s", r.Number, r.At, r.Builder, c)
	f.showWay(ctx)
	return nil
}

func (f *Follower) setState(s state) {
	f.fmu.Lock()
	f.st = s
	f.fmu.Unlock()
	f.tell(func(n *api.Follows) {
		n.Waiting = ""
		if s.obeys() {
			n.Number, n.Made, n.Builder = s.rec.Number, s.rec.At, s.rec.Builder
			var named bool
			n.Commit, _, named = target(s.rec, f.id.instance)
			n.NotNamed = !named
		}
	})
}

// Export is the one way that a version's files reach a unit here: they must be the ones that
// were signed, each time. It is serve.ExportFunc.
func (f *Follower) Export(ctx context.Context, commit, dst string) error {
	f.fmu.Lock()
	h, ok := f.hashOf(commit)
	f.fmu.Unlock()
	if !ok {
		return fmt.Errorf("no go-ahead here has the version %s", commit)
	}
	if err := f.Repo.Export(ctx, commit, dst); err != nil {
		return err
	}
	return sameFiles(dst, commit, h)
}

// apply brings the units to what is obeyed.
func (f *Follower) apply(ctx context.Context) {
	if !f.st.obeys() || f.hold != free || ctx.Err() != nil {
		return
	}
	f.release(ctx)
	first := !f.began
	f.bring(ctx)
	if first { // nothing was released before that
		f.release(ctx)
	}
}

// bring is that for the units that stay or come, once for each go-ahead and once at a start.
func (f *Follower) bring(ctx context.Context) {
	if f.applied || ctx.Err() != nil {
		return
	}
	defer f.showWay(ctx)
	if f.wayBad != "" {
		f.stay(ctx)
		return
	}
	if err := f.endHold(ctx); err != nil {
		f.trouble(err)
		if f.began {
			return
		}
	}
	c, h, _ := target(f.st.rec, f.id.instance)
	req := contract.ApplyRequest{Commit: c, Leave: f.stuck()}
	if !f.began {
		// Nothing runs under this serve yet. A version that can't be read must not end the
		// controllers that an earlier one left: they are better than none.
		if err := f.version(ctx, c, h, func(string, *system.System) error { return nil }); err != nil {
			f.trouble(f.noStart(fmt.Errorf("the saved version %s can't be read, so no unit is started: %w", c, err)))
			return
		}
		if f.way.Held == nil {
			f.Plant.EndLeftovers(ctx)
		}
	}
	if f.way.Held != nil {
		f.stay(ctx)
		return
	}
	refused := map[string]string{} // of those in Stay: the others had no turn with c
	keeps := f.keeps()
	if !f.began || f.last == c || keeps {
		req.Back, req.Stay, req.Why = map[string]string{}, map[string]string{}, map[string]string{}
		for n, u := range f.st.Units {
			switch {
			case u.Good == "" || u.Good == c:
			case u.Refused == c:
				req.Stay[n] = u.Good
				refused[n] = u.Good
			case keeps && !f.same(ctx, u.Good, c, n):
				req.Stay[n] = u.Good
				req.Why[n] = "this instance is the builder, and can't bring a unit a change now"
			default:
				req.Back[n] = u.Good
			}
		}
	}
	res, err := f.Plant.Apply(ctx, req)
	if errors.Is(err, contract.ErrCutOff) || ctx.Err() != nil {
		return // the next start does it again
	}
	if err != nil {
		if err = fmt.Errorf("applying %s: %w", c, err); !f.began {
			err = f.noStart(err)
		}
		f.trouble(err)
		return
	}
	f.began, f.applied, f.last = true, true, c
	f.tried, f.came = req, res
	f.took(ctx, res, signed{c, h}, func(string) string { return c }, refused)
}

// took saves what the units did with an apply that was to bring each to what to gives. now is the version that is
// obeyed.
func (f *Follower) took(ctx context.Context, res contract.ApplyResult, now signed, to func(unit string) string, stay map[string]string) {
	f.lacks = false
	c, was := now.Commit, f.st
	s := f.st.clone()
	var took []string
	for _, u := range res.Units {
		x, want := s.Units[u.Unit], to(u.Unit)
		untried := u.Untouched || u.NotTried && stay[u.Unit] == ""
		if !u.OK && u.Action != contract.ActionStop && (untried || !u.RolledBack) {
			f.lacks = true
		}
		switch {
		case u.OK && u.Action == contract.ActionStop:
			delete(s.Units, u.Unit)
			continue
		case u.Action == contract.ActionStop:
			continue
		case u.OK && want != c: // held: what it didn't take stays known
			x.Good = want
			if h, ok := f.hashOf(want); ok {
				s.Files[want] = h
			}
		case u.OK:
			x = unit{Good: c}
			took = append(took, u.Unit)
		case want == c && x.Good != c && !untried: // a full disk, say, is no word against the version
			x.Refused = c
		}
		if !u.OK && untried && u.NotTried && u.Commit != "" && f.Own != nil && f.keeps() {
			// It may have had that version, when serve was killed before this was noted.
			if f.Own.Holds(ctx, want, u.Commit) {
				f.Logf("reef serve: %s is on %s, the version before %s: %s", u.Unit, u.Commit, want, u.Error)
			} else {
				f.Logf("reef serve: %s is on %s, which it ran last, and not on %s: %s", u.Unit, u.Commit, want, u.Error)
			}
		} else if !u.OK && untried && u.NotTried {
			f.Logf("reef serve: %s stays on %s, and hasn't had the version %s: %s", u.Unit, cmp.Or(u.Commit, "nothing"), want, u.Error)
		} else if !u.OK {
			f.Logf("reef serve: %s didn't take the version %s: %s", u.Unit, want, u.Error)
		}
		s.Units[u.Unit] = x
	}
	// Before the state: see backFile.
	if f.wayBad == "" && f.way.Held == nil {
		if err := f.noteStep(ctx, now, was, took); err != nil {
			f.trouble(fmt.Errorf("what the units ran before the version %s can't be saved, so there is no going back from it here: %w", c, err))
		}
	}
	// Not saved, it is still what the units run, and the next save has it. A start before
	// that tries the version once more on each unit, with the way back that was saved before.
	if err := f.Dir.save(&s); err != nil {
		f.trouble(fmt.Errorf("what the units did with the version %s can't be saved: %w", c, err))
	}
	f.setState(s)
}
