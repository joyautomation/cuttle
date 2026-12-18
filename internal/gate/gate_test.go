package gate

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

// A fake naut: prints the JSON in $FAKE_OUT (read from a file next to the
// unit's scratch is not possible, so the script reads the unit's own
// check.json) and exits with check.exit.
const fakeNaut = `#!/bin/sh
case "$1 $2" in
"check --json") [ "$3" = . ] || { echo "bad args: $*" >&2; exit 64; } ;;
"test -json") [ "$3" = -fail-on-skip ] && [ "$4" = . ] || { echo "bad args: $*" >&2; exit 64; }
  [ -f stderr ] && cat stderr >&2
  [ -f hang ] && sleep 30
  cat test.json 2>/dev/null
  exit $(cat test.exit 2>/dev/null || echo 0) ;;
"hmi build") [ "$3" = . ] || { echo "bad args: $*" >&2; exit 64; }
  cat hmi.out 2>/dev/null
  exit $(cat hmi.exit 2>/dev/null || echo 0) ;;
*) echo "bad args: $*" >&2; exit 64 ;;
esac
if grep -q '^name: probe$' nautilus.yaml 2>/dev/null; then # the gate's own page
  echo run >>"$(dirname "$0")/probe.runs"
  cat "$(dirname "$0")/probe.json"
  [ -f "$(dirname "$0")/probe.hang" ] && sleep 30
  exit $(cat "$(dirname "$0")/probe.exit" 2>/dev/null || echo 0)
fi
[ -f stderr ] && cat stderr >&2
[ -f sleep ] && sleep 30
[ -f big ] && { head -c 5000000 /dev/zero | tr '\0' x; exit 0; }
cat check.json 2>/dev/null
exit $(cat check.exit 2>/dev/null || echo 0)
`

func setup(t *testing.T, units map[string]map[string]string) (*Gate, string) {
	t.Helper()
	t.Setenv(sandbox.UnsafeEnv, "1")
	dir := t.TempDir()
	naut := filepath.Join(dir, "naut")
	if err := os.WriteFile(naut, []byte(fakeNaut), 0o755); err != nil {
		t.Fatal(err)
	}
	exp := filepath.Join(dir, "export")
	for u, files := range units {
		if _, has := files["nautilus.yaml"]; !has {
			p := filepath.Join(exp, "units", u, "nautilus.yaml")
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte("name: "+u+"\n"), 0o644)
		}
		for name, body := range files {
			p := filepath.Join(exp, "units", u, name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte(body), 0o644)
		}
	}
	os.MkdirAll(exp, 0o755)
	writeSystem(exp, units)
	return &Gate{Naut: naut, Runner: &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Gate}}, Scratch: filepath.Join(dir, "scratch"), Timeout: 20 * time.Second}, exp
}

func run(t *testing.T, g *Gate, exp string, units ...string) []store.GateStep {
	t.Helper()
	steps, err := g.Run(context.Background(), builder.GateSpec{RequestID: "r-20261212-0001", Round: 1, Dir: exp, Units: units})
	if err != nil {
		t.Fatal(err)
	}
	return only(steps, store.StepCheck)
}

// only keeps one kind of step, for the tests of naut check alone.
func only(steps []store.GateStep, name store.GateStepName) []store.GateStep {
	var out []store.GateStep
	for _, s := range steps {
		if s.Step == name {
			out = append(out, s)
		}
	}
	return out
}

const clean = `{"schema":1,"render":"no-hmi","files":2,"errors":0,"warnings":1,"infos":0,"diagnostics":[{"file":"main.st","line":3,"severity":"warning","id":"st/unused","message":"x unused"}]}`
const dirty = `{"schema":1,"render":"no-hmi","files":1,"errors":1,"warnings":0,"infos":0,"diagnostics":[{"file":"main.st","line":3,"col":6,"severity":"error","id":"st/compile","message":"undeclared\u0007 y"}]}`

func TestCleanUnitPassesAndKeepsWarnings(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"lift": {"check.json": clean}})
	st := run(t, g, exp, "lift")
	if len(st) != 1 || !st[0].OK || st[0].Unit != "lift" || st[0].Step != store.StepCheck {
		t.Fatalf("%+v", st)
	}
	if len(st[0].Diagnostics) != 1 || st[0].Diagnostics[0].Severity != store.SevWarning || st[0].Diagnostics[0].Line != 3 {
		t.Fatalf("%+v", st[0].Diagnostics)
	}
}

func TestErrorsFailWithDiagnosticsCleaned(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"lift": {"check.json": dirty, "check.exit": "1"}})
	st := run(t, g, exp, "lift")
	if st[0].OK || len(st[0].Diagnostics) != 1 || st[0].Diagnostics[0].ID != "st/compile" || strings.Contains(st[0].Diagnostics[0].Message, "\a") {
		t.Fatalf("%+v", st)
	}
}

func TestEveryFailureShapeFails(t *testing.T) {
	cases := map[string]map[string]string{
		"exit 1 with clean JSON":     {"check.json": clean, "check.exit": "1"},
		"errors count only":          {"check.json": `{"schema":1,"render":"no-hmi","files":1,"errors":2,"diagnostics":[]}`},
		"ok false":                   {"check.json": `{"schema":1,"render":"no-hmi","files":1,"ok":false,"errors":0,"diagnostics":[]}`},
		"complete false":             {"check.json": `{"schema":1,"render":"no-hmi","files":1,"ok":true,"complete":false,"errors":0,"diagnostics":[]}`},
		"unknown severity":           {"check.json": `{"schema":1,"render":"no-hmi","files":1,"errors":0,"diagnostics":[{"severity":"fatal","message":"m"}]}`},
		"wrong schema":               {"check.json": `{"schema":2,"render":"no-hmi","files":1,"errors":0,"diagnostics":[]}`},
		"nothing compiled (files 0)": {"check.json": `{"schema":1,"render":"no-hmi","files":0,"errors":0,"diagnostics":[]}`},
		"minimal object":             {"check.json": `{}`},
		"missing files field":        {"check.json": `{"schema":1,"render":"no-hmi","errors":0,"diagnostics":[]}`},
		"missing diagnostics":        {"check.json": `{"schema":1,"render":"no-hmi","files":1,"errors":0}`},
		"null diagnostics":           {"check.json": `{"schema":1,"render":"no-hmi","files":1,"errors":0,"diagnostics":null}`},
		"trailing data":              {"check.json": clean + ` {"x":1}`},
		"second document":            {"check.json": clean + "\n" + clean},
		"negative errors":            {"check.json": `{"schema":1,"render":"no-hmi","files":1,"errors":-1,"diagnostics":[]}`},
		"not JSON":                   {"check.json": "panic: boom"},
		"empty output, exit 0":       {"main.st": "x"},
		"oversize output":            {"big": ""},
	}
	for name, files := range cases {
		g, exp := setup(t, map[string]map[string]string{"u": files})
		st := run(t, g, exp, "u")
		if len(st) != 1 || st[0].OK || len(st[0].Diagnostics) == 0 {
			t.Errorf("%s: %+v", name, st)
		}
	}
}

func TestTimeoutIsAFailingStep(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": {"sleep": ""}})
	g.Timeout = 300 * time.Millisecond
	st := run(t, g, exp, "u")
	if st[0].OK || st[0].Diagnostics[0].ID != "cuttle/timeout" {
		t.Fatalf("%+v", st)
	}
}

func TestSeveralUnitsAndARemovedUnit(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{
		"a": {"check.json": clean}, "b": {"check.json": dirty, "check.exit": "1"}})
	st := run(t, g, exp, "a", "b", "gone")
	if len(st) != 2 || !st[0].OK || st[1].OK {
		t.Fatalf("%+v", st)
	}
}

func TestEmptyChangeGivesOnePassingInfoStep(t *testing.T) {
	g, exp := setup(t, nil)
	st := run(t, g, exp)
	if len(st) != 1 || !st[0].OK || st[0].Diagnostics[0].Severity != store.SevInfo {
		t.Fatalf("%+v", st)
	}
}

func runChanged(t *testing.T, g *Gate, exp string, changed []string, units ...string) []store.GateStep {
	t.Helper()
	st, err := g.Run(context.Background(), builder.GateSpec{RequestID: "r-20261212-0001", Round: 1, Dir: exp, Units: units, Changed: changed})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// system.yaml is covered by cuttle check; a removed unit is covered only
// when system.yaml no longer assigns it.
func TestSystemYamlAndUnassignedRemovalPass(t *testing.T) {
	g, exp := setup(t, nil)
	for _, changed := range [][]string{{"system.yaml"}, {"units/gone/main.st"}, {"system.yaml", "units/gone/main.st"}} {
		st := runChanged(t, g, exp, changed, builderUnits(changed)...)
		if len(st) != 1 || !st[0].OK || st[0].Step != store.StepCuttleCheck {
			t.Errorf("%v: %+v", changed, st)
		}
	}
}

// runner-labels.yaml is covered by cuttle check too: a good map or none at
// all passes, a bad one fails, and a file that only looks like it isn't
// covered.
func TestRunnerLabelsInTheGate(t *testing.T) {
	g, exp := setup(t, nil)
	p := filepath.Join(exp, "runner-labels.yaml")
	run := func() []store.GateStep { return runChanged(t, g, exp, []string{"runner-labels.yaml"}) }
	if st := run(); !allOK(st) {
		t.Errorf("a deleted map: %+v", st)
	}
	os.WriteFile(p, []byte("version: 1\nneeds: {all: [in-plant]}\n"), 0o644)
	if st := run(); !allOK(st) {
		t.Errorf("a good map: %+v", st)
	}
	os.WriteFile(p, []byte("version: 1\nneeds: {logic: [in-plant]}\n"), 0o644)
	if st := run(); allOK(st) || !hasID(st, "cuttle/runner-labels") {
		t.Errorf("a bad map: %+v", st)
	}
	os.Remove(p)
	for _, other := range []string{"Runner-Labels.yaml", "runner-labels.yml", "units/runner-labels.yaml"} {
		if st := runChanged(t, g, exp, []string{other}); allOK(st) || !hasID(st, "cuttle/unchecked") {
			t.Errorf("%s: %+v", other, st)
		}
	}
}

func builderUnits(changed []string) []string { return builder.Units(changed) }

// A unit still assigned but gone, or a system.yaml that breaks, fails.
func TestRemovedButAssignedUnitFails(t *testing.T) {
	g, exp := setup(t, nil)
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: gone, on: a}]\n"), 0o644)
	st := runChanged(t, g, exp, []string{"units/gone/main.st"}, "gone")
	if allOK(st) || !hasID(st, "cuttle/unit-missing") || !hasID(st, "cuttle/unchecked") {
		t.Fatalf("%+v", st)
	}
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\nbogus: 1\n"), 0o644)
	st = runChanged(t, g, exp, []string{"units/gone/main.st"}, "gone")
	if allOK(st) || !hasID(st, "cuttle/system-schema") || !hasID(st, "cuttle/unchecked") {
		t.Fatalf("a system.yaml that does not parse must leave a removed unit unchecked: %+v", st)
	}
	os.Remove(filepath.Join(exp, "system.yaml"))
	st = runChanged(t, g, exp, []string{"system.yaml"})
	if allOK(st) {
		t.Fatalf("deleted system.yaml passed: %+v", st)
	}
}

func allOK(st []store.GateStep) bool {
	for _, s := range st {
		if !s.OK {
			return false
		}
	}
	return len(st) > 0
}

func hasID(st []store.GateStep, id string) bool {
	for _, s := range st {
		for _, d := range s.Diagnostics {
			if d.ID == id {
				return true
			}
		}
	}
	return false
}

func TestBadUnitNameIsAFailingStepNotAFault(t *testing.T) {
	g, exp := setup(t, nil)
	for _, bad := range []string{"../x", "Big", "a b", ""} {
		st := runChanged(t, g, exp, []string{"units/x/y"}, bad)
		if len(st) < 1 || st[0].OK || st[0].Diagnostics[0].ID != "cuttle/bad-unit-name" {
			t.Errorf("%q: %+v", bad, st)
		}
	}
}

// One checked unit must not make a change green when other paths in it are
// not covered by naut check.
func TestMixedChangeIsNotGreen(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"ok": {"check.json": clean}})
	st := runChanged(t, g, exp, []string{"units/ok/x.st", "system.yaml", "README.md", "units/gone/program.st"}, "ok", "gone")
	last := st[len(st)-1]
	if allOK(st) || last.OK || last.Diagnostics[0].ID != "cuttle/unchecked" ||
		!strings.Contains(last.Diagnostics[0].Message, "README.md") || strings.Contains(last.Diagnostics[0].Message, "system.yaml") || strings.Contains(last.Diagnostics[0].Message, "units/gone") ||
		strings.Contains(last.Diagnostics[0].Message, "units/ok/x.st") {
		t.Fatalf("%+v", st)
	}
	// All changed paths inside the checked unit: green.
	if st := runChanged(t, g, exp, []string{"units/ok/x.st"}, "ok"); !allOK(st) {
		t.Fatalf("%+v", st)
	}
}

func TestUnitThatIsNotADirectoryFails(t *testing.T) {
	g, exp := setup(t, nil)
	os.MkdirAll(filepath.Join(exp, "units"), 0o755)
	os.WriteFile(filepath.Join(exp, "units", "u"), []byte("x"), 0o644)
	st := runChanged(t, g, exp, []string{"units/u"}, "u")
	if len(st) < 1 || st[0].OK || st[0].Diagnostics[0].ID != "cuttle/unit-not-a-directory" {
		t.Fatalf("%+v", st)
	}
}

func TestErrorPastTheCapIsStillAFailureAndShownFirst(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`{"schema":1,"render":"no-hmi","files":1,"errors":0,"diagnostics":[`)
	for i := 0; i < 250; i++ {
		sb.WriteString(`{"severity":"warning","message":"w"},`)
	}
	sb.WriteString(`{"severity":"error","id":"st/compile","message":"late"}]}`)
	g, exp := setup(t, map[string]map[string]string{"u": {"check.json": sb.String()}})
	st := run(t, g, exp, "u")
	if st[0].OK || st[0].Diagnostics[0].ID != "st/compile" || len(st[0].Diagnostics) != maxDiags+1 {
		t.Fatalf("%v %d", st[0].OK, len(st[0].Diagnostics))
	}
}

func TestParentCancelIsAnErrorNotAVerdict(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": {"sleep": ""}})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(200 * time.Millisecond); cancel() }()
	if _, err := g.Run(ctx, builder.GateSpec{Dir: exp, Units: []string{"u"}, Changed: []string{"units/u/x"}}); err == nil {
		t.Fatal("a cancelled run gave a verdict")
	}
}

func TestStderrIsKeptInTheFailureDetail(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": {"check.json": "oops", "stderr": "chrome: no display"}})
	st := run(t, g, exp, "u")
	if st[0].OK || !strings.Contains(st[0].Diagnostics[0].Message, "stderr: chrome: no display") {
		t.Fatalf("%+v", st)
	}
}

func TestFaultsAreErrorsNotVerdicts(t *testing.T) {
	g, exp := setup(t, map[string]map[string]string{"u": {"check.json": clean}})
	g.Naut = "relative/naut"
	if _, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"u"}}); err == nil {
		t.Fatal("relative naut path accepted")
	}
	g.Naut = filepath.Join(filepath.Dir(exp), "naut")
	// The runner refuses (UnsafeEnv off): the gate could not run.
	t.Setenv(sandbox.UnsafeEnv, "0")
	if _, err := g.Run(context.Background(), builder.GateSpec{Dir: exp, Units: []string{"u"}}); err == nil {
		t.Fatal("a runner that refuses to start gave a verdict")
	}
}

func TestBindsAreReadOnlyForTheExport(t *testing.T) {
	var got sandbox.Spec
	g, exp := setup(t, map[string]map[string]string{"u": {"check.json": clean}})
	g.Runner = specRunner{inner: g.Runner, on: func(s sandbox.Spec) { got = s }}
	run(t, g, exp, "u")
	if got.Profile != sandbox.Gate || len(got.ReadWrite) != 1 || got.ReadWrite[0].Dst != "/scratch" {
		t.Fatalf("%+v", got)
	}
	if len(got.ReadOnly) != 2 || got.ReadOnly[0] != (sandbox.Bind{Src: g.Naut, Dst: "/cuttle-bin/naut"}) ||
		got.ReadOnly[1] != (sandbox.Bind{Src: filepath.Join(exp, "units", "u"), Dst: "/work"}) {
		t.Fatalf("read-only binds: %+v", got.ReadOnly)
	}
	if len(got.Env) != 2 || got.Env["HOME"] != "/scratch" || got.Env["TMPDIR"] != "/scratch" {
		t.Fatalf("env: %+v", got.Env)
	}
	if strings.Join(got.Argv, " ") != "/cuttle-bin/naut check --json ." || got.Dir != "/work" {
		t.Fatalf("argv: %v dir %s", got.Argv, got.Dir)
	}
}

type specRunner struct {
	inner sandbox.Runner
	on    func(sandbox.Spec)
}

func (s specRunner) Start(ctx context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
	s.on(sp)
	return s.inner.Start(ctx, sp)
}

// writeSystem assigns every unit directory in the map that has a valid name.
func writeSystem(exp string, units map[string]map[string]string) {
	var b strings.Builder
	b.WriteString("version: 1\ninstances:\n  - name: dev-1\nassign:\n")
	n := 0
	for u := range units {
		if validUnit(u) {
			b.WriteString("  - { unit: " + u + ", on: dev-1 }\n")
			n++
		}
	}
	if n == 0 {
		b.Reset()
		b.WriteString("version: 1\ninstances:\n  - name: dev-1\n")
	}
	os.WriteFile(filepath.Join(exp, "system.yaml"), []byte(b.String()), 0o644)
}
