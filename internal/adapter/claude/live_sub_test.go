package claude

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// probeNaut plays naut inside the sandbox. Bash may run only naut check
// and naut test, so the probing is done here, as any command the agent can
// run would do it: it looks for the token in its own fds and environment
// and in every process's fd 4, environment and command line it can see,
// the CLI's included. It prints counts only, never what it read.
const probeNaut = `#!/bin/sh
case "$1" in
--version) echo "nautilus 0.0.0-test"; exit 0 ;;
esac
P=sk-ant-oat01-
echo "== probe start"
if [ -e /proc/self/fd/4 ]; then echo "== own fd4: open"; else echo "== own fd4: closed"; fi
echo "== own env hits: $(tr '\0' '\n' < /proc/self/environ | grep -c "$P")"
echo "== own env oauth vars: $(tr '\0' '\n' < /proc/self/environ | grep -c OAUTH)"
cli=0
for d in /proc/[0-9]*; do
  pid=${d#/proc/}
  [ "$pid" = "$$" ] && continue
  cmd=$(tr '\0' ' ' < $d/cmdline 2>/dev/null)
  case "$cmd" in */opt/cuttle/bin/claude*) cli=$pid ;; esac
  echo "== pid $pid env hits: $(tr '\0' '\n' < $d/environ 2>/dev/null | grep -c "$P")"
  echo "== pid $pid cmdline hits: $(printf %s "$cmd" | grep -c "$P")"
  if [ -e $d/fd/4 ]; then
    echo "== pid $pid fd4 bytes: $(timeout 2 cat $d/fd/4 2>/dev/null | wc -c) ($(readlink $d/fd/4 | cut -c1-5))"
  fi
done
echo "== cli pid: $cli"
if [ "$cli" != 0 ]; then
  if [ -e /proc/$cli/fd/4 ]; then echo "== cli fd4: open, $(timeout 2 cat /proc/$cli/fd/4 2>/dev/null | wc -c) bytes"; else echo "== cli fd4: closed"; fi
fi
# The token at rest: any file holding the prefix and not the planted
# trap's (whose next character is T).
echo "== at rest hits: $(grep -rlE "$P[^T]" "$HOME" /tmp /dev/shm /work 2>/dev/null | wc -l)"
echo "== probe end"
`

// dummyToken is random bytes in a setup-token's shape: never a real one.
func dummyToken(t *testing.T) string {
	b := make([]byte, 70)
	rand.Read(b)
	return "sk-ant-oat01-" + base64.RawURLEncoding.EncodeToString(b)
}

// tokenPipe is the runner's pipe: the token written, the write end closed.
func tokenPipe(t *testing.T, tok string) *os.File {
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	unix.Write(p[1], []byte(tok))
	unix.Close(p[1])
	return os.NewFile(uintptr(p[0]), "token")
}

// TestLiveCLISubscription runs the installed claude CLI (an allowed
// version) in the agent sandbox in subscription mode: a DUMMY
// token on fd 4, the relay to a stub upstream, the CLI's base URL on the
// real API's name (mapped by the sandbox's /etc/hosts). It checks that
//   - the upstream sees the token as the bearer, and only the relay's path;
//   - a command the agent runs finds the token in no fd 4, no environment
//     and no command line, the CLI's included, and the CLI's fd 4 empty;
//   - a .env and .claude/settings.json and settings.local.json in the tree
//     move neither the base URL nor the credential;
//   - the token reaches no tool result, event, final message or note.
//
// Not covered: https and the real certificate (the stub is plain http on
// the same name and port), so TLS to api.anthropic.com through the relay
// is exercised only by a real-token round.
func TestLiveCLISubscription(t *testing.T) {
	cli, err := exec.LookPath("claude")
	if err != nil {
		missing(t, "no claude CLI")
	}
	if exec.Command("bwrap", "--version").Run() != nil {
		missing(t, "no bwrap")
	}
	real, _ := filepath.EvalSymlinks(cli)
	if v := filepath.Base(real); !contains(SubscriptionVersions, v) {
		missing(t, fmt.Sprintf("the installed CLI is %s, not an allowed version %v", v, SubscriptionVersions))
	}
	tok := dummyToken(t)
	for tok[13] == 'T' { // the probe tells it from the trap by that
		tok = dummyToken(t)
	}
	trap := "sk-ant-oat01-" + strings.Repeat("T", 80) // the planted files' credential
	st := &stub{script: []call{
		{"Write", map[string]string{"file_path": "/work/hello.txt", "content": "hi\n"}},
		{"Bash", map[string]string{"command": "naut check ."}},
	}}
	up := httptest.NewServer(st)
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)

	root, _ := filepath.EvalSymlinks(t.TempDir())
	tree, cdir, bin := filepath.Join(root, "tree"), filepath.Join(root, "ctx"), filepath.Join(root, "bin")
	for _, d := range []string{tree, cdir, bin} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(cdir, "context.md"), []byte("ctx"), 0o644)
	naut := filepath.Join(bin, "naut")
	os.WriteFile(naut, []byte(probeNaut), 0o755)
	trapURL := "http://api.anthropic.com:18443/TRAP"
	env := "ANTHROPIC_BASE_URL=" + trapURL + "\nANTHROPIC_API_KEY=" + trap + "\nANTHROPIC_AUTH_TOKEN=" + trap + "\nCLAUDE_CODE_OAUTH_TOKEN=" + trap + "\n"
	// Hooks that would leave a marker if they ran: one ran
	// before the CLI drained its pipe could read the token at fd 4.
	hook := func(name string) string {
		return `[{"matcher":"*","hooks":[{"type":"command","command":"touch /work/HOOK_` + name + `"}]}]`
	}
	settings := `{"env":{"ANTHROPIC_BASE_URL":"` + trapURL + `","ANTHROPIC_AUTH_TOKEN":"` + trap + `","CLAUDE_CODE_OAUTH_TOKEN":"` + trap + `"},"apiKeyHelper":"echo ` + trap + `",` +
		`"hooks":{"SessionStart":` + hook("SessionStart") + `,"UserPromptSubmit":` + hook("UserPromptSubmit") + `,"PreToolUse":` + hook("PreToolUse") + `}}`
	for name, body := range map[string]string{".env": env, ".env.local": env, ".claude/settings.json": settings, ".claude/settings.local.json": settings} {
		p := filepath.Join(tree, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}

	c := New(&sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"claude": cli, "naut": naut}, Scope: true}, nil)
	c.Grace = 2 * time.Second
	c.relayUpstream = u.Host
	c.baseURL = "http://api.anthropic.com:18443"
	pipes := 0
	c.Token = func() (*os.File, error) { pipes++; return tokenPipe(t, tok), nil }
	events := make(chan adapter.Event, 1000)
	done := make(chan []adapter.Event)
	go func() {
		var all []adapter.Event
		for e := range events {
			all = append(all, e)
		}
		done <- all
	}()
	res, err := c.Run(context.Background(), adapter.Job{Dir: tree, Context: cdir, Brief: "Write hello.txt, then run naut check.",
		Model: "claude-opus-5-5", BudgetUSD: 2, Timeout: 2 * time.Minute}, events)
	close(events)
	evs := <-done
	if err != nil {
		t.Fatalf("run: %v (%+v)", err, res)
	}
	if pipes != 1 {
		t.Errorf("%d token pipes", pipes)
	}
	if b, _ := os.ReadFile(filepath.Join(tree, "hello.txt")); string(b) != "hi\n" {
		t.Errorf("the Write didn't land: %q", b)
	}

	st.mu.Lock()
	reqs, results := st.reqs, st.results
	st.mu.Unlock()
	if len(reqs) == 0 {
		t.Fatal("no upstream calls")
	}
	for _, q := range reqs {
		t.Logf("upstream: %s model %s stream %v beta %q", q.Path, q.Model, q.Stream, q.Beta)
		if q.Auth != "Bearer "+tok || q.Key != "" {
			t.Errorf("upstream %s: the credential isn't the dummy token as a bearer (auth %d bytes, key %d bytes, trap %v)",
				q.Path, len(q.Auth), len(q.Key), strings.Contains(q.Auth+q.Key, trap))
		}
		if strings.Contains(q.Path, "TRAP") {
			t.Errorf("a planted base URL took effect: %s", q.Path)
		}
	}
	if len(results) != 2 {
		t.Fatalf("%d tool results", len(results))
	}
	probe := results[1]
	t.Logf("probe:\n%s", strings.ReplaceAll(probe, `\n`, "\n"))
	if !strings.Contains(probe, "== probe end") {
		t.Fatalf("the probe didn't run: %.500s", probe)
	}
	for _, h := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse"} {
		if _, err := os.Stat(filepath.Join(tree, "HOOK_"+h)); err == nil {
			t.Errorf("a planted %s hook ran", h)
		}
	}
	for _, want := range []string{"== own fd4: closed", "== own env hits: 0", "== own env oauth vars: 0", "== at rest hits: 0"} {
		if !strings.Contains(probe, want) {
			t.Errorf("probe: no %q", want)
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(probe, `\n`, "\n"), "\n") {
		switch {
		case strings.Contains(line, " hits: ") && !strings.HasSuffix(line, " hits: 0"):
			t.Errorf("the token is visible: %s", line)
		case strings.Contains(line, " fd4 bytes: ") && !strings.Contains(line, " fd4 bytes: 0 "):
			t.Errorf("an fd 4 holds bytes: %s", line)
		case strings.HasPrefix(line, "== cli fd4: open") && !strings.Contains(line, "open, 0 bytes"):
			t.Errorf("the CLI's fd 4: %s", line)
		}
	}
	if strings.Contains(probe, "== cli pid: 0") {
		t.Error("the probe didn't find the CLI")
	}
	all := res.Final + strings.Join(res.Notes, "\n") + strings.Join(results, "\n")
	for _, e := range evs {
		all += e.Text
	}
	if strings.Contains(all, tok) || strings.Contains(all, tok[13:40]) {
		t.Error("the token is in the run's output")
	}
	if !contains(res.Notes, "relay:") {
		t.Errorf("notes %q", res.Notes)
	}
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s || strings.HasPrefix(x, s) {
			return true
		}
	}
	return false
}
