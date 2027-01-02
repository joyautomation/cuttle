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
// record, in serve's state folder. The record says the same of its own file, for a state folder that was put back alone. What a
// marker can't see, it doesn't see here either. Nor does it see a repo from a copy beside an empty state folder.
type RepoMark struct{ repo, state *Dir }

const (
	ownFile = "builder-marker.json"
	kindOwn = "reef builder, the marker of its system repo"
)

type ownSaved struct {
	Kind   string `json:"kind"`
	V      int    `json:"v"`
	Marker marker `json:"marker"`          // of the repo; without a name: it has none
	Self   marker `json:"self"`            // of this file itself
	Signs  bool   `json:"signs,omitempty"` // serve had a signing key here, at this start or an earlier one
	Begun  bool   `json:"begun,omitempty"` // a catch-up moves refs, or was cut off while it did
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
	s, kept, err := o.read()
	switch {
	case !kept:
		return ""
	case err != nil:
		return "what it keeps to tell that (" + o.state.file(ownFile) + ") can't be read"
	case s.Begun:
		return "reef builder catch-up was cut off here, so the repo has a part of what it took"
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

// Renew makes a new marker, after a start that found no sign, or after a person's word. Cut off anywhere, it leaves the old
// one or the new one, and both are whole: in the order of Dir.save. signs: this builder has a signing key. Once it had one,
// the record keeps that.
func (o RepoMark) Renew(signs bool) error {
	var r [8]byte
	rand.Read(r[:])
	name := markerPrefix + hex.EncodeToString(r[:])
	if err := writeNew(o.repo.file(name), []byte("This file is how reef serve tells that this repo was put back from a copy. Leave it here.\n")); err != nil {
		return err
	}
	if err := syncDir(o.repo.path); err != nil {
		return err
	}
	o.repo.step("marker synced")
	old, _, _ := o.read()
	if err := o.write(ownSaved{Marker: o.repo.look(o.repo.file(name)), Signs: signs || old.Signs}); err != nil {
		return err
	}
	o.repo.step("marker saved")
	o.repo.sweepMarkers(name)
	return nil
}

// Begin has Copied say from now on that a catch-up was cut off, until Renew or Drop. It is for before the first ref moves:
// nothing else may show that the repo is from a copy, and then the next start would run on a part of it.
func (o RepoMark) Begin(signs bool) error {
	s, _, _ := o.read()
	s.Begun, s.Signs = true, signs || s.Signs
	return o.write(s)
}

// Drop removes the record: no builder runs on this state folder any more, or it needs no marker.
func (o RepoMark) Drop() error {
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
