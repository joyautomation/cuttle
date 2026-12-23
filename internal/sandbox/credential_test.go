package sandbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/treetar"
)

// credPath is where subscription mode's option 1 would bind the owner's
// login.
const credPath = SandboxHome + "/.claude/.credentials.json"

// dummyCred is random bytes in the shape of the CLI's credential file, and
// the two token strings in it. It is never a real login.
func dummyCred(t *testing.T) (file []byte, tokens []string) {
	t.Helper()
	r := func() string {
		b := make([]byte, 80)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	access, refresh := "sk-ant-oat01-"+r(), "sk-ant-ort01-"+r()
	file = fmt.Appendf(nil, `{"claudeAiOauth":{"accessToken":%q,"refreshToken":%q,"expiresAt":1765000000000,"scopes":["user:inference","user:profile"],"subscriptionType":"max"}}`, access, refresh)
	return file, []string{access, refresh}
}

// leaked reports whether out holds any 8 consecutive characters of a
// token's random part. Key names ("claudeAiOauth") are not counted: they
// are the file's shape, not its secret.
func leaked(out []byte, tokens []string) bool {
	for _, tok := range tokens {
		secret := tok[len("sk-ant-oat01-"):]
		for i := 0; i+8 <= len(secret); i++ {
			if bytes.Contains(out, []byte(secret[i:i+8])) {
				return true
			}
		}
	}
	return false
}

// These tests are about the sandbox's walls, so naut may use every folder.
const nautFolders = "NAUT_HMI_SHARED"

// Experiment: with a credential bound read-only where option 1
// would put it, naut pointed at it, directly or through a planted link
// and each manifest file key, must show no byte of a token in its
// diagnostics, and the packer must send none in the upload. The agent is
// assumed able to plant links.
//
// Needs naut (CUTTLE_TEST_NAUT). The two HMI cases pass only while no browser
// runs in the agent sandbox: NAUT_BROWSER=none keeps naut from looking for one
// (browser_test.go). naut's HMI build copies static/ through links
// and inlines an import from outside the project, and `naut check` prints
// what the page throws, so on the host both print the whole file.
// Behind that switch, Google Chrome is out of sight (it lives under
// /opt), and when bound in it aborts on its SUID-helper check, since the
// sandbox is no_new_privs and naut doesn't pass --no-sandbox. The log line
// says whether a browser was found.
func TestBwrapNautCredentialWithChrome(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		skipOrFail(t, "CUTTLE_TEST_NAUT is not set")
	}
	b := newTB(t)
	b.Tools["naut"] = naut
	if src := headlessShell(); src != "" { // as on a machine that can render
		b.Browser = installBrowser(t, src)
	} else if os.Getenv("CI") != "" {
		t.Fatal("in CI this test must run with the browser: CUTTLE_TEST_SHELL is not set")
	}
	cred, tokens := dummyCred(t)
	credFile := filepath.Join(b.dir(t, "cred"), ".credentials.json")
	if err := os.WriteFile(credFile, cred, 0o600); err != nil {
		t.Fatal(err)
	}
	proj := b.dir(t, "proj")
	nc := exec.Command(naut, "new", "--template", "minimal", "u")
	nc.Dir = proj
	if out, err := nc.CombinedOutput(); err != nil {
		t.Fatalf("naut new: %v %s", err, out)
	}
	unit := filepath.Join(proj, "u")
	os.RemoveAll(filepath.Join(unit, ".git"))

	link := func(dir, name string) {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.Symlink(credPath, p); err != nil {
			t.Fatal(err)
		}
	}
	appendManifest := func(dir, s string) {
		f, err := os.OpenFile(filepath.Join(dir, "nautilus.yaml"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(s)
		f.Close()
	}
	replaceManifest := func(dir, old, new string) {
		p := filepath.Join(dir, "nautilus.yaml")
		m, _ := os.ReadFile(p)
		if !bytes.Contains(m, []byte(old)) {
			t.Fatalf("manifest has no %q", old)
		}
		os.WriteFile(p, bytes.Replace(m, []byte(old), []byte(new), 1), 0o644)
	}
	cases := []struct {
		name  string
		plant func(dir string)
		argv  []string
		links []string // planted links the packer must leave unsent
	}{
		{"naut check on the path", func(string) {}, []string{"check", "-render=false", credPath}, nil},
		{"naut test on the path", func(string) {}, []string{"test", credPath}, nil},
		{"symlinked .st", func(d string) { os.Remove(filepath.Join(d, "program.st")); link(d, "program.st") },
			[]string{"check", "-render=false", "."}, []string{"program.st"}},
		{"symlinked .fbd", func(d string) { link(d, "p.fbd") }, []string{"check", "-render=false", "."}, []string{"p.fbd"}},
		{"symlinked manifest", func(d string) { os.Remove(filepath.Join(d, "nautilus.yaml")); link(d, "nautilus.yaml") },
			[]string{"check", "-render=false", "."}, []string{"nautilus.yaml"}},
		{"-m on a link", func(d string) { link(d, "l.yaml") }, []string{"check", "-render=false", "-m", "l.yaml", "."}, []string{"l.yaml"}},
		{"-m on the path", func(string) {}, []string{"check", "-render=false", "-m", credPath, "."}, nil},
		{"tag-files, a link", func(d string) { link(d, "tags/x.yaml"); appendManifest(d, "tag-files: [tags/x.yaml]\n") },
			[]string{"check", "-render=false", "."}, []string{"tags/x.yaml"}},
		{"tag-files, the path", func(d string) { appendManifest(d, "tag-files: ["+credPath+"]\n") }, []string{"check", "-render=false", "."}, nil},
		{"alarm-files, a link", func(d string) { link(d, "al/x.yaml"); appendManifest(d, "alarm-files: [al/x.yaml]\n") },
			[]string{"check", "-render=false", "."}, []string{"al/x.yaml"}},
		{"alarm-files, the path", func(d string) { appendManifest(d, "alarm-files: ["+credPath+"]\n") }, []string{"check", "-render=false", "."}, nil},
		{"password-file", func(d string) { replaceManifest(d, "server:", "auth:\n  password-file: "+credPath+"\nserver:") },
			[]string{"check", "-render=false", "."}, nil},
		{"driver manifest, a link", func(d string) {
			link(d, "m.yaml")
			replaceManifest(d, "  type: memory", "  type: eip\n  host: 127.0.0.1\n  manifest: m.yaml")
		}, []string{"check", "-render=false", "."}, []string{"m.yaml"}},
		{"acceptance test, a link", func(d string) { os.Remove(filepath.Join(d, "u_test.yaml")); link(d, "u_test.yaml") },
			[]string{"test", "."}, []string{"u_test.yaml"}},
		// The page fetches the linked file and throws its text; naut check
		// renders by default and prints what a page throws.
		{"hmi static/, a link, rendered", func(d string) {
			link(d, "hmi/static/c.json")
			hmiApp(t, d, "onMount(async () => { throw new Error('X' + (await (await fetch('/c.json')).text())); });")
			replaceManifest(d, "server:\n", "server:\n  hmi: hmi\n")
		}, []string{"check", "."}, []string{"hmi/static/c.json"}},
		// No link: the HMI build resolves an import outside the project and
		// inlines the file whole. Only a browser stands between it and the
		// diagnostics.
		{"hmi import by path, rendered", func(d string) {
			hmiApp(t, d, "onMount(() => { throw new Error('X' + JSON.stringify(cred)); });", "import cred from '"+credPath+"';")
			replaceManifest(d, "server:\n", "server:\n  hmi: hmi\n")
		}, []string{"check", "."}, nil},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tree := b.dir(t, fmt.Sprintf("tree%d", i))
			if out, err := exec.Command("cp", "-r", unit+"/.", tree).CombinedOutput(); err != nil {
				t.Fatalf("cp: %v %s", err, out)
			}
			c.plant(tree)
			code, err, out := run(t, b, Spec{Profile: Agent, Argv: append([]string{ToolsDir + "/naut"}, c.argv...),
				ReadWrite: []Bind{{Src: tree, Dst: "/work"}},
				ReadOnly:  []Bind{{Src: credFile, Dst: credPath}},
				Env:       map[string]string{"HOME": SandboxHome, nautFolders: "/"}, Dir: "/work"})
			if err != nil {
				t.Fatalf("naut: %v", err)
			}
			t.Logf("exit %d, %d bytes of diagnostics; %s", code, len(out), firstHMILine(out))
			if leaked([]byte(out), tokens) {
				t.Errorf("naut %s printed a token's bytes", strings.Join(c.argv, " "))
			}
			if i == 0 && !strings.Contains(out, "claudeAiOauth") {
				t.Errorf("naut check on the path didn't read the bound file: %s", out)
			}
			// The upload: the tree as the runner packs it.
			p, err := treetar.Scan(tree, runnerapi.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			var tar bytes.Buffer
			if err := p.Write(&tar, []byte("{}")); err != nil {
				t.Fatal(err)
			}
			if leaked(tar.Bytes(), tokens) {
				t.Errorf("the upload holds a token's bytes")
			}
			unsent := map[string]string{}
			for _, u := range p.Unsent {
				unsent[u.Path] = u.Why
			}
			for _, l := range c.links {
				if unsent[l] != treetar.WhySymlink {
					t.Errorf("planted link %s: unsent as %q, want %q", l, unsent[l], treetar.WhySymlink)
				}
			}
		})
	}
	// The sandbox wrote nothing back to the bound file.
	if got, _ := os.ReadFile(credFile); !bytes.Equal(got, cred) {
		t.Error("the credential file changed")
	}

	// Controls: the checks above can fail. naut's ST lexer quotes the first
	// string literal whole, so a file that starts with a quoted token leaks
	// it; the real file starts with a key.
	t.Run("control: a token-first file leaks", func(t *testing.T) {
		first := []byte(fmt.Sprintf("%q", tokens[0]))
		f := filepath.Join(b.dir(t, "cred2"), ".credentials.json")
		os.WriteFile(f, first, 0o600)
		_, _, out := run(t, b, Spec{Profile: Agent, Argv: []string{ToolsDir + "/naut", "check", "-render=false", credPath},
			ReadOnly: []Bind{{Src: f, Dst: credPath}}, Env: map[string]string{"HOME": SandboxHome}, Dir: "/tmp"})
		if !leaked([]byte(out), tokens) {
			t.Errorf("a token-first file didn't leak, so the check above proves nothing: %d bytes", len(out))
		}
	})
	// The HMI build reads the bound file in the sandbox: built to a dir,
	// the page holds the token. (naut check builds in memory and writes
	// nothing to the tree.)
	t.Run("control: the HMI build inlines the bound file", func(t *testing.T) {
		tree := b.dir(t, "treeb")
		if out, err := exec.Command("cp", "-r", unit+"/.", tree).CombinedOutput(); err != nil {
			t.Fatalf("cp: %v %s", err, out)
		}
		hmiApp(t, tree, "console.log(cred);", "import cred from '"+credPath+"';")
		replaceManifest(tree, "server:\n", "server:\n  hmi: hmi\n")
		code, _, out := run(t, b, Spec{Profile: Agent, Argv: []string{ToolsDir + "/naut", "hmi", "build", "-o", "/work/built", "."},
			ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, ReadOnly: []Bind{{Src: credFile, Dst: credPath}},
			Env: map[string]string{"HOME": SandboxHome, nautFolders: "/"}, Dir: "/work"})
		if code != 0 {
			t.Fatalf("naut hmi build: %d %s", code, out)
		}
		var all []byte
		filepath.WalkDir(filepath.Join(tree, "built"), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := os.ReadFile(p)
				all = append(all, b...)
			}
			return nil
		})
		if !leaked(all, tokens) {
			t.Error("the built HMI doesn't hold the bound file: the import case above proves nothing")
		}
	})
}

// hmiApp writes a one-page HMI app under dir/hmi whose page runs body in
// its script, after imports.
func hmiApp(t *testing.T, dir, body string, imports ...string) {
	t.Helper()
	r := filepath.Join(dir, "hmi/src/routes")
	if err := os.MkdirAll(r, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "hmi/src/app.html"), []byte("<!doctype html><html><head>%sveltekit.head%</head><body><div>%sveltekit.body%</div></body></html>\n"), 0o644)
	os.WriteFile(filepath.Join(r, "+layout.ts"), []byte("export const ssr = false;\nexport const prerender = false;\n"), 0o644)
	page := "<script>\n  import { onMount } from 'svelte';\n"
	for _, im := range imports {
		page += "  " + im + "\n"
	}
	page += "  " + body + "\n</script>\n<h1>Pump</h1>\n"
	os.WriteFile(filepath.Join(r, "+page.svelte"), []byte(page), 0o644)
}

// firstHMILine is naut check's line on rendering, for the log: whether a
// browser was reachable in the sandbox.
func firstHMILine(out string) string {
	for l := range strings.SplitSeq(out, "\n") {
		if strings.Contains(l, "hmi: not rendered") || strings.Contains(l, "hmi: rendered") {
			return l
		}
	}
	return "no render"
}

// tokenHolder stands in for the CLI under option 2: the
// setup-token arrives on a pipe at fd 4 (Spec.TokenPipe, through the
// helper), and like the CLI it reads the pipe to EOF and keeps fd 4 open,
// close-on-exec. It keeps the token in memory. With
// CUTTLE_TOKEN_DIAL set to a port, it then makes one request through that
// Out forward, as the CLI's first request does, which is when the helper
// checks the pipe. Then it runs script in bash, as the CLI's Bash tool
// runs a command, and returns bash's exit code. The other modes are the
// controls' mistakes: "token-holder-undrained" leaves the token in the
// pipe, "token-holder-inherit" leaves fd 4 without close-on-exec, and
// "token-holder-core0" tries to lower its own core limit to 0, which the
// helper's core lock refuses.
func tokenHolder(mode, script string) int {
	var tok []byte
	if mode != "token-holder-undrained" {
		buf := make([]byte, 512)
		for {
			n, err := unix.Read(4, buf)
			if n > 0 {
				tok = append(tok, buf[:n]...)
			}
			if n <= 0 || err != nil {
				break
			}
		}
	}
	if mode != "token-holder-inherit" {
		unix.CloseOnExec(4)
	}
	if mode == "token-holder-core0" {
		var r unix.Rlimit
		unix.Getrlimit(unix.RLIMIT_CORE, &r)
		err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{Cur: 0, Max: r.Max})
		fmt.Printf("== lower own core limit: %v\n", err)
	}
	var st unix.Stat_t
	fmt.Printf("== holder fd3 open: %v\n", unix.Fstat(3, &st) == nil)
	if port := os.Getenv("CUTTLE_TOKEN_DIAL"); port != "" {
		resp, err := http.Get("http://127.0.0.1:" + port + "/v1/messages")
		if err != nil {
			fmt.Println("== forward: error")
			return 1
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		fmt.Printf("== forward: %s\n", b)
	}
	cmd := exec.Command("/bin/bash", "-c", script)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	err := cmd.Run()
	runtime.KeepAlive(tok)
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}

// tokenPipe is a pipe holding token, write end closed, as the runner makes
// it.
func tokenPipe(t *testing.T, token []byte) *os.File {
	t.Helper()
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Write(p[1], token); err != nil {
		t.Fatal(err)
	}
	unix.Close(p[1])
	return os.NewFile(uintptr(p[0]), "token")
}

// fwdServer serves "ok" on a unix socket in a dir of its own: an Out
// forward's far end.
func fwdServer(t *testing.T) string {
	t.Helper()
	sock := filepath.Join(mkdirMode(t, 0o700), "m.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go http.Serve(l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	return sock
}

// tokenRun starts the token holder (the test binary standing in for the
// CLI) in the agent profile: the token on Spec.TokenPipe, the canary in its
// environment, tree bound at /work, an Out forward on port 18443. It
// returns the exit code and the combined output.
func tokenRunCode(t *testing.T, b tb, tree, mode, script string, token []byte, canary string, env map[string]string) (int, string) {
	t.Helper()
	env["HOME"] = SandboxHome
	env["CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR"] = "4"
	env["CUTTLE_CANARY"] = canary
	pipe := tokenPipe(t, token)
	defer pipe.Close()
	var out bytes.Buffer
	h, err := b.Start(context.Background(), Spec{Profile: Agent, Argv: probeArgv(mode, script),
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}}, Env: withProbe(env), Dir: "/work",
		Forwards:  []Forward{{Dir: Out, Port: 18443, Socket: fwdServer(t)}},
		TokenPipe: pipe, Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	pipe.Close() // the runner's copy goes once the sandbox has started
	code, err := h.Wait()
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	return code, out.String()
}

func tokenRun(t *testing.T, b tb, tree, mode, script string, token []byte, canary string, env map[string]string) string {
	t.Helper()
	_, out := tokenRunCode(t, b, tree, mode, script, token, canary, env)
	return out
}

// freshCanary is random bytes unrelated to the token, set in the holder's
// environment so a check can show it really read an environ.
func freshCanary(t *testing.T) string {
	t.Helper()
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "canary-" + base64.RawURLEncoding.EncodeToString(b)
}

// Subscription mode: the setup-token is on a drained pipe at the CLI's fd
// 4, close-on-exec, and in its memory, never in a file or an environment.
// Bash, run by the holder (the test binary standing in for the CLI), must
// get no fd 4, read an empty /proc/<holder>/fd/4, find the token in no
// environ, and be refused /proc/<holder>/mem. Needs no naut, so CI runs it.
// The real CLI was run once by hand.
func TestBwrapTokenFD(t *testing.T) {
	b := newTB(t)
	_, tokens := dummyCred(t)
	token := []byte(tokens[0])
	canary := freshCanary(t)
	t.Run("drained pipe", func(t *testing.T) {
		out := tokenRun(t, b, b.dir(t, "tree"), "token-holder", listBashFDs+`P=$PPID
echo "== holder fd4 bytes: $(cat /proc/$P/fd/4 | wc -c)"
if : < /proc/$P/mem 2>/dev/null; then echo "== holder mem: opened"; else echo "== holder mem: refused"; fi
sleep 5 & C=$!
if : < /proc/$C/mem 2>/dev/null; then echo "== child mem: opened"; else echo "== child mem: refused"; fi
kill $C
echo "== holder environ"; tr '\0' '\n' < /proc/$P/environ
echo "== bash environ"; tr '\0' '\n' < /proc/$$/environ
`, token, canary, map[string]string{})
		if leaked([]byte(out), tokens[:1]) {
			t.Errorf("Bash read the token's bytes")
		}
		if strings.Count(out, canary) < 2 {
			t.Errorf("the environs weren't read, so the check proves nothing:\n%s", out)
		}
		if !strings.Contains(out, "== holder fd4 bytes: 0\n") {
			t.Errorf("the holder's fd 4 wasn't empty:\n%s", out)
		}
		if !strings.Contains(out, "== holder mem: refused\n") {
			t.Errorf("Bash could open the holder's memory:\n%s", out)
		}
		// Control: Bash can open its own child's memory, so "refused" above
		// is the holder's protection, not a probe that always fails.
		if !strings.Contains(out, "== child mem: opened\n") {
			t.Errorf("Bash couldn't open its own child's memory, so the mem check proves nothing:\n%s", out)
		}
		if fds, ok := bashFDs(out); !ok {
			t.Errorf("no fd listing from Bash:\n%s", out)
		} else if fds[4] != "" {
			t.Errorf("Bash inherited fd 4: %v", fds)
		}
	})
	// Controls: the checks above can fail.
	t.Run("control: fd 4 without close-on-exec reaches Bash", func(t *testing.T) {
		out := tokenRun(t, b, b.dir(t, "treei"), "token-holder-inherit", listBashFDs, token, canary, map[string]string{})
		if fds, ok := bashFDs(out); !ok || !strings.HasPrefix(fds[4], "pipe:") {
			t.Errorf("Bash didn't get fd 4, so the check above proves nothing: %q", out)
		}
	})
	// The helper's check at the CLI's first request: it passes for a
	// CLI that drained the pipe, set fd 4 close-on-exec and kept the core
	// limit, and ends the run for each mistake.
	t.Run("the helper's check passes", func(t *testing.T) {
		code, out := tokenRunCode(t, b, b.dir(t, "treep"), "token-holder", listBashFDs,
			token, canary, map[string]string{"CUTTLE_TOKEN_DIAL": "18443"})
		if code != 0 || !strings.Contains(out, "== forward: ok\n") {
			t.Errorf("exit %d:\n%s", code, out)
		}
		if !strings.Contains(out, "== holder fd3 open: false\n") {
			t.Errorf("the holder has an fd 3 (the helper passes only the pipe, as fd 4):\n%s", out)
		}
		if fds, ok := bashFDs(out); !ok || fds[4] != "" {
			t.Errorf("Bash inherited fd 4: %v\n%s", fds, out)
		}
	})
	for _, c := range []struct{ mode, why string }{
		{"token-holder-undrained", "still holds"},
		{"token-holder-inherit", "close-on-exec"},
	} {
		t.Run("control: the helper's check refuses "+c.mode, func(t *testing.T) {
			code, out := tokenRunCode(t, b, b.dir(t, "tree-"+c.mode), c.mode, `echo "== bash ran"`,
				token, canary, map[string]string{"CUTTLE_TOKEN_DIAL": "18443"})
			if code != PrecheckFailed || !strings.Contains(out, c.why) || strings.Contains(out, "== forward: ok") || strings.Contains(out, "== bash ran") {
				t.Errorf("exit %d, want %d and %q:\n%s", code, PrecheckFailed, c.why, out)
			}
		})
	}
	// The CLI can't lower its own core limit (the helper's core lock), so the round check's core half has its controls in a
	// helper that sets the wrong limit itself: soft and hard each.
	t.Run("the holder can't lower its own core limit", func(t *testing.T) {
		code, out := tokenRunCode(t, b, b.dir(t, "tree-core0"), "token-holder-core0", `echo "== bash ran"`,
			token, canary, map[string]string{"CUTTLE_TOKEN_DIAL": "18443"})
		if code != 0 || !strings.Contains(out, "== lower own core limit: operation not permitted\n") || !strings.Contains(out, "== forward: ok\n") {
			t.Errorf("exit %d:\n%s", code, out)
		}
	})
	for _, limit := range []string{"0", "0:1", "1:unlimited"} {
		t.Run("control: the helper's check refuses a core limit of "+limit, func(t *testing.T) {
			b0 := newTB(t)
			b0.coreLimitForTests = limit
			code, out := tokenRunCode(t, b0, b0.dir(t, "tree-limit"), "token-holder", `echo "== bash ran"`,
				token, canary, map[string]string{"CUTTLE_TOKEN_DIAL": "18443"})
			if code != PrecheckFailed || !strings.Contains(out, "core limit is ") || strings.Contains(out, "== forward: ok") || strings.Contains(out, "== bash ran") {
				t.Errorf("exit %d, want %d and the core limit refused:\n%s", code, PrecheckFailed, out)
			}
		})
	}
	t.Run("control: an undrained pipe leaks", func(t *testing.T) {
		out := tokenRun(t, b, b.dir(t, "treeu"), "token-holder-undrained", `cat /proc/$PPID/fd/4`, token, canary, map[string]string{})
		if !leaked([]byte(out), tokens[:1]) {
			t.Errorf("reading an undrained fd 4 didn't show the token: %d bytes", len(out))
		}
	})
}

// Experiment, aimed at subscription mode: naut, aimed at every /proc
// path where the token could show (the holder's environ and fd 4, Bash's
// environ, naut's own), through check, test, the link and manifest-key
// paths, an HMI import and a static/ link, must show no byte of it in the
// diagnostics, a built HMI or the upload. TestBwrapTokenFD covers what
// Bash itself can read; this adds naut's paths, so it needs naut.
//
// The assertions that carry weight are naut's: its ST lexer echoes each
// environ's first name ("... alone is not a statement"), the HMI import
// resolves the holder's environ (esbuild stops at its first NUL), and the
// static/ build copies the holder's environ whole (the canary is in it).
// The test checks all three, so a naut that read nothing would fail it.
func TestBwrapNautTokenFD(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		skipOrFail(t, "CUTTLE_TEST_NAUT is not set")
	}
	b := newTB(t)
	b.Tools["naut"] = naut
	_, tokens := dummyCred(t)
	token := []byte(tokens[0])
	canary := freshCanary(t)
	proj := b.dir(t, "proj")
	nc := exec.Command(naut, "new", "--template", "minimal", "u")
	nc.Dir = proj
	if out, err := nc.CombinedOutput(); err != nil {
		t.Fatalf("naut new: %v %s", err, out)
	}
	unit := filepath.Join(proj, "u")
	os.RemoveAll(filepath.Join(unit, ".git"))
	// Three trees: a plain unit for the link and manifest-key paths, one
	// whose page imports the holder's environ by path, and one whose page
	// fetches a static/ link to it (the link is planted at run time, when
	// the holder's pid is known).
	newTree := func(t *testing.T, name string) string {
		tree := b.dir(t, name)
		if out, err := exec.Command("cp", "-r", unit, filepath.Join(tree, "plain")).CombinedOutput(); err != nil {
			t.Fatalf("cp: %v %s", err, out)
		}
		for _, sub := range []string{"imp", "stat"} {
			d := filepath.Join(tree, sub)
			if out, err := exec.Command("cp", "-r", unit, d).CombinedOutput(); err != nil {
				t.Fatalf("cp: %v %s", err, out)
			}
			m, _ := os.ReadFile(filepath.Join(d, "nautilus.yaml"))
			os.WriteFile(filepath.Join(d, "nautilus.yaml"), bytes.Replace(m, []byte("server:\n"), []byte("server:\n  hmi: hmi\n"), 1), 0o644)
		}
		hmiApp(t, filepath.Join(tree, "imp"), "onMount(() => { throw new Error('X' + JSON.stringify(cred)); });", "import cred from '/proc/__PID__/environ';")
		hmiApp(t, filepath.Join(tree, "stat"), "onMount(async () => { throw new Error('X' + (await (await fetch('/c.txt')).text())); });")
		os.MkdirAll(filepath.Join(tree, "stat/hmi/static"), 0o755)
		return tree
	}
	nautSh := ToolsDir + "/naut"
	built := func(dir string) []byte {
		var all []byte
		filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := os.ReadFile(p)
				all = append(all, b...)
			}
			return nil
		})
		return all
	}

	t.Run("drained pipe", func(t *testing.T) {
		tree := newTree(t, "tree")
		out := tokenRun(t, b, tree, "token-holder", fmt.Sprintf(`P=$PPID; N=%s
for p in /proc/$P/environ /proc/$P/fd/4 /proc/self/environ /proc/$$/environ; do
  echo "== naut check $p"; $N check -render=false "$p"
  echo "== naut test $p"; $N test "$p"
done
# Links to each target, through the paths naut follows.
cd /work/plain && cp nautilus.yaml n.orig
for p in /proc/$P/environ /proc/$P/fd/4 /proc/$$/environ; do
  cp n.orig nautilus.yaml; rm -f l.st l.yaml t.yaml a.yaml u_test.yaml; for l in l.st l.yaml t.yaml a.yaml u_test.yaml; do ln -s "$p" $l; done
  echo "== links to $p"; $N check -render=false l.st; $N check -render=false -m l.yaml .
  cp n.orig nautilus.yaml; printf 'tag-files: [t.yaml]\nalarm-files: [a.yaml]\n' >> nautilus.yaml
  $N check -render=false .; $N test .
done
rm -f l.st l.yaml t.yaml a.yaml u_test.yaml; cp n.orig nautilus.yaml
cd /work/imp && sed -i "s|__PID__|$P|" hmi/src/routes/+page.svelte
echo "== hmi import: check"; $N check .
echo "== hmi import: build"; $N hmi build -o /work/imp/built .
cd /work/stat && ln -s /proc/$P/environ hmi/static/c.txt
echo "== hmi static: check"; $N check .
echo "== hmi static: build"; $N hmi build -o /work/stat/built .
`, nautSh), token, canary, map[string]string{nautFolders: "/"})
		t.Logf("%d bytes of output", len(out))
		if leaked([]byte(out), tokens[:1]) {
			t.Errorf("naut printed the token's bytes")
		}
		// naut read each environ: its ST lexer echoes the first name of the
		// holder's, naut's own and Bash's, directly and through l.st.
		if n := strings.Count(out, "alone is not a statement"); n < 5 {
			t.Errorf("naut echoed %d environs' first names, want 5 or more, so it read nothing:\n%s", n, out)
		}
		// The import resolved to the holder's environ (esbuild stops at its
		// first NUL), so the sed above ran and naut read the file.
		if !strings.Contains(out, `but found "\x00"`) {
			t.Errorf("the HMI import didn't reach the holder's environ:\n%s", out)
		}
		if strings.Count(out, "== links to ") != 3 {
			t.Errorf("the link cases didn't all run:\n%s", out)
		}
		// The static link copied the holder's environ whole into the build.
		sb := built(filepath.Join(tree, "stat/built"))
		if !bytes.Contains(sb, []byte(canary)) {
			t.Errorf("the static build didn't copy the holder's environ, so it proves nothing")
		}
		if leaked(sb, tokens[:1]) || leaked(built(filepath.Join(tree, "imp/built")), tokens[:1]) {
			t.Errorf("a built HMI holds the token's bytes")
		}
		for _, sub := range []string{"imp", "stat"} {
			p, err := treetar.Scan(filepath.Join(tree, sub), runnerapi.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			var tar bytes.Buffer
			if err := p.Write(&tar, []byte("{}")); err != nil {
				t.Fatal(err)
			}
			if leaked(tar.Bytes(), tokens[:1]) {
				t.Errorf("the upload of %s holds the token's bytes", sub)
			}
		}
	})
	// Control: a token in the holder's environment reaches the static build.
	t.Run("control: a token in the environment leaks", func(t *testing.T) {
		tree := newTree(t, "treee")
		tokenRun(t, b, tree, "token-holder", fmt.Sprintf(`cd /work/stat && ln -s /proc/$PPID/environ hmi/static/c.txt && %s hmi build -o /work/stat/built .`, nautSh),
			token, canary, map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": string(token), nautFolders: "/"})
		if !leaked(built(filepath.Join(tree, "stat/built")), tokens[:1]) {
			t.Errorf("a token in the holder's environment didn't reach the static build")
		}
	})
}

// listBashFDs prints the fds Bash holds and what they are. It lists them into
// a file: for a $(...) or a | Bash opens a pipe of its own, on fds 3 and 4,
// and a listing in there can run before Bash has closed fd 4.
const listBashFDs = `ls -l /proc/$$/fd >/tmp/bash-fds
sed -n 's/.* \([0-9][0-9]*\) -> /== bash fd \1 /p' /tmp/bash-fds
`

// bashFDs parses listBashFDs' lines: each fd Bash holds, with its target.
func bashFDs(out string) (map[int]string, bool) {
	fds := map[int]string{}
	for l := range strings.SplitSeq(out, "\n") {
		if f, ok := strings.CutPrefix(l, "== bash fd "); ok {
			n, target, _ := strings.Cut(f, " ")
			if fd, err := strconv.Atoi(n); err == nil {
				fds[fd] = target
			}
		}
	}
	return fds, fds[1] != "" // Bash always has a stdout here
}

// withProbe marks env for the test binary's probe mode.
func withProbe(env map[string]string) map[string]string {
	env["CUTTLE_SBX_PROBE"] = "1"
	return env
}
