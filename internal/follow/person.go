package follow

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
)

// OldFile is the age from which a join file is used only with a person's extra word.
const OldFile = 24 * time.Hour

// ErrNewKeys and ErrOldFile are joins that a person must ask for in so many words.
var (
	ErrNewKeys = errors.New("this instance has joined with other keys: check that the new ones are right (their ids are printed by the command that made the file), then give --new-keys")
	ErrOldFile = errors.New("the join file is more than a day old, and nothing newer is saved here. Go-aheads from after it was made could be played back to this instance, and it couldn't tell. Make a new file on the builder, or give --old-file")
)

// JoinOpts are a person's words for a join that is out of the ordinary.
type JoinOpts struct {
	NewKeys, OldFile bool
	Now              time.Time
}

// Joined is what a join came to.
type Joined struct {
	Number uint64 // nothing below it is obeyed
	Kept   bool   // the number is from what was saved here, and is newer than the file's
	Again  bool   // the instance had joined before
}

// Join makes the instance of j in d, or gives it j's keys. The caller holds serve's lock on the
// state folder. It never lowers the number that was saved, but for go-aheads that no key in
// j signed.
func (d *Dir) Join(j Join, o JoinOpts) (Joined, error) {
	if err := os.MkdirAll(d.path, 0o700); err != nil {
		return Joined{}, err
	}
	// The same keys in another order are the same keys: each builder writes its own first.
	if old, err := d.identity(); err == nil && sameKeys(old.builders, j.Builders) {
		j.Builders = old.builders
	}
	b, err := encodeIdentity(j.System, j.Instance, j.Builders)
	if err != nil {
		return Joined{}, err
	}
	keys, err := goahead.NewKeys(j.Builders...)
	if err != nil {
		return Joined{}, err
	}
	next := identity{j.System, j.Instance, j.Builders, keys, sum(b)}
	old, err := d.identity()
	had := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Joined{}, fmt.Errorf("%s can't be read (%w). Move it away to join as if this instance had never joined", d.file(identityFile), err)
	}
	if had && old.instance != j.Instance {
		return Joined{}, fmt.Errorf("this state folder is that of the instance %s, and the file is for %s: one file is for one instance, and each has its own folder", old.instance, j.Instance)
	}
	if had && old.hash != next.hash && !o.NewKeys {
		return Joined{}, ErrNewKeys
	}
	s := state{Seen: j.Last.state(), Joined: next.hash}
	out := Joined{Again: had}
	// What was saved counts if it is whole and goes with the old keys, or with the new ones:
	// a join that was cut off has written the state and not yet the keys.
	saved, fromFile := state{}, true
	serr := errors.New("nothing is saved")
	if had {
		saved, serr = d.load(old)
	}
	if serr != nil {
		saved, serr = d.load(next)
	}
	if serr == nil {
		same := had && old.hash == next.hash || saved.Joined == next.hash
		if saved.obeys() {
			_, err := keys.Open(saved.Record, saved.Signature)
			same = same || err == nil
		}
		if same {
			fromFile = false
			s = saved.clone()
			s.Joined = next.hash
			if newer(j.Last, saved.Seen) {
				// The file names a newer go-ahead than the one obeyed. The units keep that one until
				// the newer one is here, but nothing in between is obeyed any more.
				s.Floor = &j.Last
			} else {
				out.Kept = saved.Seen.Number > j.Last.Number || saved.Seen.Term > j.Last.Term
			}
		}
	}
	if fromFile && o.Now.Sub(j.Made) > OldFile && !o.OldFile {
		return Joined{}, ErrOldFile
	}
	out.Number = s.Seen.Number
	if s.Floor != nil {
		out.Number = s.Floor.Number
	}
	if err := d.save(&s); err != nil {
		return Joined{}, err
	}
	if err := d.rejoin(old.hash, next.hash); err != nil {
		return Joined{}, err
	}
	if err := d.replace(identityFile, b); err != nil {
		return Joined{}, err
	}
	d.dropConfirm()
	return out, nil
}

func sameKeys(a, b []goahead.PublicKey) bool {
	ids := func(l []goahead.PublicKey) (all []string) {
		for _, k := range l {
			all = append(all, k.ID()+" "+k.Builder)
		}
		slices.Sort(all)
		return all
	}
	return slices.Equal(ids(a), ids(b))
}

func newer(l Last, s goahead.State) bool {
	return l.Term > s.Term || l.Term == s.Term && l.Number > s.Number
}

// Copy is what a person is shown before they say that no other copy runs.
type Copy struct {
	Instance string
	Why      string // the sign of a copy, "" for none
	Number   uint64
	At       string // when that go-ahead was made, "" when none is obeyed yet
	Commit   string
}

func (d *Dir) both() (identity, state, error) {
	id, err := d.identity()
	if err != nil {
		return id, state{}, fmt.Errorf("the keys that this instance joined with can't be read: %w", err)
	}
	s, err := d.load(id)
	if err != nil {
		return id, s, fmt.Errorf("the saved go-ahead can't be used: %w", err)
	}
	return id, s, nil
}

// Copy looks at the state here. An error is one that no confirmation helps with.
func (d *Dir) Copy() (Copy, error) {
	id, s, err := d.both()
	if err != nil {
		return Copy{}, fmt.Errorf("%w. Join again: reef instance join", err)
	}
	c := Copy{Instance: id.instance, Why: d.restored(s), Number: s.Seen.Number}
	if s.obeys() {
		c.At = s.rec.At
		c.Commit, _, _ = target(s.rec, id.instance)
	}
	return c, nil
}

// Confirm leaves a person's word for serve that no other copy of the instance runs. serve
// takes it up by itself, or at its next start.
func (d *Dir) Confirm() error {
	_, s, err := d.both()
	if err != nil {
		return err
	}
	c, err := d.here(s)
	if err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return d.replace(confirmFile, b)
}

// Builders are the keys that the instance joined with.
func (d *Dir) Builders() []goahead.PublicKey {
	id, err := d.identity()
	if err != nil {
		return nil
	}
	return slices.Clone(id.builders)
}

// Follows is the builder that the instance here obeyed last, "" when it has obeyed none yet. joined: one has joined here.
func (d *Dir) Follows() (builder string, joined bool, err error) {
	id, err := d.identity()
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", true, err
	}
	st, err := d.load(id)
	return st.rec.Builder, true, err
}

// Name is the name of the instance that joined here.
func (d *Dir) Name() (string, error) {
	id, err := d.identity()
	if err != nil {
		return "", fmt.Errorf("%s isn't the state folder of an instance that joined: %w", d.path, err)
	}
	return id.instance, nil
}
