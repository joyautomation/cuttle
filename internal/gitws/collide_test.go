package gitws

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// clashes is CaseCollisions as one line: each clash's names, and after a -
// what the change deletes there.
func clashes(t *testing.T, r *Repo, from, to string) string {
	t.Helper()
	cs, err := r.CaseCollisions(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range cs {
		s := strings.Join(c.Names, " ")
		if len(c.Deleted) > 0 {
			s += " - " + strings.Join(c.Deleted, " ")
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

// The loss: main holds both names, a Mac's disk
// one of them, and the upload reads as a change and a deletion.
func TestCaseCollisionOneComesBack(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/a/Main.st": "A", "units/a/main.st": "B", "units/a/x.st": "X"})
	dir := export(t, r, main)
	if err := os.Remove(filepath.Join(dir, "units/a/main.st")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "units/a/Main.st", "B") // the second unpacked replaced the first
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := clashes(t, r, main, ing.Commit), "units/a/Main.st units/a/main.st - units/a/main.st"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCaseCollisions(t *testing.T) {
	const nfc, nfd = "café.st", "café.st"
	for _, tc := range []struct {
		name      string
		main      []string
		add, edit []string
		del       []string
		want      string
	}{
		{"none", []string{"a.st"}, []string{"b.st"}, []string{"a.st"}, nil, ""},
		{"a twin added", []string{"u/Main.st"}, []string{"u/main.st"}, nil, nil, "u/Main.st u/main.st"},
		{"both added", []string{"x"}, []string{"u/Main.st", "u/main.st"}, nil, nil, "u/Main.st u/main.st"},
		{"three", []string{"AB"}, []string{"ab", "Ab"}, nil, nil, "AB Ab ab"},
		{"one of a pair edited", []string{"Main.st", "main.st"}, nil, []string{"main.st"}, nil, "Main.st main.st"},
		{"one of a pair deleted", []string{"Main.st", "main.st"}, nil, nil, []string{"Main.st"}, "Main.st main.st - Main.st"},
		{"one of a pair deleted, a third added", []string{"Main.st", "main.st"}, []string{"MAIN.st"}, nil, []string{"main.st"}, "MAIN.st Main.st main.st - main.st"},
		{"a pair on main left alone", []string{"Main.st", "main.st", "x"}, nil, []string{"x"}, nil, ""},
		{"renamed to another case", []string{"Main.st"}, []string{"main.st"}, nil, []string{"Main.st"}, ""},
		{"the same name in another directory", []string{"a/Main.st"}, []string{"b/main.st"}, nil, nil, ""},
		{"directories", []string{"Units/a.st"}, []string{"units/b.st"}, nil, nil, "Units/ units/"},
		{"directories, the same file: one clash", []string{"Units/a.st"}, []string{"units/A.st"}, nil, nil, "Units/ units/"},
		{"a directory deep down", []string{"u/Lib/a.st"}, []string{"u/lib/x/b.st"}, nil, nil, "u/Lib/ u/lib/"},
		{"a file and a directory", []string{"Foo"}, []string{"foo/x.st"}, nil, nil, "Foo foo/"},
		{"a file beside directories that clash", []string{"Lib/a", "lib/b", "x"}, nil, []string{"x"}, nil, ""},
		{"NFC and NFD", []string{nfc}, []string{nfd}, nil, nil, nfd + " " + nfc},
		{"NFC and NFD and case", []string{nfc}, []string{strings.ToUpper(nfd)}, nil, nil, strings.ToUpper(nfd) + " " + nfc},
		{"a full fold", []string{"straße"}, []string{"STRASSE"}, nil, nil, "STRASSE straße"},
		{"two sigmas", []string{"σ"}, []string{"ς"}, nil, nil, "ς σ"},
		{"a dot at the end", []string{"u/Main.st"}, []string{"u/Main.st."}, nil, nil, "u/Main.st u/Main.st."},
		{"spaces and dots at the end, and case", []string{"Main.st"}, []string{"main.st. ."}, nil, nil, "Main.st main.st. ."},
		{"a directory with a space at the end", []string{"lib/a.st"}, []string{"lib /b.st"}, nil, nil, "lib / lib/"},
		{"dots elsewhere count", []string{"a.b"}, []string{"ab", ".a.b", " a.b"}, nil, nil, ""},
		{"look-alikes are two names", []string{"a"}, []string{"а"}, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := map[string]string{}
			for i, p := range tc.main {
				m[p] = fmt.Sprint(i)
			}
			r, main := newRepo(t, m)
			ch := map[string]string{}
			for _, p := range append(tc.add, tc.edit...) {
				ch[p] = "new " + p
			}
			gone := map[string]entry{}
			for _, p := range tc.del {
				gone[p] = entry{}
			}
			to := seed(t, r, main, ch, gone)
			if got := clashes(t, r, main, to); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// One clash of many names, each with a changed file, takes one copy of each
// name, not one for each file.
func TestCaseCollisionsWork(t *testing.T) {
	const letters = 10
	b := map[string]entry{}
	for i := range 1 << letters {
		name := []byte("abcdefghij")
		for j := range letters {
			if i>>j&1 == 1 {
				name[j] -= 'a' - 'A'
			}
		}
		b[string(name)+"/f.st"] = entry{mode: modeFile, oid: "new"}
	}
	a := map[string]entry{}
	for p := range b {
		a[p] = entry{mode: modeFile, oid: "old"}
	}
	cs, copied := collisions(a, b)
	if len(cs) != 1 || len(cs[0].Names) != len(b) {
		t.Fatalf("%d clashes", len(cs))
	}
	if copied > 2*len(b) {
		t.Errorf("copied %d names for %d in each of two trees", copied, len(b))
	}
}

// What Export doesn't write never reaches a runner's disk: a symlink on
// main and Cuttle's own records clash with nothing.
func TestCaseCollisionsOnlyExported(t *testing.T) {
	r, main := newRepo(t, map[string]string{"x": "1", ".cuttle/requests/R1.md": "r"})
	link := r.blobID([]byte("x"))
	if err := r.writeBlob(ctx, []byte("x"), link); err != nil {
		t.Fatal(err)
	}
	main = seed(t, r, main, nil, map[string]entry{"Link": {mode: "120000", oid: link}})
	to := seed(t, r, main, map[string]string{"link": "2", ".cuttle/requests/r1.md": "s"}, nil)
	if got := clashes(t, r, main, to); got != "" {
		t.Errorf("got %q", got)
	}
	if got := clashes(t, r, to, to); got != "" {
		t.Errorf("the same commit: %q", got)
	}
	if _, err := r.CaseCollisions(ctx, "--output=x", to); err == nil {
		t.Error("took a commit that isn't an id")
	}
}
