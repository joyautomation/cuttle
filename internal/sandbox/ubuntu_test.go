package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The copy is trusted only when nobody but its owner can have put it there.
func TestCheckCopy(t *testing.T) {
	me := uint32(os.Getuid())
	notRoots := "doesn't belong to root"
	if inUserns(uidMapFile) {
		notRoots = "doesn't look like root's"
	}
	for _, c := range []struct {
		name   string
		change func(t *testing.T, top, cp string)
		owner  uint32
		say    string // empty: trusted
	}{
		{name: "as the setup leaves it", owner: me},
		{name: "another owner", owner: me + 1, say: notRoots},
		{name: "the group can write it", owner: me, say: "must be a file with the mode 0750",
			change: func(t *testing.T, _, cp string) { chmod(t, cp, 0o770) }},
		{name: "everyone can run it", owner: me, say: "must be a file with the mode 0750",
			change: func(t *testing.T, _, cp string) { chmod(t, cp, 0o751) }},
		{name: "setuid", owner: me, say: "must be a file with the mode 0750",
			change: func(t *testing.T, _, cp string) { chmod(t, cp, 0o750|os.ModeSetuid) }},
		{name: "a symlink", owner: me, say: "must be a file with the mode 0750",
			change: func(t *testing.T, _, cp string) { swapForLink(t, cp) }},
		{name: "its directory is a symlink", owner: me, say: "must be a directory that only root can write to",
			change: func(t *testing.T, _, cp string) { swapForLink(t, filepath.Dir(cp)) }},
		{name: "others can write its directory", owner: me, say: "must be a directory that only root can write to",
			change: func(t *testing.T, _, cp string) { chmod(t, filepath.Dir(cp), 0o757) }},
		{name: "the group can write a directory above", owner: me, say: "must be a directory that only root can write to",
			change: func(t *testing.T, top, _ string) { chmod(t, top, 0o775) }},
		{name: "nobody can run it", owner: me, say: "this user can't run",
			change: func(t *testing.T, _, cp string) { chmod(t, cp, 0o640) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := filepath.Join(t.TempDir(), "cuttle")
			cp := filepath.Join(top, "libexec", "cuttle-bwrap")
			if err := os.MkdirAll(filepath.Dir(cp), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cp, []byte("#!/bin/sh\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			chmod(t, cp, 0o750)
			chmod(t, top, 0o755)
			chmod(t, filepath.Dir(cp), 0o755)
			if c.change != nil {
				c.change(t, top, cp)
			}
			err := checkCopy(cp, c.owner, top)
			if c.say == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.say) {
				t.Fatalf("got %v, want %q", err, c.say)
			}
		})
	}
}

func chmod(t *testing.T, p string, m os.FileMode) {
	t.Helper()
	if err := os.Chmod(p, m); err != nil {
		t.Fatal(err)
	}
}

func swapForLink(t *testing.T, p string) {
	t.Helper()
	if err := os.Rename(p, p+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p+".real", p); err != nil {
		t.Fatal(err)
	}
}

func TestCopyWarning(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, same, other, gone := write("a", "v1"), write("same", "v1"), write("other", "v2"), filepath.Join(dir, "gone")
	for _, c := range []struct {
		cp, installed, say string
		state              CopyState
		fails              bool
	}{
		{gone, a, "", NoCopy, false},
		{gone, gone, "", NoCopy, false},
		{a, same, "", CopySame, false},
		{a, other, "differs from the installed", CopyDiffers, false},
		{a, gone, "can't tell", CopyDiffers, true},
		{dir, a, "can't tell", CopyDiffers, true}, // a copy that can't be read
	} {
		if st, err := compareCopy(c.cp, c.installed); st != c.state || (err != nil) != c.fails {
			t.Errorf("%s %s: state %v, %v", filepath.Base(c.cp), filepath.Base(c.installed), st, err)
		}
		got := copyWarning(c.cp, c.installed)
		if (got == "") != (c.say == "") || !strings.Contains(got, c.say) {
			t.Errorf("%s %s: %q, want %q", filepath.Base(c.cp), filepath.Base(c.installed), got, c.say)
		}
	}
	// Nothing is kept from the last call: an update comes while serve runs.
	write("same", "v3")
	if st, err := compareCopy(a, same); st != CopyDiffers || err != nil {
		t.Errorf("after an update: %v, %v", st, err)
	}
	if w := copyWarning(a, other); !strings.Contains(w, "sudo sh "+setupFile) {
		t.Errorf("the warning doesn't say how to refresh the copy: %s", w)
	}
}

func TestLimitMessages(t *testing.T) {
	f := filepath.Join(t.TempDir(), "limit")
	if limitOn(f) {
		t.Error("a machine without the limit has it on")
	}
	for body, want := range map[string]bool{"1\n": true, "0\n": false} {
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if limitOn(f) != want {
			t.Errorf("%q: %v", body, !want)
		}
	}
	cause := errors.New("the cause")
	const net, uid = "bwrap: loopback: Failed RTM_NEWADDR: Operation not permitted", "bwrap: setting up uid map: Permission denied"
	for _, c := range []struct {
		bwrap, stderr string
		say           []string
		root          bool // it says to run the setup
	}{
		{"/usr/bin/bwrap", net, []string{"Ubuntu's limit on user namespaces stops bubblewrap", "one-time setup"}, true},
		{"/usr/bin/bwrap", uid, []string{"Ubuntu's limit on user namespaces stops bubblewrap"}, true},
		{CopyPath, net, []string{"AppArmor profile isn't loaded"}, true},
		{"/usr/bin/bwrap", "bwrap: Creating new namespace failed: Operation not permitted", []string{"may be why", "Creating new namespace failed", "container"}, false},
		{CopyPath, "bwrap: Creating new namespace failed: Operation not permitted", []string{"may be why", "Creating new namespace failed"}, false},
		{"/usr/bin/bwrap", "", []string{"may be why"}, false},
	} {
		err := limitError(c.bwrap, c.stderr, cause)
		if !errors.Is(err, cause) {
			t.Errorf("%s: the cause is lost", c.bwrap)
		}
		for _, s := range c.say {
			if !strings.Contains(err.Error(), s) {
				t.Errorf("%s, %q: %q isn't in: %v", c.bwrap, c.stderr, s, err)
			}
		}
		if strings.Contains(err.Error(), "sudo") != c.root {
			t.Errorf("%s, %q: names a command for root = %v: %v", c.bwrap, c.stderr, !c.root, err)
		}
	}
}

// Whoever has sudo doesn't run the account's program with rights of their
// own, and runs the bytes that they read.
func TestSetupSteps(t *testing.T) {
	got := stepsFor("cuttle", "/home/a b/cuttle", "ops")
	for _, s := range []string{"`sudo -u cuttle '/home/a b/cuttle' sandbox-setup | cat > ~/cuttle-sandbox-setup.sh`", "`less ~/cuttle-sandbox-setup.sh`", "`sudo sh ~/cuttle-sandbox-setup.sh ops`"} {
		if !strings.Contains(got, s) {
			t.Errorf("%q isn't in: %s", s, got)
		}
	}
	if got := stepsFor("cuttle", "/c", ""); !strings.Contains(got, "sh GROUP`, where GROUP is a group that holds only the accounts that run Cuttle") {
		t.Errorf("with no group known: %s", got)
	}
	page, err := os.ReadFile("../../" + setupPage)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := os.ReadFile("../../cmd/cuttle/sandbox_setup.go")
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"the page": string(page), "the script": UbuntuSetup, "the command": string(cmd), "the messages": got} {
		for _, bad := range []string{"| sudo", "sh -s", "sandbox-setup >"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s says %q", name, bad)
			}
		}
		if name != "the command" && !strings.Contains(text, "sandbox-setup | cat > "+setupFile) {
			t.Errorf("%s doesn't say how to write the file", name)
		}
	}
}

// A refresh names the group the copy has. Without a copy, or with one that
// someone else put there, no group is proposed.
func TestSetupGroup(t *testing.T) {
	cp := filepath.Join(t.TempDir(), "copy")
	me := uint32(os.Getuid())
	if g := setupGroup(cp, me); g != "" {
		t.Errorf("no copy: %q", g)
	}
	if err := os.WriteFile(cp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if g, want := setupGroup(cp, me), groupOf(cp); g != want {
		t.Errorf("the copy's group: %q, want %q", g, want)
	}
	if g := setupGroup(cp, me+1); g != "" {
		t.Errorf("somebody else's copy: %q", g)
	}
}

func TestCopyPathMessages(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, notDir := os.Lstat(filepath.Join(f, "x"))
	for _, c := range []struct {
		err error
		say string
	}{{notDir, "one of them is a file"}, {&os.PathError{Op: "lstat", Path: "x", Err: os.ErrPermission}, "can't look into"}, {errors.New("odd"), "can't look for"}} {
		if err := lookError(c.err); !errors.Is(err, c.err) || !strings.Contains(err.Error(), c.say) {
			t.Errorf("%v: %v, want %q", c.err, err, c.say)
		}
	}
	for body, want := range map[string]bool{"         0          0 4294967295\n": false, "      1000          0          1\n": true, "0 100000 65536\n": true} {
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if inUserns(f) != want {
			t.Errorf("%q: a user namespace = %v", body, !want)
		}
	}
	if err := ownerError("/", true); strings.Contains(err.Error(), "who changed") || strings.Contains(err.Error(), "sudo") {
		t.Errorf("inside a user namespace: %v", err)
	}
	if err := ownerError("/", false); !strings.Contains(err.Error(), "find out who changed it") {
		t.Error(err)
	}
}

// No sandbox gets the copy's directory, or one that holds it.
func TestCopyIsRefused(t *testing.T) {
	b := &Bwrap{homeDir: "/home/x"}
	for p, want := range map[string]bool{"/opt": true, "/opt/cuttle": true, "/opt/cuttle/libexec": true, CopyPath: true,
		"/opt/cuttle/bin": false, "/opt/cuttle/libexec2": false, "/opt/naut": false} {
		if err := b.alwaysRefused(p); (err != nil) != want {
			t.Errorf("%s: %v", p, err)
		}
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/opt/cuttle/bin/cuttle": "/opt/cuttle/bin/cuttle", "alice": "alice",
		"/home/a b/cuttle": "'/home/a b/cuttle'", "it's": `'it'\''s'`, "$(id)": "'$(id)'", "--undo": "'--undo'", "": "''",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

// The script and the Go code name the same paths.
func TestUbuntuSetupPaths(t *testing.T) {
	for _, s := range []string{"copy=" + CopyPath + "\n", "profile cuttle-bwrap " + CopyPath + " flags=(unconfined) {", "-m 0750 " + installedPath + " ", "limit=" + limitFile + "\n"} {
		if !strings.Contains(UbuntuSetup, s) {
			t.Errorf("the setup script doesn't say %q", s)
		}
	}
}
