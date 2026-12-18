package runner

import (
	"errors"
	"fmt"
	"os/exec"

	"crypto/rand"
	"encoding/base64"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dummySetupToken is random bytes in a setup-token's shape: never a real one.
func dummySetupToken(t *testing.T) string {
	b := make([]byte, 70)
	rand.Read(b)
	return SetupTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func TestTokenPipe(t *testing.T) {
	dir := t.TempDir()
	tok := dummySetupToken(t)
	good := filepath.Join(dir, "good")
	// A line break where the terminal wrapped it, and a final newline.
	os.WriteFile(good, []byte(tok[:50]+"\n"+tok[50:]+"\n"), 0o600)
	p, err := TokenPipe(good)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(p)
	p.Close()
	if string(b) != tok {
		t.Errorf("the pipe held %d bytes, not the token's %d with the whitespace removed", len(b), len(tok))
	}
	write := func(name, data string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(data), mode)
		os.Chmod(p, mode)
		return p
	}
	link := filepath.Join(dir, "link")
	os.Symlink(good, link)
	for name, path := range map[string]string{
		"symlink":     link,
		"mode 0644":   write("open", tok, 0o644),
		"not a token": write("key", "sk-ant-api03-"+tok[len(SetupTokenPrefix):], 0o600),
		"too short":   write("short", SetupTokenPrefix+"abc", 0o600),
		"bad chars":   write("chars", tok+"+/=", 0o600),
		"empty":       write("empty", "", 0o600),
		"two tokens":  write("two", tok+"\n"+tok, 0o600),
		"a directory": dir,
		"missing":     filepath.Join(dir, "none"),
		"too big":     write("big", SetupTokenPrefix+strings.Repeat("a", 5000), 0o600),
	} {
		p, err := TokenPipe(path)
		if err == nil {
			p.Close()
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), tok[len(SetupTokenPrefix):len(SetupTokenPrefix)+12]) {
			t.Errorf("%s: the error holds the token: %v", name, err)
		}
	}
}

// The token file may not be where the sandbox can read it.
func TestCheckClaudeTokenPath(t *testing.T) {
	state := t.TempDir()
	elsewhere := t.TempDir()
	ok := filepath.Join(elsewhere, "tok")
	os.WriteFile(ok, []byte("x"), 0o600)
	if err := CheckClaudeTokenPath(ok, []string{state}); err != nil {
		t.Errorf("elsewhere: %v", err)
	}
	in := filepath.Join(state, "rounds", "tok")
	os.MkdirAll(filepath.Dir(in), 0o700)
	os.WriteFile(in, []byte("x"), 0o600)
	link := filepath.Join(elsewhere, "link")
	os.Symlink(in, link)
	for name, p := range map[string]string{
		"under state":       in,
		"a link into state": link,
		"relative":          "tok",
		"under /etc":        "/etc/hostname",
		"under /usr":        "/usr/bin/env",
	} {
		if err := CheckClaudeTokenPath(p, []string{state}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCheckCgroup(t *testing.T) {
	if err := checkCgroup("0::/user.slice/user-1000.slice/user@1000.service/app.slice/cuttle-runner.service\n"); err != nil {
		t.Error(err)
	}
	if err := checkCgroup("0::/system.slice/cuttle-runner.service\n"); err == nil {
		t.Error("system.slice accepted")
	}
}

func TestCheckCorePattern(t *testing.T) {
	for text, ok := range map[string]bool{
		"|/usr/share/apport/apport -p%p -s%s -c%c -d%d -P%P -u%u -g%g -F%F -- %E\n": true,
		"|/usr/lib/systemd/systemd-coredump %P %u %g %s %t %c %h\n":                 true,
		"core\n": true, "/var/cores/core.%e.%p\n": true, "": true, "\n": true,
		"@/run/x\n": false, "@@/run/x\n": false, " @/run/x": false, "@": false,
	} {
		if err := checkCorePattern(text, nil); (err == nil) != ok {
			t.Errorf("%q: %v", text, err)
		}
	}
	if checkCorePattern("", errors.New("permission denied")) == nil {
		t.Error("an unreadable pattern accepted")
	}
}

func TestCheckPtraceScope(t *testing.T) {
	for text, ok := range map[string]bool{"1\n": true, "2\n": true, "3\n": true, "0\n": false, "": false, "x": false} {
		if err := checkPtraceScope(text, nil); (err == nil) != ok {
			t.Errorf("%q: %v", text, err)
		}
	}
	if checkPtraceScope("", os.ErrNotExist) == nil {
		t.Error("no Yama accepted")
	}
}

// Guard leaves the process non-dumpable, whatever else it finds (it may
// refuse a CI host's system.slice): run in a child, which then reports
// PR_GET_DUMPABLE.
func TestGuardMakesNonDumpable(t *testing.T) {
	if os.Getenv("CUTTLE_GUARD_CHILD") == "1" {
		if p := os.Getenv("CUTTLE_GUARD_CORE_PATTERN"); p != "" {
			corePatternFile = p
		}
		if p := os.Getenv("CUTTLE_GUARD_PTRACE_SCOPE"); p != "" {
			ptraceScopeFile = p
		}
		if p := os.Getenv("CUTTLE_GUARD_CGROUP"); p != "" {
			cgroupFile = p
		}
		err := Guard()
		d, _ := unix.PrctlRetInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0)
		fmt.Printf("== guard: %v\n== dumpable %d\n", err, d)
		return
	}
	self, _ := os.Executable()
	cmd := exec.Command(self, "-test.run=^TestGuardMakesNonDumpable$")
	cmd.Env = append(os.Environ(), "CUTTLE_GUARD_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "== dumpable 0\n") {
		t.Errorf("%v:\n%s", err, out)
	}
	t.Logf("%s", out)

	// A socket core_pattern: refused at start, and still non-dumpable.
	sock := filepath.Join(t.TempDir(), "core_pattern")
	os.WriteFile(sock, []byte("@@/run/systemd/coredump\n"), 0o600)
	cmd = exec.Command(self, "-test.run=^TestGuardMakesNonDumpable$")
	cmd.Env = append(os.Environ(), "CUTTLE_GUARD_CHILD=1", "CUTTLE_GUARD_CORE_PATTERN="+sock)
	out, _ = cmd.CombinedOutput()
	if !strings.Contains(string(out), "socket core_pattern") || !strings.Contains(string(out), "== dumpable 0\n") {
		t.Errorf("a socket core_pattern at start:\n%s", out)
	}

	// Guard calls each host check: ptrace_scope 0, then a
	// system.slice cgroup, each refused with the others fine. The fine
	// files are the control: with them Guard passes.
	dir := t.TempDir()
	file := func(name, text string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(text), 0o600)
		return p
	}
	pattern := file("core_pattern", "core\n")
	scope1, scope0 := file("scope1", "1\n"), file("scope0", "0\n")
	user := file("cg-user", "0::/user.slice/user-1000.slice/user@1000.service/app.slice/cuttle-runner.service\n")
	system := file("cg-system", "0::/system.slice/cuttle-runner.service\n")
	for _, c := range []struct{ name, scope, cgroup, want string }{
		{"control: all fine", scope1, user, "== guard: <nil>\n"},
		{"ptrace_scope 0", scope0, user, "ptrace_scope 1 or more, and it is 0"},
		{"system.slice", scope1, system, "system service (system.slice)"},
	} {
		cmd = exec.Command(self, "-test.run=^TestGuardMakesNonDumpable$")
		cmd.Env = append(os.Environ(), "CUTTLE_GUARD_CHILD=1", "CUTTLE_GUARD_CORE_PATTERN="+pattern,
			"CUTTLE_GUARD_PTRACE_SCOPE="+c.scope, "CUTTLE_GUARD_CGROUP="+c.cgroup)
		out, _ = cmd.CombinedOutput()
		if !strings.Contains(string(out), c.want) || !strings.Contains(string(out), "== dumpable 0\n") {
			t.Errorf("%s: want %q:\n%s", c.name, c.want, out)
		}
	}
}
