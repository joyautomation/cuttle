package follow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
)

// Pusher is the git server as the instance that becomes the builder needs it: remote.Remote.
type Pusher interface {
	// PushOver puts the go-ahead commit k where the server has last, and nothing else.
	PushOver(ctx context.Context, k, last string) error
}

// Promoter is the repo as it needs it: gitws.Repo.
type Promoter interface {
	KeepGoAhead(ctx context.Context, commit string) error
	WriteGoAhead(ctx context.Context, record, signature []byte, parents []string) (string, error)
	SetGoRef(ctx context.Context, name, commit string) error
	DropGoRef(ctx context.Context, name string) error
	// After says whether commit is old, or comes after it.
	After(ctx context.Context, commit, old string) (bool, error)
}

// Found is what an instance that is to become the builder found on the git server: verified, and no older than what
// it obeys. Its versions are all here.
type Found struct {
	Record goahead.Record
	Hash   string
	Commit string // that the server has it in
	// Main is the version in Record that has all the others in it. The new builder goes on from it.
	Main string
}

// Promote makes this instance the builder: it signs the next term with key, with the same version for every
// instance. It runs while serve doesn't, or in the loop (Between). word is asked with what was found, before anything is signed.
// already: this instance was the builder before, and only what was missing here is saved.
//
// It has no state of its own. What the server has is verified and obeyed as by any instance that follows, before
// the push and after it, and the builder is who signed the newest one. So after a kill at any step the same
// command goes on, and two that run at once see the same one win.
func (f *Follower) Promote(ctx context.Context, key *goahead.PrivateKey, repo Promoter, push Pusher, word func(now Found) error) (r goahead.Record, already bool, err error) {
	if err := f.mayPromote(key); err != nil {
		return r, false, err
	}
	tip, err := f.catchUp(ctx)
	if err != nil {
		return r, false, err
	}
	now := f.st.rec
	if now.Key == key.ID() {
		return now, true, f.keepMine(ctx, repo, tip)
	}
	if _, ok := now.For(f.id.instance); !ok {
		return r, false, fmt.Errorf("the newest go-ahead doesn't name %s: an instance that isn't in system.yaml can't become the builder", f.id.instance)
	}
	hash := f.st.Seen.Hash
	if err := f.keep(ctx, repo, tip); errors.Is(err, errBehind) {
		return r, false, errMoved
	} else if err != nil {
		return r, false, err
	}
	main, err := newest(ctx, repo, now)
	if err != nil {
		return r, false, err
	}
	if err := word(Found{now, hash, tip, main}); err != nil {
		return r, false, err
	}
	if at, err := f.Server.Tip(ctx); err != nil {
		return r, false, err
	} else if at != tip {
		return r, false, errMoved
	}
	// The same versions, also where they differ: a change that is halfway stays there.
	next, err := goahead.Record{Term: now.Term + 1, Number: now.Number + 1, Prev: hash, Complete: true,
		At: time.Now().UTC().Format(time.RFC3339), Instances: now.Instances}.Follow(&now, hash, nil, f.look(ctx))
	if no := (*goahead.Refused)(nil); errors.As(err, &no) {
		return r, false, fmt.Errorf("%s can't become the builder: no instance would obey the go-ahead that it has to sign for that, with the versions that they have now: %s. "+
			"If the builder %s can be reached, put it right there with a change. If it is lost, start over with new keys: see \"A key was stolen or lost\" in docs/Git-server.md", f.id.instance, no.Why, now.Builder)
	} else if err != nil {
		return r, false, err
	}
	rec, sig, err := key.Sign(next)
	if err != nil {
		return r, false, err
	}
	f.Dir.step("kept")
	parents := []string{tip}
	for _, i := range now.Instances {
		if !slices.Contains(parents, i.Commit) {
			parents = append(parents, i.Commit)
		}
	}
	mine, err := repo.WriteGoAhead(ctx, rec, sig, parents)
	if err != nil {
		return r, false, err
	}
	if err := repo.SetGoRef(ctx, "pending", mine); err != nil { // on the disk before anybody can have it
		return r, false, err
	}
	f.Dir.step("signed")
	pushed := push.PushOver(ctx, mine, tip)
	f.Dir.step("pushed")
	if tip, err = f.catchUp(ctx); err != nil {
		return r, false, errors.Join(pushed, fmt.Errorf("whether %s is the builder now isn't known: %w. Run the same command again", f.id.instance, err))
	}
	if now = f.st.rec; now.Key != key.ID() {
		who := fmt.Errorf("%s is not the builder: the newest go-ahead on the git server is number %d of %s (term %d)", f.id.instance, now.Number, now.Builder, now.Term)
		return r, false, errors.Join(who, pushed)
	}
	return now, false, f.keepMine(ctx, repo, tip)
}

// Took is the last apply, for the builder's half of serve, which goes on from it without another: it would try again
// what a unit refused. ok is false while the units haven't had their turn with the go-ahead that is obeyed. To be
// called in the loop (Between).
func (f *Follower) Took() (req contract.ApplyRequest, res contract.ApplyResult, ok bool) {
	return f.tried, f.came, f.applied && f.hold == free && f.way.Held == nil && f.wayBad == ""
}

// Main is the version that the builder goes on from, by the go-ahead that is obeyed, which this instance signed. To be
// called in the loop, or without one.
func (f *Follower) Main(ctx context.Context, repo Promoter) (string, error) {
	if !f.st.obeys() || f.st.rec.Builder != f.id.instance {
		return "", fmt.Errorf("the newest go-ahead here isn't one of %s", f.id.instance)
	}
	return newest(ctx, repo, f.st.rec)
}

// Held refuses what can't be while a person holds the units here on an older version, or may do so, and says who or why.
// To be called in the loop.
func (f *Follower) Held() error {
	switch {
	case f.wayBad != "":
		return fmt.Errorf("whether a person holds the units here on an older version can't be read (%s). Let go first: on this instance's page, or with reef instance let-go", f.wayBad)
	case f.way.Held != nil:
		return f.way.Held.first()
	case f.hold != free:
		return errNoUnit
	}
	return nil
}

var errNoUnit = errors.New("no unit may start here yet: this instance's page says why")

func (h *held) first() error {
	return fmt.Errorf("%s holds units here on an older version, since %s. Let go first, with reef serve running: on this instance's page, or with reef instance let-go", h.By, h.At.Format(time.RFC3339))
}

var errMoved = errors.New("the git server has another go-ahead by now, and nothing was signed. Run the same command again to see what it says")

// newest is the version in r that has all the others in it.
func newest(ctx context.Context, repo Promoter, r goahead.Record) (string, error) {
	unread := func(err error) error {
		return fmt.Errorf("the versions that the newest go-ahead names can't be compared, and nothing was signed: %w", err)
	}
	top := r.Instances[0].Commit
	// Of versions on one line this ends with the last one. Whether they are is looked at below.
	for _, i := range r.Instances[1:] {
		if on, err := repo.After(ctx, i.Commit, top); err != nil {
			return "", unread(err)
		} else if on {
			top = i.Commit
		}
	}
	for _, i := range r.Instances {
		on, err := repo.After(ctx, top, i.Commit)
		if err != nil {
			return "", unread(err)
		}
		if on {
			continue
		}
		var all []string
		for _, i := range r.Instances {
			all = append(all, i.Name+" may run "+i.Commit)
		}
		return "", fmt.Errorf("no version here has all the others in it, so nobody can say which one the next change goes on from, and nothing was signed: %s. "+
			"If the builder %s can be reached, bring them together there: approve a change that goes to every instance. If it is lost, start over with new keys: see \"A key was stolen or lost\" in docs/Git-server.md", strings.Join(all, ", "), r.Builder)
	}
	return top, nil
}

// mayPromote refuses what needs no server to refuse.
func (f *Follower) mayPromote(key *goahead.PrivateKey) error {
	me := f.id.instance
	switch {
	case key.System != f.id.system:
		return fmt.Errorf("the key is for system %s, and this instance is in system %s", key.System, f.id.system)
	case key.Builder != me:
		return fmt.Errorf("the key is that of %s, and this instance is %s", key.Builder, me)
	case !slices.ContainsFunc(f.id.builders, func(p goahead.PublicKey) bool { return p.ID() == key.ID() }):
		return fmt.Errorf("this instance doesn't hold the public key that goes with it, so the others don't either, as far as is known here: they would obey nothing that %s signs. "+
			"Every instance, this one too, has to join with a file that names it (reef instance add --builder-key)", me)
	}
	st, err := f.Dir.load(f.id)
	if err != nil {
		return fmt.Errorf("the saved go-ahead can't be used: %w. Run reef instance join here with a new file", err)
	}
	if why := f.Dir.restored(st); why != "" {
		return fmt.Errorf("the state folder is from a copy: %s. Start reef serve --follow first, and see that it follows", why)
	}
	// A builder has no "Go back", and its units run what it signs: the hold would be gone without a word.
	switch w, err := f.Dir.way(f.id.hash); {
	case err != nil:
		return fmt.Errorf("whether a person holds the units here on an older version can't be read (%s: %w). Let go first, with reef serve running: on this instance's page, or with reef instance let-go", f.Dir.file(backFile), err)
	case w.Held != nil:
		return w.Held.first()
	case f.hold != free:
		return errNoUnit
	}
	f.setState(st)
	return nil
}

// catchUp obeys what the server has now, and gives its commit. What an instance that follows would refuse, it refuses.
func (f *Follower) catchUp(ctx context.Context) (tip string, err error) {
	for try := 0; ; try++ {
		if tip, err = f.Server.Tip(ctx); err != nil {
			return "", err
		}
		if tip == "" {
			return "", errors.New("the git server has no go-ahead. The builder has to put it back; if there is none any more, see \"A key was stolen or lost\" in docs/Git-server.md")
		}
		if err = f.take(ctx, tip); !errors.Is(err, errBehind) || try == 3 {
			return tip, err
		}
	}
}

// keep has the repo hold the server's go-ahead at tip, which was verified, with all before it.
func (f *Follower) keep(ctx context.Context, repo Promoter, tip string) error {
	if err := f.Server.Fetch(ctx); err != nil {
		return err
	}
	at, err := f.Repo.Fetched(ctx)
	if err == nil && at != tip {
		err = errBehind
	}
	if err == nil {
		err = repo.KeepGoAhead(ctx, tip)
	}
	return errors.Join(err, f.Repo.SweepFetch(context.WithoutCancel(ctx)))
}

// keepMine saves the go-ahead at tip, which this instance signed, as a builder saves its last one.
func (f *Follower) keepMine(ctx context.Context, repo Promoter, tip string) error {
	if err := f.keep(ctx, repo, tip); err != nil {
		return err
	}
	if err := repo.SetGoRef(ctx, "go", tip); err != nil {
		return err
	}
	f.Dir.step("saved")
	// Of an earlier time as the builder, which ended when another one took over.
	return repo.DropGoRef(ctx, "replaced-by")
}
