package gitws

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
)

// A file swapped for a directory (or back) must not drop a kept entry.
func TestSwapKeepsKeptEntries(t *testing.T) {
	r, main := newRepo(t, map[string]string{"AGENTS.md": "rules\n", "units/x/CLAUDE.md": "c\n", "units/x/a.st": "a\n", "units/z/f.st": "f\n", "units/w/d/g.st": "g\n"})
	link := r.blobID([]byte("target"))
	r.writeBlob(ctx, []byte("target"), link)
	main = seed(t, r, main, nil, map[string]entry{"units/y": {mode: "120000", oid: link}})
	dir := export(t, r, main)
	os.Remove(filepath.Join(dir, "AGENTS.md"))
	write(t, dir, "AGENTS.md/x.md", "dir now\n")
	os.RemoveAll(filepath.Join(dir, "units/x"))
	write(t, dir, "units/x", "a file now\n")
	write(t, dir, "units/y/a.st", "under a link\n")
	// Legitimate swaps both ways.
	os.Remove(filepath.Join(dir, "units/z/f.st"))
	write(t, dir, "units/z/f.st/inner.st", "dir\n")
	os.RemoveAll(filepath.Join(dir, "units/w/d"))
	write(t, dir, "units/w/d", "file\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := refusedPaths(ing)
	for _, p := range []string{"AGENTS.md/x.md", "units/x", "units/y/a.st"} {
		if ref[p] == "" {
			t.Errorf("%s not refused: %v", p, ing.Refused)
		}
	}
	sameMap(t, "tree", treeFiles(t, r, ing.Commit), map[string]string{
		"AGENTS.md": "rules\n", "units/x/CLAUDE.md": "c\n", "units/y": "<120000>",
		"units/z/f.st/inner.st": "dir\n", "units/w/d": "file\n",
	})
}

// What naut and an HMI build leave in a tree is skipped: not taken, not
// refused, and not a deletion.
func TestSkipToolOutput(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/lift/main.st": "x\n", "units/lift/retain.json": "{}\n"})
	dir := export(t, r, main)
	r.MaxFiles = 50
	for i := 0; i < 100; i++ {
		write(t, dir, "units/lift/hmi/node_modules/pkg/f"+string(rune('a'+i%26))+string(rune('a'+i/26))+".js", "x")
	}
	write(t, dir, "units/lift/hmi/.svelte-kit/out.js", "x")
	write(t, dir, "units/lift/hmi/build/index.html", "x")
	write(t, dir, "units/lift/audit/2026.log", "x")
	write(t, dir, "units/lift/retain.json", "{\"sp\": 3}\n")
	write(t, dir, "units/lift/lift", "\x7fELF\x02\x01binary")
	write(t, dir, "QUESTIONS.md", "Which pump?\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ing.Commit != main || len(ing.Changed) != 0 || len(ing.Refused) != 0 || ing.Questions == "" {
		t.Errorf("ingest %+v", ing)
	}
	// A real edit next to the output still goes in.
	write(t, dir, "units/lift/main.st", "y\n")
	os.Remove(filepath.Join(dir, "units/lift/retain.json"))
	if ing, _ := r.Ingest(ctx, id1, main, dir, nil); len(ing.Changed) != 1 || ing.Changed[0] != "units/lift/main.st" {
		t.Errorf("changed %v", ing.Changed)
	}
}

// A file of main's under a skipped directory stays when the tree has no
// such directory at all: the packer leaves the whole directory out, and leaving it out is not a deletion.
func TestSkippedDirLeftOut(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/lift/main.st": "x\n", "units/lift/audit/2026.log": "a\n", "units/lift/hmi/build/index.html": "b\n"})
	dir := export(t, r, main)
	if err := os.RemoveAll(filepath.Join(dir, "units/lift/audit")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(dir, "units/lift/hmi")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "units/lift/main.st", "y\n")
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ing.Changed) != 1 || ing.Changed[0] != "units/lift/main.st" {
		t.Errorf("changed %v", ing.Changed)
	}
	sameMap(t, "tree", treeFiles(t, r, ing.Commit), map[string]string{
		"units/lift/main.st": "y\n", "units/lift/audit/2026.log": "a\n", "units/lift/hmi/build/index.html": "b\n",
	})
}

// Paths refused before the walk (a runner's unsent paths, the files its
// upload refused) keep the parent's version, at or under them, and are
// listed: leaving them out of the tree is not a deletion.
func TestPreRefused(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/lift/main.st": "x\n", "units/lift/link.st": "l\n",
		"units/lift/big.bin": "b\n", "units/lift/d/a.st": "a\n", "units/lift/d/b.st": "b\n"})
	dir := export(t, r, main)
	for _, p := range []string{"units/lift/link.st", "units/lift/big.bin", "units/lift/d"} {
		if err := os.RemoveAll(filepath.Join(dir, p)); err != nil {
			t.Fatal(err)
		}
	}
	write(t, dir, "units/lift/main.st", "y\n")
	ing, err := r.Ingest(ctx, id1, main, dir, []builder.Refusal{
		{Path: "units/lift/link.st", Why: "unsent: symlink"}, {Path: "units/lift/big.bin", Why: "over 8 MiB"},
		{Path: "units/lift/d", Why: "unsent: unreadable"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(ing.Changed) != 1 || ing.Changed[0] != "units/lift/main.st" {
		t.Errorf("changed %v", ing.Changed)
	}
	if got := refusedPaths(ing); got["units/lift/link.st"] == "" || got["units/lift/big.bin"] == "" || got["units/lift/d"] == "" {
		t.Errorf("refused %v", got)
	}
	sameMap(t, "tree", treeFiles(t, r, ing.Commit), map[string]string{"units/lift/main.st": "y\n", "units/lift/link.st": "l\n",
		"units/lift/big.bin": "b\n", "units/lift/d/a.st": "a\n", "units/lift/d/b.st": "b\n"})
}
