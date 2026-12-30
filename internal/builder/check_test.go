package builder

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
	if err := json.Unmarshal(b, &raw); err != nil || len(raw) != 3 {
		t.Errorf("%v: %s", err, b)
	}
	g, err := system.ReadGiven(p)
	if err != nil {
		t.Fatal(err)
	}
	if g.Cuttle != "test" || strings.Contains(strings.Join(g.Units, " "), "fresh") || !reflect.DeepEqual(g.Unkept["lift"], system.Marks{Names: []string{"Old"}}) {
		t.Errorf("%s", b)
	}
	diffs, err := e.ws.Diff(e.ctx, base, parent)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := g.Change(export).Added, AddedUnits(diffs); !reflect.DeepEqual(got, want) || len(want) != 1 {
		t.Errorf("added: the command says %q, the gate %q", got, want)
	}
}
