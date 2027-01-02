// Package follow is an instance that runs what another one, the builder, has signed for it.
//
// It asks the git server for the builder's newest go-ahead, checks it with keys that a
// person carried here, saves that it obeys it, and only then changes a unit. Whatever is
// refused, or can't be reached, leaves the units as they run.
package follow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
	"golang.org/x/sys/unix"
)

const (
	kindJoin     = "reef instance, join file"
	kindIdentity = "reef instance, joined"
	format       = 1
	maxSmall     = 256 << 10 // the join file and the identity
)

// Last is the go-ahead that was the newest when a join file was made: nothing older is obeyed.
type Last struct {
	Term   uint64 `json:"term"`
	Number uint64 `json:"number"`
	Hash   string `json:"hash"`
	Key    string `json:"key"`
}

func (l Last) state() goahead.State {
	return goahead.State{Term: l.Term, Number: l.Number, Hash: l.Hash, Terms: map[uint64]string{l.Term: l.Key}}
}

// Join is what `reef instance add` writes on the builder and a person carries to the new
// instance. Nothing in it is secret. Whoever can change it on the way chooses the keys.
type Join struct {
	System   string
	Instance string
	Builders []goahead.PublicKey
	Last     Last
	Made     time.Time
	// First: the builder never made a file for this instance before, so no other machine runs as it.
	First bool
}

type joinFile struct {
	Kind     string            `json:"kind"`
	V        int               `json:"v"`
	System   string            `json:"system"`
	Instance string            `json:"instance"`
	Builders []json.RawMessage `json:"builders"`
	Last     *Last             `json:"last,omitempty"`
	Made     *time.Time        `json:"made,omitempty"`
	First    bool              `json:"first,omitempty"` // a Reef from before it refuses the file
}

func (f joinFile) keys() ([]goahead.PublicKey, error) {
	var out []goahead.PublicKey
	for _, b := range f.Builders {
		p, err := goahead.DecodePublic(b)
		if err != nil {
			return nil, err
		}
		if p.System != f.System {
			return nil, fmt.Errorf("the key of %s in it is for another system", p.Builder)
		}
		out = append(out, p)
	}
	_, err := goahead.NewKeys(out...)
	return out, err
}

func encodeKeys(keys []goahead.PublicKey) ([]json.RawMessage, error) {
	var out []json.RawMessage
	for _, k := range keys {
		b, err := goahead.EncodePublic(k)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// Encode gives j's file.
func (j Join) Encode() ([]byte, error) {
	b, err := encodeKeys(j.Builders)
	if err != nil {
		return nil, err
	}
	made := j.Made.UTC().Truncate(time.Second)
	out, err := json.MarshalIndent(joinFile{kindJoin, format, j.System, j.Instance, b, &j.Last, &made, j.First}, "", "  ")
	return append(out, '\n'), err
}

// ReadJoin reads a join file.
func ReadJoin(path string) (Join, error) {
	bad := func(err error) (Join, error) { return Join{}, fmt.Errorf("%s: %w", path, err) }
	f, _, err := readFile(path, kindJoin)
	if err != nil {
		return bad(err)
	}
	keys, err := f.keys()
	if err != nil {
		return bad(err)
	}
	if f.Last == nil || f.Made == nil || f.Last.Term < 1 || f.Last.Number < 1 || f.Last.Hash == "" || f.Last.Key == "" {
		return bad(errors.New("it isn't whole"))
	}
	return Join{System: f.System, Instance: f.Instance, Builders: keys, Last: *f.Last, Made: *f.Made, First: f.First}, nil
}

// readFile reads a join file or the identity: one JSON object of a known form.
func readFile(path, kind string) (joinFile, []byte, error) {
	var f joinFile
	b, err := readSmall(path, maxSmall)
	if err != nil {
		return f, nil, err
	}
	if err := strictJSON(b, &f); err != nil || f.Kind != kind {
		return f, nil, errors.New("it is not a " + kind)
	}
	if f.V != format {
		return f, nil, fmt.Errorf("its format is version %d, and this Reef knows version %d", f.V, format)
	}
	if f.Instance == "" || len(f.Builders) == 0 {
		return f, nil, errors.New("it isn't whole")
	}
	return f, b, nil
}

func strictJSON(b []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("there is something after its end")
	}
	return nil
}

// readSmall reads a regular file of at most most bytes, never through a link.
func readSmall(path string, most int64) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return nil, err
	} else if !st.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, most+1))
	if err == nil && int64(len(b)) > most {
		err = errors.New("it is too large")
	}
	return b, err
}
