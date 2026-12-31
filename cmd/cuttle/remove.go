package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/system"
)

// cuttle remove: in an agent's sandbox, takes away one file that the agent made in the same round, or a whole unit,
// which a request can ask for. Without it the agent can delete nothing. It guards nothing: the agent's file tools can
// empty any file, and what comes back is judged by the checks and by a person.
func init() {
	register("remove", "in an agent's sandbox: take away a file that this round made, or a whole unit", runRemove)
}

func runRemove(args []string) int {
	at, ok := os.LookupEnv(runnerapi.CheckEnv)
	if !ok && !inSandbox() {
		fmt.Fprintln(os.Stderr, "cuttle remove: only an agent runs this, in its sandbox")
		return 2
	}
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "cuttle remove: NOTHING was removed: give one file, or units/<name> for a whole unit, by its path from the root of the tree")
		return 2
	}
	err := removeNew(".", at, args[0])
	if part := (*partError)(nil); errors.As(err, &part) {
		fmt.Fprintf(os.Stderr, "cuttle remove: %v\n", err)
		return 1
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "cuttle remove: NOTHING was removed: %v\n", err)
		return 1
	}
	fmt.Printf("cuttle remove: %s is gone\n", args[0])
	return 0
}

// partError is a unit that couldn't be taken away whole.
type partError struct {
	unit string
	err  error
}

func (e *partError) Error() string {
	return fmt.Sprintf("%q is NOT gone, and a part of it may be: %v", e.unit, e.err)
}

// removeNew takes the file p out of the tree at root, when the file at given (system.Given) knows
// what the round began with, and p isn't in it. When p is units/<name>, all of that unit goes, whoever made it:
// whether it may is for the checks to say, and for a person.
func removeNew(root, given, p string) error {
	if given == "" {
		return errors.New("this round didn't say what was there before")
	}
	g, err := system.ReadGiven(given)
	if g.Cuttle != "" && g.Cuttle != cuttleVersion() {
		return fmt.Errorf("this is cuttle %s, and %s gave the round", cuttleVersion(), g.Cuttle)
	}
	if err != nil {
		return fmt.Errorf("what was there before can't be read: %w", err)
	}
	if g.Files == nil {
		return errors.New("this round didn't say what was there before")
	}
	if in, name := path.Split(strings.TrimSuffix(p, "/")); in == "units/" && name != "" {
		p = strings.TrimSuffix(p, "/")
	}
	if !filepath.IsLocal(p) || strings.Contains(p, `\`) || path.Clean(p) != p || p == "." {
		return fmt.Errorf("%q is no plain path from the root of the tree", p)
	}
	// Folded, since some disks take both for one file.
	if slices.ContainsFunc(g.Files, func(f string) bool { return strings.EqualFold(f, p) }) {
		return fmt.Errorf("%q was there when the round began", p)
	}
	r, err := os.OpenRoot(root) // nothing below leaves it, whatever is a link
	if err != nil {
		return err
	}
	defer r.Close()
	// No link on the way either: behind one, a file that was there before has another name.
	for i, c := range p {
		if c != '/' {
			continue
		}
		if fi, err := r.Lstat(p[:i]); err != nil {
			return notThere(p, err)
		} else if !fi.IsDir() {
			return fmt.Errorf("%q is no folder", p[:i])
		}
	}
	fi, err := r.Lstat(p)
	if err != nil {
		return notThere(p, err)
	}
	if in, name := path.Split(p); fi.IsDir() && in == "units/" && name != "" {
		if _, err := r.Lstat(p + "/nautilus.yaml"); err != nil && !slices.Contains(g.Units, name) {
			return fmt.Errorf("%q is no unit: it has no nautilus.yaml", p)
		}
		if g.Stays == nil {
			return errors.New("this round didn't say what has to stay")
		}
		for _, f := range g.Stays {
			if len(f) > len(p) && strings.EqualFold(f[:len(p)+1], p+"/") {
				return fmt.Errorf("%q holds %q, which only a person can take away, and as long as it is there the unit can't go. Leave the unit and its line in system.yaml as they are, and name that file in your summary", p, f)
			}
		}
		if err := r.RemoveAll(p); err != nil { // a link in it goes, what it names stays
			return &partError{p, err}
		}
		return nil
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%q is no file, and no whole unit", p)
	}
	return r.Remove(p)
}

func notThere(p string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("there is no %q", p)
	}
	return err
}
