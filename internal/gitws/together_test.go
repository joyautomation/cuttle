package gitws

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
)

// A chain is undone newest first, as one commit with no branch or commit between, and says which
// of it a conflict is about.
func TestSeveralAreUndoneAsOneCommit(t *testing.T) {
	const f, g = "units/a/a.st", "units/b/b.st"
	r, _ := newRepo(t, map[string]string{f: "a1\n", g: "b1\n"})
	m1 := landed(t, r, id1, map[string]string{f: "a2\n"})
	m2 := landed(t, r, id2, map[string]string{f: "a3\n", "units/a/new.st": "n\n"})
	m3 := landed(t, r, id3, map[string]string{g: "b2\n"})
	look, err := r.RevertTree(ctx, []string{m2, m1}, m3)
	if err != nil || look.Conflict != "" || look.Empty || look.Commit != "" {
		t.Fatalf("%+v %v", look, err)
	}
	made, err := r.Revert(ctx, id4, []string{m2, m1}, m3)
	if err != nil || made.Tree != look.Tree {
		t.Fatalf("%+v %v, looked at %s", made, err, look.Tree)
	}
	if p, err := r.line(ctx, "rev-parse", made.Commit+"^1"); err != nil || p != m3 {
		t.Errorf("its parent is %s, not main: %v", p, err)
	}
	files := treeFiles(t, r, made.Commit)
	if files[f] != "a1\n" || files[g] != "b2\n" || files["units/a/new.st"] != "" || files[".cuttle/requests/"+id2+".md"] == "" {
		t.Errorf("%q", files)
	}
	for i, l := range [][]string{{m1, m2}, {m3, m1}} {
		if rp, err := r.RevertTree(ctx, l, m3); err != nil || rp.Conflict == "" || rp.At != i || rp.Tree != "" {
			t.Errorf("%d: %+v %v", i, rp, err)
		}
	}
	if _, err := r.RevertTree(ctx, nil, m3); err == nil {
		t.Error("nothing to undo is no revert")
	}
	short, end := context.WithCancel(ctx)
	end()
	if _, err := r.RevertTree(short, []string{m2, m1}, m3); err == nil {
		t.Error("an answer after the time was over")
	}
}

// What has to go is found with real git: neither a later change to another place of the file, nor
// one that only the first guess needed.
func TestOnlyWhatIsInTheWayGoesOutToo(t *testing.T) {
	const f, g = "units/a/a.st", "units/a/b.st"
	lines := func(l ...string) string { return strings.Join(l, "\n\n\n\n\n\n") + "\n" }
	r, _ := newRepo(t, map[string]string{f: lines("one", "two", "three"), g: lines("one", "two")})
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	b := &builder.Builder{Store: st, WS: r, Logf: t.Logf, Now: time.Now}
	applied := func(id string, files map[string]string) {
		t.Helper()
		base, _ := r.Head(ctx)
		m := landed(t, r, id, files)
		x := store.Request{ID: id, Title: id, State: store.Applied, Base: base, Merge: m, Rounds: []store.Round{{N: 1, Commit: m}}}
		x.Normalize()
		data, _ := json.Marshal(x)
		if err := os.WriteFile(filepath.Join(dir, id+".json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const y, z, w = id2, id3, id4
	applied(id1, map[string]string{f: lines("ONE", "two", "three")})
	applied(y, map[string]string{f: lines("one more", "two", "three")})
	applied(z, map[string]string{f: lines("one more", "two", "THREE"), g: lines("ONE", "two")}) // the newest in f, not in the way
	applied(w, map[string]string{g: lines("one again", "two")})                                 // in the way of z only
	x, err := st.Get(id1)
	if err != nil {
		t.Fatal(err)
	}
	u := b.Undo(ctx, x)
	var got []string
	for _, x := range u.Together {
		got = append(got, x.ID)
	}
	if !u.Overlap || strings.Join(got, " ") != y+" "+id1 || len(u.Way) != 2 {
		t.Errorf("%q of %+v", got, u)
	}
}
