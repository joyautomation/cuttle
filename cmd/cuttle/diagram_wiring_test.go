package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/gitws"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"github.com/joyautomation/cuttle/internal/serve"
	"github.com/joyautomation/cuttle/internal/twin"
)

// A fake naut that answers `diagram model <file>` from the file's own first
// line, so the test sees what the sandbox gave it: the unit's files, read
// only, in /work.
const wiringNaut = `#!/bin/sh
[ "$1 $2" = "diagram model" ] || { echo "usage" >&2; exit 2; }
if [ "$3" = "-" ]; then cat >/dev/null; echo '{"schema":1,"file":"","lang":"ld","model":{"name":"","blank":true}}'; exit 0; fi
body=$(head -c 200 "$3" | tr -d '\n"')
touch /work/x 2>/dev/null && body="$body WRITABLE"
echo '{"schema":1,"file":"'"$3"'","lang":"'"${3##*.}"'","model":{"name":"M","text":"'"$body"'"}}'
`

// The diagram Modeler as `cuttle serve` wires it, with the real Bwrap runner:
// its per-run dirs must lie under a sandbox root, or every diagram falls back.
// It also shows the run is read-only and that a commit's own files reach naut.
func TestDiagramsRunInTheRealSandbox(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("no bwrap")
	}
	ctx := context.Background()
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(state, 0o700)
	naut := filepath.Join(state, "..", "naut-wiring-"+filepath.Base(state))
	naut, _ = filepath.Abs(naut)
	if err := os.WriteFile(naut, []byte(wiringNaut), 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(naut)
	sb, err := newSandbox(ctx, state, naut)
	if err != nil {
		t.Skipf("this host can't run the sandbox: %v", err)
	}
	repo := filepath.Join(t.TempDir(), "sys.git")
	if err := gitws.Init(ctx, repo); err != nil {
		t.Skipf("gitws.Init: %v", err)
	}
	work := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", work, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	write := func(p, body string) {
		f := filepath.Join(work, p)
		os.MkdirAll(filepath.Dir(f), 0o755)
		os.WriteFile(f, []byte(body), 0o644)
	}
	write("units/lift/pressure.fbd", "FBD one\n")
	git("add", "-A")
	git("commit", "-q", "-m", "one")
	base := git("rev-parse", "HEAD")
	write("units/lift/pressure.fbd", "FBD two\n")
	write("units/lift/programs/seal.ld", "LD seal\n")
	git("add", "-A")
	git("commit", "-q", "-m", "two")
	head := git("rev-parse", "HEAD")
	git("push", "-q", repo, "HEAD:refs/heads/main")

	d, err := newDeps(ctx, repo, state, sb.Runner, t.Logf)
	if err != nil {
		t.Skipf("newDeps: %v", err)
	}
	defer d.Store.Close()
	svc, err := newService(d, &instance.Instance{Nauts: &serve.NautHost{}, Twins: &twin.Manager{}}, "i", state,
		serviceOpts{Naut: sb.Naut, NautVersion: "0.0.0", Tokens: runnertoken.OpenRegistry(state)})
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	svc.Logf = func(f string, a ...any) { logged = append(logged, f) }
	for _, c := range []struct{ path, base, head string }{
		{"units/lift/pressure.fbd", `"text":"FBD one"`, `"text":"FBD two"`},
		{"units/lift/programs/seal.ld", `"blank":true`, `"text":"LD seal"`},
	} {
		r := svc.Diagrams.Diagram(ctx, base, head, c.path)
		bj, _ := json.Marshal(r.Base)
		hj, _ := json.Marshal(r.Head)
		if r.Base.Fallback != "" || r.Head.Fallback != "" || !strings.Contains(string(bj), c.base) || !strings.Contains(string(hj), c.head) {
			t.Errorf("%s: base %s head %s (log %v)", c.path, bj, hj, logged)
		}
		if strings.Contains(string(bj)+string(hj), "WRITABLE") {
			t.Errorf("%s: the unit was writable in the sandbox", c.path)
		}
		if r.Lang != filepath.Ext(c.path)[1:] {
			t.Errorf("%s: lang %q", c.path, r.Lang)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(state, "diagram", "diagram-*")); len(left) > 0 {
		t.Errorf("scratch dirs left: %v", left)
	}
}
