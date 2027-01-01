package builder

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// The test runner says that its cuttle is "test".
func TestTheBriefOffersCuttleCheckToTheSameVersion(t *testing.T) {
	const look = `case "$BRIEF" in *"- ` + "\\`" + CheckCommand + "\\`" + `"*) echo named;; *) echo "not named";; esac
if [ -e "$CUTTLE_CONTEXT/check.json" ]; then echo "file $(cat "$CUTTLE_CONTEXT/check.json")"; else echo "no file"; fi
`
	for _, c := range []struct {
		ours, log string
		offered   bool
	}{
		{"test", "", true},
		{"test2", "runner r has cuttle test and this is test2", false},
		{"dev", "without a version of its own (dev)", false},
		{"v1+dirty", "without a version of its own (v1+dirty)", false},
		{"", "", false},
	} {
		t.Run(c.ours, func(t *testing.T) {
			e := setup(t, look+editLift)
			e.b.Version = c.ours
			var log []string
			e.b.Logf = func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
			for _, x := range []string{"one", "two"} {
				id := e.create(x, "lift")
				e.step()
				if r := e.want(id, store.Review); r.Lease != nil && r.Lease.Cuttle != "test" {
					t.Errorf("the lease says %q", r.Lease.Cuttle)
				}
			}
			var said []string
			for _, ev := range e.sink.events {
				said = append(said, ev.Text)
			}
			all := strings.Join(said, "\n")
			if strings.Count(all, "not named") == 0 != c.offered || strings.Contains(all, "no file") == c.offered || strings.Contains(all, `file {"cuttle":"test"`) != c.offered {
				t.Errorf("the agent said:\n%s", all)
			}
			why := 0
			for _, l := range log {
				if strings.Contains(l, "agents aren't told of") {
					why++
					if c.log == "" || !strings.Contains(strings.Replace(l, "runner "+e.run.c.Name, "runner r", 1), c.log) {
						t.Errorf("the log: %s", l)
					}
				}
			}
			if want := map[bool]int{true: 1}[c.log != ""]; why != want {
				t.Errorf("said why %d times, want %d", why, want)
			}
		})
	}
}

// A serve that was updated while a runner held its lease compares again.
func TestAnUpdatedCuttleComparesAgain(t *testing.T) {
	e := setup(t, editLift)
	e.b.Version = "test"
	id := e.create("x", "lift")
	e.upload()
	l := e.get(id).Lease
	if l == nil || l.Cuttle != "test" || !e.b.offersCheck(l) {
		t.Fatalf("%+v", l)
	}
	e.b.Version = "newer"
	if e.b.offersCheck(e.get(id).Lease) {
		t.Error("offered to an older runner")
	}
	if e.b.offersCheck(nil) {
		t.Error("offered without a lease")
	}
}

// The file says what stood in the request's base, not in the tree that the round starts from.
func TestWhatCuttleCheckIsGivenIsTheBase(t *testing.T) {
	const old = "name: lift\ntags:\n  - { name: Old, role: state, init: 1, retain: true }\n"
	e := setup(t, editLift)
	e.b.Version = "test"
	head, _ := e.ws.Head(e.ctx)
	files := clone(e.ws.commits[head].files)
	files["units/lift/nautilus.yaml"] = old
	files["units/lift/notes.txt"] = "a secret of nobody"
	base := e.ws.put(head, files, "base", nil)
	files = clone(files)
	files["units/lift/nautilus.yaml"] = old + "  - { name: New, role: state, init: 1, retain: true }\n"
	files["units/fresh/nautilus.yaml"] = "name: fresh\n"
	files["units/fresh/.gitignore"] = "x\n"
	parent := e.ws.put(base, files, "round", nil)
	dir := t.TempDir()
	export := filepath.Join(dir, "export")
	if err := os.MkdirAll(export, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.ws.Export(e.ctx, parent, export); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, runnerapi.CheckFile)
	if err := e.b.writeGiven(e.ctx, base, parent, export, p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "base")); !os.IsNotExist(err) {
		t.Errorf("the export of the base is left: %v", err)
	}
	b, _ := os.ReadFile(p)
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil || len(raw) != 6 || strings.Contains(string(b), "a secret of nobody") {
		t.Errorf("%v: %s", err, b)
	}
	g, err := system.ReadGiven(p)
	if err != nil {
		t.Fatal(err)
	}
	// Ingest compares with parent, so that says what stays.
	if !reflect.DeepEqual(g.Stays, []string{"units/fresh/.gitignore"}) {
		t.Errorf("what stays: %v", g.Stays)
	}
	if g.Cuttle != "test" || strings.Contains(strings.Join(g.Units, " "), "fresh") || !reflect.DeepEqual(g.Unkept["lift"], system.Marks{Names: []string{"Old"}}) {
		t.Errorf("%s", b)
	}
	// But the files are those of the tree that the round starts from: what an earlier round made isn't this one's.
	if want := slices.Sorted(maps.Keys(files)); !slices.Equal(slices.Sorted(slices.Values(g.Files)), want) || !slices.Contains(want, "units/fresh/nautilus.yaml") {
		t.Errorf("files %q, not %q", g.Files, want)
	}
	diffs, err := e.ws.Diff(e.ctx, base, parent)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := g.Change(export).Added, AddedUnits(diffs); !reflect.DeepEqual(got, want) || len(want) != 1 {
		t.Errorf("added: the command says %q, the gate %q", got, want)
	}
}

// A base whose manifest is a folder: when a file takes its place, the unit is new to both.
func TestAManifestThatWasAFolder(t *testing.T) {
	e := setup(t, editLift)
	e.b.Version = "test"
	head, _ := e.ws.Head(e.ctx)
	files := clone(e.ws.commits[head].files)
	files["units/dm/nautilus.yaml/keep"] = "x"
	base := e.ws.put(head, files, "base", nil)
	files = clone(files)
	delete(files, "units/dm/nautilus.yaml/keep")
	files["units/dm/nautilus.yaml"] = "name: dm\n"
	parent := e.ws.put(base, files, "round", nil)
	dir := t.TempDir()
	export := filepath.Join(dir, "export")
	if err := os.MkdirAll(export, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.ws.Export(e.ctx, parent, export); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, runnerapi.CheckFile)
	if err := e.b.writeGiven(e.ctx, base, parent, export, p); err != nil {
		t.Fatal(err)
	}
	g, err := system.ReadGiven(p)
	if err != nil {
		t.Fatal(err)
	}
	diffs, err := e.ws.Diff(e.ctx, base, parent)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := g.Change(export).Added, AddedUnits(diffs); !reflect.DeepEqual(got, want) || len(want) != 1 {
		t.Errorf("added: the command says %q, the gate %q", got, want)
	}
}

// Why not is said once for each runner and version, in words that fit.
func TestWhyCuttleCheckIsNotOffered(t *testing.T) {
	e := setup(t, editLift)
	e.b.Version = "v2"
	var log []string
	e.b.Logf = func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	for range 2 {
		for _, l := range []store.Lease{{Runner: "a", Cuttle: "v1"}, {Runner: "b", Cuttle: "v1"}, {Runner: "a", Cuttle: "v3"}, {Runner: "a"}} {
			if e.b.offersCheck(&l) {
				t.Errorf("offered to %+v", l)
			}
		}
	}
	want := []string{"runner a has cuttle v1 and this is v2;", "runner b has cuttle v1 and this is v2;", "runner a has cuttle v3 and this is v2;",
		"runner a took its round before this Cuttle knew of versions."}
	if len(log) != len(want) {
		t.Fatalf("%q", log)
	}
	for i, w := range want {
		if !strings.Contains(log[i], w) {
			t.Errorf("%q has no %q", log[i], w)
		}
	}
}

// folderInTheWay leaves something where the file for cuttle check goes.
type folderInTheWay struct{ ContextBuilder }

func (f folderInTheWay) Build(ctx context.Context, r store.Request, tree, dir string) error {
	d := filepath.Join(dir, runnerapi.CheckFile)
	if err := os.Mkdir(d, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(d, "half"), []byte("{"), 0o600); err != nil {
		return err
	}
	return f.ContextBuilder.Build(ctx, r, tree, dir)
}

// The file for cuttle check can't be written: the round goes on without the command.
func TestARoundGoesOnWithoutCuttleCheck(t *testing.T) {
	const look = `case "$BRIEF" in *"` + "\\`" + CheckCommand + "\\`" + `"*) echo named;; *) echo "not named";; esac
if [ -e "$CUTTLE_CONTEXT/check.json" ]; then echo "a file"; else echo "no file"; fi
`
	for _, c := range []struct {
		what  string
		env   func(t *testing.T) *env
		spoil func(e *env)
		again func(e *env, id string) // starts the round that lacks it
		said  string
	}{
		{"half of it is there", func(t *testing.T) *env { return setup(t, look+editLift) },
			func(e *env) { e.b.ContextBuilder = folderInTheWay{e.b.ContextBuilder} }, nil, "not named,no file"},
		{"after a comment", func(t *testing.T) *env { return setup(t, look+editLift) },
			func(e *env) { e.b.WS = &failWS{memWS: e.ws, base: true} },
			func(e *env, id string) { e.comment(id, "once more"); e.step() }, "named,a file,not named,no file"},
		{"the round for the drawing", func(t *testing.T) *env { return drawEnv(t, look+"rm "+warnFile) },
			func(e *env) { e.b.WS = &failWS{memWS: e.ws, base: true} }, nil, "not named,no file"},
	} {
		t.Run(c.what, func(t *testing.T) {
			e := c.env(t)
			e.b.Version = "test"
			var log []string
			e.b.Logf = func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
			c.spoil(e)
			id := e.create("x", "lift")
			e.step()
			if c.again != nil {
				e.want(id, store.Review)
				c.again(e, id)
			}
			r := e.want(id, store.Review)
			for _, x := range r.Rounds {
				if x.Drawing != nil && x.Drawing.State != store.DrawingTaken {
					t.Errorf("round %d: %+v", x.N, x.Drawing)
				}
			}
			var said []string
			for _, ev := range e.sink.events {
				for _, l := range strings.Split(ev.Text, "\n") {
					if strings.HasSuffix(l, "named") || strings.HasSuffix(l, " file") {
						said = append(said, l)
					}
				}
			}
			if got := strings.Join(said, ","); got != c.said {
				t.Errorf("the agent said %q, want %q", got, c.said)
			}
			if n := strings.Count(strings.Join(log, "\n"), "in this round, since the file for it can't be written: "); n != 1 {
				t.Errorf("logged %d times: %q", n, log)
			}
		})
	}
}
