package follow

import (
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
	ok(o.Renew())
	sign(false)
	ok(exec.Command("cp", "-a", repo, repo+".old").Run())
	ok(o.Renew())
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
			cut.Renew() //nolint:errcheck // it doesn't return
		}()
		<-done
		sign(false)
	}
	ok(os.WriteFile(filepath.Join(state, ownFile), []byte("{"), 0o600))
	sign(true)
	ok(o.Renew())
	sign(false)
}
