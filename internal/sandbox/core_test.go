package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// withCrashDirs points CrashDirs and apport's own report at temp dirs
// owned by the test's uid, for the rest of the test.
func withCrashDirs(t *testing.T) (crash, apportCores, systemdCores string) {
	t.Helper()
	d := t.TempDir()
	crash, apportCores, systemdCores = filepath.Join(d, "crash"), filepath.Join(d, "apport-coredump"), filepath.Join(d, "systemd-coredump")
	for _, x := range []string{crash, apportCores, systemdCores} {
		if err := os.Mkdir(x, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	dirs, dir, uid := CrashDirs, apportOwnDir, apportOwnUID
	CrashDirs, apportOwnDir, apportOwnUID = []string{crash, apportCores, systemdCores}, crash, os.Getuid()
	t.Cleanup(func() { CrashDirs, apportOwnDir, apportOwnUID = dirs, dir, uid })
	return
}

// apportSelfReport is the shape of the report apport files on a Python
// exception in itself, as seen on GitHub's ubuntu-24.04 runner.
const apportSelfReport = `ProblemType: Crash
Date: Mon Dec 14 21:19:42 2026
ExecutablePath: /usr/share/apport/apport
InterpreterPath: /usr/bin/python3.12
ProcCmdline: /usr/bin/python3 /usr/share/apport/apport --from-systemd-coredump 0-4279-0
ProcMaps:
 5f1e2a000000-5f1e2a0b2000 r--p 00000000 08:01 1234 /usr/bin/python3.12
Traceback:
 Traceback (most recent call last):
   File "/usr/share/apport/apport", line 1307, in <module>
 FileNotFoundError: [Errno 2] No such file or directory: '/opt/cuttle/bin/probe'
`

const coreDumpKey = "CoreDump: base64\n H4sICAAAAAAC/0NvcmVEdW1wAA==\n"

func ownName(uid int) string { return fmt.Sprintf("_usr_share_apport_apport.%d.crash", uid) }

// Only apport's own report, readable, with a Traceback and no core, is
// let pass; anything a crash of ours could make is not.
func TestApportOwnReport(t *testing.T) {
	crash, _, systemdCores := withCrashDirs(t)
	uid := os.Getuid()
	long := " " + strings.Repeat("x", 4095) + "CoreDump: not a key, the tail of a long line\n"
	for _, c := range []struct {
		name, dir, file, body string
		mode                  os.FileMode
		want                  bool
	}{
		{"apport's own report", crash, ownName(uid), apportSelfReport, 0o640, true},
		{"a long line's tail isn't a key", crash, ownName(uid), apportSelfReport + long, 0o640, true},
		{"with a core", crash, ownName(uid), apportSelfReport + coreDumpKey, 0o640, false},
		{"a core after a long line", crash, ownName(uid), apportSelfReport + long + coreDumpKey, 0o640, false},
		{"no Traceback (a signal crash, or written in part)", crash, ownName(uid), strings.Split(apportSelfReport, "Traceback:")[0], 0o640, false},
		{"Traceback only inside a value", crash, ownName(uid), strings.Replace(apportSelfReport, "Traceback:\n", "Title:\n Traceback:\n", 1), 0o640, false},
		{"another uid in the name", crash, ownName(uid + 1), apportSelfReport, 0o640, false},
		{"in another crash dir", systemdCores, ownName(uid), apportSelfReport, 0o640, false},
		{"a report on our dummy", crash, fmt.Sprintf("_.cuttle_cuttle-sandbox-init.%d.crash", uid), apportSelfReport, 0o640, false},
		{"unreadable", crash, ownName(uid), apportSelfReport, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.mode == 0 && uid == 0 {
				t.Skip("root reads a mode-0 file")
			}
			p := filepath.Join(c.dir, c.file)
			if err := os.WriteFile(p, []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(p)
			if err := os.Chmod(p, c.mode); err != nil {
				t.Fatal(err)
			}
			if got := apportOwnReport(p); got != c.want {
				t.Errorf("apportOwnReport(%s) = %v, want %v", p, got, c.want)
			}
		})
	}
	t.Run("not a regular file", func(t *testing.T) {
		p := filepath.Join(crash, ownName(uid))
		real := filepath.Join(t.TempDir(), "report")
		os.WriteFile(real, []byte(apportSelfReport), 0o640)
		if err := os.Symlink(real, p); err != nil {
			t.Fatal(err)
		}
		if apportOwnReport(p) {
			t.Error("a link named as apport's own report passed")
		}
		os.Remove(p)
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if apportOwnReport(p) {
			t.Error("a dir named as apport's own report passed")
		}
		os.Remove(p)
		if err := syscall.Mkfifo(p, 0o640); err != nil {
			t.Fatal(err)
		}
		if apportOwnReport(p) {
			t.Error("a fifo named as apport's own report passed")
		}
	})
}

// CoreCheck, with a file appearing in the crash dirs while it runs (as a
// handler's late file would): apport's own report passes, anything else
// fails the check.
func TestCoreCheckNewFile(t *testing.T) {
	b := newTB(t)
	crash, apportCores, systemdCores := withCrashDirs(t)
	uid := os.Getuid()
	for _, c := range []struct {
		name, path, body string
		ok               bool
	}{
		{"apport's own report", filepath.Join(crash, ownName(uid)), apportSelfReport, true},
		{"apport's own report, with a core", filepath.Join(crash, ownName(uid)), apportSelfReport + coreDumpKey, false},
		{"a report on our dummy", filepath.Join(crash, fmt.Sprintf("_.cuttle_cuttle-sandbox-init.%d.crash", uid)), apportSelfReport, false},
		{"apport's core store", filepath.Join(apportCores, "core._.cuttle_cuttle-sandbox-init.1001.x.1.2"), "core", false},
		{"systemd-coredump's store", filepath.Join(systemdCores, "core.cuttle-sandbox-.1001.x.1.2.zst"), "core", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b.coreCheckHookForTests = func() {
				if err := os.WriteFile(c.path, []byte(c.body), 0o640); err != nil {
					t.Error(err)
				}
			}
			defer func() { b.coreCheckHookForTests = nil; os.Remove(c.path) }()
			err := b.CoreCheck(context.Background())
			switch {
			case c.ok && err != nil:
				t.Errorf("CoreCheck: %v", err)
			case !c.ok && (err == nil || !strings.Contains(err.Error(), c.path+" appeared")):
				t.Errorf("CoreCheck with %s new: %v", c.path, err)
			}
		})
	}
	// As on GitHub's runner, where it is root's, 0640. Nothing shows that it
	// holds no core, so the check stays closed; the tests that cause such a
	// report wait for it themselves (settleCrashDirs).
	t.Run("apport's own report, unreadable", func(t *testing.T) {
		if uid == 0 {
			t.Skip("root reads a mode-0 file")
		}
		p := filepath.Join(crash, ownName(uid))
		defer os.Remove(p)
		b.coreCheckHookForTests = func() {
			if err := os.WriteFile(p, []byte(apportSelfReport), 0); err != nil {
				t.Error(err)
			}
		}
		defer func() { b.coreCheckHookForTests = nil }()
		if err := b.CoreCheck(context.Background()); err == nil || !strings.Contains(err.Error(), p+" appeared") {
			t.Errorf("CoreCheck with an unreadable report new: %v", err)
		}
	})
	t.Run("apport's own report, changed", func(t *testing.T) {
		p := filepath.Join(crash, ownName(uid))
		os.WriteFile(p, []byte(apportSelfReport), 0o640)
		defer os.Remove(p)
		b.coreCheckHookForTests = func() { os.WriteFile(p, []byte(apportSelfReport+"Title: again\n"), 0o640) }
		defer func() { b.coreCheckHookForTests = nil }()
		if err := b.CoreCheck(context.Background()); err != nil {
			t.Errorf("CoreCheck: %v", err)
		}
	})
}
