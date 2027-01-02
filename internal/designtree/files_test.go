package designtree

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/joyautomation/reef/internal/gap"
	"github.com/joyautomation/reef/internal/manifest"
)

// unitRepo is a repository with the files of a unit, a name with a trailing * being a program.
func unitRepo(t *testing.T, files map[string]string) (site, unit string) {
	t.Helper()
	root := t.TempDir()
	must(t, runGit(root, "init", "-q"))
	must(t, runGit(root, "config", "user.email", "t@example.invalid"))
	must(t, runGit(root, "config", "user.name", "t"))
	site = filepath.Join(root, "site")
	unit = filepath.Join(site, "cuttle", "units", "u1")
	for n, text := range files {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(n, "*") {
			n, mode = strings.TrimSuffix(n, "*"), 0o755
		}
		p := filepath.Join(unit, n)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(text), mode))
		must(t, os.Chmod(p, mode))
	}
	must(t, runGit(root, "add", "-A", "-f"))
	must(t, runGit(root, "commit", "-qm", "x"))
	return site, unit
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// The id worked out from the files is git's own, whatever the names, modes and folders are.
func TestTreeIDIsGitsForAllSortsOfFiles(t *testing.T) {
	site, unit := unitRepo(t, map[string]string{
		"a": "1", "a.b": "2", "a-b": "3", "a0": "4", "sub/a/x": "5", "sub/a.x": "6", "sub/a0": "7", "sub.x": "8", "sub-x": "9", "sub0": "",
		"run.sh*": "#!/bin/sh\n", "ünï": "x", "deep/1/2/3/4/f": "y", "with space": "z", "crlf": "a\r\nb\r\n",
	})
	must(t, os.MkdirAll(filepath.Join(unit, "empty", "within"), 0o755)) // git knows no empty folder
	got := Units(site, manifest.FormatArgonaut, []string{"u1"})["u1"]
	if want := sh(t, site, "rev-parse", "HEAD:./cuttle/units/u1"); got.ID != want || got.Problem != "" {
		t.Errorf("got %+v, want %s", got, want)
	}
}

// A unit whose files aren't byte for byte those of the commit has no id, also where git says that nothing changed.
func TestNoIDWhenTheFilesAreNotTheCommits(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, site, unit string){
		"changed": func(t *testing.T, _, unit string) {
			must(t, os.WriteFile(filepath.Join(unit, "f"), []byte("other"), 0o644))
		},
		"gone":   func(t *testing.T, _, unit string) { must(t, os.Remove(filepath.Join(unit, "f"))) },
		"new":    func(t *testing.T, _, unit string) { must(t, os.WriteFile(filepath.Join(unit, "g"), nil, 0o644)) },
		"a mode": func(t *testing.T, _, unit string) { must(t, os.Chmod(filepath.Join(unit, "f"), 0o755)) },
		"a mode that git is told to miss": func(t *testing.T, site, unit string) {
			must(t, runGit(site, "config", "core.fileMode", "false"))
			must(t, os.Chmod(filepath.Join(unit, "f"), 0o755))
		},
		"ignored": func(t *testing.T, site, unit string) {
			must(t, os.WriteFile(filepath.Join(site, "..", ".git", "info", "exclude"), []byte("state\n"), 0o644))
			must(t, os.WriteFile(filepath.Join(unit, "state"), []byte("x"), 0o644))
		},
		"other line ends": func(t *testing.T, site, unit string) {
			must(t, runGit(site, "config", "core.autocrlf", "true"))
			must(t, os.WriteFile(filepath.Join(unit, "f"), []byte("one\r\ntwo\r\n"), 0o644))
		},
		"said to be unchanged": func(t *testing.T, site, unit string) {
			must(t, runGit(unit, "update-index", "--assume-unchanged", "f"))
			must(t, os.WriteFile(filepath.Join(unit, "f"), []byte("other"), 0o644))
		},
		"a link": func(t *testing.T, _, unit string) { must(t, os.Symlink("f", filepath.Join(unit, "g"))) },
		"a committed link": func(t *testing.T, site, unit string) {
			must(t, os.Symlink("f", filepath.Join(unit, "g")))
			must(t, runGit(site, "add", "-A"))
			must(t, runGit(site, "commit", "-qm", "y"))
		},
		"the unit is a link": func(t *testing.T, _, unit string) {
			must(t, os.Rename(unit, unit+"-real"))
			must(t, os.Symlink("u1-real", unit))
		},
		"a pipe": func(t *testing.T, _, unit string) { must(t, syscall.Mkfifo(filepath.Join(unit, "g"), 0o644)) },
		"a repository in it": func(t *testing.T, _, unit string) {
			must(t, os.MkdirAll(filepath.Join(unit, "sub"), 0o755))
			must(t, runGit(filepath.Join(unit, "sub"), "init", "-q"))
		},
		"a .git of its own": func(t *testing.T, _, unit string) {
			must(t, os.WriteFile(filepath.Join(unit, ".git"), []byte("x"), 0o644))
		},
	} {
		t.Run(name, func(t *testing.T) {
			site, unit := unitRepo(t, map[string]string{"f": "one\ntwo\n", "sub/f": "x"})
			if got := Units(site, manifest.FormatArgonaut, []string{"u1"})["u1"]; got.ID == "" {
				t.Fatalf("before: %+v", got)
			}
			change(t, site, unit)
			if got := Units(site, manifest.FormatArgonaut, []string{"u1"})["u1"]; got.ID != "" || got.Problem == "" {
				t.Errorf("%+v", got)
			}
		})
	}
}

// opensFS notes each file that is opened in it.
type opensFS struct {
	fsys   fs.FS
	opened map[string]bool
}

func (o opensFS) Open(name string) (fs.File, error) {
	f, err := o.fsys.Open(name)
	if err == nil {
		if i, serr := f.Stat(); serr == nil && !i.IsDir() {
			o.opened[name] = true
		}
	}
	return f, err
}

// Every file of a unit that is read for its tree id is in the design's hash, whatever its name.
func TestTheFilesOfAUnitAreInTheDesignsHash(t *testing.T) {
	site, unit := unitRepo(t, map[string]string{"nautilus.yaml": "name: u1\n", "AGENTS.md": "x", ".reef/log": "x", "runner-labels.yaml": "x"})
	must(t, os.WriteFile(filepath.Join(site, "site.yaml"), []byte("argonaut: 1\nsite: {id: t}\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(site, "tests.yaml"), []byte("tests: []\n"), 0o644))
	hash := func() string {
		d, err := gap.LoadDesign(os.DirFS(site))
		must(t, err)
		return d.Hash
	}
	rec := opensFS{os.DirFS(site), map[string]bool{}}
	if got := in(site, rec, manifest.FormatArgonaut, []string{"u1"})["u1"]; got.ID == "" {
		t.Fatalf("%+v", got)
	}
	if len(rec.opened) != 4 {
		t.Errorf("opened %v", rec.opened)
	}
	first := hash()
	for name := range rec.opened {
		p := filepath.Join(unit, strings.TrimPrefix(name, "cuttle/units/u1/"))
		old, err := os.ReadFile(p)
		must(t, err)
		must(t, os.WriteFile(p, append(old, '#'), 0o644))
		if hash() == first {
			t.Errorf("another %s has the same hash", name)
		}
		must(t, os.WriteFile(p, old, 0o644))
	}
}

// A `reef: 1` design has its units at its root, and those of its section units have a tree id too.
func TestTheUnitsOfAReefDesign(t *testing.T) {
	site, _ := unitRepo(t, map[string]string{"nautilus.yaml": "name: old\n"}) // in cuttle/, which is no part of it
	for name, text := range map[string]string{
		"site.yaml":   "reef: 1\nsite: {id: t}\nplaces: {p: {kind: site}}\ndevices:\n  plc1: {kind: plc, in: p, plc: {addr: 192.0.2.1, cuttle: {instance: i1, unit: u1}}}\nunits: {u1: {role: control, in: p, redundancy: none}, u2: {role: scada, in: p, redundancy: none}, u3: {role: scada, in: p, redundancy: none}}\n",
		"system.yaml": "instances: [{name: i1}]\nassign: [{unit: u1, on: i1}]\n", "units/u1/nautilus.yaml": "name: u1\n", "units/u2/nautilus.yaml": "name: u2\n",
	} {
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(site, name)), 0o755))
		must(t, os.WriteFile(filepath.Join(site, name), []byte(text), 0o644))
	}
	must(t, runGit(site, "add", "-A"))
	must(t, runGit(site, "commit", "-qm", "y"))
	got := ForDir(site, os.DirFS(site))
	old := Units(site, manifest.FormatArgonaut, []string{"u1"})
	if len(got) != 3 || got["u1"].ID == "" || got["u2"].ID == "" || got["u1"].ID == got["u2"].ID || got["u3"].ID != "" || old["u1"].ID == "" || got["u1"].ID == old["u1"].ID {
		t.Errorf("%+v, and in cuttle/ %+v", got, old)
	}
	must(t, os.WriteFile(filepath.Join(site, "units", "u2", "nautilus.yaml"), []byte("name: other\n"), 0o644))
	if got := ForDir(site, os.DirFS(site)); got["u2"].ID != "" || got["u1"].ID == "" {
		t.Errorf("with a changed u2: %+v", got)
	}
}

// The time for git is for all units together, so those that a check needs come first.
func TestTheUnitsOfAPLCComeFirst(t *testing.T) {
	plc := func(unit string) manifest.Device {
		return manifest.Device{PLC: &manifest.PLC{Cuttle: &manifest.PLCCuttle{Unit: unit}}}
	}
	m := &manifest.Manifest{Devices: map[string]manifest.Device{"a": plc("y"), "b": plc("x")},
		Units: map[string]manifest.Unit{"a": {}, "b": {}, "x": {}, "z": {}}}
	if got := strings.Join(UnitsOf(m), " "); got != "x y a b z" {
		t.Errorf("%s", got)
	}
}
