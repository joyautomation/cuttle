package follow

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"
)

// Given is the builder's list of the instances that ever got a join file, in its repo's folder. Another machine may run
// as one of them. Nothing else here tells: system.yaml and the go-aheads name an instance before it first joins, and
// reports are optional.
type Given struct {
	dir  string
	step func(name string) // tests: called after each step
}

const (
	givenFile = "joined.json"
	givenLock = "joined.lock"
	kindGiven = "reef builder, instances that got a join file"
)

type givenSaved struct {
	Kind string `json:"kind"`
	V    int    `json:"v"`
	// Any: another builder came before this one, and nobody here knows to whom it gave files.
	Any       bool     `json:"any,omitempty"`
	Instances []string `json:"instances"`
}

// OpenGiven is for the builder's repo. It makes nothing.
func OpenGiven(repo string) Given { return Given{repo, func(string) {}} }

func (g Given) read() (s givenSaved, err error) {
	b, err := readSmall(filepath.Join(g.dir, givenFile), maxState)
	if err != nil {
		return s, err
	}
	if strictJSON(b, &s) != nil || s.Kind != kindGiven {
		return s, errors.New("it is damaged")
	}
	if s.V != format {
		return s, fmt.Errorf("its format is version %d, and this Reef knows version %d", s.V, format)
	}
	return s, nil
}

func (g Given) save(s givenSaved) error {
	s.Kind, s.V = kindGiven, format
	slices.Sort(s.Instances)
	s.Instances = slices.Compact(s.Instances)
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return (&Dir{path: g.dir, step: g.step}).replace(givenFile, append(b, '\n'))
}

// alone calls do while no other command, nor serve, changes the list.
func (g Given) alone(do func() error) error {
	f, err := os.OpenFile(filepath.Join(g.dir, givenLock), os.O_RDWR|os.O_CREATE|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // and with it the lock
	for {
		if err = unix.Flock(int(f.Fd()), unix.LOCK_EX); err != unix.EINTR {
			break
		}
	}
	if err != nil {
		return err
	}
	return do()
}

// Before is what a repo says of the time before there was a list.
type Before struct {
	Signed bool // a go-ahead is saved here: without one nobody could join
	// Alone: the git server was heard, and neither it nor this repo has a go-ahead. Nobody can have joined.
	Alone bool
	Later bool     // another builder signed before this one, or that can't be read
	Named []string // every instance that a version, or a saved go-ahead, named
}

// Start makes the list, if there is none that can be read and the repo can tell who may have joined: a go-ahead is
// saved, or Alone. Without a go-ahead, it must be made before the first one is signed: after that, a new system looks like
// one from before the list. Until there is one, nobody is first.
func (g Given) Start(before func() (Before, error)) error {
	return g.alone(func() error {
		_, was := g.read()
		if was == nil {
			return nil
		}
		b, err := before()
		if err != nil {
			return err
		}
		if !b.Signed && !b.Alone {
			return nil // the git server may have a go-ahead that this repo lacks: a copy of the repo has no refs/reef
		}
		s := givenSaved{Any: b.Later, Instances: []string{}}
		if b.Signed || !errors.Is(was, fs.ErrNotExist) {
			s.Instances = append(s.Instances, b.Named...)
		}
		return g.save(s)
	})
}

// Give notes that name gets a file now, on the disk before it returns. first: no other one can have got one, so no
// machine runs as name.
func (g Given) Give(name string) (first bool, err error) {
	err = g.alone(func() error {
		s, err := g.read()
		if err != nil || slices.Contains(s.Instances, name) {
			return nil // without a list anybody may have: a later start of serve makes one, with all names in it
		}
		s.Instances = append(s.Instances, name)
		if err := g.save(s); err != nil {
			return fmt.Errorf("that %s gets a file can't be noted: %w", name, err)
		}
		first = !s.Any
		return nil
	})
	return first, err
}
