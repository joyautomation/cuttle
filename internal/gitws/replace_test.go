package gitws

import (
	"testing"
)

// Reef's own commit of values changes the files that it names and nothing else, on the request's branch alone.
func TestReplaceChangesOnlyTheFilesThatItNames(t *testing.T) {
	r, _ := newRepo(t, nil)
	link := mustBlob(t, r, "a.yaml")
	link.mode = "120000"
	main := seed(t, r, "", map[string]string{"units/a/a.yaml": "init: 50\n", "units/a/run.sh*": "old\n", "units/b/b.yaml": "b\n",
		"AGENTS.md": "rules\n", ".reef/requests/x.md": "x\n", "units/a/retain.json": "{}"}, map[string]entry{"units/a/link.yaml": link})
	before := treeFiles(t, r, main)
	ing, err := r.Replace(ctx, id1, main, map[string][]byte{"units/a/a.yaml": []byte("init: 62.5\n"), "units/a/run.sh": []byte("new\n"),
		"units/b/b.yaml": []byte("b\n")})
	if err != nil {
		t.Fatal(err)
	}
	if len(ing.Changed) != 2 || ing.Changed[0] != "units/a/a.yaml" || ing.Changed[1] != "units/a/run.sh" {
		t.Errorf("changed: %v", ing.Changed)
	}
	want := map[string]string{}
	for p, v := range before {
		want[p] = v
	}
	want["units/a/a.yaml"], want["units/a/run.sh"] = "init: 62.5\n", "new\n"
	sameMap(t, "the commit", treeFiles(t, r, ing.Commit), want)
	sameMap(t, "the tree", treeFiles(t, r, ing.Tree), want)
	if ents, _ := r.lsTree(ctx, ing.Commit); ents["units/a/run.sh"].mode != modeExec || ents["units/a/a.yaml"].mode != modeFile {
		t.Error("a mode changed")
	}
	at := func() string {
		out, err := r.line(ctx, "rev-parse", "refs/heads/req/"+id1)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if p, _ := r.line(ctx, "rev-parse", ing.Commit+"^"); at() != ing.Commit || p != main {
		t.Error("the commit isn't the branch's, on its parent")
	}
	if h, _ := r.Head(ctx); h != main {
		t.Error("main moved")
	}

	// A crash came between the commit and its save: it is made again from the same parent.
	if again, err := r.Replace(ctx, id1, main, map[string][]byte{"units/a/a.yaml": []byte("init: 70\n")}); err != nil || at() != again.Commit {
		t.Errorf("again: %v", err)
	}
	if same, err := r.Replace(ctx, id1, main, map[string][]byte{"units/a/a.yaml": []byte("init: 50\n")}); err != nil || same.Commit != main || same.Tree == "" || len(same.Changed) != 0 {
		t.Errorf("nothing to change: %+v, %v", same, err)
	}

	was := at()
	for _, p := range []string{"units/a/new.yaml", "units/a", "units/a/link.yaml", "AGENTS.md", ".reef/requests/x.md", "units/a/retain.json",
		"../x", "units/a/../a/a.yaml", ""} {
		if _, err := r.Replace(ctx, id1, main, map[string][]byte{"units/b/b.yaml": []byte("c\n"), p: []byte("x")}); err == nil || at() != was {
			t.Errorf("%q was taken: %v", p, err)
		}
	}
	for _, bad := range [][2]string{{"../x", main}, {id1, "main"}} {
		if _, err := r.Replace(ctx, bad[0], bad[1], map[string][]byte{"units/b/b.yaml": []byte("c\n")}); err == nil {
			t.Errorf("%q", bad)
		}
	}
}
