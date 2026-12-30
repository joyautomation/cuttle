package gitws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// place is what the history says of a unit that is about to get a place to save its values in.
type place int

const (
	placeUnknown place = iota // the zero value: whoever wasn't looked at isn't known
	placeNever                // no version of it ever had one
	placeBefore               // one had
)

// words are what the red flag of such a unit says beside the key. Cuttle sets the saved file aside
// once a version without a place runs, and that of a unit that was deleted and made again with other
// files at its start. It can still be there: that failed, or the unit is back as it was. Then it is loaded.
func (p place) words() string {
	switch p {
	case placeBefore:
		return ". This unit kept values before. If Cuttle set those aside while the unit had no place for them, it starts from its initial values. So it does if it was deleted since and is made again here with other files. If they are still in its saved file otherwise, it starts with those old ones. Either way, what it runs with now is not kept"
	case placeUnknown:
		return ". It can't be told whether this unit kept values before. If it did and they are still in its saved file, it starts with those old ones, else from its initial values. Either way, what it runs with now is not kept"
	}
	return ""
}

// The limits of a look at the history. Past any of them it can't be told.
var (
	maxPlaceTime  = 15 * time.Second
	maxPlaceReads = 20000    // versions of manifests
	maxPlaceBytes = 64 << 20 // of them together
)

var errPlaceLimit = errors.New("gitws: too much history to look through")

// placesBefore looks through the whole history of commit for manifests at units/<name>/nautilus.yaml
// that gave the unit a place to save in, also from before the unit was deleted and made again. dirs
// are the units' folders. It goes by git and not by the saved files of this machine, since the
// unit may run on another one. What can't be told is placeUnknown; the error is ctx's.
func (r *Repo) placesBefore(ctx context.Context, commit string, dirs []string) (map[string]place, error) {
	if len(dirs) == 0 {
		return nil, nil
	}
	look, cancel := context.WithTimeout(ctx, maxPlaceTime)
	defer cancel()
	out, err := r.lookForPlaces(look, commit, dirs)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		r.logf("cuttle: whether %d units kept values before can't be told: %v", len(dirs), err)
	}
	return out, nil
}

// lookForPlaces is placesBefore. With an error, what it gives is only what was found until then.
func (r *Repo) lookForPlaces(ctx context.Context, commit string, dirs []string) (map[string]place, error) {
	out := map[string]place{}
	if s, err := r.line(ctx, "rev-parse", "--is-shallow-repository"); err != nil {
		return out, err
	} else if s != "false" {
		return out, errors.New("the history was cut off")
	}
	// Every commit, not only the first parents, and a merge against each of its parents: a
	// version that a merge made is in neither of them. units is a literal path (env).
	raw, err := r.run(ctx, nil, nil, "log", "--full-history", "-m", "--root", "--raw", "-r", "-z", "--no-abbrev", "--no-renames",
		"--no-ext-diff", "--no-textconv", "--no-show-signature", "--format=", "--end-of-options", commit, "--", "units")
	if err != nil {
		return out, err
	}
	want := map[string][]string{} // as a Mac's disk has it → dirs
	for _, d := range dirs {
		want[fold(d)] = append(want[fold(d)], d)
	}
	of := map[string][]string{} // a version → the units that had it
	odd := map[string]bool{}    // units with one that is no plain file
	recs := bytes.Split(raw, []byte{0})
	for i := 0; i < len(recs); i++ {
		meta := bytes.TrimSpace(recs[i])
		if len(meta) == 0 {
			continue
		}
		f := strings.Fields(string(meta))
		if len(f) != 5 || f[0][0] != ':' || i+1 == len(recs) {
			return out, fmt.Errorf("gitws: log: %q", meta)
		}
		i++
		p := string(recs[i])
		if fold(path.Base(p)) != "nautilus.yaml" || len(want[fold(path.Dir(p))]) == 0 {
			continue
		}
		for _, d := range want[fold(path.Dir(p))] {
			switch f[1] {
			case "000000": // deleted
			case modeFile, modeExec:
				if !slices.Contains(of[f[3]], d) {
					of[f[3]] = append(of[f[3]], d)
				}
			default:
				odd[d] = true
			}
		}
	}
	if len(of) > maxPlaceReads {
		return out, errPlaceLimit
	}
	unclear, ents, size := map[string]bool{}, map[string]entry{}, 0
	for oid := range of {
		ents[oid] = entry{mode: modeFile, oid: oid}
	}
	err = r.catBlobs(ctx, sortedKeys(ents), ents, func(oid string, _ entry, data []byte) error {
		if size += len(data); size > maxPlaceBytes {
			return errPlaceLimit
		}
		none, known := noPlace(data)
		for _, d := range of[oid] {
			if !known {
				unclear[d] = true
			} else if !none {
				out[d] = placeBefore
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return out, err
	}
	for _, d := range dirs {
		if out[d] == placeUnknown && !unclear[d] && !odd[d] {
			out[d] = placeNever
		}
	}
	return out, nil
}
