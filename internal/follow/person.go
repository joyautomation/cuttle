package follow

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	// WasBuilder: the folder is that of the builder which the instance was, so this machine is the one that ran as it.
	WasBuilder bool
	// WasDoubt is what the old builder's folder shows against that, where WasBuilder is given.
	WasDoubt Doubt
	// Answered is the Doubt that a person typed the instance's name under.
	Answered Doubt
	Now      time.Time
	Step     func(string) // tests: called after each step that Join saves; nil: none
}

// Doubt is why another machine may run as the instance that joins. The zero value: there is no reason to think so.
type Doubt struct {
	Taken bool   // others may have joined under the name, and nothing here shows that it was this folder
	Copy  string // the sign that the state here is from a copy
}

// ErrDoubt is a join that a person didn't answer the Doubt of.
var ErrDoubt = errors.New("another machine may run as this instance, and nobody said that it is off")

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
	p, err := d.plan(j, o)
	if err != nil {
		return Joined{}, err
	}
	if p.doubt != (Doubt{}) && p.doubt != o.Answered {
		return Joined{}, ErrDoubt
	}
	if o.Step != nil {
		d.step = o.Step
	}
	if err := os.MkdirAll(d.path, 0o700); err != nil {
		return Joined{}, err
	}
	if err := d.save(&p.state); err != nil {
		return Joined{}, err
	}
	if err := d.rejoin(p.old, p.state.Joined); err != nil {
		return Joined{}, err
	}
	if err := d.replace(identityFile, p.identity); err != nil {
		return Joined{}, err
	}
	d.dropConfirm()
	return p.out, nil
}

// Doubts is what a person must answer before Join takes j. It changes nothing, and makes no folder.
func (d *Dir) Doubts(j Join, o JoinOpts) (Doubt, error) {
	p, err := d.plan(j, o)
	return p.doubt, err
}

// joinPlan is what a join is going to save.
type joinPlan struct {
	state    state
	identity []byte // the file
	old      string // the hash of the one that was there
	out      Joined
	doubt    Doubt
}

func (d *Dir) plan(j Join, o JoinOpts) (joinPlan, error) {
	// The same keys in another order are the same keys: each builder writes its own first.
	if old, err := d.identity(); err == nil && sameKeys(old.builders, j.Builders) {
		j.Builders = old.builders
	}
	b, err := encodeIdentity(j.System, j.Instance, j.Builders)
	if err != nil {
		return joinPlan{}, err
	}
	keys, err := goahead.NewKeys(j.Builders...)
	if err != nil {
		return joinPlan{}, err
	}
	next := identity{j.System, j.Instance, j.Builders, keys, sum(b)}
	old, err := d.identity()
	had := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return joinPlan{}, fmt.Errorf("%s can't be read (%w). Move it away to join as if this instance had never joined", d.file(identityFile), err)
	}
	if had && old.instance != j.Instance {
		return joinPlan{}, fmt.Errorf("this state folder is that of the instance %s, and the file is for %s: one file is for one instance, and each has its own folder", old.instance, j.Instance)
	}
	if had && old.hash != next.hash && !o.NewKeys {
		return joinPlan{}, ErrNewKeys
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
		return joinPlan{}, ErrOldFile
	}
	out.Number = s.Seen.Number
	if s.Floor != nil {
		out.Number = s.Floor.Number
	}
	var doubt Doubt
	if serr != nil {
		// Who joined here and lost the state can have moved since. A file says first also when it is used again, and
		// one that lay for more than a day may have been used elsewhere meanwhile.
		old := o.Now.Sub(j.Made) > OldFile
		doubt.Taken = (!j.First || old || had || d.ran()) && !o.WasBuilder
	} else if !d.isConfirmed(saved) { // Join makes a new marker, and the sign of a copy would be gone
		doubt.Copy = d.restored(saved)
	}
	doubt.Taken = doubt.Taken || o.WasDoubt.Taken
	doubt.Copy = cmp.Or(doubt.Copy, o.WasDoubt.Copy)
	return joinPlan{s, b, old.hash, out, doubt}, nil
}

// ran reports whether an instance may have run here, by what is left of it: its state, a marker of a save, or a repo
// that got a version. A repo as the join makes it, before it saves, says nothing. What can't be read counts.
func (d *Dir) ran() bool {
	if _, err := os.Lstat(d.file(stateFile)); !errors.Is(err, fs.ErrNotExist) {
		return true
	}
	ents, err := os.ReadDir(d.path)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), markerPrefix) {
			return true
		}
	}
	if info, err := os.Lstat(filepath.Join(d.Repo(), "packed-refs")); err == nil && info.Size() > 0 || err != nil && !errors.Is(err, fs.ErrNotExist) {
		return true
	}
	got := false
	err = filepath.WalkDir(filepath.Join(d.Repo(), "refs"), func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.IsDir() {
			got = true
			return filepath.SkipAll
		}
		return nil
	})
	return got || err != nil && !errors.Is(err, fs.ErrNotExist)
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
