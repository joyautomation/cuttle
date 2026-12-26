package scopetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/gate"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// standIn is a naut that passes every step but the one that the unit's file "hangs"
// names. In that one it says so in its scratch folder, and SIGTERM doesn't end it.
const standIn = `#!/bin/sh
if [ "$1" = "$(cat hangs)" ]; then
	trap '' TERM
	sleep "$(cat sleeps)" &
	: > /scratch/hangs
	while :; do sleep 0.1; done
fi
case $1 in
check) echo '{"schema":1,"render":"done","files":1,"errors":0,"diagnostics":[]}' ;;
test) echo '{"suite":"u_test.yaml","name":"a","passed":true,"status":"passed"}' ;;
esac
`

// The gate stops in each of its steps, also when only SIGKILL ends that. Then no
// process of the run is left, and the gate knows it by the run's scope.
func TestGateStopsInEachStep(t *testing.T) {
	if ns, _ := os.Readlink("/proc/self/ns/pid"); os.Getenv("GITHUB_ACTIONS") == "" && ns == "pid:[4026531836]" {
		t.Skip("only on GitHub's runner or in a PID namespace of its own")
	}
	scope := haveScopes()
	for step, sleeps := range map[string]string{"check": "600.01", "test": "600.02", "hmi": "600.03"} { // each its own, to know it by
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			writeUnit(t, root, "u", "")
			unit := filepath.Join(root, "export", "units", "u")
			naut := filepath.Join(root, "naut")
			for p, body := range map[string]string{filepath.Join(unit, "hangs"): step, filepath.Join(unit, "sleeps"): sleeps, filepath.Join(unit, "u_test.yaml"): "x", naut: standIn} {
				if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			run := &kept{last: make(chan sandbox.Handle, 1), Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: scope, UnscopedForTests: !scope}}
			g := &gate.Gate{Naut: naut, Scratch: filepath.Join(root, "gate"), Runner: run, Logf: t.Logf}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ended := make(chan error, 1)
			go func() {
				_, err := g.Run(ctx, builder.GateSpec{Dir: filepath.Join(root, "export"), Units: []string{"u"}, Changed: []string{"units/u/main.st"}})
				ended <- err
			}()
			for end := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
				if up, _ := filepath.Glob(filepath.Join(g.Scratch, "*", "hangs")); len(up) == 1 {
					break
				}
				select {
				case err := <-ended:
					t.Fatal("the gate ended before the step hung: ", err)
				default:
				}
				if time.Now().After(end) {
					t.Fatal("the step never hung")
				}
			}
			last := <-run.last
			l := sandbox.Rest(last)
			if l == nil {
				t.Fatal("a run in the middle of its work counts as gone")
			}
			// What the kernel shows, whatever the gate and the sandbox say of it.
			alive := func() (ps []string, sleeping bool) {
				for pid, p := range below(1) { // not below this test: an orphan is no longer there
					ours := strings.Contains(p.cmd, sleeps)
					if (ours || filepath.Base(p.cgroup) == l.String()) && p.state != "Z" && p.state != "X" {
						ps, sleeping = append(ps, fmt.Sprintf("%d %s %s", pid, p.state, p.name)), sleeping || ours
					}
				}
				return ps, sleeping
			}
			// The stand-in says it hangs when its sleep is forked, which may be
			// before the sleep is the program: wait, within a limit, for it.
			ps, sleeping := alive()
			for end := time.Now().Add(30 * time.Second); (!sleeping || scope && len(ps) < 3) && time.Now().Before(end); {
				time.Sleep(50 * time.Millisecond)
				ps, sleeping = alive()
			}
			if !sleeping || scope && len(ps) < 3 { // bubblewrap, the stand-in and its sleep
				t.Fatalf("not the processes of the run: %q", ps)
			}
			t.Logf("scopes: %v, the run is %v: %q", scope, l, ps)
			cancel()
			select {
			case err := <-ended:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("the gate ended with %v", err)
				}
			case <-time.After(sandbox.DefaultGrace + sandbox.StopLimit + 10*time.Second):
				t.Fatal("the gate didn't end")
			}
			if !g.Idle() || !l.Gone() {
				t.Errorf("after the stop: idle %v, gone %v", g.Idle(), l.Gone())
			}
			if ps, _ := alive(); len(ps) != 0 {
				t.Errorf("still alive: %q", ps)
			}
			if ents, err := os.ReadDir(g.Scratch); err != nil || len(ents) != 0 {
				t.Errorf("left in the scratch folder: %v %v", ents, err)
			}
		})
	}
}

// kept hands out the handle of the last run.
type kept struct {
	sandbox.Runner
	last chan sandbox.Handle
}

func (k *kept) Start(ctx context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	h, err := k.Runner.Start(ctx, s)
	select {
	case <-k.last: // of the step before
	default:
	}
	k.last <- h
	return h, err
}
