package follow

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/joyautomation/reef/internal/goahead"

	"golang.org/x/sys/unix"
)

const (
	stateFile    = "follow.json"
	identityFile = "instance.json"
	confirmFile  = "confirm.json"
	markerPrefix = "marker-"
	trialPrefix  = "trial-"

	maxState = 2 << 20
)

// Dir is the folder that a following instance keeps its state in, below serve's.
type Dir struct {
	path string
	step func(name string)     // tests: called after each step of a save
	look func(p string) marker // look, or a test's
}

// OpenDir is for serve's state folder. It makes nothing.
func OpenDir(state string) *Dir {
	return &Dir{path: filepath.Join(state, "follow"), step: func(string) {}, look: look}
}

// Repo is where the instance keeps its own copy of the system repo.
func (d *Dir) Repo() string { return filepath.Join(d.path, "system.git") }

// state is serve's state folder.
func (d *Dir) state() string { return filepath.Dir(d.path) }

func (d *Dir) file(name string) string { return filepath.Join(d.path, name) }

// identity is who this instance is and whose word it takes. Only a person's join writes it;
// serve only reads it.
type identity struct {
	system, instance string
	builders         []goahead.PublicKey
	keys             *goahead.Keys
	hash             string // of the file
}

func encodeIdentity(system, instance string, builders []goahead.PublicKey) ([]byte, error) {
	b, err := encodeKeys(builders)
	if err != nil {
		return nil, err
	}
	out, err := json.MarshalIndent(joinFile{Kind: kindIdentity, V: format, System: system, Instance: instance, Builders: b}, "", "  ")
	return append(out, '\n'), err
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (d *Dir) identity() (identity, error) {
	f, b, err := readFile(d.file(identityFile), kindIdentity)
	if err != nil {
		return identity{}, err
	}
	keys, err := f.keys()
	if err != nil {
		return identity{}, err
	}
	ks, err := goahead.NewKeys(keys...)
	return identity{f.System, f.Instance, keys, ks, sum(b)}, err
}

// unit is what is known of one unit from its applies.
type unit struct {
	Good    string `json:"good,omitempty"`    // the last commit that it ran well
	Refused string `json:"refused,omitempty"` // the commit that it was tried on and didn't take, until a go-ahead names another one
}

// state is what must survive: above all the newest go-ahead that was obeyed.
type state struct {
	V int `json:"v"`
	// Joined is the hash of the identity that this state goes with.
	Joined string        `json:"joined"`
	Seen   goahead.State `json:"seen"`
	// Floor is a newer go-ahead than Seen that a join file named: nothing older than it is
	// obeyed any more. It goes once that one, or a newer one, is obeyed.
	Floor *Last `json:"floor,omitempty"`
	// Record and Signature are the go-ahead that is obeyed, empty before the first one.
	Record    []byte `json:"record,omitempty"`
	Signature []byte `json:"signature,omitempty"`
	// Files are the signed hashes of the commits that a unit may still need.
	Files map[string]string `json:"files"`
	Units map[string]unit   `json:"units"`
	// Marker is the marker file of this save.
	Marker marker `json:"marker"`

	rec goahead.Record // what Record says
}

// base is the go-ahead that the next one must follow.
func (s state) base() goahead.State {
	if s.Floor == nil {
		return s.Seen
	}
	b := s.Floor.state()
	for t, k := range s.Seen.Terms {
		if b.Terms[t] == "" {
			b.Terms[t] = k
		}
	}
	return b
}

func (s state) obeys() bool { return len(s.Record) > 0 }

// clone is a copy that can be changed.
func (s state) clone() state {
	s.Files, s.Units = maps.Clone(s.Files), maps.Clone(s.Units)
	if s.Files == nil {
		s.Files = map[string]string{}
	}
	if s.Units == nil {
		s.Units = map[string]unit{}
	}
	return s
}

// target is the commit that a record brings to the instance name, and its files' hash. For
// an instance that it doesn't name that is the first one it has: the instance isn't in that
// version either (check), so it runs no unit.
func target(r goahead.Record, name string) (commit, files string, named bool) {
	if i, ok := r.For(name); ok {
		return i.Commit, i.Files, true
	}
	return r.Instances[0].Commit, r.Instances[0].Files, false
}

// load reads the state and checks it against id: the record is opened with the keys again.
func (d *Dir) load(id identity) (state, error) {
	b, err := readSmall(d.file(stateFile), maxState)
	if err != nil {
		return state{}, err
	}
	var s state
	if err := strictJSON(b, &s); err != nil {
		return state{}, errors.New("it is damaged")
	}
	if s.V != format {
		return state{}, fmt.Errorf("its format is version %d, and this Reef knows version %d", s.V, format)
	}
	if s.Joined != id.hash {
		return state{}, errors.New("it doesn't belong to the keys here")
	}
	if s.Seen.Term < 1 || s.Seen.Number < 1 || s.Seen.Hash == "" || s.Seen.Terms[s.Seen.Term] == "" || s.Marker.Name == "" {
		return state{}, errors.New("it isn't whole")
	}
	if s.obeys() {
		if s.rec, err = id.keys.Open(s.Record, s.Signature); err != nil {
			return state{}, err
		}
		if goahead.Hash(s.Record) != s.Seen.Hash {
			return state{}, errors.New("its go-ahead isn't the newest one that it names")
		}
		c, files, _ := target(s.rec, id.instance)
		if s.Files[c] != files {
			return state{}, errors.New("it isn't whole")
		}
	}
	return s, nil
}

// restored is the sign that the state is from a copy, "" for none.
func (d *Dir) restored(s state) string {
	p := d.file(s.Marker.Name)
	if filepath.Base(s.Marker.Name) != s.Marker.Name || !strings.HasPrefix(s.Marker.Name, markerPrefix) {
		return "its marker file has no valid name"
	}
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		// Never from a power cut: the marker is on the disk before the state that names it,
		// and goes only once a newer state is.
		return "it is an older one than what is beside it"
	}
	return s.Marker.copied(d.look(p))
}

// save makes s the state, with a new marker. The order is what a power cut can't upset: the
// new marker is on the disk before the state names it, and the old one goes only when the
// new state is on the disk. So whatever state is found, its marker is there, untouched.
//
// When it fails, the state on the disk is the old one or, from the rename on, s: the caller
// goes on as if it were the old one, and saves again.
func (d *Dir) save(s *state) error {
	var r [8]byte
	rand.Read(r[:])
	name := markerPrefix + hex.EncodeToString(r[:])
	if err := writeNew(d.file(name), []byte("This file is how reef serve tells that its state was put back from a copy. Leave it here.\n")); err != nil {
		return err
	}
	d.step("marker written")
	if err := syncDir(d.path); err != nil {
		return err
	}
	d.step("marker synced")
	s.V, s.Marker = format, d.look(d.file(name))
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if len(b) > maxState {
		return errors.New("the state is too large")
	}
	if err := d.replace(stateFile, b); err != nil {
		return err
	}
	d.step("state synced")
	d.sweepMarkers(name)
	d.step("old marker removed")
	return nil
}

// replace writes the file name in one step.
func (d *Dir) replace(name string, b []byte) error {
	tmp := d.file(name + ".tmp")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := writeNew(tmp, b); err != nil {
		return err
	}
	d.step(name + " written")
	if err := os.Rename(tmp, d.file(name)); err != nil {
		return err
	}
	d.step(name + " renamed")
	return syncDir(d.path)
}

// replaceMarked is replace for a file that says of itself what the file system knows of it. It is made empty first: a rename
// changes nothing of that.
func (d *Dir) replaceMarked(name string, with func(self marker) any) error {
	tmp := d.file(name + ".tmp")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := writeNew(tmp, nil); err != nil {
		return err
	}
	b, err := json.MarshalIndent(with(d.look(tmp)), "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	if _, err = f.Write(append(b, '\n')); err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	d.step(name + " written")
	if err := os.Rename(tmp, d.file(name)); err != nil {
		return err
	}
	d.step(name + " renamed")
	return syncDir(d.path)
}

// sweepMarkers removes every marker but the one that the state names. One that can't be
// removed does no harm.
func (d *Dir) sweepMarkers(keep string) {
	d.each(markerPrefix, func(name string) {
		if name != keep {
			os.Remove(d.file(name))
		}
	})
}

func (d *Dir) each(prefix string, f func(name string)) {
	ents, _ := os.ReadDir(d.path)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), prefix) {
			f(e.Name())
		}
	}
}

func writeNew(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// confirmed is a person's word, left for serve, that no other copy of this instance runs.
// It is bound to the state and to the marker as they are now: it is no word for a later copy.
type confirmed struct {
	State  string `json:"state"`
	Marker marker `json:"marker"`
}

func (d *Dir) here(s state) (confirmed, error) {
	b, err := readSmall(d.file(stateFile), maxState)
	return confirmed{sum(b), d.look(d.file(s.Marker.Name))}, err
}

// isConfirmed reports whether a person confirmed s as it is here.
func (d *Dir) isConfirmed(s state) bool {
	b, err := readSmall(d.file(confirmFile), maxSmall)
	if err != nil {
		return false
	}
	var c confirmed
	now, err := d.here(s)
	return err == nil && strictJSON(b, &c) == nil && c == now
}

func (d *Dir) dropConfirm() { os.Remove(d.file(confirmFile)) }
