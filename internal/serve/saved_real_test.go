package serve

// What a unit's saved values go through when a change fails, with a real naut
// (CUTTLE_TEST_NAUT) under the real NautHost, Supervisor and Reconciler. The only fake is
// Health, which fails for the commits named sick, as for a unit whose program faults.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

type sickHost struct {
	*NautHost
	sick map[string]bool
}

func (s sickHost) Health(ctx context.Context, unit string) error {
	if c := s.Running()[unit]; s.sick[c] {
		return fmt.Errorf("sick on %s (this test's fake)", c)
	}
	return s.NautHost.Health(ctx, unit)
}

const countProgram = `PROGRAM P
VAR_EXTERNAL Counter : DINT; END_VAR
Counter := Counter + 1;
END_PROGRAM
`

// probeTree is a system tree with one unit, probe.
func probeTree(t *testing.T, tags, program string) string {
	t.Helper()
	dir := t.TempDir()
	u := filepath.Join(dir, "units", "probe")
	if err := os.MkdirAll(u, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := "name: probe\ntasks:\n  - program: p.st\n    scan: 100ms\nretain: {}\ntags:\n" + tags +
		"  - { name: Counter, role: state, type: DINT, init: 0, retain: true }\n"
	for name, body := range map[string]string{
		filepath.Join(u, "nautilus.yaml"): manifest,
		filepath.Join(u, "p.st"):          program,
		filepath.Join(dir, "system.yaml"): "version: 1\ninstances: [{name: dev-1}]\nassign: [{unit: probe, on: dev-1}]\n",
	} {
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type savedRig struct {
	t   *testing.T
	h   *NautHost
	r   *reconcile.Reconciler
	ctx context.Context
}

func newSavedRig(t *testing.T, trees map[string]string, sick ...string) *savedRig {
	t.Helper()
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT is not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT to run against a real naut")
	}
	pool, _ := NewPool(18500, 18560)
	sup := NewSupervisor(pool)
	ctx, cancel := context.WithCancel(context.Background())
	export := func(c context.Context, commit, dir string) error {
		src, ok := trees[commit]
		if !ok {
			return fmt.Errorf("no commit %s", commit)
		}
		return copyExport(src)(c, commit, dir)
	}
	h := &NautHost{Naut: naut, StateDir: t.TempDir(), Export: export, Sup: sup, Ctx: ctx}
	t.Cleanup(func() { h.StopAll(); sup.StopAll(); cancel() })
	s := map[string]bool{}
	for _, c := range sick {
		s[c] = true
	}
	// 8 s: a sick version runs past naut's first save (2 s) and a SaveRetain tick, as it
	// does in the 30 s of a real serve.
	return &savedRig{t: t, h: h, ctx: ctx,
		r: &reconcile.Reconciler{Host: sickHost{h, s}, Instance: "dev-1", HealthWait: 8 * time.Second}}
}

func (g *savedRig) apply(req contract.ApplyRequest) contract.UnitApply {
	g.t.Helper()
	res, err := g.r.Apply(g.ctx, req)
	if err != nil || len(res.Units) != 1 {
		g.t.Fatalf("apply %s: %+v %v", req.Commit, res, err)
	}
	return res.Units[0]
}

func (g *savedRig) tags() map[string]any {
	g.t.Helper()
	var s struct {
		Tags map[string]any `json:"tags"`
		Scan struct {
			RetainErrors    int    `json:"retainErrors"`
			LastRetainError string `json:"lastRetainError"`
		} `json:"scan"`
	}
	if err := get(g.ctx, &http.Client{Timeout: 5 * time.Second}, fmt.Sprintf("http://127.0.0.1:%d/api/state", g.h.Port("probe")), &s); err != nil {
		g.t.Fatal(err)
	}
	g.t.Logf("unit says: tags %v, retainErrors %d, lastRetainError %q", s.Tags, s.Scan.RetainErrors, s.Scan.LastRetainError)
	return s.Tags
}

// write is an operator's write of a setpoint.
func (g *savedRig) write(name string, value any) {
	g.t.Helper()
	b, _ := json.Marshal(map[string]any{"name": name, "value": value})
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/api/tags", g.h.Port("probe")), "application/json", strings.NewReader(string(b)))
	if err != nil {
		g.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		g.t.Fatalf("write %s: %s", name, resp.Status)
	}
}

func (g *savedRig) saved() string {
	b, _ := os.ReadFile(g.h.retainPath("probe"))
	return strings.Join(strings.Fields(string(b)), "")
}

// A change that retypes a setpoint and whose unit is unhealthy rolls back. The person was
// told "apply failed, rolled back", so the unit must hold what it held before the apply.
func TestAFailedApplyKeepsSavedValues(t *testing.T) {
	for _, tc := range []struct {
		name, tagsNew string
	}{
		{"control: the failed change retypes nothing", "  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }\n  - { name: Same, role: setpoint, type: REAL, init: 9.0 }\n"},
		{"the failed change retypes LevelSP", "  - { name: LevelSP, role: setpoint, type: DINT, init: 62 }\n  - { name: Same, role: setpoint, type: REAL, init: 9.0 }\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := probeTree(t, "  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }\n  - { name: Same, role: setpoint, type: REAL, init: 9.0 }\n", countProgram)
			g := newSavedRig(t, map[string]string{"c1": old, "c2": probeTree(t, tc.tagsNew, countProgram)}, "c2")
			if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
				t.Fatalf("first apply: %+v", ua)
			}
			g.write("LevelSP", 71.5)
			g.write("Same", 13.5)
			time.Sleep(3 * time.Second) // naut saves
			ua := g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"probe": {"nautilus.yaml"}}})
			if ua.OK || !ua.RolledBack || ua.Commit != "c1" {
				t.Fatalf("the apply of c2 should fail and roll back: %+v", ua)
			}
			t.Logf("apply: %+v", ua)
			got := g.tags()
			t.Logf("cuttle's copy: %s", g.saved())
			if got["LevelSP"] != 71.5 || got["Same"] != 13.5 {
				t.Errorf("after the roll-back to c1 the unit holds LevelSP=%v Same=%v, the operator had set 71.5 and 13.5", got["LevelSP"], got["Same"])
			}
		})
	}
}

// What the failed version did to values that it restored is kept too: it refused nothing at
// its start, so nothing is in a list of "lost" values, and the roll-back starts on its file.
//   - Tbl gets longer: the saved [7,8] fits 3 elements, the saved [7,8,1] doesn't fit 2 again.
//   - Total is restored, and the failed version's program sets it to 0.
func TestARollBackUndoesWhatTheFailedVersionTook(t *testing.T) {
	const oldTags = "  - { name: Tbl, role: setpoint, type: \"ARRAY[1..2] OF INT\", init: [1, 1] }\n  - { name: Total, role: setpoint, type: REAL, init: 0.0 }\n"
	const newTags = "  - { name: Tbl, role: setpoint, type: \"ARRAY[1..3] OF INT\", init: [1, 1, 1] }\n  - { name: Total, role: state, type: REAL, init: 0.0, retain: true }\n"
	const newProgram = "PROGRAM P\nVAR_EXTERNAL Counter : DINT; Total : REAL; END_VAR\nCounter := Counter + 1;\nTotal := 0.0;\nEND_PROGRAM\n"
	g := newSavedRig(t, map[string]string{"c1": probeTree(t, oldTags, countProgram), "c2": probeTree(t, newTags, newProgram)}, "c2")
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("first apply: %+v", ua)
	}
	g.write("Tbl", []int{7, 8})
	g.write("Total", 1234.5)
	time.Sleep(3 * time.Second)
	if got := g.tags(); !reflect.DeepEqual(got["Tbl"], []any{7.0, 8.0}) || got["Total"] != 1234.5 {
		t.Fatalf("before the change: %v", got)
	}
	// The failed version's own start, seen while it runs: does it refuse anything?
	done := make(chan contract.UnitApply, 1)
	go func() {
		done <- g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"probe": {"nautilus.yaml", "p.st"}}})
	}()
	for i := 0; i < 50 && g.h.Running()["probe"] != "c2"; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(3 * time.Second)
	if g.h.Running()["probe"] == "c2" && g.h.Port("probe") != 0 {
		t.Log("the failed version c2, while it runs:")
		g.tags()
	}
	ua := <-done
	if ua.OK || !ua.RolledBack || ua.Commit != "c1" {
		t.Fatalf("the apply of c2 should fail and roll back: %+v", ua)
	}
	got := g.tags()
	t.Logf("cuttle's copy: %s", g.saved())
	if !reflect.DeepEqual(got["Tbl"], []any{7.0, 8.0}) {
		t.Errorf("after the roll-back Tbl is %v, was [7 8]", got["Tbl"])
	}
	if got["Total"] != 1234.5 {
		t.Errorf("after the roll-back Total is %v, was 1234.5", got["Total"])
	}
}

// Main keeps the failed change, so every start of Cuttle starts the unit on it again and
// puts it back (StartPlan.Back). A value that the operator typed in again after the first
// loss is lost again at each restart of Cuttle.
func TestAStartOnAFailedCommitKeepsSavedValues(t *testing.T) {
	const oldTags = "  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }\n"
	const newTags = "  - { name: LevelSP, role: setpoint, type: DINT, init: 62 }\n"
	g := newSavedRig(t, map[string]string{"c1": probeTree(t, oldTags, countProgram), "c2": probeTree(t, newTags, countProgram)}, "c2")
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("first apply: %+v", ua)
	}
	g.write("LevelSP", 71.5)
	time.Sleep(3 * time.Second)
	if ua := g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"probe": {"nautilus.yaml"}}}); !ua.RolledBack {
		t.Fatalf("the apply of c2 should roll back: %+v", ua)
	}
	g.write("LevelSP", 71.5) // the operator saw 62 and typed it in again
	time.Sleep(3 * time.Second)
	if got := g.tags(); got["LevelSP"] != 71.5 {
		t.Fatalf("typed in again: %v", got)
	}
	g.h.StopAll()                                                                              // cuttle serve ends
	ua := g.apply(contract.ApplyRequest{Commit: "c2", Back: map[string]string{"probe": "c1"}}) // and starts
	if ua.OK || !ua.RolledBack || ua.Commit != "c1" {
		t.Fatalf("the start on c2 should fail and go back to c1: %+v", ua)
	}
	if got := g.tags(); got["LevelSP"] != 71.5 {
		t.Errorf("after a restart of Cuttle the unit holds LevelSP=%v, the operator had typed 71.5 in again", got["LevelSP"])
	}
}

// Nothing is retyped, and an operator writes while the failed version is tried. The old
// version runs on its own state again, and the result names what that undid, without a value.
func TestAWriteDuringAFailedApplyIsNamed(t *testing.T) {
	const tags = "  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }\n  - { name: Recipe, role: setpoint, type: \"ARRAY[1..2] OF INT\", init: [1, 1] }\n"
	g := newSavedRig(t, map[string]string{"c1": probeTree(t, tags, countProgram), "c2": probeTree(t, tags, countProgram+"(* c2 *)\n")}, "c2")
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK || ua.NoCopy {
		t.Fatalf("first apply: %+v", ua)
	}
	g.write("LevelSP", 71.5)
	time.Sleep(3 * time.Second)
	done := make(chan contract.UnitApply, 1)
	go func() {
		done <- g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"probe": {"p.st"}}})
	}()
	for range 100 {
		if g.h.Running()["probe"] == "c2" && g.h.Health(g.ctx, "probe") == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	g.write("LevelSP", 88.25)
	g.write("Recipe", []int{5, 6})
	for range 20 { // as serve's timer does, all through the window and the roll-back
		g.h.SaveRetain()
		time.Sleep(500 * time.Millisecond)
	}
	ua := <-done
	g.h.SaveRetain()
	if ua.OK || !ua.RolledBack || ua.Commit != "c1" || ua.Undone == nil || !ua.Undone.Back {
		t.Fatalf("the apply of c2 should fail and roll back on the copy: %+v", ua)
	}
	if got := g.tags(); got["LevelSP"] != 71.5 || !reflect.DeepEqual(got["Recipe"], []any{1.0, 1.0}) {
		t.Errorf("after the roll-back: %v", got)
	}
	names := map[string][]string{}
	for _, l := range ua.Undone.Lines {
		names[l.Kind] = l.Names
	}
	want := map[string][]string{contract.UndoneTyped: {"LevelSP"}, contract.UndoneEither: {"Recipe"}, contract.UndoneRest: {"Counter"}}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("undone: %v, want %v", names, want)
	}
	b, _ := json.Marshal(ua)
	for _, v := range []string{"88.25", "71.5", "[5,6]", "anonymous"} {
		if strings.Contains(string(b), v) {
			t.Errorf("the result gives %s away: %s", v, b)
		}
	}
}
