package system

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
)

// Given is what `cuttle check` gets in an agent's sandbox, so that it judges the tree as the
// gate will: the version of the Cuttle whose gate that is, and what the gate knows of the repo
// before the change. All but the version is read from that repo.
type Given struct {
	Cuttle string           `json:"cuttle"`
	Units  []string         `json:"units"`  // those with a manifest
	Unkept map[string]Marks `json:"unkept"` // as in Change; null: not known
	Links  *LinksBefore     `json:"links"`  // as in Change; null: not known
	// Files are all files that the round began with, for `cuttle remove`; null: not known.
	Files []string `json:"files"`
	// Stays are those in units that stay on main also when the round's tree is without them,
	// and those that the tree never had; null: not known.
	Stays []string `json:"stays"`
}

// FilesIn are the files under dir, by their paths from there.
func FilesIn(dir string) ([]string, error) {
	out := []string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		out = append(out, filepath.ToSlash(rel))
		return err
	})
	return out, err
}

// maxGiven bounds the file that ReadGiven reads. The unpacker of a round takes no larger one.
const maxGiven = 32 << 20

// GivenOf is what the repo at base, the one before the change, has to say.
func GivenOf(base, version string) (g Given, err error) {
	g = Given{Cuttle: version, Units: withManifest(base)}
	defer func() { // as in the gate: what was before isn't known then
		if x := recover(); x != nil {
			log.Printf("cuttle: looking for values that nothing keeps: %v", x)
			g.Unkept, g.Links, err = nil, nil, nil
		}
	}()
	if g.Unkept, err = Unkept(base); err != nil {
		return g, err
	}
	g.Links, err = LinksOf(base)
	return g, err
}

// ReadGiven reads the file at p that has a Given in it.
func ReadGiven(p string) (g Given, err error) {
	f, err := os.Open(p)
	if err != nil {
		return g, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxGiven+1))
	if err != nil {
		return g, err
	}
	if len(b) > maxGiven {
		return g, errors.New("it is too large")
	}
	// The version first: another one's file may have another shape.
	var v struct {
		Cuttle string `json:"cuttle"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return g, err
	}
	if v.Cuttle == "" {
		return g, errors.New("it names no version")
	}
	g.Cuttle = v.Cuttle
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	var all Given
	if err := d.Decode(&all); err != nil {
		return g, fmt.Errorf("version %s: %w", v.Cuttle, err)
	}
	return all, nil
}

// Change is what the gate would know of the change that made the repo at dir.
func (g Given) Change(dir string) Change {
	ch := Change{Unkept: g.Unkept, Links: g.Links}
	for _, u := range withManifest(dir) {
		if !slices.Contains(g.Units, u) {
			ch.Added = append(ch.Added, u)
		}
	}
	return ch
}

// withManifest are the folders in units/ of the repo at dir that have a manifest. A folder of
// that name is none: git, which the gate asks, lists files.
func withManifest(dir string) []string {
	out := []string{}
	ents, _ := os.ReadDir(filepath.Join(dir, "units"))
	for _, e := range ents {
		if fi, err := os.Lstat(filepath.Join(dir, "units", e.Name(), "nautilus.yaml")); err == nil && !fi.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}
