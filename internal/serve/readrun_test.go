package serve

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const foreign = `{"tags":{"SP":666}}`

// swaps are what can be in the place of what a unit saved. Each gets the unit's folder, and another folder that
// has a file of the same name.
var swaps = map[string]func(root, other string) error{
	"a link": func(root, other string) error {
		return inPlace(root, func(p string) error { return os.Symlink(filepath.Join(other, retainFile), p) })
	},
	"a hard link": func(root, other string) error {
		return inPlace(root, func(p string) error { return os.Link(filepath.Join(other, retainFile), p) })
	},
	"a pipe": func(root, _ string) error {
		return inPlace(root, func(p string) error { return unix.Mkfifo(p, 0o600) })
	},
	"its folder is a link out of the export": func(root, other string) error {
		if err := os.Rename(root, root+".was"); err != nil {
			return err
		}
		return os.Symlink(other, root)
	},
	"its folder is a link to another unit's": func(root, other string) error {
		b := filepath.Join(filepath.Dir(root), "b")
		if err := os.Mkdir(b, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(b, retainFile), []byte(foreign), 0o600); err != nil {
			return err
		}
		if err := os.Rename(root, root+".was"); err != nil {
			return err
		}
		return os.Symlink("b", root)
	},
}

// inPlace has put make something, and moves it over what the unit saved.
func inPlace(root string, put func(path string) error) error {
	tmp := filepath.Join(root, "swap")
	if err := put(tmp); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(root, retainFile))
}

// runFolder is a unit's folder in an export, with a saved file, and a folder elsewhere with another one.
func runFolder(t *testing.T) (root, other string) {
	t.Helper()
	d := t.TempDir()
	root, other = filepath.Join(d, "exports", "c1", "units", "u"), filepath.Join(d, "other")
	for p, b := range map[string]string{root: stateA, other: foreign} {
		if err := errors.Join(os.MkdirAll(p, 0o700), os.WriteFile(filepath.Join(p, retainFile), []byte(b), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	return root, other
}

// soon fails the test when f takes long: it waits for a pipe then.
func soon(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("it hangs")
	}
}

func TestReadRun(t *testing.T) {
	root, _ := runFolder(t)
	if b, err := readRun(root, retainFile, MaxSaved); err != nil || string(b) != stateA {
		t.Fatalf("%s %v", b, err)
	}
	if _, err := readRun(root, retainFile, 5); !errors.Is(err, errTooBig) {
		t.Errorf("too large: %v", err)
	}
	if _, err := readRun(root, "none.json", 5); !errors.Is(err, fs.ErrNotExist) || !os.IsNotExist(err) {
		t.Errorf("no file: %v", err)
	}
	if _, err := readRun(root+"x", retainFile, 5); !os.IsNotExist(err) {
		t.Errorf("no folder: %v", err)
	}
	for name, swap := range swaps {
		t.Run(name, func(t *testing.T) {
			root, other := runFolder(t)
			if err := swap(root, other); err != nil {
				t.Fatal(err)
			}
			soon(t, func() {
				if b, err := readRun(root, retainFile, MaxSaved); err == nil || os.IsNotExist(err) || b != nil {
					t.Errorf("%s %v", b, err)
				} else if two := name == "a hard link"; two != errors.Is(err, errTwoNames) {
					t.Error(err)
				}
			})
		})
	}
	for _, p := range []string{"", "..", "../.."} {
		root, _ := runFolder(t)
		p = filepath.Join(root, p)
		if err := errors.Join(os.Rename(p, p+".was"), os.Symlink(p+".was", p)); err != nil {
			t.Fatal(err)
		}
		if b, err := readRun(root, retainFile, MaxSaved); err == nil {
			t.Errorf("%s is a link: %s", p, b)
		}
	}
}

// The file is another one by the time that it is opened.
func TestReadRunWhenTheFileIsSwapped(t *testing.T) {
	t.Cleanup(func() { testHookLookedAt = func() {} })
	for _, name := range []string{"a link", "a hard link", "a pipe"} {
		t.Run(name, func(t *testing.T) {
			root, other := runFolder(t)
			testHookLookedAt = func() {
				testHookLookedAt = func() {}
				if err := swaps[name](root, other); err != nil {
					t.Error(err)
				}
			}
			soon(t, func() {
				if b, err := readRun(root, retainFile, MaxSaved); err == nil {
					t.Errorf("%s", b)
				}
			})
		})
	}
	save := func(root, b string) {
		if err := inPlace(root, func(p string) error { return os.WriteFile(p, []byte(b), 0o600) }); err != nil {
			t.Error(err)
		}
	}
	t.Run("the unit saves", func(t *testing.T) {
		root, _ := runFolder(t)
		testHookLookedAt = func() { testHookLookedAt = func() {}; save(root, stateB) }
		if b, err := readRun(root, retainFile, MaxSaved); err != nil || string(b) != stateB {
			t.Fatalf("%s %v", b, err)
		}
	})
	t.Run("it never stays", func(t *testing.T) {
		root, _ := runFolder(t)
		testHookLookedAt = func() { save(root, stateB) }
		if b, err := readRun(root, retainFile, MaxSaved); !errors.Is(err, errChanging) {
			t.Fatalf("%s %v", b, err)
		}
	})
}

// Cuttle's own files are read without following a link and without waiting too, but one with a second name is
// taken: bringBack makes the saved file that way.
func TestReadCapped(t *testing.T) {
	for name, swap := range swaps {
		if strings.HasPrefix(name, "its folder") {
			continue
		}
		root, other := runFolder(t)
		if err := swap(root, other); err != nil {
			t.Fatal(err)
		}
		soon(t, func() {
			b, err := readSavedFile(filepath.Join(root, retainFile))
			if two := name == "a hard link"; two != (err == nil) || two && string(b) != foreign {
				t.Errorf("%s: %s %v", name, b, err)
			}
		})
	}
}

// What a unit puts in the place of its saved values isn't copied, neither while it runs nor from the run of an
// earlier serve, and the copy made before stays.
func TestWhatAUnitPutsThereIsNotCopied(t *testing.T) {
	for name, swap := range swaps {
		for _, when := range []string{"it runs", "it stops", "the next serve"} {
			t.Run(name+", "+when, func(t *testing.T) {
				s := newSavedHost(t)
				if u := s.apply("c1", "", nil); !u.OK {
					t.Fatalf("%+v", u)
				}
				s.saves(stateA)
				s.h.SaveRetain()
				other := filepath.Join(t.TempDir(), "other")
				if err := errors.Join(os.Mkdir(other, 0o700), os.WriteFile(filepath.Join(other, retainFile), []byte(foreign), 0o600)); err != nil {
					t.Fatal(err)
				}
				s.h.mu.Lock()
				root := s.h.roots["u"]
				s.h.mu.Unlock()
				if err := swap(root, other); err != nil {
					t.Fatal(err)
				}
				soon(t, func() {
					switch when {
					case "it runs":
						s.h.SaveRetain()
						if s.h.NotCopied("u") == nil {
							t.Error("nothing says that it isn't copied")
						}
					case "it stops":
						if err := s.h.Stop("u"); err != nil {
							t.Error(err)
						}
					default:
						s.again()
						if _, err := s.h.StartKeep(s.h.Ctx, "u", "c1", false); err != nil {
							t.Error(err)
						}
						if b := s.has(); b != stateA {
							t.Errorf("it starts on %s", b)
						}
					}
				})
				if b, err := os.ReadFile(s.h.retainPath("u")); err != nil || string(b) != stateA {
					t.Errorf("the copy: %s %v", b, err)
				}
				if b, err := os.ReadFile(filepath.Join(other, retainFile)); err != nil || string(b) != foreign {
					t.Errorf("the other file: %s %v", b, err)
				}
			})
		}
	}
}

// Whether a version saves is what its files said before the start. A unit that writes its manifest anew while it
// runs still has its values copied.
func TestAManifestThatTheUnitChanges(t *testing.T) {
	s := newSavedHost(t)
	if u := s.apply("c1", "", nil); !u.OK {
		t.Fatalf("%+v", u)
	}
	s.h.mu.Lock()
	root := s.h.roots["u"]
	s.h.mu.Unlock()
	if err := os.WriteFile(filepath.Join(root, "nautilus.yaml"), []byte("name: u\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.saves(stateB)
	s.h.SaveRetain()
	if b, err := os.ReadFile(s.h.retainPath("u")); err != nil || string(b) != stateB {
		t.Errorf("%s %v", b, err)
	}
	if s.h.savesNothing("u") {
		t.Error("it saves")
	}
	if err := s.h.Stop("u"); err != nil || s.h.runSaves("u") != savesUnknown {
		t.Errorf("%v, and what it was stays", err)
	}
}

// That goes for the start itself too: a version that doesn't save sets the old values aside once it runs, also when
// its manifest says by then that it saves.
func TestAManifestThatChangesAtTheStart(t *testing.T) {
	s := newSavedHost(t)
	naut, changed := s.h.Naut, []byte("name: u\nretain: {}\n")
	s.h.Pick = func(string) string { // after the look at the manifest, before the process runs
		dirs, _ := filepath.Glob(filepath.Join(s.h.StateDir, "exports", "*", "units", "u"))
		for _, d := range dirs {
			p := filepath.Join(d, "nautilus.yaml")
			if b, _ := os.ReadFile(p); string(b) != "name: u\n" {
				continue
			}
			// The folder is in the way of the one that would put the manifest back.
			if err := errors.Join(os.MkdirAll(filepath.Join(p+".cuttle-new", "x"), 0o700), os.WriteFile(p, changed, 0o600)); err != nil {
				t.Error(err)
			}
		}
		return naut
	}
	s.runsBare("c3")
	s.h.mu.Lock()
	root := s.h.roots["u"]
	s.h.mu.Unlock()
	if b, err := os.ReadFile(filepath.Join(root, "nautilus.yaml")); err != nil || string(b) != string(changed) {
		t.Fatalf("the manifest didn't stay changed: %s %v", b, err)
	}
	if !s.hasCopy(stateA) {
		t.Errorf("no copy: %s", s.kinds())
	}
}

// A backup made of hard links, of a unit that runs: a change is refused and says how to end that, and goes through
// once the backup's file is gone.
func TestABackupOfHardLinks(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.mu.Lock()
	root := s.h.roots["u"]
	s.h.mu.Unlock()
	backup := filepath.Join(t.TempDir(), retainFile)
	if err := os.Link(filepath.Join(root, retainFile), backup); err != nil {
		t.Fatal(err)
	}
	at, err := filepath.Rel(s.h.StateDir, filepath.Join(root, retainFile))
	if err != nil {
		t.Fatal(err)
	}
	want := "not applied, and the unit was not stopped: its saved values could not be copied: open " + at + ": " + errTwoNames.Error()
	if ua := s.apply("c3", "c1", nil); ua.OK || !ua.Untouched || ua.Commit != "c1" || ua.Error != want {
		t.Fatalf("%+v, want %s", ua, want)
	}
	if err := os.Remove(backup); err != nil {
		t.Fatal(err)
	}
	if ua := s.apply("c3", "c1", nil); !ua.OK || s.has() != stateA {
		t.Errorf("%+v, started on %s", ua, s.has())
	}
}

// Two more places read what a run saved: to say what a start didn't take over, and what a roll-back started on.
func TestWhatAUnitPutsThereIsNotSaid(t *testing.T) {
	root, other := runFolder(t)
	h := &NautHost{StateDir: t.TempDir(), Ctx: t.Context(), roots: map[string]string{"u": root}, places: map[string]savesAnswer{"u": savesSome}}
	c := savedCopy{name: "c.json"}
	if err := writeSynced(filepath.Join(h.beforeDir("u"), c.name), []byte(foreign)); err != nil {
		t.Fatal(err)
	}
	look := func() (saved *savedState, lines int) {
		ctx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer stop()
		return h.firstSave(ctx, "u"), len(h.startedOnNothing("u", c, nil).Lines)
	}
	if err := os.WriteFile(filepath.Join(root, retainFile), []byte(foreign), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, n := look(); s == nil || n != 1 {
		t.Fatalf("its own file, with the values of the copy: %v, %d lines", s, n)
	}
	if err := swaps["a hard link"](root, other); err != nil {
		t.Fatal(err)
	}
	if s, n := look(); s != nil || n == 1 {
		t.Errorf("the other file was read: %v, %d lines", s, n)
	}
}
