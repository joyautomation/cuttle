package follow

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// RepoMark is how a builder tells that its system repo, or its state folder, was put back from a copy, when the git server can't
// say so: the marker of an instance that follows (marker.go), with the file in the repo's folder and the word of it, the
// record, in serve's state folder. The record says the same of its own file, for a state folder that was put back alone, and a
// marker in the repo that no record names shows a state folder from before it. The marker is renewed at each start and before
// each change, so a state folder older than the last change names one that is gone. What a marker can't see, it doesn't see here
// either.
type RepoMark struct{ repo, state *Dir }

const (
	ownFile = "builder-marker.json"
	kindOwn = "reef builder, the marker of its system repo"
)

type ownSaved struct {
	Kind   string `json:"kind"`
	V      int    `json:"v"`
	Marker marker `json:"marker"`           // of the repo; without a name: it has none
	Self   marker `json:"self"`             // of this file itself
	Signs  bool   `json:"signs,omitempty"`  // serve had a signing key here, at this start or an earlier one
	Begun  bool   `json:"begun,omitempty"`  // a catch-up moves refs, or was cut off while it did
	Making string `json:"making,omitempty"` // the name of the first marker, which is about to be made
	Floor  string `json:"floor,omitempty"`  // the oldest version to start on, which the last catch-up set
}

// OpenRepoMark is for a builder's --repo and --state. It makes nothing.
func OpenRepoMark(repo, state string) RepoMark {
	none := func(string) {}
	return RepoMark{&Dir{path: repo, step: none, look: look}, &Dir{path: state, step: none, look: look}}
}

// read gives the record. kept: there is one, also when it can't be read.
func (o RepoMark) read() (s ownSaved, kept bool, err error) {
	b, err := readSmall(o.state.file(ownFile), maxSmall)
	if errors.Is(err, fs.ErrNotExist) {
		return s, false, nil
	}
	if err == nil && (strictJSON(b, &s) != nil || s.Kind != kindOwn || s.V != format) {
		err = errors.New("it is damaged")
	}
	return s, true, err
}

// Kept reports whether an earlier start, or a catch-up, left a marker of the repo here.
func (o RepoMark) Kept() bool {
	s, kept, err := o.read()
	return kept && (err != nil || s.Marker.Name != "")
}

// Copied is the sign that the repo, the state folder or the machine is another one than at the last start, "" for none. A
// builder that never kept a marker shows none. The caller holds serve's lock on the state folder.
func (o RepoMark) Copied() string {
	s, _, err := o.read()
	switch {
	case err != nil:
		return "what it keeps to tell that (" + o.state.file(ownFile) + ") can't be read"
	case s.Begun:
		return "reef builder catch-up was cut off here, so the repo has a part of what it took"
	case s.Marker.Name == "": // also without a record. One instance alone has one after a catch-up, for the floor
		why := ""
		o.repo.each(markerPrefix, func(name string) {
			if name != s.Making {
				why = "the state folder knows nothing of the marker in the repo, so it is an older one than the repo"
			}
		})
		return why
	}
	if why := s.Self.copied(o.state.look(o.state.file(ownFile))); why != "" {
		return "in the state folder, " + why
	}
	return o.repo.restored(state{Marker: s.Marker})
}

// Signed reports whether serve had a signing key here. known: the record says so or says not. One that can't be read says
// nothing, nor does one that isn't there.
func (o RepoMark) Signed() (signed, known bool) {
	s, kept, err := o.read()
	return s.Signs, kept && err == nil && (s.Signs || s.Self.Name != "")
}

// Floor is the oldest version to start on, which the last catch-up set, "" for none. The requests in the state folder can be older than it, and
// know nothing of what it has.
func (o RepoMark) Floor() (string, error) {
	s, _, err := o.read()
	return s.Floor, err
}

// Renew makes a new marker, after a start that found no sign. Cut off anywhere, it leaves the old one or the new one, and both
// are whole: in the order of Dir.save. signs: this builder has a signing key. Once it had one, the record keeps that, and it
// keeps the floor.
func (o RepoMark) Renew(signs bool) error {
	old, _, _ := o.read()
	return o.renew(signs, old.Floor)
}

// CaughtUp is Renew after a person's word, with the floor from now on, "" for none.
func (o RepoMark) CaughtUp(signs bool, floor string) error { return o.renew(signs, floor) }

// CaughtUpAlone is CaughtUp for one instance alone, which gets no marker. Cut off before the last step, it leaves the sign of a
// marker that the record doesn't name.
func (o RepoMark) CaughtUpAlone(signs bool, floor string) error {
	old, _, _ := o.read()
	if err := o.write(ownSaved{Signs: signs || old.Signs, Floor: floor}); err != nil {
		return err
	}
	o.repo.step("record alone")
	o.repo.sweepMarkers("")
	return syncDir(o.repo.path)
}

func (o RepoMark) renew(signs bool, floor string) error {
	var r [8]byte
	rand.Read(r[:])
	name := markerPrefix + hex.EncodeToString(r[:])
	old, _, _ := o.read()
	if old.Marker.Name == "" { // the first one: without this, a cut after it would look like an older state folder
		// One that an earlier cut left goes first: once the record names another, it would look like that too.
		if err := o.dropNamed(old.Making); err != nil {
			return err
		}
		s := old
		s.Making = name
		if err := o.write(s); err != nil {
			return err
		}
		o.repo.step("marker named")
	}
	if err := writeNew(o.repo.file(name), []byte("This file is how reef serve tells that this repo was put back from a copy. Leave it here.\n")); err != nil {
		return err
	}
	if err := syncDir(o.repo.path); err != nil {
		return err
	}
	o.repo.step("marker synced")
	if err := o.write(ownSaved{Marker: o.repo.look(o.repo.file(name)), Signs: signs || old.Signs, Floor: floor}); err != nil {
		return err
	}
	o.repo.step("marker saved")
	o.repo.sweepMarkers(name)
	return nil
}

// dropNamed removes the marker with that name from the repo, if it is there.
func (o RepoMark) dropNamed(name string) (err error) {
	o.repo.each(markerPrefix, func(n string) {
		if n == name {
			err = errors.Join(os.Remove(o.repo.file(n)), syncDir(o.repo.path))
		}
	})
	return err
}

// Begin has Copied say from now on that a catch-up was cut off, until Renew or Drop. It is for before the first ref moves:
// nothing else may show that the repo is from a copy, and then the next start would run on a part of it.
func (o RepoMark) Begin(signs bool) error {
	s, _, _ := o.read()
	s.Begun, s.Signs = true, signs || s.Signs
	return o.write(s)
}

// Drop removes the marker and then the record: no builder runs on this state folder any more. Cut off in between, it leaves the
// sign of a copy.
func (o RepoMark) Drop() error {
	o.repo.sweepMarkers("")
	if err := syncDir(o.repo.path); err != nil {
		return err
	}
	o.repo.step("marker dropped")
	if err := os.Remove(o.state.file(ownFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncDir(o.state.path)
}

func (o RepoMark) write(s ownSaved) error {
	return o.state.replaceMarked(ownFile, func(self marker) any {
		s.Kind, s.V, s.Self = kindOwn, format, self
		return s
	})
}

// Blind reports that the repo's file system says nothing of a copy.
func (o RepoMark) Blind() bool {
	ents, _ := os.ReadDir(o.repo.path)
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), markerPrefix) {
			return o.repo.look(filepath.Join(o.repo.path, e.Name())).blind()
		}
	}
	return false
}
