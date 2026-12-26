package guestsetup

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/adapter/claude"
	"github.com/joyautomation/cuttle/internal/guest"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// These tests read the script and never run it: that is for a machine that can
// be thrown away, which is CI's workflow "guest".

func script(t *testing.T, name string) (text, exe string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(dir, name)
	if err := os.WriteFile(exe, []byte("a cuttle"), 0o755); err != nil {
		t.Fatal(err)
	}
	text, err = Script(exe)
	if err != nil {
		t.Fatal(err)
	}
	return text, exe
}

// value is what sh makes of the script's line name=..., on its own.
func value(t *testing.T, text, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^`+name+`=.*$`).FindAllString(text, -1)
	if len(m) != 1 {
		t.Fatalf("%d lines set %s", len(m), name)
	}
	out, err := exec.Command("/bin/sh", "-c", m[0]+"\nprintf %s \"$"+name+"\"").CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", m[0], err, out)
	}
	return string(out)
}

func TestScriptNamesTheCuttleThatPrintsIt(t *testing.T) {
	for _, name := range []string{"cuttle", "my cuttle", "it's $(echo x) `echo y` \"z\" \\ *", "@CUTTLE_SUM@", "küttel"} {
		text, exe := script(t, name)
		if got := value(t, text, "cuttle_from"); got != exe {
			t.Errorf("sh reads the path as %q, want %q", got, exe)
		}
		if got, want := value(t, text, "cuttle_sum"), fmt.Sprintf("%x", sha256.Sum256([]byte("a cuttle"))); got != want {
			t.Errorf("%s: the sum is %q, want %q", name, got, want)
		}
		if out, err := exec.Command("/bin/sh", "-n", "-c", text).CombinedOutput(); err != nil {
			t.Errorf("%s: sh doesn't take the script: %v: %s", name, err, out)
		}
	}
}

func TestScriptFollowsALink(t *testing.T) {
	_, exe := script(t, "cuttle")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	text, err := Script(link)
	if err != nil || value(t, text, "cuttle_from") != exe {
		t.Errorf("%v, want the file behind the link", err)
	}
}

func TestScriptRefusesAPathOrFile(t *testing.T) {
	dir := t.TempDir()
	for name, make := range map[string]func(string) error{
		"a line\nbreak":     func(p string) error { return os.WriteFile(p, nil, 0o755) },
		"an \x1b[2K escape": func(p string) error { return os.WriteFile(p, nil, 0o755) },
		"not \xff utf-8":    func(p string) error { return os.WriteFile(p, nil, 0o755) },
		"turn \u202e over":  func(p string) error { return os.WriteFile(p, nil, 0o755) },
		"a directory":       func(p string) error { return os.Mkdir(p, 0o755) },
		"nothing":           func(string) error { return nil },
	} {
		p := filepath.Join(dir, name)
		if err := make(p); err != nil {
			t.Fatal(err)
		}
		if s, err := Script(p); err == nil || s != "" {
			t.Errorf("%q: %v", name, err)
		}
	}
	if _, err := Script("guestsetup.go"); err == nil {
		t.Error("a path that isn't full")
	}
}

func TestScriptIsWhole(t *testing.T) {
	text, _ := script(t, "cuttle")
	if m := regexp.MustCompile(`@[A-Z][A-Z0-9_]+@`).FindString(text); m != "" {
		t.Errorf("%s has no value", m)
	}
	if !strings.HasSuffix(text, "\nmain \"$@\"\n") || strings.Count(text, "\nmain \"$@\"\n") != 2 {
		t.Error("main isn't the last line of the script, and of the sandbox's setup in it, and nowhere else")
	}
	// The sandbox's setup arrives as it is: what sh puts in the file.
	const end = "CUTTLE_SANDBOX_SETUP"
	if n := len(regexp.MustCompile(`(?m)^`+end+`$`).FindAllString(text, -1)); n != 1 {
		t.Fatalf("%d lines end the sandbox's setup", n)
	}
	_, rest, _ := strings.Cut(text, "<<'"+end+"'\n")
	body, _, _ := strings.Cut(rest, "\n"+end+"\n")
	if body+"\n" != sandbox.UbuntuSetup {
		t.Error("the sandbox's setup in the script isn't `cuttle sandbox-setup`")
	}
}

// Every refusal comes before the first change.
func TestScriptRefusesBeforeItChanges(t *testing.T) {
	text, _ := script(t, "cuttle")
	i := strings.LastIndex(text, "\nmain() {\n")
	var steps []string
	for _, l := range strings.Split(text[i:], "\n") {
		if f := strings.Fields(l); len(f) > 0 && regexp.MustCompile(`^(check|root|install|make|finish)`).MatchString(f[0]) {
			steps = append(steps, f[0])
		}
	}
	want := "check_args check_machine check_programs check_fresh check_cuttle root_dir install_packages make_account " +
		"root_dir root_dir root_dir root_dir install_programs install_sandbox install_runner finish"
	if got := strings.Join(steps, " "); got != want {
		t.Errorf("the steps are\n%s\nwant\n%s", got, want)
	}
	// "refuse" says that nothing was changed, so only the checks may say it.
	refusals, steps2, ok := strings.Cut(text, "\n# --- The steps ---\n")
	if !ok || strings.Contains(steps2, "refuse \"") {
		t.Error("a step says that nothing was changed")
	}
	_, refusals, _ = strings.Cut(refusals, "\n# --- What it refuses.")
	refusals = regexp.MustCompile(`(?m)^ *#.*$`).ReplaceAllString(refusals, "")
	refusals = strings.ReplaceAll(refusals, ">/dev/null", "")
	for _, w := range []string{"mkdir", "rm ", "mv ", "install ", "useradd", "apt-get", "systemctl", "put ", ">/", ">\"", "enable"} {
		if strings.Contains(refusals, w) {
			t.Errorf("a check has %q", w)
		}
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../..", p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The pins are those that the rest of Cuttle was tested with.
func TestPins(t *testing.T) {
	if v := claude.SubscriptionVersions; v[len(v)-1] != claudeVersion {
		t.Errorf("claude %s, and the runner takes %v", claudeVersion, v)
	}
	readme := read(t, "README.md")
	for _, s := range []string{
		"install.sh | bash -s " + claudeVersion + "\n",
		"https://go.dev/dl/go" + goVersion + ".linux-amd64.tar.gz",
		goSumAMD64 + " go" + goVersion + ".linux-amd64.tar.gz",
	} {
		if !strings.Contains(readme, s) {
			t.Errorf("the README doesn't say %q", s)
		}
	}
	pin := read(t, "overlay/diagram/NAUTILUS_PIN")
	for _, s := range []string{"\nrepo=" + nautRepo + "\n", "\ncommit=" + nautCommit + "\n"} {
		if !strings.Contains(pin, s) {
			t.Errorf("NAUTILUS_PIN doesn't say %q", s)
		}
	}
	text, _ := script(t, "cuttle")
	seen := map[string]bool{}
	for name, want := range map[string]string{
		"claude_version": claudeVersion, "claude_sum_amd64": claudeSumAMD64, "claude_sum_arm64": claudeSumARM64,
		"go_version": goVersion, "go_sum_amd64": goSumAMD64, "go_sum_arm64": goSumARM64,
		"naut_repo": nautRepo, "naut_commit": nautCommit,
	} {
		got := value(t, text, name)
		if got != want || seen[got] {
			t.Errorf("%s is %q, want %q, and no other's value", name, got, want)
		}
		seen[got] = true
		if strings.Contains(name, "_sum_") && !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(got) {
			t.Errorf("%s is no sha256: %q", name, got)
		}
	}
}

// Each kind that the script makes is one that --guest knows by the same mark.
func TestKinds(t *testing.T) {
	text, _ := script(t, "cuttle")
	m := regexp.MustCompile(`(?m)^  ([a-z]+)\) virt=([a-z]+) ;;$`).FindAllStringSubmatch(text, -1)
	if len(m) != 1 {
		t.Fatalf("%q", m)
	}
	for _, k := range m {
		got, err := guest.Lookup(k[1])
		if err != nil || got.VM != k[2] || got.Unfinished {
			t.Errorf("%s with %s: %+v %v", k[1], k[2], got, err)
		}
	}
}
