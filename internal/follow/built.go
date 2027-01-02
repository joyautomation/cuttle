package follow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/unitmoves"
)

// An instance that was made the builder can come to a start at which it can't build: a key's disk isn't there, the runners'
// address is taken. Its units then start as those of one that follows, and have to stay on what they ran. Two things say
// what that is, and each alone isn't enough:
//   - The newest go-ahead that this instance signed and saved (adopt) says which version is approved here. It is read at the
//     start, since the builder's half saves it at each push anyway, and a second copy could be behind it.
//   - What each unit took or refused is nowhere in a go-ahead. So the builder's applies are noted here as the follower's are
//     (Built), in the file that a start reads.

// Own is what this instance keeps as a builder: gitws.Repo.
type Own interface {
	GoRefs(ctx context.Context) (map[string]string, error)
	// FilesSum is the hash that a go-ahead signs for commit.
	FilesSum(ctx context.Context, commit string) (string, error)
	// Holds reports whether commit has the version old in it.
	Holds(ctx context.Context, commit, old string) bool
}

// OwnFile is for a builder whose saved state is lost: it can't make a file for itself, since nobody follows themselves.
const OwnFile = "If this instance was made the builder itself, no file can be made for it: join with the one that it joined with before, and add --old-file. Its service needs --follow from then on."

// Built runs apply, an apply of the builder's half, and saves what the units did with req as after one of the follower's.
// To be called once the loop has ended (Between), or before it: nothing else may change the state then. What can't be
// saved is logged, and stops no apply.
func (f *Follower) Built(ctx context.Context, req contract.ApplyRequest, apply func() (contract.ApplyResult, error)) (contract.ApplyResult, error) {
	now := signed{Commit: req.Commit}
	var sumErr error
	if f.st.obeys() {
		if c, h, _ := target(f.st.rec, f.id.instance); c == req.Commit {
			now.Files = h
		}
	}
	if now.Files == "" { // before the apply, so that little lies between it and the save
		now.Files, sumErr = f.Own.FilesSum(ctx, req.Commit)
	}
	res, err := apply()
	if err != nil {
		return res, err
	}
	if sumErr != nil {
		f.Logf("reef serve: WARNING: what the units ran can't be noted for a start at which this instance can't build: %v", sumErr)
		return res, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute) // also when serve is told to stop now
	defer cancel()
	// A word to let go was for what was approved by then. The units may run something newer now, also newer than the
	// go-ahead, and it must not take them back from that (keeps).
	if w := f.way; w.LetGo != nil && f.wayBad == "" {
		w.LetGo = nil
		if err := f.putWay(w); err != nil {
			f.Logf("reef serve: %s: %v", f.Dir.file(backFile), err)
		}
	}
	s := f.st.clone()
	files := map[string]string{now.Commit: now.Files}
	if s.obeys() {
		c, h, _ := target(s.rec, f.id.instance)
		files[c] = h
	}
	for _, u := range s.Units {
		if h, ok := s.Files[u.Good]; ok {
			files[u.Good] = h
		}
	}
	s.Files = files
	f.setState(s)
	f.took(ctx, res, now, func(string) string { return now.Commit }, req.Stay)
	return res, nil
}

// adopt has the newest go-ahead that this instance signed itself be the one that is obeyed, if it is newer. None is no
// error: this instance never was the builder.
func (f *Follower) adopt(ctx context.Context) error {
	if f.Own == nil {
		return nil
	}
	refs, err := f.Own.GoRefs(ctx)
	if err != nil {
		return err
	}
	oid := refs["go"]
	if oid == "" {
		return nil
	}
	rec, sig, err := f.Repo.ReadGoAhead(ctx, oid)
	if err != nil {
		return err
	}
	r, err := f.id.keys.Open(rec, sig)
	if err != nil {
		return err
	}
	if r.Builder != f.id.instance {
		return fmt.Errorf("it is one of %s", r.Builder)
	}
	base, hash := f.st.base(), goahead.Hash(rec)
	if r.Term < base.Term || r.Term == base.Term && r.Number <= base.Number {
		return nil // obeyed already, or another one builds since
	}
	next, err := base.Next(r, hash)
	if err != nil {
		return err
	}
	c, h, _ := target(r, f.id.instance)
	if !f.Repo.HasCommit(ctx, c) {
		return fmt.Errorf("its version %s isn't here", c)
	}
	s := f.st.clone()
	s.Seen, s.Floor, s.Record, s.Signature, s.rec = next, nil, rec, sig, r
	s.Files[c] = h
	// Each one that it signed was noted as it was made, so none is missing in between.
	if err := unitmoves.MarkFor(f.Dir.state(), f.box(), r); err != nil {
		return err
	}
	if err := f.Dir.save(&s); err != nil {
		return err
	}
	f.setState(s)
	f.Logf("reef serve: the newest go-ahead that this instance signed itself is number %d of %s: version %s", r.Number, r.At, c)
	return nil
}

// adopted is adopt, for a start. Without that go-ahead the units still stay on what they ran (keeps).
func (f *Follower) adopted(ctx context.Context) {
	if err := f.adopt(ctx); err != nil && !errors.Is(err, context.Canceled) {
		f.Logf("reef serve: WARNING: the newest go-ahead that this instance signed itself can't be used: %v", err)
	}
}

// keeps says that a unit stays on what it ran, which isn't what the go-ahead has: this instance signed that one itself, so
// it is the builder, and it brings no change to a unit as one that follows. But once a person has let go of the units
// since, they are to have what is approved.
func (f *Follower) keeps() bool {
	if f.st.rec.Builder != f.id.instance {
		return false
	}
	w := f.way.LetGo
	if w == nil {
		return true
	}
	at, err := time.Parse(time.RFC3339, f.st.rec.At)
	return err == nil && w.At.Before(at)
}
