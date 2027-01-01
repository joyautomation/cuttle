package follow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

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
}

// Promote makes this instance the builder: it signs the next term with key, with the same version for every
// instance. It runs while serve doesn't. word is asked with the server's go-ahead, before anything is signed.
// already: this instance was the builder before, and only what was missing here is saved.
//
// It has no state of its own. What the server has is verified and obeyed as by any instance that follows, before
// the push and after it, and the builder is who signed the newest one. So after a kill at any step the same
// command goes on, and two that run at once see the same one win.
func (f *Follower) Promote(ctx context.Context, key *goahead.PrivateKey, repo Promoter, push Pusher, word func(now goahead.Record) error) (r goahead.Record, already bool, err error) {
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
	if err := word(now); err != nil {
		return r, false, err
	}
	// The same versions, also where they differ: a change that is halfway stays there.
	rec, sig, err := key.Sign(goahead.Record{Term: now.Term + 1, Number: now.Number + 1, Prev: f.st.Seen.Hash, Complete: true,
		At: time.Now().UTC().Format(time.RFC3339), Instances: now.Instances})
	if err != nil {
		return r, false, err
	}
	if err := f.keep(ctx, repo, tip); errors.Is(err, errBehind) {
		return r, false, errors.New("the git server has another go-ahead by now, and nothing was signed. Run the same command again to see what it says")
	} else if err != nil {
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
		return fmt.Errorf("%s holds units here on an older version, since %s. Let go first, with reef serve running: on this instance's page, or with reef instance let-go", w.Held.By, w.Held.At.Format(time.RFC3339))
	case f.hold != free:
		return errors.New("no unit may start here yet: this instance's page says why")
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
	return nil
}
