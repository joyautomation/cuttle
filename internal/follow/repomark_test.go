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
