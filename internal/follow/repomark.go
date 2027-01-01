package follow

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// RepoMark is how a builder tells that its system repo was put back from a copy, when the git server can't say so: the marker of
// an instance that follows (marker.go), with the file in the repo's folder and the word of it in serve's state folder. What a
// marker can't see, it doesn't see here either. Nor does it see a repo from a copy beside an empty state folder.
type RepoMark struct{ repo, state *Dir }

const (
	ownFile = "builder-marker.json"
	kindOwn = "reef builder, the marker of its system repo"
)

type ownSaved struct {
	Kind   string `json:"kind"`
	V      int    `json:"v"`
	Marker marker `json:"marker"`
}

// OpenRepoMark is for a builder's --repo and --state. It makes nothing.
func OpenRepoMark(repo, state string) RepoMark {
	none := func(string) {}
	return RepoMark{&Dir{path: repo, step: none, look: look}, &Dir{path: state, step: none, look: look}}
}

// Copied is the sign that the repo, or the machine, is another one than at the last start, "" for none. A builder that never
// kept a marker shows none. The caller holds serve's lock on the state folder.
func (o RepoMark) Copied() string {
	b, err := readSmall(o.state.file(ownFile), maxSmall)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	var s ownSaved
	if err != nil || strictJSON(b, &s) != nil || s.Kind != kindOwn || s.V != format {
		return "what it keeps to tell that (" + o.state.file(ownFile) + ") can't be read"
	}
	return o.repo.restored(state{Marker: s.Marker})
}

// Renew makes a new marker, after a start that found no sign, or after a person's word. Cut off anywhere, it leaves the old
// one or the new one, and both are whole: in the order of Dir.save.
func (o RepoMark) Renew() error {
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
	b, err := json.MarshalIndent(ownSaved{kindOwn, format, o.repo.look(o.repo.file(name))}, "", "  ")
	if err != nil {
		return err
	}
	if err := o.state.replace(ownFile, append(b, '\n')); err != nil {
		return err
	}
	o.repo.step("marker saved")
	o.repo.sweepMarkers(name)
	return nil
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
