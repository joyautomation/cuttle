package follow

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRepoMark(t *testing.T) {
	t.Parallel()
	repo, state := filepath.Join(t.TempDir(), "repo.git"), t.TempDir()
	os.Mkdir(repo, 0o700)
	o := OpenRepoMark(repo, state)
	sign := func(want bool) {
		t.Helper()
		if why := o.Copied(); (why != "") != want {
			t.Errorf("the sign is %q", why)
		}
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sign(false) // a builder from before there was a marker
	ok(o.Renew(false))
	sign(false)
	ok(exec.Command("cp", "-a", repo, repo+".old").Run())
	ok(o.Renew(false))
	sign(false)
	if ents, _ := filepath.Glob(filepath.Join(repo, markerPrefix+"*")); len(ents) != 1 {
		t.Errorf("markers: %v", ents)
	}
	// An older copy, on any file system: its marker has another name.
	ok(os.Rename(repo, repo+".now"))
	ok(os.Rename(repo+".old", repo))
	sign(true)
	// The same one, copied.
	ok(os.RemoveAll(repo))
	ok(exec.Command("cp", "-a", repo+".now", repo).Run())
	sign(!o.Blind())
	// Moved to and fro it is the same.
	ok(os.RemoveAll(repo))
	ok(os.Rename(repo+".now", repo))
	sign(false)
	// Another machine.
	o.repo.look = func(p string) marker { m := look(p); m.Machine = "0123456789abcdef0123456789abcdef"; return m }
	sign(machineID("/etc") != "")
	o = OpenRepoMark(repo, state)
	// Cut off at each step, the old one or the new one is whole.
	for _, at := range []string{"marker synced", "marker saved"} {
		done := make(chan bool)
		go func() {
			defer close(done)
			cut := OpenRepoMark(repo, state)
			cut.repo.step = func(s string) {
				if s == at {
					panic(at)
				}
			}
			defer func() { recover() }()
			cut.Renew(false) //nolint:errcheck // it doesn't return
		}()
		<-done
		sign(false)
	}
	ok(os.WriteFile(filepath.Join(state, ownFile), []byte("{"), 0o600))
	sign(true)
	ok(o.Renew(false))
	sign(false)
}

// The state folder alone is put back: the repo's marker is the live one, and the record is a copy of its file. Also, what the
// record says beside the marker stays through every write of it.
func TestRepoMarkOfTheStateFolder(t *testing.T) {
	t.Parallel()
	repo, state := t.TempDir(), filepath.Join(t.TempDir(), "state")
	os.Mkdir(state, 0o700)
	o := OpenRepoMark(repo, state)
	is := func(when string, sign, signed, known, kept bool) {
		t.Helper()
		why := o.Copied()
		if s, k := o.Signed(); (why != "") != sign || s != signed || k != known || o.Kept() != kept {
			t.Errorf("%s: the sign is %q, signed %v, known %v, kept %v", when, why, s, k, o.Kept())
		}
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	is("nothing", false, false, false, false)
	ok(o.Begin(false))
	is("begun, without a marker", true, false, true, false)
	ok(o.Drop())
	ok(o.Drop())
	is("dropped", false, false, false, false)
	ok(o.Renew(false))
	is("no key", false, false, true, true)
	ok(o.Renew(true))
	is("a key", false, true, true, true)
	ok(o.Renew(false))
	is("the key left out", false, true, true, true)
	ok(o.Begin(false))
	is("begun", true, true, true, true)
	ok(o.Renew(false))
	is("ended", false, true, true, true)

	ok(exec.Command("cp", "-a", state, state+".copy").Run())
	ok(os.Rename(state, state+".now"))
	ok(os.Rename(state+".copy", state))
	is("the state from a copy", !o.Blind(), true, true, true)
	ok(os.RemoveAll(state))
	ok(os.Rename(state+".now", state))
	is("moved back", false, true, true, true)

	// From before the record said anything of itself.
	b, err := os.ReadFile(filepath.Join(state, ownFile))
	ok(err)
	var s map[string]any
	ok(json.Unmarshal(b, &s))
	delete(s, "self")
	delete(s, "signs")
	b, _ = json.Marshal(s)
	ok(os.WriteFile(filepath.Join(state, ownFile), b, 0o600))
	is("an older record", false, false, false, true)
	ok(os.WriteFile(filepath.Join(state, ownFile), []byte("{"), 0o600))
	is("a damaged one", true, false, false, true)
}

// The floor stays through every write but that of a later catch-up, and where there is one instance it is there without a marker.
func TestTheFloorInTheRecord(t *testing.T) {
	t.Parallel()
	o := OpenRepoMark(t.TempDir(), t.TempDir())
	is := func(when, want string, kept bool) {
		t.Helper()
		if f, err := o.Floor(); err != nil || f != want || o.Kept() != kept {
			t.Errorf("%s: the floor is %q (%v), kept %v", when, f, err, o.Kept())
		}
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	is("nothing", "", false)
	ok(o.CaughtUpAlone(false, "x"))
	is("alone", "x", false)
	if why := o.Copied(); why != "" {
		t.Errorf("alone it shows %q", why)
	}
	ok(o.Renew(false))
	is("more instances since", "x", true)
	ok(o.Begin(false))
	is("begun", "x", true)
	ok(o.CaughtUp(true, "y"))
	is("caught up again", "y", true)
	ok(o.Renew(false))
	is("a start", "y", true)
	ok(o.CaughtUp(true, ""))
	is("caught up with none", "", true)
	if signed, _ := o.Signed(); !signed {
		t.Error("it forgot the key")
	}
	ok(os.WriteFile(o.state.file(ownFile), []byte("{"), 0o600))
	if f, err := o.Floor(); err == nil {
		t.Errorf("a damaged record: %q", f)
	}
}

// The repo has a marker that no record names: the state folder is from before there was one. No cut of a start, of a catch-up of
// one instance alone or of a join makes that up, and none loses it.
func TestAMarkerThatNoRecordNames(t *testing.T) {
	t.Parallel()
	repo, state := t.TempDir(), t.TempDir()
	o := OpenRepoMark(repo, state)
	sign := func(when string, want bool) {
		t.Helper()
		if why := OpenRepoMark(repo, state).Copied(); (why != "") != want {
			t.Errorf("%s: the sign is %q", when, why)
		}
	}
	cut := func(at string, f func(o RepoMark) error) {
		t.Helper()
		done := make(chan bool)
		go func() {
			defer close(done)
			c, hit := OpenRepoMark(repo, state), false
			c.repo.step = func(s string) {
				if s == at {
					hit = true
					panic(at)
				}
			}
			defer func() {
				if recover(); !hit {
					t.Errorf("it never came to %s", at)
				}
			}()
			f(c) //nolint:errcheck // it doesn't return
		}()
		<-done
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, at := range []string{"marker named", "marker synced", "marker saved"} {
		cut(at, func(o RepoMark) error { return o.Renew(false) })
		sign("the first one, cut at "+at, false)
		for _, again := range []string{"marker named", "marker synced", "marker saved"} { // and the start after it too
			if at != "marker saved" {
				cut(again, func(o RepoMark) error { return o.Renew(false) })
				sign("cut at "+at+" and at "+again, false)
			}
		}
		ok(o.Renew(false))
		sign("whole after a cut at "+at, false)
		os.Remove(filepath.Join(state, ownFile))
		o.repo.sweepMarkers("")
	}
	ok(o.Renew(false))
	ok(os.Remove(filepath.Join(state, ownFile)))
	sign("no record", true)
	ok(o.write(ownSaved{Floor: "x"}))
	sign("a record that names none", true)
	cut("marker synced", func(o RepoMark) error { return o.CaughtUp(false, "x") })
	sign("a catch-up cut off over an older one", true)
	cut("record alone", func(o RepoMark) error { return o.CaughtUpAlone(false, "x") })
	sign("alone, cut off", true)
	ok(o.CaughtUpAlone(false, "x"))
	sign("alone", false)
	ok(o.CaughtUp(false, "x"))
	sign("caught up", false)
	cut("marker dropped", func(o RepoMark) error { return o.Drop() })
	sign("a join that was cut off", true)
	ok(o.Drop())
	sign("dropped", false)
}
