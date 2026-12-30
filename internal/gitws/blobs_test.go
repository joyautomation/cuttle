package gitws

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The tree of a change with every sort of entry. The id was made with one
// git per file, so it says that the tree is byte for byte what that made.
func TestIngestTreeOfAMixedChange(t *testing.T) {
	base := map[string]string{
		"AGENTS.md": "rules\n", ".gitignore": "x\n", "system.yaml": "version: 1\n",
		"units/x/main.st": "x\n", "units/x/run.sh*": "#!/bin/sh\n", "units/x/gone.st": "gone\n",
		"units/x/mode.st": "mode\n", "units/x/dir/kept.st": "kept\n", "units/x/big": "small\n",
	}
	r, main := newRepo(t, base)
	r.MaxFile = 4096
	dir := export(t, r, main)
	for _, p := range []string{"a b.txt", `q"uote.txt`, "-dash", "ünïcode.txt", "#hash", "$(x)", "*", "new\nline", `back\slash`, "bad\xffname"} {
		write(t, dir, "units/x/odd/"+p, "odd "+p+"\n")
	}
	write(t, dir, `"quoted at the top"`, "q\n")
	for i := range 300 {
		write(t, dir, fmt.Sprintf("units/x/d%d/f%03d.st", i%7, i), fmt.Sprintf("file %d\r\n", i%250)) // some the same twice
	}
	write(t, dir, "units/x/empty", "")
	write(t, dir, "units/x/bytes.png", "\x00\x01\xff\n")
	write(t, dir, "units/x/filtered.txt", "a\r\nb\r\n$Id$\n")
	write(t, dir, "units/x/main.st", "changed\n")
	write(t, dir, "units/x/big", string(make([]byte, 5000)))
	write(t, dir, "units/x/copy.st", "kept\n") // bytes that main has
	write(t, dir, "units/x/bad.yaml", "a: [\n")
	write(t, dir, "units/x/good.yaml", "a: 1\n")
	write(t, dir, "units/x/QUESTIONS.md", "why?\n")
	write(t, dir, "AGENTS.md", "new rules\n")
	must(t, os.Chmod(filepath.Join(dir, "units/x/mode.st"), 0o755))
	must(t, os.Chmod(filepath.Join(dir, "units/x/run.sh"), 0o644))
	must(t, os.Remove(filepath.Join(dir, "units/x/gone.st")))
	must(t, os.RemoveAll(filepath.Join(dir, "units/x/dir")))
	write(t, dir, "units/x/dir", "a file where a directory was\n")
	must(t, os.Symlink("/etc/passwd", filepath.Join(dir, "units/x/link")))
	write(t, dir, "units/x/hard", "hard\n")
	must(t, os.Link(filepath.Join(dir, "units/x/hard"), filepath.Join(dir, "units/x/hard2")))

	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("%s %d %d %q", ing.Tree, len(ing.Changed), len(ing.Refused), ing.Questions)
	t.Logf("%s", got)
	for _, p := range ing.Changed {
		b, err := os.ReadFile(filepath.Join(dir, p))
		if err != nil {
			continue // deleted
		}
		must(t, err)
		if in := treeFiles(t, r, ing.Commit)[p]; in != string(b) {
			t.Errorf("%q: %q, want %q", p, in, b)
		}
	}
	if got != golden {
		t.Errorf("got %s", got)
	}
}

const golden = `7df59abeae3683e9a8b14a7d3e803d340864d36b 319 9 "# From units/x/QUESTIONS.md\n\nwhy?\n"`

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
