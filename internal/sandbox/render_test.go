package sandbox

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
)

// headlessShell is the folder that CUTTLE_TEST_SHELL names: in CI the pinned
// browser, as Cuttle's own command installed it. Without it, it is the newest
// headless shell that Playwright installed, or "" when there is none.
func headlessShell() string {
	if dir := os.Getenv("CUTTLE_TEST_SHELL"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	found, _ := filepath.Glob(filepath.Join(home, ".cache/ms-playwright/chromium_headless_shell-*/chrome-headless-shell-linux64"))
	if len(found) == 0 {
		return ""
	}
	return found[len(found)-1]
}

// installBrowser makes a browser's folder, with the launcher, outside the
// Runner's root.
func installBrowser(t *testing.T, src string) string {
	t.Helper()
	dir := filepath.Join(ourDir(t), "browser")
	if out, err := exec.Command("cp", "-r", "--reflink=auto", src, dir).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, BrowserLauncher), []byte(BrowserLauncherText), 0o755); err != nil {
		t.Fatal(err)
	}
	// The copy has the source's modes, and Playwright's folders the umask's.
	if out, err := exec.Command("chmod", "-R", "go-w", dir).CombinedOutput(); err != nil {
		t.Fatalf("chmod: %v %s", err, out)
	}
	return dir
}

// ourDir is a folder that nobody else can write to, whatever the umask. It is
// $HOME for the rest of the test, so what is above it doesn't count: in a user
// namespace /tmp isn't root's.
func ourDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	return dir
}

func skipOrFail(t *testing.T, what string) {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Fatal("in CI this test must run, not skip: " + what)
	}
	t.Skip(what)
}

// rtb is a Runner that can render, with the probe at /probe/probe: Render has
// no tool but naut.
type rtb struct {
	tb
	probe Bind
}

func newRTB(t *testing.T) rtb {
	t.Helper()
	b := newTB(t)
	src := headlessShell()
	if src == "" {
		skipOrFail(t, "no headless shell: set CUTTLE_TEST_SHELL to the folder that cuttle gate-browser install names")
	}
	t.Log("browser:", src)
	b.Browser = installBrowser(t, src)
	if naut := os.Getenv("CUTTLE_TEST_NAUT"); naut != "" {
		b.Tools["naut"] = naut
	} else {
		skipOrFail(t, "CUTTLE_TEST_NAUT is not set")
	}
	bin := b.dir(t, "bin")
	if out, err := exec.Command("cp", b.Tools["probe"], filepath.Join(bin, "probe")).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	return rtb{b, Bind{Src: bin, Dst: "/probe"}}
}

// render runs the probe with args in the Render profile, on a unit if there is
// one.
func (b rtb) render(t *testing.T, unit string, args ...string) string {
	t.Helper()
	sp := Spec{Profile: Render, Argv: append([]string{"/probe/probe"}, args...), ReadOnly: []Bind{b.probe}}
	if unit != "" {
		sp.ReadOnly = append(sp.ReadOnly, Bind{Src: unit, Dst: "/work"})
		sp.Dir = "/work"
	}
	code, err, out := run(t, b, sp)
	if code != 0 || err != nil {
		t.Fatalf("%v: %d %v\n%s", args, code, err, out)
	}
	return out
}

var nautCheck = []string{ToolsDir + "/naut", "check", "--json", "."}

// nautSays reads naut's JSON out of what a run printed.
func nautSays(t *testing.T, out string) (render string, messages []string) {
	t.Helper()
	var res struct {
		Render      string
		Diagnostics []struct{ Severity, Message string }
	}
	_, js, _ := strings.Cut(out, "{")
	if err := json.NewDecoder(strings.NewReader("{" + js)).Decode(&res); err != nil {
		t.Fatalf("naut's answer: %v\n%s", err, out)
	}
	for _, d := range res.Diagnostics {
		if d.Severity == "error" {
			messages = append(messages, d.Message)
		}
	}
	return res.Render, messages
}

func TestBrowserLauncherText(t *testing.T) {
	const want = `#!/bin/sh
for a; do
	shift
	t=${a#"${a%%[![:space:]]*}"}
	t=${t%"${t##*[![:space:]]}"}
	case $t in
	-enable-unsafe-swiftshader | -enable-unsafe-swiftshader=* | --enable-unsafe-swiftshader | --enable-unsafe-swiftshader=*) ;;
	*) set -- "$@" "$a" ;;
	esac
done
exec /opt/cuttle/browser/chrome-headless-shell --gpu-sandbox-start-early "$@"
`
	if BrowserLauncherText != want {
		t.Errorf("the launcher is\n%s", BrowserLauncherText)
	}
}

// The launcher takes one flag of naut's out, and passes on all else.
func TestBrowserLauncherArguments(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "chrome-headless-shell"), []byte("#!/bin/sh\nprintf '%s\\0' \"$@\"\n"), 0o755)
	launch := filepath.Join(dir, BrowserLauncher)
	os.WriteFile(launch, []byte(strings.Replace(BrowserLauncherText, BrowserDir, dir, 1)), 0o755)
	const flag = "--enable-unsafe-swiftshader"
	keep := []string{"--headless=new", "", "a b", "*", "$HOME", "--x=" + flag, flag + "2", "two\nlines", "-e", "", "it's", `\n`, "  a  b \n", " ", "\n", " " + flag + "2 ", "x " + flag, "\u00a0" + flag, flag + " =1", "--", "about:blank"}
	given := []string{flag, flag + "=1", flag[1:]}
	for i, a := range keep {
		given = append(given, a)
		if i%3 == 0 {
			given = append(given, flag, flag+"=", flag[1:]+"=x y", " "+flag, "\t\n\v\f\r "+flag+" \n", flag+" ", " "+flag+"=1 ")
		}
	}
	for _, c := range []struct{ given, want []string }{{given, keep}, {nil, nil}, {[]string{flag}, nil}} {
		c2 := exec.Command(launch, c.given...)
		c2.Dir = "/" // where a * would find something
		out, err := c2.Output()
		got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		if want := append([]string{"--gpu-sandbox-start-early"}, c.want...); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %v\n%q\nwant\n%q", c.given, err, got, want)
		}
	}
}

// What a Spec and a Bwrap may not say. No browser is started, so a folder with
// only the launcher will do.
func TestRenderRefusals(t *testing.T) {
	b := newTB(t)
	above := ourDir(t)
	dir := filepath.Join(above, "browser")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(dir, BrowserLauncher)
	write := func(text string) {
		t.Helper()
		os.Remove(launcher)
		if err := os.WriteFile(launcher, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(BrowserLauncherText)
	refused := func(what, why string, b *Bwrap, sp Spec) {
		t.Helper()
		if sp.Argv == nil {
			sp.Argv = []string{"/bin/true"}
		}
		h, err := b.Start(context.Background(), sp)
		if err == nil {
			h.Wait()
			t.Errorf("%s: started", what)
		} else if !strings.Contains(err.Error(), why) {
			t.Errorf("%s: want %q: %v", what, why, err)
		}
	}
	refused("no browser", "needs a browser", b.Bwrap, Spec{Profile: Render})

	with := func(change func(*Bwrap)) *Bwrap {
		x := testBwrap(b.root)
		x.Browser = dir
		if change != nil {
			change(x)
		}
		return x
	}
	ok := with(nil)
	if code, err, out := run(t, ok, Spec{Profile: Render, Argv: []string{"/bin/true"}}); code != 0 || err != nil {
		t.Fatalf("the refusals prove nothing: %d %v %s", code, err, out)
	}
	tree := b.dir(t, "tree")
	refused("a bind of a root", "not under a sandbox root", ok, Spec{Profile: Render, ReadOnly: []Bind{{Src: b.root, Dst: "/work"}}})
	refused("a bind of a root in a root", "no whole root", with(func(x *Bwrap) { x.Roots = append(x.Roots, tree) }), Spec{Profile: Render, ReadOnly: []Bind{{Src: tree, Dst: "/work"}}})
	refused("a bind of a tool", "binds no tool", ok, Spec{Profile: Render, ReadOnly: []Bind{{Src: ok.Tools["probe"], Dst: "/work"}}})
	refused("a writable bind", "no writable bind", ok, Spec{Profile: Render, ReadWrite: []Bind{{Src: tree, Dst: "/work"}}})
	refused("a forward", "no forward", ok, Spec{Profile: Render, Forwards: []Forward{{Dir: In, Port: 80, Socket: "/x/y"}}})
	for _, v := range []string{"", "none", BrowserDir + "/chrome-headless-shell"} {
		refused("NAUT_BROWSER="+v, "NAUT_BROWSER", ok, Spec{Profile: Render, Env: map[string]string{"NAUT_BROWSER": v}})
	}
	for _, p := range []Profile{Agent, Gate, Twin, Render} {
		refused(string(p)+": a bind of the browser", "the browser's folder", ok, Spec{Profile: p, ReadOnly: []Bind{{Src: dir, Dst: "/b"}}})
		refused(string(p)+": a bind in the browser", "the browser's folder", ok, Spec{Profile: p, ReadOnly: []Bind{{Src: launcher, Dst: "/b"}}})
		refused(string(p)+": a bind at the browser's place", "reserved", ok, Spec{Profile: p, ReadOnly: []Bind{{Src: tree, Dst: BrowserDir}}})
	}
	refused("the browser as a tool", "the browser's folder", with(func(x *Bwrap) { x.Tools["b"] = launcher }), Spec{Profile: Agent})
	refused("a root that holds the browser", "the browser's folder", with(func(x *Bwrap) { x.Roots = []string{filepath.Dir(dir)} }), Spec{Profile: Agent})
	link := filepath.Join(b.root, "link")
	os.Symlink(dir, link)
	refused("the browser through a link", "symlink", with(func(x *Bwrap) { x.Browser = link }), Spec{Profile: Agent})

	// Who can write there. Checked at every start, so one Runner sees it all.
	other := filepath.Join(dir, "locales")
	os.Mkdir(other, 0o755)
	page := filepath.Join(other, "en.pak")
	os.WriteFile(page, nil, 0o644)
	for _, c := range []struct {
		path string
		mode os.FileMode
	}{{above, 0o775}, {above, 0o757}, {dir, 0o775}, {other, 0o777}, {other, 0o777 | os.ModeSticky}, {page, 0o664}, {page, 0o646}, {launcher, 0o775}} {
		fi, err := os.Stat(c.path)
		if err != nil {
			t.Fatal(err)
		}
		os.Chmod(c.path, c.mode)
		refused(fmt.Sprintf("%s with the mode %o", c.path, c.mode), "chmod go-w "+c.path, ok, Spec{Profile: Render})
		os.Chmod(c.path, fi.Mode())
	}
	os.Symlink("en.pak", filepath.Join(other, "link"))
	refused("a link in the folder", "neither a file nor a folder", ok, Spec{Profile: Render})
	os.Remove(filepath.Join(other, "link"))
	if code, err, out := run(t, ok, Spec{Profile: Render, Argv: []string{"/bin/true"}}); code != 0 || err != nil {
		t.Fatalf("not as it was before: %d %v %s", code, err, out)
	}

	// A folder that every profile would show.
	for _, p := range []string{"/usr", "/usr/share/doc", "/etc", "/etc/ssl/certs"} {
		refused("the browser in "+p, "every sandbox gets", with(func(x *Bwrap) { x.Browser = p }), Spec{Profile: Agent})
	}
	helperDir := filepath.Join(above, "helper")
	os.Mkdir(helperDir, 0o755)
	self, _ := os.Executable()
	if err := os.Link(self, filepath.Join(helperDir, "cuttle")); err != nil {
		if out, err := exec.Command("cp", self, filepath.Join(helperDir, "cuttle")).CombinedOutput(); err != nil {
			t.Fatalf("cp: %v %s", err, out)
		}
	}
	refused("the helper in the browser's folder", "every sandbox gets", with(func(x *Bwrap) { x.Browser, x.Helper = helperDir, filepath.Join(helperDir, "cuttle") }), Spec{Profile: Agent})
	home := filepath.Join(above, "home")
	os.MkdirAll(filepath.Join(home, "user"), 0o755)
	t.Setenv("HOME", filepath.Join(home, "user"))
	for _, p := range []string{filepath.Join(home, "user"), home} {
		refused("the browser's folder "+p, "is $HOME or holds it", with(func(x *Bwrap) { x.Browser = p }), Spec{Profile: Agent})
	}
	t.Setenv("HOME", above)

	write(BrowserLauncherText + "\n")
	refused("a longer launcher", "isn't this Cuttle's", ok, Spec{Profile: Render})
	write(strings.Replace(BrowserLauncherText, "--gpu-sandbox-start-early", "--no-sandbox", 1))
	refused("another launcher", "isn't this Cuttle's", ok, Spec{Profile: Render})
	os.Rename(launcher, filepath.Join(dir, "real"))
	refused("no launcher", BrowserLauncher, ok, Spec{Profile: Render})
	write(BrowserLauncherText)
	os.Rename(launcher, filepath.Join(dir, "real"))
	os.Symlink("real", launcher)
	refused("the launcher as a link", BrowserLauncher, ok, Spec{Profile: Render})
	// The check of the whole folder refuses that first. The launcher's own must too.
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := checkLauncher(f); !errors.Is(err, unix.ELOOP) {
		t.Errorf("the launcher as a link: %v", err)
	}
}

// Everything that Render shows of the machine: a page can print any of it. What
// is new here must be named here.
func TestWhatRenderBinds(t *testing.T) {
	b := newTB(t)
	b.Browser = filepath.Join(ourDir(t), "browser")
	if err := os.Mkdir(b.Browser, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b.Browser, BrowserLauncher), []byte(BrowserLauncherText), 0o755); err != nil {
		t.Fatal(err)
	}
	b.Tools["naut"] = b.Tools["probe"]
	unit := b.dir(t, "export/units/u")
	b.dir(t, "export/units/another")
	code, err, out := run(t, b, Spec{Profile: Render, Dir: "/work", Argv: []string{"/bin/cat", "/proc/self/mountinfo"}, ReadOnly: []Bind{{Src: unit, Dst: "/work"}}})
	if code != 0 || err != nil {
		t.Fatalf("%d %v %s", code, err, out)
	}
	from := map[string]string{ // the files of ours, and what each shows
		"/work": unit, BrowserDir: b.Browser, ToolsDir + "/naut": b.Tools["naut"], helperPath: b.helper,
	}
	system := []string{"/", "/usr", "/usr/local", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32", "/proc", "/dev", "/dev/pts", "/dev/shm",
		"/dev/null", "/dev/zero", "/dev/full", "/dev/random", "/dev/urandom", "/dev/tty", "/tmp", SandboxHome,
		"/etc/ld.so.cache", "/etc/ld.so.conf", "/etc/ld.so.conf.d", "/etc/nsswitch.conf", "/etc/localtime", "/etc/alternatives", "/etc/ssl/certs", "/etc/ca-certificates",
		"/etc/passwd", "/etc/group", "/etc/hosts"}
	seen := map[string]bool{}
	for l := range strings.Lines(out) {
		f := strings.Fields(l) // id, parent, device, root in its file system, place, ...
		if len(f) < 6 {
			t.Fatalf("mountinfo: %q", l)
		}
		root, at := f[3], f[4]
		seen[at] = true
		src, ours := from[at]
		switch {
		case ours && !strings.HasSuffix(src, strings.TrimSuffix(root, "/")):
			t.Errorf("%s shows %s, want %s", at, root, src)
		case ours, slices.Contains(system, at):
		case strings.HasPrefix(at, "/usr/"): // what the machine itself mounts there
		case strings.HasPrefix(at, "/proc/"): // the masks: TestRenderShowsWithChrome
		default:
			t.Errorf("the render profile shows %s, from %s", at, root)
		}
	}
	for at := range from {
		if !seen[at] {
			t.Errorf("%s isn't there", at)
		}
	}
}

// Which folders above a path count, and that all at fault are named at once.
func TestCheckParents(t *testing.T) {
	top := ourDir(t)
	home := filepath.Join(top, "home")
	p := filepath.Join(home, "a", "b", "c", "browser")
	mk := func(d string) {
		t.Helper()
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mk(filepath.Join(home, "a", "b"))
	for _, d := range []string{home, home + "/a", home + "/a/b"} {
		os.Chmod(d, 0o755)
	}
	t.Setenv("HOME", home)
	if err := CheckParents(p); err != nil {
		t.Errorf("nobody else can write, and c isn't there yet: %v", err)
	}
	os.Chmod(home, 0o775)
	os.Chmod(home+"/a", 0o775)
	os.Chmod(home+"/a/b", 0o777|os.ModeSticky) // as /tmp
	err := CheckParents(p)
	var open *OthersCanWriteError
	if !errors.As(err, &open) || !slices.Equal(open.Paths, []string{home + "/a", home}) || !strings.HasSuffix(err.Error(), "chmod go-w "+home+"/a "+home) {
		t.Errorf("got %v", err)
	}
	os.Chmod(home, 0o755)
	os.Chmod(home+"/a", 0o755)
	os.Chmod(top, 0o777)
	if err := CheckParents(p); err != nil {
		t.Errorf("above the home folder: %v", err)
	}
	// The command survives the shell with any path.
	odd := filepath.Join(home, "it's a $(home)")
	mk(odd)
	os.Chmod(odd, 0o777)
	err = CheckParents(odd + "/browser")
	if _, cmd, ok := strings.Cut(fmt.Sprint(err), "with: "); !ok || exec.Command("sh", "-c", cmd).Run() != nil {
		t.Errorf("the command for an odd path: %v", err)
	}
	if err := CheckParents(odd + "/browser"); err != nil {
		t.Errorf("the command didn't help: %v", err)
	}
	t.Setenv("HOME", home+"/a/b")
	open = nil
	err = CheckParents(home + "/x")
	// In a user namespace it can get as far as /tmp, which looks like a stranger's.
	if errors.As(err, &open) && !slices.Equal(open.Paths, []string{top}) || err == nil || open == nil && !strings.Contains(err.Error(), "belongs to another user") {
		t.Errorf("outside the home folder all of them count: %v", err)
	}
	t.Setenv("HOME", home)
	os.WriteFile(home+"/file", nil, 0o644)
	if err := CheckParents(home + "/file/x"); err == nil || !strings.HasSuffix(err.Error(), "/file is not a folder") {
		t.Errorf("a file above it: %v", err)
	}
	if !trustedOwner(1000, 1000) || !trustedOwner(0, 1000) || trustedOwner(1001, 1000) || trustedOwner(1000, 0) {
		t.Error("the owner may be this user or root, and nobody else")
	}
}

// A folder of another user is refused, whatever its mode. The test can't make
// one, so it asks as another user about its own.
func TestBrowserOfAnotherUser(t *testing.T) {
	us := uint32(os.Getuid())
	if us == 0 {
		skipOrFail(t, "root's folders are fine for everybody")
	}
	home := ourDir(t) // the only folder that counts for a path right in it
	for _, mode := range []fs.FileMode{0o755, 0o777 | fs.ModeSticky} {
		if err := os.Chmod(home, mode); err != nil {
			t.Fatal(err)
		}
		if err := checkParents(home+"/browser", us); err != nil {
			t.Errorf("%v, our own: %v", mode, err)
		}
		if err := checkParents(home+"/browser", us+1); err == nil || err.Error() != home+" belongs to another user" {
			t.Errorf("%v, another user's: %v", mode, err)
		}
	}
	os.Chmod(home, 0o755)
	dir, err := os.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := checkTree(dir, "/b", us); err != nil {
		t.Errorf("our own browser: %v", err)
	}
	if err := checkTree(dir, "/b", us+1); err == nil || err.Error() != "/b belongs to another user" {
		t.Errorf("another user's browser: %v", err)
	}
}

// The filter, from inside a nested user and network namespace with every
// capability there. An "ok", ENOTTY or the like is a control: the probe's call
// works when no rule is in the way.
func TestRenderFilterWithChrome(t *testing.T) {
	b := newRTB(t)
	got := map[string]string{}
	out := b.render(t, "", "nested", "doors")
	for l := range strings.Lines(out) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		got[k] = v
	}
	want := map[string]string{"caps": "true", "467": "ENOSYS", "500": "ENOSYS", "1000": "ENOSYS", "clone3": "ENOSYS", "chroot": "ok",
		"unshare time": "EPERM", "unshare mnt high": "EPERM", "unshare net": "ok", "clone net": "ok", "clone pid": "ok",
		"mount": "EPERM", "umount": "EPERM", "open_tree": "EPERM", "setns": "EPERM", "ioctl 0x8c00": "ENOTTY"}
	all := func(v, prefix string, names ...string) {
		for _, n := range names {
			want[prefix+" "+n] = v
		}
	}
	all("EPERM", "unshare", "mnt", "ipc", "uts", "cgroup")
	all("EPERM", "clone", "mnt", "ipc", "uts", "cgroup")
	all("ok", "socket", "unix", "unix dgram", "tcp", "tcp 6")
	all("EPERM", "socket", "udp", "raw", "sctp", "mptcp", "smc", "udp high", "mptcp high")
	all("EAFNOSUPPORT", "socket", "inet6", "netlink", "packet", "alg", "netlink high")
	all("ok", "socketpair", "unix")
	all("EAFNOSUPPORT", "socketpair", "inet", "inet6", "netlink", "packet")
	all("EPERM", "ioctl", "0x8900", "SIOCGIFNAME", "SIOCGIFFLAGS", "SIOCBRADDBR", "0x89ff", "SIOCGIFNAME high", "0x8a00", "SIOCGIWNAME", "0x8bff")
	all("ok", "ioctl", "FIONREAD")
	all("ok", "set", "SO_REUSEADDR", "SO_KEEPALIVE", "SO_RCVBUF", "TCP_NODELAY", "TCP_KEEPIDLE", "TCP_KEEPINTVL", "TCP_KEEPCNT")
	all("EPERM", "set", "SO_MARK", "SO_PRIORITY", "SO_ATTACH_FILTER", "SO_RCVBUFFORCE", "IP_TRANSPARENT", "IP_XFRM_POLICY", "iptables",
		"TCP_REPAIR", "TCP_ULP", "TCP_MD5SIG", "TCP_CORK", "UDP_ENCAP", "TCP_CORK high")
	all("ok", "get", "SO_ERROR", "SO_RCVBUF")
	all("EPERM", "get", "SO_PEERCRED", "SO_TYPE", "iptables", "IP_TTL", "TCP_INFO", "TCP_CONGESTION", "SO_TYPE high")
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if got[k] != want[k] {
			t.Errorf("%s: %q, want %q", k, got[k], want[k])
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s=%s: not in this test's list", k, got[k])
		}
	}
}

// The rule that empties /proc, on a made-up listing: an entry nobody named is
// emptied, whatever machine the test runs on.
func TestProcMasks(t *testing.T) {
	proc := t.TempDir()
	for _, d := range []string{"1", "4321", "asound", "sys"} {
		os.Mkdir(filepath.Join(proc, d), 0o755)
	}
	os.WriteFile(filepath.Join(proc, "version"), nil, 0o644)
	os.WriteFile(filepath.Join(proc, "newthing"), nil, 0o644)
	for l, to := range map[string]string{"self": "4321", "thread-self": "4321/task/4321", "net": "self/net", "device-tree": "/sys/firmware/devicetree/base"} {
		os.Symlink(to, filepath.Join(proc, l))
	}
	const want = "--tmpfs /proc/asound --remount-ro /proc/asound --ro-bind /e /proc/newthing --tmpfs /proc/sys --remount-ro /proc/sys --ro-bind /e /proc/version"
	if a, err := procMasks(proc, "/e", nil); err != nil || strings.Join(a, " ") != want {
		t.Errorf("%v\n got %s\nwant %s", err, strings.Join(a, " "), want)
	}
	if a, err := procMasks(proc, "/e", []string{"version"}); err != nil || strings.Contains(strings.Join(a, " "), "version") {
		t.Errorf("a shown entry was emptied: %v %v", a, err)
	}
	for _, to := range []string{"bus/usb", "/etc/passwd"} {
		os.Remove(filepath.Join(proc, "odd"))
		os.Symlink(to, filepath.Join(proc, "odd"))
		if _, err := procMasks(proc, "/e", nil); err == nil {
			t.Errorf("a link to %s, which can't be covered, was let through", to)
		}
	}
	if len(procShown) != 0 {
		t.Errorf("a page can print what is in %v: say what each shows, and change this test", procShown)
	}
}

// All that a page could import and print: the whole list of what is mounted,
// the environment, and nothing in /proc but the processes' folders.
func TestRenderShowsWithChrome(t *testing.T) {
	b := newRTB(t)
	want := map[string]bool{"/": true, "/proc": true, "/usr": true, "/usr/local": true, "/probe": true, "/work": true,
		"/tmp": true, SandboxHome: true, helperPath: true, ToolsDir + "/naut": true, BrowserDir: true,
		"/etc/passwd": true, "/etc/group": true, "/etc/hosts": true}
	for _, f := range etcFiles {
		want["/etc/"+f] = true
	}
	for _, d := range rootDirs {
		if fi, err := os.Lstat(d); err == nil && fi.IsDir() {
			want[d] = true
		}
	}
	unit := b.dir(t, "unit")
	mounts := b.render(t, unit, "mounts")
	if !strings.Contains(mounts, "/usr/local\n") {
		t.Error("/usr/local is the machine's own")
	}
	for l := range strings.Lines(mounts) {
		m := strings.TrimSpace(l)
		if !want[m] && m != "/dev" && !strings.HasPrefix(m, "/dev/") && !strings.HasPrefix(m, "/proc/") {
			t.Errorf("mounted: %s", m)
		}
	}
	for l := range strings.Lines(b.render(t, unit, "writable")) {
		if m := strings.TrimSpace(strings.TrimPrefix(l, "writable ")); m != "/tmp" && m != SandboxHome && m != "/dev/shm" {
			t.Errorf("writable: %s", m)
		}
	}
	const env = "CUTTLE_SBX_PROBE HOME LANG NAUT_BROWSER PATH PWD TMPDIR USER"
	var names []string
	for l := range strings.Lines(b.render(t, "", "environ")) {
		if n, v, ok := strings.Cut(strings.TrimSpace(l), "="); ok {
			names = append(names, n)
			if n == "NAUT_BROWSER" && v != BrowserDir+"/"+BrowserLauncher {
				t.Errorf("NAUT_BROWSER is %q", v)
			}
		}
	}
	slices.Sort(names)
	if strings.Join(names, " ") != env {
		t.Errorf("the environment has %v, want %s", names, env)
	}
	for l := range strings.Lines(b.render(t, "", "read", "/proc/self/net/dev")) {
		if n, _, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(n) != "lo" {
			t.Errorf("a network beside lo: %s", l)
		}
	}
	checkSweep(t, b.render(t, "", "proc-sweep"))
	sys := b.render(t, "", "nested", "try-write", "/proc/sys/net/core/somaxconn", "/proc/sys/net/ipv4/ip_forward", "/proc/sys/user/max_user_namespaces", "/proc/sys/new", "/usr/local/x")
	if strings.Count(sys, "=ENOENT\n") != 3 || strings.Count(sys, "=EROFS\n") != 2 {
		t.Errorf("/proc/sys and /usr/local aren't empty and read-only:\n%s", sys)
	}
	if out := b.render(t, "", "read", "/proc/self/oom_score_adj"); out != "1000" && out != "1000\n" {
		t.Errorf("oom_score_adj is %q", out)
	}
}

func checkSweep(t *testing.T, out string) {
	t.Helper()
	swept := false
	for l := range strings.Lines(out) {
		what, which, _ := strings.Cut(strings.TrimSpace(l), " ")
		switch what {
		case "release":
			t.Errorf("%s holds the kernel's release", which)
		case "shown":
			t.Errorf("%s isn't empty", which)
		case "endless":
			// A process's memory and its map: no text of the kernel's.
			if which != "mem" && which != "pagemap" {
				t.Errorf("a file that never ends: %s", which)
			}
		case "swept":
			swept = true
			t.Log(l)
		}
	}
	if !swept {
		t.Errorf("no sweep:\n%s", out)
	}
}

// Every kind of process that Chrome runs has the walls of the table.
func TestRenderRealNautProcessKindsWithChrome(t *testing.T) {
	b := newRTB(t)
	// The page says whether it got WebGL.
	unit := hmiUnit(t, b.dir(t, "unit"), "const c = (k) => !!document.createElement('canvas').getContext(k); throw new Error('webgl ' + c('webgl') + ' ' + c('webgl2') + ' 2d ' + c('2d'));")
	out := b.render(t, unit, append([]string{"render-watch"}, nautCheck...)...)
	render, errs := nautSays(t, out)
	if render != "done" || !strings.Contains(strings.Join(errs, "\n"), "throws: Error: webgl false false 2d true") {
		t.Errorf("render %q, want done and a page without WebGL: %q", render, errs)
	}
	if _, err := ReadWalls(out); err != nil {
		t.Error(err)
	}
	// Chrome lowers the score of some of its own, but not the browser's.
	if !strings.Contains(out, "kind=browser "+chromeWalls["browser"]+" oom=1000\n") {
		t.Error("the browser's oom_score_adj isn't 1000")
	}
	checkSweep(t, out)
	if t.Failed() {
		t.Log(out)
	}
}

// What our own flag is for: with naut's for WebGL in software let through, ours
// alone keeps WebGL off. Without either a page would get it, which shows that this
// test could see one.
func TestRenderRealNautNoWebGLWithChrome(t *testing.T) {
	b := newRTB(t)
	unit := hmiUnit(t, b.dir(t, "unit"), "const c = (k) => !!document.createElement('canvas').getContext(k); throw new Error('webgl ' + c('webgl') + ' ' + c('webgl2'));")
	chrome := filepath.Join(b.Browser, "chrome-headless-shell")
	if err := os.Rename(chrome, chrome+"-real"); err != nil {
		t.Fatal(err)
	}
	for ours, want := range map[string]string{"$1": "webgl false false", "": "webgl true true"} {
		script := "#!/bin/sh\n[ \"$1\" = --gpu-sandbox-start-early ] || exit 1\nours=" + ours + "\nshift\n" +
			"exec " + BrowserDir + "/chrome-headless-shell-real $ours --enable-unsafe-swiftshader \"$@\"\n"
		if err := os.WriteFile(chrome, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		render, errs := nautSays(t, b.render(t, unit, append([]string{"render-watch"}, nautCheck...)...))
		if render != "done" || !strings.Contains(strings.Join(errs, "\n"), "throws: Error: "+want) {
			t.Errorf("our flag %q: render %q, want done and %s: %q", ours, render, want, errs)
		}
	}
}

// What a page's own script reaches: naut's server, and nothing else. The page
// is told the address of Chrome's DevTools, which it would have to find, and is
// refused all the same. naut has a block of its own for other addresses, which
// is lifted here: what refuses then is ours. The test itself listens on the
// machine's own 127.0.0.1, which a page would reach if the network were shared.
func TestRenderRealNautReachWithChrome(t *testing.T) {
	b := newRTB(t)
	var asked atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
	}))
	defer host.Close()
	if resp, err := http.Get(host.URL); err != nil || asked.Swap(0) != 1 {
		t.Fatalf("the control: %v", err)
	} else {
		resp.Body.Close()
	}
	unit := hmiUnit(t, b.dir(t, "unit"), `
  const { real, held } = window;
  const t = (p) => Promise.race([p.then((r) => 'REACHED ' + r, () => 'no'), new Promise((r) => real(() => r('no'), 3000))]);
  onMount(async () => {
    const out = [], say = (k, v) => out.push(k + '=' + v);
    say('naut', await t(fetch('/api/meta').then((r) => r.status)));
    const [port, path] = (await (await fetch('http://`+tellAddr+`/')).text()).split('\n');
    say('told', port > 0 && path.startsWith('/devtools/browser/'));
    const dev = '127.0.0.1:' + port;
    say('json', await t(fetch('http://' + dev + '/json/version').then((r) => r.text())));
    say('new', await t(fetch('http://' + dev + '/json/new?file:///etc/passwd', { method: 'PUT' }).then((r) => r.status)));
    say('ws', await t(new Promise((ok, no) => { const w = new WebSocket('ws://' + dev + path); w.onopen = ok; w.onerror = no })));
    say('file', await t(fetch('file:///etc/passwd').then((r) => r.text())));
    say('host', await t(fetch('`+host.URL+`/').then((r) => r.status)));
    say('net', await t(fetch('http://1.1.1.1/', { mode: 'no-cors' }).then((r) => r.type)));
    say('dns', await t(fetch('http://example.com/', { mode: 'no-cors' }).then((r) => r.type)));
    // The same from a window that the page opens: one that goes there, one that asks.
    const there = window.open('`+host.URL+`/popup'), asks = window.open('about:blank');
    say('windows', !!there && !!asks);
    say('popup', await t(asks.fetch('`+host.URL+`/').then((r) => r.status)));
    await new Promise((r) => real(r, 1000)); // for the one that goes there
    console.error(new Error('reach ' + out.join(' ') + ' end'));
    window.ended = true;
    for (const f of held) f();
  });
`)
	// naut looks at a page 1.5 s after it has loaded. This holds that timer until
	// the page has tried everything.
	html := filepath.Join(unit, "hmi/src/app.html")
	page, err := os.ReadFile(html)
	if err != nil {
		t.Fatal(err)
	}
	const hold = "<head><script>window.real = window.setTimeout.bind(window); window.held = [];" +
		"window.setTimeout = (f, ms) => ms === 1500 && !window.ended ? held.push(f) : real(f, ms)</script>"
	if err := os.WriteFile(html, []byte(strings.Replace(string(page), "<head>", hold, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	out := b.render(t, unit, "render-watch", ToolsDir+"/naut", "check", "--json", "--render-external", ".")
	render, errs := nautSays(t, out)
	const want = "reach naut=REACHED 200 told=true json=no new=no ws=no file=no host=no net=no dns=no windows=true popup=no end"
	if render == "" || !strings.Contains(strings.Join(errs, "\n"), want) {
		t.Errorf("render %q, want %q in %q\n%s", render, want, errs, out)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("the machine's own 127.0.0.1 was asked %d times", n)
	}
}

// The other profiles never get the browser: its folder isn't there, and one
// that is bound in and named doesn't start. The same browser renders in Render.
func TestRenderRealNautOnlyThereWithChrome(t *testing.T) {
	b := newRTB(t)
	unit := hmiUnit(t, b.dir(t, "unit"), "")
	if render, errs := nautSays(t, b.render(t, unit, append([]string{"render-watch"}, nautCheck...)...)); render != "done" || len(errs) != 0 {
		t.Errorf("control: render %q %q", render, errs)
	}
	forced := testBwrap(b.root)
	forced.Tools["naut"] = b.Tools["naut"]
	forced.Tools["shell"] = b.Browser
	for _, p := range []Profile{Agent, Gate, Twin} {
		if code, _, out := run(t, b, Spec{Profile: p, Argv: []string{"/bin/ls", BrowserDir}}); code == 0 {
			t.Errorf("%s: the browser is there: %s", p, out)
		}
		_, _, out := run(t, forced, Spec{Profile: p, Argv: append([]string{"/usr/bin/env", "NAUT_BROWSER=" + ToolsDir + "/shell/chrome-headless-shell"}, nautCheck...),
			ReadOnly: []Bind{{Src: unit, Dst: "/work"}}, Dir: "/work", Limits: defaultLimits[Agent]})
		if render, _ := nautSays(t, out); render != "no-browser" || strings.Contains(out, "no Chrome, Chromium or Edge") {
			t.Errorf("%s: a browser that is bound in and named: render %q, want no-browser because it didn't start:\n%s", p, render, out)
		}
	}
}

// The walls rest on naut not asking Chrome to drop its own.
func TestRealNautKeepsChromesSandbox(t *testing.T) {
	src := os.Getenv("CUTTLE_TEST_NAUT_SRC")
	if src == "" {
		skipOrFail(t, "CUTTLE_TEST_NAUT_SRC is not set")
	}
	files := 0
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		files++
		b, err := os.ReadFile(p)
		if strings.Contains(string(b), "no-sandbox") {
			t.Errorf("%s has no-sandbox", p)
		}
		return err
	})
	if err != nil || files < 100 {
		t.Errorf("%d files read: %v", files, err)
	}
}

// A real unit with four screens. The one that draws in 3D gets no WebGL and
// says so; the others must be clean.
func TestRenderRealNautLiftStationWithChrome(t *testing.T) {
	src := os.Getenv("CUTTLE_TEST_NAUT_SRC")
	if src == "" {
		skipOrFail(t, "CUTTLE_TEST_NAUT_SRC is not set")
	}
	b := newRTB(t)
	unit := filepath.Join(b.root, "lift")
	if out, err := exec.Command("cp", "-r", filepath.Join(src, "examples", "lift-station"), unit).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	render, errs := nautSays(t, b.render(t, unit, append([]string{"render-watch"}, nautCheck...)...))
	webgl := 0
	for _, e := range errs {
		if strings.Contains(e, "screen /3d ") {
			webgl++
		} else {
			t.Errorf("%s", e)
		}
	}
	if render != "done" || !strings.Contains(strings.Join(errs, "\n"), "Error creating WebGL context") || webgl == 0 {
		t.Errorf("render %q, want done and only /3d without WebGL: %q", render, errs)
	}
}

// Two rules that a call from a sandbox can't show, so this looks for their
// numbers in the filters. Only Render may chroot: without a namespace of its own
// the kernel refuses that anyway. And Render refuses every call from the list's
// end up: a kernel without those calls gives the same answer.
func TestRenderFilterText(t *testing.T) {
	for _, p := range []Profile{Agent, Gate, Twin, Render} {
		prog, err := seccompProgram(p)
		if err != nil {
			t.Fatal(err)
		}
		denied, ceiling := false, false
		for ; len(prog) >= 8; prog = prog[8:] {
			code, k := binary.NativeEndian.Uint16(prog), binary.NativeEndian.Uint32(prog[4:])
			denied = denied || code == unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K && k == unix.SYS_CHROOT
			ceiling = ceiling || code == unix.BPF_JMP|unix.BPF_JGE|unix.BPF_K && k == renderCeiling
		}
		if denied != (p != Render) {
			t.Errorf("%s: a rule for chroot: %v", p, denied)
		}
		if ceiling != (p == Render) {
			t.Errorf("%s: a rule for every call from %d up: %v", p, renderCeiling, ceiling)
		}
	}
}

// A page can read the environment and the working directory of the sandbox's
// first process, bubblewrap: the folder that Cuttle was started in isn't there.
func TestTheStartersFolderIsNotShown(t *testing.T) {
	b := newTB(t)
	dir := filepath.Join(ourDir(t), "browser")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, BrowserLauncher), []byte(BrowserLauncherText), 0o755); err != nil {
		t.Fatal(err)
	}
	b.Browser = dir
	from := b.dir(t, "started-from-here")
	t.Chdir(from)
	if env := outerEnv(); !slices.Contains(env, "PWD=/") {
		t.Errorf("bubblewrap's environment: %v", env)
	}
	for _, p := range []Profile{Agent, Gate, Twin, Render} {
		code, err, out := run(t, b, Spec{Profile: p, Argv: []string{"/bin/sh", "-c", "tr '\\0' '\\n' < /proc/1/environ && echo read; readlink /proc/1/cwd; true"}})
		if code != 0 || err != nil || !strings.Contains(out, "read") {
			t.Fatalf("%s: %d %v %s", p, code, err, out)
		}
		if strings.Contains(out, from) || !strings.Contains(out, "PWD=/\n") {
			t.Errorf("%s: shows where Cuttle was started: %s", p, out)
		}
	}
}

// The command names exactly the paths at fault, or there is none; and what is
// said about them has nothing in it that a terminal would obey.
func TestOthersCanWriteCommand(t *testing.T) {
	for p, want := range map[string]string{
		"/h/a":          "chmod go-w /ok /h/a",
		"/h/my  docs/a": "chmod go-w /ok '/h/my  docs/a'",
		"/h/ä":          "chmod go-w /ok '/h/ä'",
		"/h/\x1b[2J":    "",
		"/h/a\tb":       "",
		"/h/a\nb":       "",
		"/h/\u202ea":    "",
		"/h/\xff":       "",
	} {
		e := &OthersCanWriteError{Paths: []string{"/ok", p}}
		if got := e.Command(); got != want {
			t.Errorf("%q: %q, want %q", p, got, want)
		}
		if s := e.Error(); printable(s) != s || !strings.Contains(s, "others can write to /ok and /h/") || !strings.Contains(s, "chmod go-w") {
			t.Errorf("%q: %q", p, s)
		}
	}
}

// bubblewrap is started in /, and what was given relative to Cuttle's own
// folder is still found.
func TestRelativeHostPaths(t *testing.T) {
	b := newTB(t)
	real, err := findBwrap() // on Ubuntu with its limit only this one works
	if err != nil {
		t.Fatal(err)
	}
	dir := b.dir(t, "here")
	if err := os.WriteFile(filepath.Join(dir, "wrap"), []byte("#!/bin/sh\necho wrapped\nexec "+real+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	b.dir(t, "here/tmp")
	t.Chdir(dir)
	t.Setenv("TMPDIR", "tmp")
	b.Bwrap.Bwrap = "./wrap"
	code, err, out := run(t, b, Spec{Profile: Gate, Argv: []string{"/bin/cat", "/etc/passwd"}})
	if code != 0 || err != nil || !strings.HasPrefix(out, "wrapped\n") || !strings.Contains(out, SandboxHome) {
		t.Errorf("%d %v %s", code, err, out)
	}
	if left, _ := os.ReadDir("tmp"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}
