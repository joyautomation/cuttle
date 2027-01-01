package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/joyautomation/cuttle/internal/links"
)

func init() {
	register("links", "make the files that let a unit read tags of other units, from its links.yaml", runLinks)
}

// runLinks makes the files of every unit that has a links.yaml. It is for the root of a system
// repo; an agent runs it in its sandbox. A links.yaml that reads nothing goes, with its files. Exit 0 all made, 1 a links.yaml is wrong, 2 it couldn't run.
func runLinks(args []string) int {
	if len(args) > 0 {
		fmt.Fprintln(os.Stderr, "usage: cuttle links, with nothing after it, from the root of the tree")
		return 2
	}
	naut, err := exec.LookPath("naut")
	if err != nil {
		fmt.Fprintln(os.Stderr, "cuttle links: naut isn't on PATH, and it makes the files")
		return 2
	}
	return makeLinks(".", naut)
}

func makeLinks(root, naut string) int {
	all, err := filepath.Glob(filepath.Join(root, "units", "*", links.Name))
	if err != nil {
		fmt.Fprintln(os.Stderr, "cuttle links:", err)
		return 2
	}
	if len(all) == 0 {
		fmt.Println("cuttle links: no unit has a links.yaml, so there is nothing to make")
		return 0
	}
	code := 0
	for _, p := range all {
		unit := filepath.Base(filepath.Dir(p))
		changed, err := makeUnit(filepath.Dir(p), naut)
		switch {
		case errors.Is(err, errCleared):
			fmt.Printf("cuttle links: units/%s reads nothing: took links.yaml and the files made from it away\n", unit)
		case err != nil:
			fmt.Fprintf(os.Stderr, "cuttle links: units/%s/%s: %v\n", unit, links.Name, err)
			code = 1
		case len(changed) == 0:
			fmt.Printf("cuttle links: units/%s: its files are as links.yaml says\n", unit)
		default:
			fmt.Printf("cuttle links: units/%s: made %s\n", unit, strings.Join(changed, ", "))
		}
	}
	return code
}

var errCleared = errors.New("the unit reads nothing")

func makeUnit(udir, naut string) ([]string, error) {
	fi, err := os.Lstat(filepath.Join(udir, links.Name))
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return nil, errors.New("is not a regular file of at most 1 MiB")
	}
	b, err := os.ReadFile(filepath.Join(udir, links.Name))
	if err != nil {
		return nil, err
	}
	f, err := links.Parse(b)
	if errors.Is(err, links.ErrNothing) {
		if err := links.Clear(udir); err != nil {
			return nil, err
		}
		return nil, errCleared
	}
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "cuttle-links-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	made, err := f.Make(dir, func() error {
		c := exec.Command(naut, links.ImportArgs...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("naut: %v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	changed, err := links.Write(udir, made)
	if errors.Is(err, fs.ErrPermission) {
		err = fmt.Errorf("the files can't be written: %w", err)
	}
	return changed, err
}
