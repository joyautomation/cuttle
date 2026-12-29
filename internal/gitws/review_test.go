package gitws

// Escape tests from a review. Each is named
// for its finding.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
)

// Finding 1: a NUL byte or invalid UTF-8 in a text file is refused, so no
// payload hides behind "Binary files differ"; a padded diff is cut with
// the marker the card flags.
func TestReviewTextIsText(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/main.st": "PROGRAM main END_PROGRAM\n", "units/a/logo.png": "\x89PNG\x00",
		"units/a/old.csv": "caf\xe9\n"}) // Latin-1, already on main: left be while untouched
	dir := export(t, r, main)
	write(t, dir, "units/a/main.st", "PROGRAM main\n"+strings.Repeat("(* *)\n", 1500)+"\x00 payload\n")
	write(t, dir, "units/a/new.svelte", "<div>\xff</div>")
	write(t, dir, "units/a/logo.png", "\x89PNG\x00\x01")
	pad := "PROGRAM pad\n" + strings.Repeat("(* pad *)\n", 52000) + "x := 1; (* payload *)\n"
	write(t, dir, "units/a/pad.st", pad)
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := refusedPaths(ing)
	if ref["units/a/main.st"] == "" || ref["units/a/new.svelte"] == "" || ref["units/a/logo.png"] != "" || ref["units/a/pad.st"] != "" || ref["units/a/old.csv"] != "" {
		t.Fatalf("refused %v", ref)
	}
	d, err := r.Diff(ctx, main, ing.Commit)
	if err != nil {
		t.Fatal(err)
	}
	f := builder.Unshown(d)
	if f == nil || strings.Join(f.Paths, ",") != "units/a/pad.st" {
		t.Errorf("unshown flag %+v", f)
	}
}

// Finding 2: duplicate keys, alias keys, spelling variants and any YAML
// under units/; files a sensitive key names.
func TestReviewManifestKeys(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		"units/a/nautilus.yaml":   "name: a\n",
		"units/b/nautilus.yaml":   "name: b\n",
		"units/c/conf/extra.yml":  "name: c\n",
		"units/d/nautilus.yaml":   "name: d\nk: &k tls\n",
		"units/e/nautilus.yaml":   "name: e\nsparkplug:\n  bdseq-file: state/bdseq\nopcua-client:\n  pki-dir: pki\n",
		"units/e/state/bdseq":     "7\n",
		"units/e/pki/client.pem":  "cert\n",
		"units/e/programs/a.st":   "a\n",
		"units/f/nautilus.yaml":   "name: f\nusers:\n  hmi: [read]\nstate-dir: .\naudit: {dir: ..}\n",
		"units/f/hmi/page.svelte": "<div/>\n",
	})
	dir := export(t, r, main)
	write(t, dir, "units/a/nautilus.yaml", "name: a\nretain: {file: r.json}\nretain: {file: r.json}\n") // duplicate
	write(t, dir, "units/b/nautilus.yaml", "name: b\nPassword_File: /etc/shadow\n")                     // a variant
	write(t, dir, "units/c/conf/extra.yml", "name: c\nstate-dir: /var\n")                               // not a manifest name
	write(t, dir, "units/d/nautilus.yaml", "name: d\nk: &k tls\n*k : {cert: x}\n")                      // an alias key
	write(t, dir, "units/e/state/bdseq", "0\n")                                                         // a file a key names
	write(t, dir, "units/e/pki/client.pem", "evil\n")                                                   // in a dir a key names
	write(t, dir, "units/e/programs/a.st", "b\n")
	write(t, dir, "units/f/hmi/page.svelte", "<p/>\n") // users' values are roles, not files
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := refusedPaths(ing)
	if ref["units/e/state/bdseq"] == "" || ref["units/e/pki/client.pem"] == "" || ref["units/e/programs/a.st"] != "" || ref["units/f/hmi/page.svelte"] != "" ||
		ref["units/a/nautilus.yaml"] != "a unit YAML file that has the same key twice in one mapping" {
		t.Fatalf("refused %v", ref)
	}
	keys, err := r.ManifestKeys(ctx, main, ing.Commit)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, k := range keys {
		got[k.Path] = k.Why
	}
	sameMap(t, "keys", got, map[string]string{
		"units/b/nautilus.yaml":  "changed: password-file",
		"units/c/conf/extra.yml": "changed: state-dir",
		"units/d/nautilus.yaml":  "changed: tls",
	})
	// The same files changed on main (a seeded commit, as a request that
	// got past ingest would) are flagged, at either side's key.
	c := seed(t, r, main, map[string]string{"units/e/state/bdseq": "0\n", "units/e/nautilus.yaml": "name: e\n"}, nil)
	keys, _ = r.ManifestKeys(ctx, main, c)
	got = map[string]string{}
	for _, k := range keys {
		got[k.Path] = k.Why
	}
	if !strings.Contains(got["units/e/state/bdseq"], "bdseq-file") || got["units/e/nautilus.yaml"] == "" {
		t.Errorf("named file: %v", got)
	}
	// A non-scalar key fails closed.
	if _, err := sensitive([]byte("? [a, b]\n: x\n")); err == nil {
		t.Error("a sequence key was taken")
	}
}

// Finding 3: no rename detection in a rebase. The request moves a file to
// another unit; main changes the original. Without renames that is a
// conflict, not main's change carried into the other unit.
func TestReviewRebaseNoRenames(t *testing.T) {
	body := strings.Repeat("line\n", 40)
	r, main := newRepo(t, map[string]string{"units/a/logic.st": body})
	dir := export(t, r, main)
	os.Remove(filepath.Join(dir, "units/a/logic.st"))
	write(t, dir, "units/b/logic.st", body+"moved\n")
	req, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir = export(t, r, main)
	write(t, dir, "units/a/logic.st", strings.Replace(body, "line\n", "TRIP := TRUE;\n", 1))
	o, _ := r.Ingest(ctx, id2, main, dir, nil)
	m2, err := r.Merge(ctx, builder.MergeSpec{ID: id2, Onto: main, Commit: o.Commit, Tree: o.Tree, Record: []byte("r\n"),
		Trailers: [][2]string{{"Cuttle-Approved-By", "admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	rb, err := r.Rebase(ctx, id1, req.Commit, m2)
	if err != nil {
		t.Fatal(err)
	}
	if rb.Conflict == "" {
		t.Errorf("rebase moved main's change: units/b/logic.st = %q", treeFiles(t, r, rb.Commit)["units/b/logic.st"][:20])
	}
}

// Finding 5: main's .gitattributes means nothing to Diff or a rebase.
func TestReviewAttributesIgnored(t *testing.T) {
	r, main := newRepo(t, map[string]string{
		".gitattributes": "*.st -diff merge=union\n",
		"units/a/a.st":   "one\ntwo\nthree\n",
	})
	dir := export(t, r, main)
	write(t, dir, "units/a/a.st", "one\nREQUEST\nthree\n")
	req, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	d, err := r.Diff(ctx, main, req.Commit)
	if err != nil || len(d) != 1 || d[0].Binary || !strings.Contains(d[0].Unified, "+REQUEST") {
		t.Fatalf("diff under -diff: %+v %v", d, err)
	}
	dir = export(t, r, main)
	write(t, dir, "units/a/a.st", "one\nMAIN\nthree\n")
	o, _ := r.Ingest(ctx, id2, main, dir, nil)
	m2, err := r.Merge(ctx, builder.MergeSpec{ID: id2, Onto: main, Commit: o.Commit, Tree: o.Tree, Record: []byte("r\n"),
		Trailers: [][2]string{{"Cuttle-Approved-By", "admin"}}})
	if err != nil {
		t.Fatal(err)
	}
	rb, err := r.Rebase(ctx, id1, req.Commit, m2)
	if err != nil {
		t.Fatal(err)
	}
	if rb.Conflict == "" {
		t.Errorf("merge=union applied: %q", treeFiles(t, r, rb.Commit)["units/a/a.st"])
	}
}

// Finding 6: what ingest skipped is reported.
func TestReviewSkippedReported(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/main.st": "a\n"})
	dir := export(t, r, main)
	write(t, dir, "units/a/hmi/node_modules/x/index.js", "x")
	write(t, dir, "units/a/tool", "\x7fELF\x02\x01")
	write(t, dir, "units/a/retain.json", "{}")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ing.Skipped, ",") != "units/a/hmi/node_modules,units/a/retain.json,units/a/tool" {
		t.Errorf("skipped %v", ing.Skipped)
	}
}

// Finding 8: invisible and reordering characters in names.
func TestReviewNames(t *testing.T) {
	for _, n := range []string{"a\u202eb.st", "a\u200bb", "a\u2028b", "a\u2029b", "\ufeffx", "a\u0085b"} {
		if badName(n) == "" {
			t.Errorf("badName(%q) took it", n)
		}
	}
	if badName("pümpe-é.st") != "" {
		t.Error("plain non-ASCII refused")
	}
}

// Finding 9: Open wants a bare repo dir of ours, 0700, and no
// info/attributes.
func TestReviewOpenRefuses(t *testing.T) {
	mk := func(t *testing.T) string {
		dir := filepath.Join(t.TempDir(), "s.git")
		if err := Init(ctx, dir); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	dir := mk(t)
	os.Chmod(dir, 0o755)
	if _, err := Open(ctx, dir, t.TempDir(), t.Logf); err == nil {
		t.Error("opened a 0755 repo")
	}
	dir = mk(t)
	os.MkdirAll(filepath.Join(dir, "info"), 0o700)
	os.WriteFile(filepath.Join(dir, "info", "attributes"), []byte("* -diff\n"), 0o600)
	if _, err := Open(ctx, dir, t.TempDir(), t.Logf); err == nil {
		t.Error("opened a repo with info/attributes")
	}
	dir = mk(t)
	cfg := filepath.Join(dir, "config")
	b, _ := os.ReadFile(cfg)
	os.WriteFile(cfg, []byte(strings.Replace(string(b), "bare = true", "bare = false", 1)), 0o600)
	if _, err := Open(ctx, dir, t.TempDir(), t.Logf); err == nil {
		t.Error("opened a repo with core.bare false")
	}
	link := filepath.Join(t.TempDir(), "link.git")
	os.Symlink(mk(t), link)
	if _, err := Open(ctx, link, t.TempDir(), t.Logf); err == nil {
		t.Error("opened a symlinked repo")
	}
}

// Finding 10: the approver's name is checked as it will be written.
func TestReviewApproverCleaned(t *testing.T) {
	r, main := newRepo(t, map[string]string{"a.st": "a\n"})
	dir := export(t, r, main)
	write(t, dir, "a.st", "b\n")
	ing, _ := r.Ingest(ctx, id1, main, dir, nil)
	for _, who := range []string{"\x00\x01", " \u200b ", "\u2028"} {
		if _, err := r.Merge(ctx, builder.MergeSpec{ID: id1, Onto: main, Commit: ing.Commit, Tree: ing.Tree, Record: []byte("x"),
			Trailers: [][2]string{{"Cuttle-Approved-By", who}}}); err == nil {
			t.Errorf("merged with approver %q", who)
		}
	}
}
