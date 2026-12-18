package diagram

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
)

func shaOf(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

const manifest = `name: lift
tasks:
  - program: seq.ld
  - name: level
    program: programs/lvl.fbd
  - program: perm.sfc
  - program: stats.st
`

func logicCommits() map[string]map[string]string {
	return map[string]map[string]string{
		"c1": {
			"units/lift/nautilus.yaml":    manifest,
			"units/lift/seq.ld":           "SEQ rung\n",
			"units/lift/programs/lvl.fbd": "LVL net\n",
			"units/lift/perm.sfc":         "PERM step\n",
			"units/lift/stats.st":         "PROGRAM s\n",
			"units/lift/lib/a.st":         "FUNCTION_BLOCK A END_FUNCTION_BLOCK\n",
		},
		"c2": {
			"units/lift/nautilus.yaml": manifest,
			"units/lift/seq.ld":        "SEQ rung changed\n",
			"units/lift/lib/a.st":      "FUNCTION_BLOCK A END_FUNCTION_BLOCK\n",
		},
	}
}

// The task is found from the commit's own manifest by naut's rule (the first
// task is main; the others by name:, else by the program's file name), and the
// answer carries the hash of the composed text (libraries, then the file).
func TestLogicFindsTheTaskFileAndHashesTheComposedText(t *testing.T) {
	m, _, _ := setup(t, logicCommits())
	ctx := context.Background()
	for _, c := range []struct{ task, path, lang, src string }{
		{"main", "units/lift/seq.ld", "ld", "FUNCTION_BLOCK A END_FUNCTION_BLOCK\nSEQ rung\n"},
		{"", "units/lift/seq.ld", "ld", "FUNCTION_BLOCK A END_FUNCTION_BLOCK\nSEQ rung\n"},
		{"level", "units/lift/programs/lvl.fbd", "fbd", "FUNCTION_BLOCK A END_FUNCTION_BLOCK\nLVL net\n"},
		{"perm", "units/lift/perm.sfc", "sfc", "FUNCTION_BLOCK A END_FUNCTION_BLOCK\nPERM step\n"},
	} {
		r, err := m.Logic(ctx, "c1", "lift", c.task)
		if err != nil {
			t.Fatalf("%q: %v", c.task, err)
		}
		if r.Path != c.path || r.Lang != c.lang || r.Diagram.Fallback != "" || r.Diagram.Model == nil {
			t.Errorf("%q: %+v", c.task, r)
		}
		if r.SourceSHA256 != shaOf(c.src) || r.SourceBytes != len(c.src) {
			t.Errorf("%q: hash %s bytes %d, want %s %d", c.task, r.SourceSHA256, r.SourceBytes, shaOf(c.src), len(c.src))
		}
	}
	// the same task at another commit is that commit's file
	a, _ := m.Logic(ctx, "c1", "lift", "main")
	b, err := m.Logic(ctx, "c2", "lift", "main")
	if err != nil || a.SourceSHA256 == b.SourceSHA256 {
		t.Errorf("a commit's own file: %v %s %s", err, a.SourceSHA256, b.SourceSHA256)
	}
}

func TestLogicNoSuchTaskOrUnit(t *testing.T) {
	m, _, _ := setup(t, logicCommits())
	ctx := context.Background()
	for _, c := range []struct{ commit, unit, task string }{
		{"c1", "lift", "nope"},    // no such task
		{"c1", "other", "main"},   // no such unit
		{"c2", "lift", "level"},   // the task is in the manifest, the file is not in c2: not found is a fallback, see below
		{"c1", "lift", "../x"},    // not a task name
		{"c1", "../lift", "main"}, // not a unit name
		{"nope", "lift", "main"},  // no such commit
	} {
		r, err := m.Logic(ctx, c.commit, c.unit, c.task)
		var ae *api.Error
		if c.commit == "c2" {
			if err != nil || r.Diagram.Fallback == "" || r.Diagram.Model != nil {
				t.Errorf("%v: file gone: %+v %v", c, r, err)
			}
			continue
		}
		if c.commit == "nope" {
			if err == nil && r.Diagram.Fallback == "" {
				t.Errorf("%v: %+v", c, r)
			}
			continue
		}
		if !errors.As(err, &ae) || ae.Code != api.CodeNotFound {
			t.Errorf("%v: %+v %v, want not_found", c, r, err)
		}
	}
}

// A task in ST has no diagram: a fallback with the reason, not an error.
func TestLogicSTTask(t *testing.T) {
	m, _, _ := setup(t, logicCommits())
	r, err := m.Logic(context.Background(), "c1", "lift", "stats")
	if err != nil || r.Diagram.Model != nil || !strings.Contains(r.Diagram.Fallback, "text") {
		t.Errorf("%+v %v", r, err)
	}
}

func TestLogicIsCachedPerCommitAndTask(t *testing.T) {
	m, _, log := setup(t, logicCommits())
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := m.Logic(ctx, "c1", "lift", "main"); err != nil {
			t.Fatal(err)
		}
	}
	if n := runs(t, log); n != 2 { // compose + diagram model, once
		t.Errorf("runs %d, want 2", n)
	}
	if _, err := m.Logic(ctx, "c2", "lift", "main"); err != nil {
		t.Fatal(err)
	}
	if n := runs(t, log); n != 4 {
		t.Errorf("runs %d, want 4", n)
	}
}

// If naut cannot compose the program, there is no hash, so no diagram: a
// fallback, and the viewer shows text.
func TestLogicComposeFailureIsAFallback(t *testing.T) {
	c := logicCommits()
	c["c1"]["units/lift/nocompose"] = "x"
	m, _, _ := setup(t, c)
	r, err := m.Logic(context.Background(), "c1", "lift", "main")
	if err != nil || r.Diagram.Model != nil || r.SourceSHA256 != "" || r.Diagram.Fallback == "" {
		t.Errorf("%+v %v", r, err)
	}
}

func TestLogicKeyShapedModelFallsBack(t *testing.T) {
	c := logicCommits()
	c["c1"]["units/lift/seq.ld"] = "password: sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123456789ABCDEFGH\n"
	m, _, _ := setup(t, c)
	r, err := m.Logic(context.Background(), "c1", "lift", "main")
	if err != nil || r.Diagram.Model != nil || r.Diagram.Fallback == "" {
		t.Errorf("%+v %v", r, err)
	}
}

// The path found in the manifest can come from an agent's approved change:
// it must stay inside the unit's folder and must not pass through a link.
func TestPickTaskPathRules(t *testing.T) {
	root := t.TempDir()
	udir := filepath.Join(root, "unit")
	outside := filepath.Join(root, "outside")
	os.MkdirAll(filepath.Join(udir, "programs"), 0o755)
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "x.ld"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(udir, "ok.ld"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(udir, "programs", "ok.fbd"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(udir, ".hid.ld"), []byte("x"), 0o644)
	os.Symlink(outside, filepath.Join(udir, "linkdir"))
	os.Symlink(filepath.Join(outside, "x.ld"), filepath.Join(udir, "link.ld"))
	os.Mkdir(filepath.Join(udir, "dir.ld"), 0o755)
	for prog, wantRel := range map[string]string{
		"ok.ld": "ok.ld", "programs/ok.fbd": "programs/ok.fbd",
		"../outside/x.ld": "", "/etc/x.ld": "", "linkdir/x.ld": "", "link.ld": "", ".hid.ld": "",
		"programs/../ok.ld": "", "./ok.ld": "", "dir.ld": "", "missing.ld": "", "ok.ld/": "", "a b.ld": "",
	} {
		os.WriteFile(filepath.Join(udir, "nautilus.yaml"), []byte("tasks:\n  - program: \""+prog+"\"\n"), 0o644)
		rel, why, absent := pickTask(udir, "main")
		if absent || rel != wantRel || (wantRel == "") != (why != "") {
			t.Errorf("%q: rel %q why %q absent %v", prog, rel, why, absent)
		}
	}
	// a manifest that is a link out is read as nothing we trust
	os.Remove(filepath.Join(udir, "nautilus.yaml"))
	if _, _, absent := pickTask(udir, "main"); !absent {
		t.Error("no manifest: no such task")
	}
	// naut's rule: the last task of a name wins; a later "main" replaces the first
	if f, ok := taskFile([]byte("tasks:\n  - program: a.ld\n  - name: main\n    program: b.ld\n  - program: c.ld\n  - name: c\n    program: d.ld\n"), "c"); !ok || f != "d.ld" {
		t.Errorf("taskFile c: %q %v", f, ok)
	}
	if f, ok := taskFile([]byte("tasks:\n  - program: a.ld\n  - name: main\n    program: b.ld\n"), "main"); !ok || f != "b.ld" {
		t.Errorf("taskFile main: %q %v", f, ok)
	}
}

// A program in a subfolder is composed against the unit's own libraries (root
// and lib/), as the controller does, and not against the subfolder's: the real
// naut takes the file's folder as the project root.
func TestLogicSubfolderProgramSeesTheUnitsLibraries(t *testing.T) {
	c := logicCommits()
	c["c1"]["units/lift/programs/lib/inner.st"] = "FUNCTION_BLOCK INNER END_FUNCTION_BLOCK\n" // not the unit's lib/
	c["c1"]["units/lift/root.st"] = "FUNCTION_BLOCK ROOT END_FUNCTION_BLOCK\n"
	c["c1"]["units/lift/lib/deep/b.st"] = "FUNCTION_BLOCK B END_FUNCTION_BLOCK\n"
	m, _, _ := setup(t, c)
	r, err := m.Logic(context.Background(), "c1", "lift", "level")
	if err != nil || r.Diagram.Fallback != "" {
		t.Fatalf("%+v %v", r, err)
	}
	// the fake prints the sorted *.st and lib/*.st (the real-naut test checks the
	// real order and the deeper lib/ levels).
	want := "FUNCTION_BLOCK A END_FUNCTION_BLOCK\nFUNCTION_BLOCK ROOT END_FUNCTION_BLOCK\nLVL net\n"
	if r.SourceSHA256 != shaOf(want) || r.SourceBytes != len(want) {
		t.Errorf("hash %s (%d bytes), want %s", r.SourceSHA256, r.SourceBytes, shaOf(want))
	}
}

// Only naut's own verdict on the text (exit 1) is kept as the answer; other
// exits (usage, I/O, anything about the run) are asked again.
func TestLogicComposeFailureIsCachedOnlyWhenItIsNautsVerdict(t *testing.T) {
	for _, c := range []struct {
		file   string
		cached bool
	}{{"nocompose", true}, {"compose2", false}, {"compose3", false}} {
		cm := logicCommits()
		cm["c1"]["units/lift/"+c.file] = "x"
		m, _, log := setup(t, cm)
		for i := 0; i < 2; i++ {
			r, err := m.Logic(context.Background(), "c1", "lift", "main")
			if err != nil || r.Diagram.Model != nil || r.Diagram.Fallback == "" {
				t.Fatalf("%s: %+v %v", c.file, r, err)
			}
		}
		if n := runs(t, log); (n == 1) != c.cached {
			t.Errorf("%s: %d compose runs in two reads, cached=%v", c.file, n, c.cached)
		}
	}
}

// A composed text over the cap is a final fallback, not a hash of a cut text.
func TestLogicComposeOverTheCap(t *testing.T) {
	cm := logicCommits()
	cm["c1"]["units/lift/bigcompose"] = "x"
	m, _, log := setup(t, cm)
	m.MaxCompose = 1000
	for i := 0; i < 2; i++ {
		r, err := m.Logic(context.Background(), "c1", "lift", "main")
		if err != nil || r.Diagram.Model != nil || r.SourceSHA256 != "" || !strings.Contains(r.Diagram.Fallback, "too large") {
			t.Fatalf("%+v %v", r, err)
		}
	}
	if n := runs(t, log); n != 1 {
		t.Errorf("runs %d, want 1 (final, cached)", n)
	}
	m2, _, _ := setup(t, cm)
	m2.MaxCompose = 5000 // exactly the output: allowed (the unit's task then fails on the model, not the cap)
	if r, _ := m2.Logic(context.Background(), "c1", "lift", "main"); strings.Contains(r.Diagram.Fallback, "too large") {
		t.Errorf("at the cap: %+v", r)
	}
}

// A task the unit does not have costs no export, no naut run and no cache entry.
func TestLogicUnknownTaskTakesNoSlotAndNoCacheEntry(t *testing.T) {
	m, w, log := setup(t, logicCommits())
	ctx := context.Background()
	for i := 0; i < 300; i++ {
		_, err := m.Logic(ctx, "c1", "lift", "t"+strconv.Itoa(i))
		if err == nil {
			t.Fatal("want not found")
		}
	}
	if w.exports != 0 || runs(t, log) != 0 || m.lru.Len() != 0 || len(m.idx) != 0 {
		t.Errorf("exports %d runs %d cache %d", w.exports, runs(t, log), m.lru.Len())
	}
	// an ST task is answered from the manifest alone, too
	r, err := m.Logic(ctx, "c1", "lift", "stats")
	if err != nil || !strings.Contains(r.Diagram.Fallback, "text") || w.exports != 0 {
		t.Errorf("%+v %v exports %d", r, err, w.exports)
	}
	// and a unit with no manifest is not found
	if _, err := m.Logic(ctx, "c1", "ghost", "main"); err == nil {
		t.Error("no such unit")
	}
}

// The size limit on the program file: at the limit is drawn, one byte over is not.
func TestPickTaskSizeLimit(t *testing.T) {
	udir := t.TempDir()
	os.WriteFile(filepath.Join(udir, "nautilus.yaml"), []byte("tasks:\n  - program: p.ld\n"), 0o644)
	for size, ok := range map[int]bool{maxProgram: true, maxProgram + 1: false} {
		os.WriteFile(filepath.Join(udir, "p.ld"), make([]byte, size), 0o644)
		rel, why, _ := pickTask(udir, "main")
		if (rel != "") != ok || (why == "") != ok {
			t.Errorf("size %d: rel %q why %q", size, rel, why)
		}
	}
}

// The view holds what naut reads for the libraries and the model, and nothing else of the folder.
func TestComposeViewHoldsLibrariesManifestAndWhatItNames(t *testing.T) {
	udir := t.TempDir()
	w := func(rel, body string) {
		os.MkdirAll(filepath.Dir(filepath.Join(udir, rel)), 0o755)
		if err := os.WriteFile(filepath.Join(udir, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w("nautilus.yaml", "dialect: logix\ntag-files:\n  - tags/a.yaml\n  - ../out.yaml\n  - /etc/passwd\n  - lib/x.st\n")
	w("tags/a.yaml", "x")
	w("tags/b.yaml", "not named")
	w("profiles/p.yaml", "id: p")
	w("lib/a.st", "A")
	w("lib/.hid/h.st", "H")
	w("lib/node_modules/n.st", "N")
	w("lib/readme.md", "R")
	w("root.st", "R")
	w("notes.txt", "T")
	w("hmi/page.svelte", "S")
	w("programs/x.ld", "X")
	w("cuttle-program.ld", "a root file named like the view's program")
	w("cuttle-program-1.ld", "and the next")
	view := filepath.Join(t.TempDir(), "view")
	root, name, err := composeView(udir, view, "programs/x.ld")
	if err != nil {
		t.Fatal(err)
	}
	if root != view || name != "cuttle-program-2.ld" {
		t.Errorf("view %q name %q: the program's name must be free in the view", root, name)
	}
	var got []string
	filepath.WalkDir(view, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			r, _ := filepath.Rel(view, p)
			got = append(got, r)
		}
		return nil
	})
	want := "cuttle-program-1.ld cuttle-program-2.ld cuttle-program.ld lib/a.st nautilus.yaml profiles/p.yaml root.st tags/a.yaml"
	if strings.Join(got, " ") != want {
		t.Errorf("view holds %v\nwant %s", got, want)
	}
	if b, _ := os.ReadFile(filepath.Join(view, name)); string(b) != "X" {
		t.Errorf("the program in the view: %q", b)
	}
}
