package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRoot runs the setup script as root of a user namespace, where /opt,
// /etc/apparmor.d, /usr/bin/bwrap and apparmor_parser are this test's own. The
// real thing, with Ubuntu's limit on, is CI's job "ubuntu-limit".
type fakeRoot struct {
	t                  *testing.T
	dir, opt, aa, ctl  string
	script, limit, lst string
	bwrap              string
}

func newFakeRoot(t *testing.T) *fakeRoot {
	t.Helper()
	needBwrap(t)
	bw, err := findBwrap()
	if err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	f := &fakeRoot{t: t, dir: d, opt: d + "/opt", aa: d + "/aa", ctl: d + "/ctl", script: d + "/setup.sh",
		limit: d + "/ctl/limit", lst: d + "/ctl/profiles", bwrap: bw}
	for _, p := range []string{f.opt, f.aa, f.ctl} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
		chmod(t, p, 0o755)
	}
	s := UbuntuSetup
	for old, repl := range map[string]string{"limit=" + limitFile + "\n": "limit=" + f.limit + "\n",
		"loaded=/sys/kernel/security/apparmor/profiles\n": "loaded=" + f.lst + "\n"} {
		if strings.Count(s, old) != 1 {
			t.Fatalf("the script doesn't say %q once", old)
		}
		s = strings.Replace(s, old, repl, 1)
	}
	f.write(f.script, s, 0o644)
	f.write(f.limit, "1\n", 0o644)
	f.write(f.lst, "other (enforce)\n", 0o644)
	f.write(d+"/bwrap", "new bwrap", 0o755)
	// It takes a whole profile, from a file or its input, unless ctl/fail is there.
	f.write(d+"/parser", `#!/bin/sh
for a; do last=$a; done
case $last in -*) text=$(cat) ;; *) text=$(cat "$last") ;; esac
[ ! -e `+f.ctl+`/fail ] || { echo "parser: no" >&2; exit 1; }
case $text in *"profile cuttle-bwrap "*"}") ;; *) exit 1 ;; esac
echo "other (enforce)" >`+f.lst+`
case " $* " in *" -r "*) echo "cuttle-bwrap (unconfined)" >>`+f.lst+` ;; esac
`, 0o755)
	return f
}

func (f *fakeRoot) write(p, body string, mode os.FileMode) {
	f.t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
	chmod(f.t, p, mode)
}

func (f *fakeRoot) run(argv ...string) (string, error) {
	args := []string{"--unshare-all", "--unshare-user", "--uid", "0", "--gid", "0", "--die-with-parent", "--ro-bind", "/", "/",
		"--proc", "/proc", "--dev", "/dev", "--bind", f.dir, f.dir, "--bind", f.opt, "/opt", "--bind", f.aa, "/etc/apparmor.d",
		"--ro-bind", f.dir + "/bwrap", installedPath, "--ro-bind", f.dir + "/parser", "/usr/sbin/apparmor_parser", "--"}
	cmd := exec.Command(f.bwrap, append(args, argv...)...)
	cmd.Env = []string{"PATH=" + f.dir + "/evil:/usr/bin:/bin"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (f *fakeRoot) setup(arg string) (string, error) { return f.run("/bin/sh", f.script, arg) }

func (f *fakeRoot) must(arg, say string) string {
	f.t.Helper()
	out, err := f.setup(arg)
	if err != nil || !strings.Contains(out, say) {
		f.t.Fatalf("setup %s: %v, want %q: %s", arg, err, say, out)
	}
	return out
}

func (f *fakeRoot) refuses(arg, say string) {
	f.t.Helper()
	out, err := f.setup(arg)
	if err == nil || !strings.Contains(out, say) || strings.Contains(out, "setup: undone") || strings.Contains(out, "setup: done") {
		f.t.Fatalf("setup %s: %v, want a refusal with %q: %s", arg, err, say, out)
	}
}

// state lists what there is under /opt and /etc/apparmor.d, and the profile if it is loaded.
func (f *fakeRoot) state() string {
	f.t.Helper()
	var got []string
	for _, top := range []string{f.opt, f.aa} {
		err := filepath.Walk(top, func(p string, fi os.FileInfo, err error) error {
			if err == nil && p != top {
				got = append(got, strings.TrimPrefix(p, f.dir)+" "+fi.Mode().String())
			}
			return err
		})
		if err != nil {
			f.t.Fatal(err)
		}
	}
	b, err := os.ReadFile(f.lst)
	if err != nil {
		f.t.Fatal(err)
	}
	if strings.Contains(string(b), "cuttle-bwrap") {
		got = append(got, "loaded")
	}
	return strings.Join(got, "\n")
}

func (f *fakeRoot) want(state string) {
	f.t.Helper()
	if got := f.state(); got != state {
		f.t.Fatalf("there is:\n%s\nwant:\n%s", got, state)
	}
}

const installedState = "/opt/cuttle drwxr-xr-x\n/opt/cuttle/libexec drwxr-xr-x\n/opt/cuttle/libexec/cuttle-bwrap -rwxr-x---\n/aa/cuttle-bwrap -rw-r--r--\nloaded"

func TestUbuntuSetupScript(t *testing.T) {
	t.Run("install, refresh, undo", func(t *testing.T) {
		f := newFakeRoot(t)
		// Programs that the caller's PATH puts first aren't run.
		if err := os.Mkdir(f.dir+"/evil", 0o755); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"install", "mv", "id", "stat", "getent", "apparmor_parser"} {
			f.write(f.dir+"/evil/"+n, "#!/bin/sh\necho "+n+" >>"+f.ctl+"/evil\nexit 1\n", 0o755)
		}
		out := f.must("root", "done. Start Cuttle again")
		for _, s := range []string{"the group root (gid 0)", "every account that has gid 0 as its primary group"} {
			if !strings.Contains(out, s) {
				t.Errorf("%q isn't in: %s", s, out)
			}
		}
		f.want(installedState)
		f.write(f.dir+"/bwrap", "newer bwrap", 0o755)
		f.must("0", "the group root (gid 0)")
		f.want(installedState)
		if b, _ := os.ReadFile(f.opt + "/cuttle/libexec/cuttle-bwrap"); string(b) != "newer bwrap" {
			t.Errorf("the copy is %q", b)
		}
		f.write(f.opt+"/cuttle/libexec/cuttle-bwrap.new", "", 0o600)
		f.must("--undo", "setup: undone")
		f.want("")
		f.must("--undo", "setup: undone")
		f.want("")
		if b, err := os.ReadFile(f.ctl + "/evil"); err == nil {
			t.Errorf("ran from the caller's PATH: %s", b)
		}
	})
	t.Run("bad groups", func(t *testing.T) {
		f := newFakeRoot(t)
		f.refuses("", "name a group")
		for _, g := range []string{"GROUP", "-x", "x; touch /opt/PWNED"} {
			f.refuses(g, "there is no group")
		}
		f.want("")
	})
	t.Run("AppArmor doesn't take the profile", func(t *testing.T) {
		f := newFakeRoot(t)
		f.write(f.ctl+"/fail", "", 0o600)
		f.refuses("root", "nothing was installed")
		f.want("")
		// A refresh that fails leaves the old setup as it was.
		os.Remove(f.ctl + "/fail")
		f.must("root", "done.")
		f.write(f.ctl+"/fail", "", 0o600)
		f.refuses("root", "nothing was installed")
		f.want(installedState)
		// So does an undo that can't unload the profile: it must not say that it is undone.
		f.refuses("--undo", "NOT undone")
	})
	t.Run("undo without the profile's file", func(t *testing.T) {
		f := newFakeRoot(t)
		f.must("root", "done.")
		os.Remove(f.aa + "/cuttle-bwrap")
		f.must("--undo", "setup: undone")
		f.want("")
	})
	t.Run("undo leaves other files", func(t *testing.T) {
		f := newFakeRoot(t)
		f.must("root", "done.")
		f.write(f.opt+"/cuttle/mine", "", 0o644)
		f.must("--undo", "/opt/cuttle stays")
		f.want("/opt/cuttle drwxr-xr-x\n/opt/cuttle/mine -rw-r--r--")
	})
	t.Run("directories that can't be trusted", func(t *testing.T) {
		f := newFakeRoot(t)
		f.must("root", "done.")
		// The copy is now behind a link, where undo must not follow.
		if err := os.Rename(f.opt+"/cuttle", f.opt+"/other"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("other", f.opt+"/cuttle"); err != nil {
			t.Fatal(err)
		}
		f.refuses("root", "/opt/cuttle must be a directory that only root can write to")
		f.refuses("--undo", "/opt/cuttle must be a directory that only root can write to")
		if _, err := os.Stat(f.opt + "/other/libexec/cuttle-bwrap"); err != nil {
			t.Error("undo followed the link:", err)
		}
		if strings.Contains(f.state(), "loaded") {
			t.Error("undo left the profile loaded")
		}
		os.Remove(f.opt + "/cuttle")
		f.write(f.opt+"/cuttle", "a file", 0o644)
		f.refuses("root", "/opt/cuttle must be a directory")
		os.Remove(f.opt + "/cuttle")
		chmod(t, f.opt, 0o777)
		f.refuses("root", "/opt must be a directory that only root can write to")
	})
	t.Run("a file that was cut short", func(t *testing.T) {
		f := newFakeRoot(t)
		b, err := os.ReadFile(f.script)
		if err != nil {
			t.Fatal(err)
		}
		// Every line's end, and every byte of the last line but the newline.
		var cuts []string
		for i, c := range b {
			if c == '\n' && i+1 < len(b) || i > len(b)-12 && i < len(b)-1 {
				cuts = append(cuts, fmt.Sprint(i))
			}
		}
		f.write(f.dir+"/cuts.sh", `for n in `+strings.Join(cuts, " ")+`; do head -c $n `+f.script+` >`+f.dir+`/cut.sh; /bin/sh `+f.dir+`/cut.sh "$1" >/dev/null 2>&1; done; exit 0`, 0o644)
		for arg, state := range map[string]string{"root": "", "--undo": installedState} {
			if arg == "--undo" {
				f.must("root", "done.")
			} else {
				f.must("--undo", "undone")
			}
			if out, err := f.run("/bin/sh", f.dir+"/cuts.sh", arg); err != nil {
				t.Fatal(err, out)
			}
			f.want(state)
		}
	})
}
