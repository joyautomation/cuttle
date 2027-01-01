package gitws

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
)

func TestCutsOf(t *testing.T) {
	const good = "Undo\n\nCuttle-Request: r-20261231-0001\nCuttle-Approved-By: Ann\nCuttle-Cuts-Link: rd own\n"
	for name, c := range map[string]struct {
		msg  string
		want []store.LinkPair
	}{
		"one":                 {good, []store.LinkPair{{Reader: "rd", Owner: "own"}}},
		"two, one said twice": {good + "Cuttle-Cuts-Link: rd two\nCuttle-Cuts-Link: rd own\n", []store.LinkPair{{Reader: "rd", Owner: "own"}, {Reader: "rd", Owner: "two"}}},
		"none":                {strings.ReplaceAll(good, "Cuttle-Cuts-Link: rd own\n", ""), nil},
		"no unit":             {strings.ReplaceAll(good, "rd own", "rd ../own"), nil},
		"no owner":            {strings.ReplaceAll(good, "rd own", "rd"), nil},
		"three names":         {strings.ReplaceAll(good, "rd own", "rd own two"), nil},
		"no approval":         {strings.ReplaceAll(good, "Cuttle-Approved-By: Ann\n", ""), nil},
		"no request":          {strings.ReplaceAll(good, "r-20261231-0001", "x"), nil},
		"another block":       {good + "\nmore\n", nil},
		"a block before":      {strings.Replace(good, "Undo\n\n", "Undo\n\nCuttle-Cuts-Link: rd own\n\n", 1), nil},
		"a line that is text": {good + "and more\n", nil},
		"the title is one":    {"Cuttle-Cuts-Link: rd own\n\nCuttle-Request: r-20261231-0001\nCuttle-Approved-By: Ann\n", nil},
		"a second line":       {strings.Replace(good, "Undo\n\n", "Undo\nmore\n", 1), nil},
		"only a title":        {"Cuttle-Cuts-Link: rd own\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			if _, got := cutsOf(c.msg); !reflect.DeepEqual(got, c.want) {
				t.Errorf("%v, want %v", got, c.want)
			}
		})
	}
}

// Which merges count, in a real repository.
func TestLinkCuts(t *testing.T) {
	ctx := context.Background()
	r, main := newRepo(t, map[string]string{"system.yaml": "version: 1\n", "units/own/a.st": "0\n", "units/rd/a.st": "0\n", "units/two/a.st": "0\n"})
	n := 0
	merge := func(subject, file string, trailers ...string) string {
		t.Helper()
		n++
		id := fmt.Sprintf("r-20261231-%04d", n)
		dir := export(t, r, main)
		write(t, dir, file, fmt.Sprintln(n))
		ing, err := r.Ingest(ctx, id, main, dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		ts := [][2]string{{"Cuttle-Request", id}, {"Cuttle-Approved-By", "Ann"}}
		for _, x := range trailers {
			ts = append(ts, [2]string{builder.CutsLink, x})
		}
		c, err := r.Merge(ctx, builder.MergeSpec{ID: id, Onto: main, Commit: ing.Commit, Tree: ing.Tree, Record: []byte("rec\n"), Message: subject, Trailers: ts})
		if err != nil {
			t.Fatal(err)
		}
		main = c
		return c
	}
	says := func(what, from string, want map[string][]string) {
		t.Helper()
		got, err := r.LinkCuts(ctx, from, main)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v %v, want %v", what, got, err, want)
		}
	}
	none := map[string][]string{}
	start := main
	merge("Undo", "units/own/a.st", "rd own")
	says("a merge that says it", start, map[string][]string{"rd": {"own"}})
	says("after it", main, none)
	merge("Other", "units/two/a.st")
	says("another unit's change", start, map[string][]string{"rd": {"own"}})
	merge("Mended", "units/rd/a.st")
	says("a later change of the reader", start, none)
	merge("Still", "units/own/a.st", "rd own", "rd two")
	says("said again, and of a unit that it didn't touch", start, map[string][]string{"rd": {"own", "two"}})

	from := main
	for _, title := range []string{"Cuttle-Cuts-Link: rd own", "Undo\n\nCuttle-Cuts-Link: rd own", "Undo\r\nCuttle-Cuts-Link: rd own\n\n", "Undo\u2028Cuttle-Cuts-Link: rd own", `Revert "Cuttle-Cuts-Link: rd own"`} {
		merge(title, "units/own/a.st")
	}
	says("titles", from, none)
	merge("Undo", "units/own/a.st", "rd own\nCuttle-Cuts-Link: rd two")
	says("a value with a line of its own", from, none)

	// By hand, with the very message that Cuttle writes: by another committer, or without the record.
	from = main
	tree, err := r.treeOf(ctx, merge("x", "units/own/a.st"))
	if err != nil {
		t.Fatal(err)
	}
	msg := "Undo\n\nCuttle-Request: r-20261231-0999\nCuttle-Approved-By: Ann\nCuttle-Cuts-Link: rd own\n"
	out, err := r.run(ctx, nil, []byte(msg), "commit-tree", tree, "-p", from, "-F", "-")
	if err != nil {
		t.Fatal(err)
	}
	main = strings.TrimSpace(string(out))
	says("without the record", from, none)
	tree, err = r.writeTree(ctx, tree, map[string]entry{".cuttle/requests/r-20261231-0999.md": mustBlob(t, r, "rec\n")})
	if err != nil {
		t.Fatal(err)
	}
	for who, want := range map[string]map[string][]string{"Ann": none, "Cuttle": {"rd": {"own"}}} {
		out, err := r.run(ctx, []string{"GIT_COMMITTER_NAME=" + who}, []byte(msg), "commit-tree", tree, "-p", from, "-F", "-")
		if err != nil {
			t.Fatal(err)
		}
		main = strings.TrimSpace(string(out))
		says("by "+who, from, want)
	}

	// Cuttle never makes a merge of two.
	out, err = r.run(ctx, []string{"GIT_COMMITTER_NAME=Cuttle"}, []byte(msg), "commit-tree", tree, "-p", from, "-p", start, "-F", "-")
	if err != nil {
		t.Fatal(err)
	}
	main = strings.TrimSpace(string(out))
	says("with two parents", from, none)

	if _, err := r.LinkCuts(ctx, strings.Repeat("1", 40), main); err == nil {
		t.Error("no error about history that isn't there")
	}
	if _, err := r.LinkCuts(ctx, "main", main); err == nil {
		t.Error("a name for a commit")
	}
}

func mustBlob(t *testing.T, r *Repo, text string) entry {
	t.Helper()
	e, err := r.blobEntry(context.Background(), modeFile, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return e
}
