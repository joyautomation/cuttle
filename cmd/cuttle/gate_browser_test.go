package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The command takes the pin and nothing else: a zip that isn't Google's is
// refused, and the home folder stays as it was.
func TestGateBrowserCommand(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(home, 0o755)
	t.Setenv("HOME", home)
	zip := filepath.Join(t.TempDir(), "b.zip")
	os.WriteFile(zip, []byte("not Google's"), 0o644)
	for _, c := range []struct {
		args []string
		want int
	}{{nil, 2}, {[]string{"remove"}, 2}, {[]string{"install", "now"}, 2}, {[]string{"install", "--url", "https://example.com/"}, 2},
		{[]string{"install", "--from", zip}, 1}, {[]string{"install", "--from", "/no/such.zip"}, 1}} {
		if got := runGateBrowser(c.args); got != c.want {
			t.Errorf("%v: exit %d, want %d", c.args, got, c.want)
		}
	}
	if ents, _ := os.ReadDir(home); len(ents) != 0 {
		t.Errorf("left behind: %v", ents)
	}
}

// A terminal that closes in the middle of an install stops it like Ctrl-C does,
// and nothing stays behind. Under nohup the install goes on.
func TestGateBrowserHangup(t *testing.T) {
	if zip := os.Getenv("CUTTLE_TEST_HANGUP"); zip != "" {
		os.Exit(runGateBrowser([]string{"install", "--from", zip}))
	}
	zip := filepath.Join(t.TempDir(), "b.zip")
	os.WriteFile(zip, nil, 0o644)
	if err := os.Truncate(zip, 290<<20); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ how, sh, want string }{
		{"in a terminal", `exec "$0" "$@"`, "context canceled"},
		{"under nohup", `trap "" HUP; exec "$0" "$@"`, "nothing was unpacked"},
	} {
		home, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		os.Chmod(home, 0o755)
		cmd := exec.Command("sh", "-c", c.sh, os.Args[0], "-test.run=^TestGateBrowserHangup$")
		cmd.Env = append(os.Environ(), "HOME="+home, "CUTTLE_TEST_HANGUP="+zip)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
			if found, _ := filepath.Glob(home + "/.local/share/cuttle/browser/.new-*"); found != nil {
				break
			}
			if time.Now().After(end) {
				cmd.Process.Kill()
				t.Fatalf("%s: it never began: %s", c.how, out.String())
			}
		}
		cmd.Process.Signal(syscall.SIGHUP)
		var ee *exec.ExitError
		if err := cmd.Wait(); !errors.As(err, &ee) || ee.ExitCode() != 1 || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: want exit 1 and %q: %v %s", c.how, c.want, err, out.String())
		}
		if ents, _ := os.ReadDir(home); len(ents) != 0 {
			t.Errorf("%s: left behind: %v", c.how, ents)
		}
	}
}
