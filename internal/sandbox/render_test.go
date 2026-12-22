package sandbox

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// headlessShell is the folder of the newest headless shell that Playwright
// installed; "" when there is none.
func headlessShell() string {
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
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "browser")
	if out, err := exec.Command("cp", "-r", "--reflink=auto", src, dir).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, BrowserLauncher), []byte(BrowserLauncherText), 0o755); err != nil {
		t.Fatal(err)
	}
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
		skipOrFail(t, "no headless shell: npx playwright install --only-shell chromium")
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
exec /opt/cuttle/browser/chrome-headless-shell --gpu-sandbox-start-early "$@"
`
	if BrowserLauncherText != want {
		t.Errorf("the launcher is\n%s", BrowserLauncherText)
	}
}

// What a Spec and a Bwrap may not say. No browser is started, so a folder with
// only the launcher will do.
func TestRenderRefusals(t *testing.T) {
	b := newTB(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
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

	write(BrowserLauncherText + "\n")
	refused("a longer launcher", "the text it must", ok, Spec{Profile: Render})
	write(strings.Replace(BrowserLauncherText, "--gpu-sandbox-start-early", "--no-sandbox", 1))
	refused("another launcher", "the text it must", ok, Spec{Profile: Render})
	os.Rename(launcher, filepath.Join(dir, "real"))
	refused("no launcher", BrowserLauncher, ok, Spec{Profile: Render})
	write(BrowserLauncherText)
	os.Rename(launcher, filepath.Join(dir, "real"))
	os.Symlink("real", launcher)
	refused("the launcher as a link", BrowserLauncher, ok, Spec{Profile: Render})
}

// The filter, from inside a nested user and network namespace with every
// capability there. An "ok", ENOTTY or the like is a control: the probe's call
// works when no rule is in the way.
func TestRenderFilter(t *testing.T) {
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
func TestRenderShows(t *testing.T) {
	b := newRTB(t)
	want := map[string]bool{"/": true, "/proc": true, "/usr": true, "/usr/local": true, "/probe": true, "/work": true,
		"/tmp": true, SandboxHome: true, helperPath: true, ToolsDir + "/naut": true, BrowserDir: true,
		"/etc/passwd": true, "/etc/group": true, "/etc/hosts": true}
	for _, f := range etcFiles {
		want["/etc/"+f] = true
	}
	for _, d := range []string{"/bin", "/sbin", "/lib", "/lib32", "/lib64", "/libx32"} {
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

// Every kind of process that Chrome runs, and the walls each has. naut's own
// are the outer ones. A kind or a wall that isn't here fails: that is what
// notices a Chrome that runs without its sandbox.
func TestRenderRealNautProcessKinds(t *testing.T) {
	b := newRTB(t)
	const (
		same  = "user=naut's pid=naut's net=naut's root=naut's"
		apart = "user=own pid=own net=own root=empty"
		rest  = " nnp=1 caps=none"
	)
	want := map[string]string{
		"browser":                      same + " filters=+0" + rest,
		"network.mojom.NetworkService": same + " filters=+0" + rest,
		"gpu-process":                  same + " filters=+1" + rest,
		"broker":                       same + " filters=+1" + rest,
		"zygote-unsandboxed":           same + " filters=+0" + rest,  // starts the GPU process
		"zygote":                       apart + " filters=+0" + rest, // starts the renderers
		"renderer":                     apart + " filters=+1" + rest,
	}
	// There are two zygotes: the first process of the renderers' namespace, and
	// the one that starts them, which keeps CAP_SYS_ADMIN there to give each a
	// PID namespace of its own.
	const zygoteAdmin = apart + " filters=+0 nnp=1 caps=200000"
	// The page says whether it got WebGL.
	unit := hmiUnit(t, b.dir(t, "unit"), "const c = (k) => !!document.createElement('canvas').getContext(k); throw new Error('webgl ' + c('webgl') + ' ' + c('webgl2') + ' 2d ' + c('2d'));")
	out := b.render(t, unit, append([]string{"render-watch"}, nautCheck...)...)
	render, errs := nautSays(t, out)
	if render != "done" || !strings.Contains(strings.Join(errs, "\n"), "throws: Error: webgl false false 2d true") {
		t.Errorf("render %q, want done and a page without WebGL: %q", render, errs)
	}
	seen := map[string]bool{}
	for l := range strings.Lines(out) {
		l, ok := strings.CutPrefix(strings.TrimSpace(l), "kind=")
		if !ok {
			continue
		}
		kind, walls, _ := strings.Cut(l, " ")
		walls, oom, _ := strings.Cut(walls, " oom=")
		seen[kind] = true
		if want[kind] == "" {
			t.Errorf("a kind of process that isn't on the list: %s", l)
		} else if walls != want[kind] && !(kind == "zygote" && walls == zygoteAdmin) {
			t.Errorf("%s has\n%s, want\n%s", kind, walls, want[kind])
		}
		// Chrome lowers the score of some of its own, but not the browser's.
		if kind == "browser" && oom != "1000" {
			t.Errorf("the browser's oom_score_adj is %s", oom)
		}
	}
	for k := range want {
		if !seen[k] {
			t.Errorf("no %s process seen", k)
		}
	}
	checkSweep(t, out)
	if t.Failed() {
		t.Log(out)
	}
}

// What a page's own script reaches: naut's server, and nothing else. The page
// is told the address of Chrome's DevTools, which it would have to find, and is
// refused all the same.
func TestRenderRealNautReach(t *testing.T) {
	b := newRTB(t)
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
    say('net', await t(fetch('http://1.1.1.1/', { mode: 'no-cors' }).then((r) => r.type)));
    say('dns', await t(fetch('http://example.com/', { mode: 'no-cors' }).then((r) => r.type)));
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
	out := b.render(t, unit, append([]string{"render-watch"}, nautCheck...)...)
	render, errs := nautSays(t, out)
	const want = "reach naut=REACHED 200 told=true json=no new=no ws=no file=no net=no dns=no end"
	if render == "" || !strings.Contains(strings.Join(errs, "\n"), want) {
		t.Errorf("render %q, want %q in %q\n%s", render, want, errs, out)
	}
}

// The other profiles never get the browser: its folder isn't there, and one
// that is bound in and named doesn't start. The same browser renders in Render.
func TestRenderRealNautOnlyThere(t *testing.T) {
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
func TestRenderRealNautLiftStation(t *testing.T) {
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

// Only Render may chroot. A call from a sandbox shows nothing here: without a
// namespace of its own the kernel refuses it anyway. So this looks for the
// number in the filters.
func TestOnlyRenderMayChroot(t *testing.T) {
	for _, p := range []Profile{Agent, Gate, Twin, Render} {
		prog, err := seccompProgram(p)
		if err != nil {
			t.Fatal(err)
		}
		denied := false
		for ; len(prog) >= 8; prog = prog[8:] {
			code, k := binary.NativeEndian.Uint16(prog), binary.NativeEndian.Uint32(prog[4:])
			denied = denied || code == unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K && k == unix.SYS_CHROOT
		}
		if denied != (p != Render) {
			t.Errorf("%s: a rule for chroot: %v", p, denied)
		}
	}
}
