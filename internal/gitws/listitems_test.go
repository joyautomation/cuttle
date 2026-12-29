package gitws

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/builder"
)

const plain = "name: tank\ntags:\n  - { name: Level, type: REAL }\n  - { name: Pump, type: BOOL }\nalarms:\n  - { name: High, on: Level }\n"

// before puts lines in front of the first line that begins with mark.
func before(s, mark, lines string) string {
	i := strings.Index("\n"+s, "\n"+mark)
	if i < 0 {
		panic("no line " + mark)
	}
	return s[:i] + lines + s[i:]
}

const tagsFile = "units/a/tags.yaml"

// commitOf is a commit on parent, on no branch, with the file as s.
func commitOf(t *testing.T, r *Repo, parent, s string) string {
	t.Helper()
	oid := r.blobID([]byte(s))
	if err := r.writeBlob(ctx, []byte(s), oid); err != nil {
		t.Fatal(err)
	}
	tree, err := r.writeTree(ctx, parent, map[string]entry{tagsFile: {mode: modeFile, oid: oid}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := r.commitTree(ctx, tree, parent, "x\n")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// undo commits the three states of the file, and gives the revert of the middle one on the
// last, what git alone says of that, and the last commit.
func undo(t *testing.T, r *Repo, head, parent, change, main string) (got, git builder.Replayed, m string) {
	t.Helper()
	c0 := commitOf(t, r, head, parent)
	c1 := commitOf(t, r, c0, change)
	m = commitOf(t, r, c1, main)
	git, err := r.replayTree(ctx, c1, m, c0)
	if err != nil {
		t.Fatal(err)
	}
	if got, err = r.RevertTree(ctx, []string{c1}, m); err != nil {
		t.Fatal(err)
	}
	return got, git, m
}

func takeItems(parent, change, main []byte) (less, rest []byte, lists []*addedList, ok bool) {
	return newTaking(ctx).takeItems(parent, change, main)
}

// Git alone finds a conflict in every one of these. want is the file after the revert, and ""
// when the conflict must stay.
func TestARevertOfListItems(t *testing.T) {
	t.Parallel()
	r, head := newRepo(t, map[string]string{"units/a/tags.yaml": "x: 1\n"})
	const t1, t2, t3 = "  - { name: T1 }\n", "  - { name: T2 }\n", "  - { name: T3 }\n"
	add := func(s string, lines ...string) string { return before(s, "alarms:", strings.Join(lines, "")) }
	block := "tags:\n  - name: Level\n    type: REAL\nalarms: []\n"
	b1, b2 := "  - name: T1\n    type: BOOL\n", "  - name: T2\n    type: INT\n"
	spaced := "tags:\n  - name: A\n\n  - name: B\nalarms: []\n"
	deep := "devices:\n  - id: d1\n    host: a\n    regs:\n      - r1\n  - id: d2\n    host: b\n    regs:\n      - r1\n"
	far := "a: 1\nb: 2\nc: 3\nd: 4\ntags:\n  - { name: Level, type: REAL }\n  - { name: Pump, type: BOOL }\nalarms: []\n"
	for _, c := range []struct{ name, parent, change, main, want string }{
		{"the first of three", plain, add(plain, t1), add(plain, t1, t2, t3), add(plain, t2, t3)},
		{"the middle of three", add(plain, t1), add(plain, t1, t2), add(plain, t1, t2, t3), add(plain, t1, t3)},
		{"items of more lines", block, add(block, b1), add(block, b1, b2), add(block, b2)},
		{"a later one above", block, add(block, b1), add(block, b2, b1), add(block, b2)},
		{"two at once, one between them since", block, add(block, b1, b2), add(block, b1, t3, b2), add(block, t3)},
		{"in two lists", plain, add(plain, t1) + "  - { name: Low }\n", add(plain, t1, t2) + "  - { name: Low }\n  - { name: Mid }\n", add(plain, t2) + "  - { name: Mid }\n"},
		{"its comment goes, the others stay", block, add(block, "  # one\n", b1), add(block, "  # one\n", b1, "  # two\n", b2), add(block, "  # two\n", b2)},
		{"a comment that was there stays", add(block, "  # more\n"), add(block, "  # more\n", b1), add(block, "  # more\n", b1, b2), add(block, "  # more\n", b2)},
		{"empty lines between", spaced, before(spaced, "  - name: B", "  - name: N\n\n"), before(spaced, "  - name: B", "  - name: N\n\n  - name: X\n\n"), before(spaced, "  - name: B", "  - name: X\n\n")},
		{"another part of the file changed since", plain, add(plain, t1), strings.Replace(add(plain, t1, t2), "name: tank", "name: well # moved", 1), strings.Replace(add(plain, t2), "name: tank", "name: well # moved", 1)},
		{"a key that is gone since", plain, add(plain, t1), strings.Replace(add(plain, t1, t2), "name: tank\n", "", 1), strings.Replace(add(plain, t2), "name: tank\n", "", 1)},
		{"in a list in an item", deep, before(deep, "  - id: d2", "      - r2\n"), before(deep, "  - id: d2", "      - r2\n      - r3\n"), ""},
		{"a list at the top", "- a\n", "- a\n- b\n", "- a\n- b\n- c\n", "- a\n- c\n"},
		{"a text over lines", "l:\n  - a\n", "l:\n  - a\n  - |\n    # no comment\n\n    x\n", "l:\n  - a\n  - |\n    # no comment\n\n    x\n  - c\n", "l:\n  - a\n  - c\n"},

		{"a line put inside the item", block, add(block, b1), add(block, b1, "    init: 5.0\n"), ""},
		{"a line inside, then another item", block, add(block, b1), add(block, b1, "    init: 5.0\n", b2), ""},
		{"a line first in the item", block, add(block, b1), add(block, "  - unit: m\n    name: T1\n    type: BOOL\n"), ""},
		{"a comment inside the item", block, add(block, b1), add(block, "  - name: T1\n    # why\n    type: BOOL\n", b2), ""},
		{"a comment put above the item", block, add(block, b1), add(block, "  # why\n", b1, b2), ""},
		{"an item put between it and its comment", block, add(block, "  # one\n", b1), add(block, "  # one\n", b2, b1), ""},
		{"a comment that says something else now", block, add(block, "  # one\n", b1), add(block, "  # two\n", b1, b2), ""},
		{"the item written in another way", block, add(block, b1), add(block, "  - {name: T1, type: BOOL}\n", b2), ""},
		{"a value changed twice", plain, strings.Replace(plain, "REAL", "INT", 1), strings.Replace(plain, "REAL", "BOOL", 1), ""},
		{"a value changed besides", plain, strings.Replace(add(plain, t1), "REAL", "INT", 1), strings.Replace(add(plain, t1, t2), "REAL", "INT", 1), ""},
		{"a comment changed elsewhere", block + "# a\n", add(block, b1) + "# b\n", add(block, b1, b2) + "# b\n", add(block, b2) + "# a\n"},
		{"a key added", plain, plain + "more: 1\n", plain + "more: 1\nyet: 2\n", ""},
		{"an item taken out", add(plain, t1), plain, add(plain, t2), ""},
		{"one in, one out", add(plain, t1), add(plain, t2), add(plain, t2, t3), ""},
		{"the item is gone", plain, add(plain, t1), add(plain, t2), ""},
		{"the list is gone", plain, add(plain, t1), "name: tank\nalarms:\n  - { name: High, on: Level }\n", ""},
		{"twice in main", plain, add(plain, t1), add(plain, t1, t2, t1), ""},
		{"twice in the change", plain, add(plain, t1, t1), add(plain, t1, t1, t2), ""},
		{"the same as one that was there", plain, add(plain, "  - { name: Pump, type: BOOL }\n"), add(plain, "  - { name: Pump, type: BOOL }\n", t2), ""},
		{"a flow list", "l: [a]\n", "l: [a, b]\n", "l: [a, b, c]\n", ""},
		{"a flow list over lines", "l: [\n  a\n  ]\n", "l: [\n  a,\n  b\n  ]\n", "l: [\n  a,\n  b,\n  c\n  ]\n", ""},
		{"a flow list with a line for each", "l: [\n  a,\n  ]\n", "l: [\n  a,\n  b,\n  ]\n", "l: [\n  a,\n  b,\n  c,\n  ]\n", ""},
		{"the list was empty", block, strings.Replace(block, "alarms: []", "alarms:\n  - a", 1), strings.Replace(block, "alarms: []", "alarms:\n  - a\n  - b", 1), ""},
		{"an anchor", "x: &x 1\n" + plain, "x: &x 1\n" + add(plain, t1), "x: &x 1\n" + add(plain, t1, t2), ""},
		{"an anchor and its alias", "x: &x 1\ny: *x\n" + plain, "x: &x 1\ny: *x\n" + add(plain, t1), "x: &x 1\ny: *x\n" + add(plain, t1, t2), ""},
		{"a key twice", "a: 1\na: 1\n" + plain, "a: 1\na: 1\n" + add(plain, t1), "a: 1\na: 1\n" + add(plain, t1, t2), ""},
		{"two documents", plain + "---\na: 1\n", add(plain, t1) + "---\na: 1\n", add(plain, t1, t2) + "---\na: 1\n", ""},
		{"main isn't YAML", plain, add(plain, t1), add(plain, t1, t2) + "}\n", ""},
		{"no end of the last line", "l:\n  - a\n", "l:\n  - a\n  - b\n", "l:\n  - a\n  - b\n  - c", ""},
		{"line ends of Windows", strings.ReplaceAll(plain, "\n", "\r\n"), strings.ReplaceAll(add(plain, t1), "\n", "\r\n"), strings.ReplaceAll(add(plain, t1, t2), "\n", "\r\n"), ""},
		{"the item around it is another one now", deep, before(deep, "  - id: d2", "      - r2\n"), strings.Replace(before(deep, "  - id: d2", "      - r2\n      - r3\n"), "id: d1", "id: d9", 1), ""},
		{"another one was undone before", add(plain, t1), add(plain, t1, t2), add(plain, t2, t3), add(plain, t3)},
		{"another one was edited since", add(plain, t1), add(plain, t1, t2), add(plain, "  - { name: T1, unit: m }\n", t2, t3), add(plain, "  - { name: T1, unit: m }\n", t3)},
		{"others were put in another order", add(plain, t1), add(plain, t1, t2), add(plain, t3, t2, t1), add(plain, t3, t1)},
		{"a flow list in the item", plain, add(plain, "  - { name: T1, at: [1, 2] }\n"), add(plain, "  - { name: T1, at: [1, 2] }\n", t2), add(plain, t2)},
		{"another hunk that git merges", far, strings.Replace(add(far, t1), "a: 1", "a: 2", 1), strings.Replace(add(far, t1, t2), "a: 1", "a: 2", 1), add(far, t2)},
		{"another hunk that overlaps", far, strings.Replace(add(far, t1), "a: 1", "a: 2", 1), strings.Replace(add(far, t1, t2), "a: 1", "a: 3", 1), ""},
		{"an item edited in the same list", far, strings.Replace(add(far, t1), "REAL", "INT", 1), strings.Replace(add(far, t1, t2), "REAL", "INT", 1), ""},
		{"items moved in the same list", far, "a: 1\nb: 2\nc: 3\nd: 4\ntags:\n  - { name: Pump, type: BOOL }\n  - { name: Level, type: REAL }\n" + t1 + "alarms: []\n", "a: 1\nb: 2\nc: 3\nd: 4\ntags:\n  - { name: Pump, type: BOOL }\n  - { name: Level, type: REAL }\n" + t1 + t2 + "alarms: []\n", ""},
		{"a comment edited in the same list", "l:\n  # one\n  - a\n", "l:\n  # two\n  - a\n  - b\n", "l:\n  # two\n  - a\n  - b\n  - c\n", ""},
		{"it is the last one in main", "l:\n  - a\n", "l:\n  - a\n  - b\n", "l:\n  - b\n", ""},
		{"the list was no key", "k: 1\n", "k: 1\nl:\n  - a\n", "k: 1\nl:\n  - a\n  - b\n", ""},
		{"an anchor that main uses", plain, add(plain, "  - &t { name: T1 }\n"), add(plain, "  - &t { name: T1 }\n", "  - *t\n"), ""},
		{"a merge key", "x: &x { a: 1 }\n" + plain, "x: &x { a: 1 }\n" + add(plain, "  - { <<: *x }\n"), "x: &x { a: 1 }\n" + add(plain, "  - { <<: *x }\n", t2), ""},
		{"the same as one that was there, and one of them is gone", plain, add(plain, "  - { name: Pump, type: BOOL }\n"), strings.Replace(add(plain, "  - { name: Pump, type: BOOL }\n", t2), "  - { name: Level, type: REAL }\n  - { name: Pump, type: BOOL }\n", "  - { name: Level, type: REAL }\n", 1), ""},
		{"no end of the last line, a comment", "l:\n  - a\nk: 1\n", "l:\n  - a\n  - b\nk: 1\n", "l:\n  - a\n  - b\n  - c\nk: 1\n# end", ""},
		{"a key would be there twice", "x: 1\n" + far, add(far, t1), add(far, t1, t2) + "o: 1\np: 1\nx: 2\n", ""},
		{"an empty line since, that a text above would get", "l:\n  - |+\n    a\n", "l:\n  - |+\n    a\n  - b\n", "l:\n  - |+\n    a\n  - b\n\n  - c\n", ""},
		{"a tab", plain, add(plain, "  - { name: T1 }\t# x\n"), add(plain, "  - { name: T1 }\t# x\n", t2), ""},
		{"line ends of Windows on some lines", plain, add(plain, "  - { name: T1 }\r\n"), add(plain, "  - { name: T1 }\r\n", t2), ""},
		{"a key more in the item around it", deep, before(deep, "  - id: d2", "      - r2\n"), before(deep, "  - id: d2", "      - r2\n      - r3\n    off: true\n"), ""},
		{"two at once, an empty line above each", gaps("A", "B"), gaps("A", "N", "M", "B"), gaps("A", "N", "M", "Y", "B"), gaps("A", "Y", "B")},
		{"two at once, empty lines, one between them since", gaps("A", "B"), gaps("A", "N", "M", "B"), gaps("A", "N", "Y", "M", "B"), gaps("A", "Y", "B")},
		{"at the end after empty lines", gaps("A", "B"), gaps("A", "B", "N", "M"), gaps("A", "B", "N", "M", "Y"), gaps("A", "B", "Y")},
		{"two empty lines at one place", "l:\n  - A\n\n\n  - B\n", "l:\n  - A\n\n\n  - N\n\n  - M\n\n  - B\n", "l:\n  - A\n\n\n  - N\n\n  - M\n\n  - Y\n\n  - B\n", "l:\n  - A\n\n\n  - Y\n\n  - B\n"},
		{"an equal comment, its own is gone since", "l:\n  - a\n  # spare\n", "l:\n  - a\n  # spare\n  # spare\n  - x\n  # spare\n  - z\n", "l:\n  - a\n  # spare\n  # spare\n  - x\n  - y\n  - z\n", ""},
		{"an equal comment, an item between since", "l:\n  - a\n  # ---\n", "l:\n  - a\n  # ---\n  - x\n  # ---\n  - z\n", "l:\n  - a\n  # ---\n  - x\n  # pumps\n  - p\n  # ---\n  - z\n", ""},
		{"an equal comment, all in one piece", "l:\n  - a\n  # ---\n", "l:\n  - a\n  # ---\n  - x\n  # ---\n  - z\n", "l:\n  - a\n  # ---\n  - x\n  # ---\n  - z\n  - p\n", "l:\n  - a\n  # ---\n  - p\n"},
		{"a number and the same as a text", "l:\n  - a\n", "l:\n  - a\n  - 5\n", "l:\n  - a\n  - \"5\"\n  - 5\n  - 6\n", "l:\n  - a\n  - \"5\"\n  - 6\n"},
		{"a list that starts on the line of its colon", "? l\n: - a\n", "? l\n: - a\n  - x\n", "? l\n: - a\n  - x\n  - y\n", ""},
		{"as deep as is read", nest(maxYAMLDepth-2, "- a\n"), nest(maxYAMLDepth-2, "- a\n", "- x\n"), nest(maxYAMLDepth-2, "- a\n", "- x\n", "- y\n"), nest(maxYAMLDepth-2, "- a\n", "- y\n")},
		{"deeper than is read", nest(maxYAMLDepth, "- a\n"), nest(maxYAMLDepth, "- a\n", "- x\n"), nest(maxYAMLDepth, "- a\n", "- x\n", "- y\n"), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, git, main := undo(t, r, head, c.parent, c.change, c.main)
			head = main
			if git.Conflict == "" {
				t.Fatal("git finds no conflict, so this tests nothing")
			}
			if c.want == "" {
				if got.Conflict != git.Conflict || !slices.Equal(got.Paths, git.Paths) || got.Tree != "" {
					t.Errorf("%+v, git says %+v", got, git)
				}
				if got.Tree != "" {
					t.Log(fileOf(t, r, got.Tree, "units/a/tags.yaml"))
				}
				return
			}
			if got.Conflict != "" || got.Paths != nil || got.Tree == "" {
				t.Fatalf("%+v", got)
			}
			if is := fileOf(t, r, got.Tree, "units/a/tags.yaml"); is != c.want {
				t.Errorf("%s\nwant\n%s", is, c.want)
			}
		})
	}
}

// Three requests that each add a tag at the end can be undone in any order, and then the file is
// what it was, also when one of the others, or a tag from before, was edited in between.
func TestThreeTagsUndoneInAnyOrder(t *testing.T) {
	t.Parallel()
	tags := []string{"  - { name: T0 }\n", "  # the second\n  - name: T1\n    type: REAL\n", "  - { name: T2 }\n"}
	for _, edited := range []bool{false, true} {
		for _, order := range [][]int{{0, 1, 2}, {0, 2, 1}, {1, 0, 2}, {1, 2, 0}, {2, 0, 1}, {2, 1, 0}} {
			t.Run(fmt.Sprint(order, edited), func(t *testing.T) {
				r, head := newRepo(t, map[string]string{tagsFile: plain})
				var merges []string
				for i := range tags {
					head = commitOf(t, r, head, before(plain, "alarms:", strings.Join(tags[:i+1], "")))
					merges = append(merges, head)
				}
				left, base := slices.Clone(tags), plain
				if edited { // the last one to go: its own undo is then an overlap
					left[order[2]] = strings.Replace(tags[order[2]], "name: T", "unit: m, name: T", 1)
					if order[2] == 1 {
						left[1] = tags[1] + "    unit: m\n"
					}
					head = commitOf(t, r, head, before(base, "alarms:", strings.Join(left, "")))
				}
				for i, n := range order {
					rp, err := r.RevertTree(ctx, []string{merges[n]}, head)
					if err != nil {
						t.Fatal(err)
					}
					if edited && i == 2 {
						if rp.Conflict == "" {
							t.Error("an edited item was taken out")
						}
						break
					}
					left[n] = ""
					want := before(base, "alarms:", strings.Join(left, ""))
					if rp.Conflict != "" || fileOf(t, r, rp.Tree, tagsFile) != want {
						t.Fatalf("undo %d: %+v, want\n%s", n, rp, want)
					}
					if i == 2 && want != plain {
						t.Error("not the file of before")
					}
					head = commitOf(t, r, head, want)
				}
			})
		}
	}
}

// A look that is made again puts nothing more in the repo.
func TestALookAgainLeavesNoMore(t *testing.T) {
	r, head := newRepo(t, map[string]string{tagsFile: plain})
	c1 := seed(t, r, head, map[string]string{tagsFile: before(plain, "alarms:", "  - T1\n")}, nil)
	m := seed(t, r, c1, map[string]string{tagsFile: before(plain, "alarms:", "  - T1\n  - T2\n")}, nil)
	var n [2]string
	for i := range n {
		now := time.Unix(int64(1e9+i*1000), 0)
		r.Now = func() time.Time { return now }
		if rp, err := r.RevertTree(ctx, []string{c1}, m); err != nil || rp.Conflict != "" {
			t.Fatalf("%+v %v", rp, err)
		}
		var err error
		if n[i], err = r.line(ctx, "count-objects"); err != nil {
			t.Fatal(err)
		}
	}
	if n[0] != n[1] {
		t.Errorf("%s, then %s", n[0], n[1])
	}
}

// Whatever comes in between, the result is the file as if the change had never been made.
func TestTakeItemsOfRandomLists(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	n := 0
	item := func() string {
		n++
		s := ""
		if rnd.Intn(3) == 0 {
			s = fmt.Sprintf("  # about %d\n", n)
		}
		switch rnd.Intn(3) {
		case 0:
			return s + fmt.Sprintf("  - { name: N%d }\n", n)
		case 1:
			return s + fmt.Sprintf("  - name: N%d\n    # inside\n    type: REAL\n", n)
		}
		return s + fmt.Sprintf("  - N%d\n", n)
	}
	some := func(list []string, most int) (out []string, new map[string]bool) {
		out, new = slices.Clone(list), map[string]bool{}
		for range 1 + rnd.Intn(most) {
			x := item()
			new[x] = true
			out = slices.Insert(out, rnd.Intn(len(out)+1), x)
		}
		return out, new
	}
	file := func(list []string) string { return "a: 1\ntags:\n" + strings.Join(list, "") + "# end\nz: 2\n" }
	names := func(s string) (out []string) { // read by yaml alone
		var f struct{ Tags []any }
		if err := yaml.Unmarshal([]byte(s), &f); err != nil {
			t.Fatal(err)
		}
		for _, x := range f.Tags {
			out = append(out, fmt.Sprint(x))
		}
		return out
	}
	for range 3000 {
		parent, _ := some(nil, 4)
		change, mine := some(parent, 3)
		main, _ := some(change, 4)
		main = slices.DeleteFunc(main, func(x string) bool { return !mine[x] && rnd.Intn(5) == 0 })
		want := slices.DeleteFunc(slices.Clone(main), func(x string) bool { return mine[x] })
		less, got, _, ok := takeItems([]byte(file(parent)), []byte(file(change)), []byte(file(main)))
		if len(want) == 0 {
			if ok {
				t.Fatalf("an empty list:\n%s", got)
			}
			continue
		}
		if !ok || string(got) != file(want) || string(less) != file(parent) {
			t.Fatalf("%v\n%s\nwant\n%s\nof\n%s", ok, got, file(want), file(main))
		}
		all, left := names(file(main)), names(string(got))
		undone := names("tags:\n" + strings.Join(slices.Collect(maps.Keys(mine)), ""))
		if all = slices.DeleteFunc(all, func(x string) bool { return slices.Contains(undone, x) }); !slices.Equal(all, left) {
			t.Fatalf("%v, want %v", left, all)
		}
	}
}

// The items are looked for once more in what is left, before git gets it.
func TestTakeItemsReadsWhatIsLeft(t *testing.T) {
	const l = "l:\n  - |+\n    a\n"
	if _, got, _, ok := takeItems([]byte(l), []byte(l+"  - b\n"), []byte(l+"  - b\n\n  - c\n")); ok {
		t.Errorf("the text got a line more:\n%s", got)
	}
}

// gaps is a list with an empty line between the items.
func gaps(items ...string) string { return "l:\n  - " + strings.Join(items, "\n\n  - ") + "\nk: 1\n" }

// nest is a list under n keys, each in the one before.
func nest(n int, items ...string) string {
	var b strings.Builder
	for i := range n {
		b.WriteString(strings.Repeat(" ", i) + "k:\n")
	}
	for _, x := range items {
		b.WriteString(strings.Repeat(" ", n) + x)
	}
	return b.String()
}

// The largest list that fits in a file is solved, and it uses little of the steps.
func TestManyListItems(t *testing.T) {
	t.Parallel()
	var b, more strings.Builder
	b.WriteString("tags:\n")
	for i := range 45000 {
		fmt.Fprintf(&b, "  - { name: T%d }\n", i)
	}
	for i := range 20000 {
		fmt.Fprintf(&more, "\n  - { name: X%d }\n", i)
	}
	const x, y = "  - { name: X }\n", "  - { name: Y }\n"
	r, head := newRepo(t, map[string]string{tagsFile: "x: 1\n"})
	p := b.String()
	start := time.Now()
	got, git, _ := undo(t, r, head, p, p+x, p+x+y)
	if git.Conflict == "" || got.Conflict != "" || fileOf(t, r, got.Tree, tagsFile) != p+y {
		t.Errorf("git: %q, and then %q", git.Conflict, got.Conflict)
	}
	t.Log("the whole revert:", time.Since(start))
	for _, c := range []struct{ parent, change, main, want string }{
		{p, p + x, p + x + y, p + y},
		{"tags:\n  - a\n", "tags:\n  - a\n" + more.String(), "tags:\n  - a\n" + more.String() + y, "tags:\n  - a\n" + y},
	} {
		w := newTaking(ctx)
		start := time.Now()
		_, rest, _, ok := w.takeItems([]byte(c.parent), []byte(c.change), []byte(c.main))
		if !ok || string(rest) != c.want {
			t.Errorf("not solved, %v", ok)
		}
		t.Log("took", time.Since(start), "and steps", maxItemSteps-w.steps)
		if used := maxItemSteps - w.steps; used > 100000 {
			t.Errorf("%d steps", used)
		}
	}
}

// Equal comments that could go with any of many items end in git's conflict when the steps are used
// up, and that is the same each time.
func TestTooManyWaysStayGits(t *testing.T) {
	t.Parallel()
	// n items under 50 equal comments each, and half as many comments were there before: with
	// more steps every one of these could be solved.
	files := func(n int) (parent, change, main string) {
		var b strings.Builder
		b.WriteString("tags:\n  - a\n")
		for i := range n {
			fmt.Fprintf(&b, "%s  - x%d\n", strings.Repeat("  # c\n", 50), i)
		}
		return "tags:\n  - a\n" + strings.Repeat("  # c\n", n*25), b.String(), b.String() + "  - y\n"
	}
	take := func(n int) (steps int, ok bool) {
		p, c, m := files(n)
		w := newTaking(ctx)
		start := time.Now()
		_, rest, _, ok := w.takeItems([]byte(p), []byte(c), []byte(m))
		t.Log(n, "items:", ok, "after", time.Since(start))
		if ok && string(rest) != p+"  - y\n" {
			t.Errorf("%d items: %.300s", n, rest)
		}
		return w.steps, ok
	}
	if left, ok := take(10); !ok || left <= 0 {
		t.Errorf("a few: %v, %d steps left", ok, left)
	}
	n1, ok1 := take(1000)
	n2, ok2 := take(1000)
	if ok1 || ok2 || n1 >= 0 || n1 != n2 {
		t.Errorf("many: %v and %v, %d and %d steps left", ok1, ok2, n1, n2)
	}
	r, head := newRepo(t, map[string]string{tagsFile: "x: 1\n"})
	p, c, m := files(1000)
	got, git, _ := undo(t, r, head, p, c, m)
	if git.Conflict == "" || got.Conflict != git.Conflict || !slices.Equal(got.Paths, git.Paths) || got.Tree != "" {
		t.Errorf("%.200q, git says %.200q", got.Conflict, git.Conflict)
	}
}

// endsAfter is done once it was asked n times.
type endsAfter struct {
	context.Context
	n *int
}

func (e endsAfter) Err() error {
	if *e.n--; *e.n < 0 {
		return context.Canceled
	}
	return nil
}

// Whenever a look is cut short, it says so: it is never a conflict.
func TestALookCutShortIsNoConflict(t *testing.T) {
	t.Parallel()
	parent, change := plain, before(plain, "alarms:", "  - T1\n  - T2\n")
	main := before(change, "alarms:", "  - T3\n")
	r, head := newRepo(t, map[string]string{tagsFile: parent})
	c1 := seed(t, r, head, map[string]string{tagsFile: change}, nil)
	m := seed(t, r, c1, map[string]string{tagsFile: main}, nil)
	cut := 0
	for n := 0; ; n++ {
		left := n
		rp, err := r.revertTree(endsAfter{ctx, &left}, c1, m, head)
		if err == nil {
			if rp.Conflict != "" {
				t.Fatalf("asked %d times: %+v", n, rp)
			}
			if left >= 0 {
				break
			}
			continue
		}
		if cut++; !errors.Is(err, context.Canceled) || rp.Tree != "" || rp.Conflict != "" {
			t.Fatalf("asked %d times: %+v %v", n, rp, err)
		}
	}
	if cut < 5 {
		t.Errorf("only %d were cut short", cut)
	}
	// The search for comments stops by itself, and doesn't first come to its end.
	over, end := context.WithCancel(ctx)
	end()
	l := splitLines([]byte("# c\n- x\n"))
	if _, ok := newTaking(over).withComments(l, nil, []block{{1, 1, 2}}); ok {
		t.Error("it went on")
	}
	if _, ok := newTaking(ctx).withComments(l, nil, []block{{1, 1, 2}}); !ok {
		t.Error("it doesn't fit at all, so this tests nothing")
	}
}

// A panic in the second try is git's conflict, and is logged.
func TestAPanicInTheSecondTryStaysGits(t *testing.T) {
	r, head := newRepo(t, map[string]string{tagsFile: "x: 1\n"})
	var log []string
	r.Logf = func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	r.onSecondTry = func() { panic("the reader broke") }
	one := before(plain, "alarms:", "  - T1\n")
	got, git, _ := undo(t, r, head, plain, one, before(one, "alarms:", "  - T2\n"))
	if git.Conflict == "" || got.Conflict != git.Conflict || !slices.Equal(got.Paths, git.Paths) || got.Tree != "" {
		t.Errorf("%+v, git says %+v", got, git)
	}
	if len(log) != 1 || !strings.Contains(log[0], "the reader broke") {
		t.Errorf("logged %q", log)
	}
}

// Files under .cuttle/ are never changed by a revert, so they get no second try.
func TestAConflictInCuttlesFolderStaysGits(t *testing.T) {
	r, head := newRepo(t, map[string]string{tagsFile: "x: 1\n"})
	const y = ".cuttle/x.yaml"
	at := func(parent, s string) string {
		oid := r.blobID([]byte(s))
		if err := r.writeBlob(ctx, []byte(s), oid); err != nil {
			t.Fatal(err)
		}
		tree, err := r.writeTree(ctx, parent, map[string]entry{y: {mode: modeFile, oid: oid}})
		if err != nil {
			t.Fatal(err)
		}
		c, err := r.commitTree(ctx, tree, parent, "x\n")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	one := before(plain, "alarms:", "  - T1\n")
	c0 := at(head, plain)
	c1 := at(c0, one)
	m := at(c1, before(one, "alarms:", "  - T2\n"))
	git, err := r.replayTree(ctx, c1, m, c0)
	if err != nil || git.Conflict == "" {
		t.Fatalf("no conflict: %+v %v", git, err)
	}
	if got, err := r.RevertTree(ctx, []string{c1}, m); err != nil || got.Conflict != git.Conflict || !slices.Equal(got.Paths, git.Paths) || got.Tree != "" {
		t.Errorf("%+v %v, git says %+v", got, err, git)
	}
}

func fileOf(t *testing.T, r *Repo, tree, p string) string {
	t.Helper()
	b, err := r.File(ctx, tree, p, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Of three requests that each add a tag at the end, one can be taken out: looked at, made, and
// made again it is the same. The rest of the merge is git's.
func TestARevertTakesOutListItems(t *testing.T) {
	t.Parallel()
	const y, st = "units/a/tags.yaml", "units/a/a.st"
	add := func(lines string) string { return before(plain, "alarms:", lines) }
	r, _ := newRepo(t, map[string]string{y: plain, st: "a\nb\nc\nd\ne\n", "units/a/o.st": "o\n"})
	m1 := landed(t, r, id1, map[string]string{y: add("  - T1\n"), st: "a1\nb\nc\nd\ne\n", "units/a/o.st": "o1\n"})
	m2 := landed(t, r, id2, map[string]string{y: add("  - T1\n  - T2\n"), st: "a1\nb\nc\nd\ne2\n"})
	base, err := r.line(ctx, "rev-parse", m1+"^1")
	if err != nil {
		t.Fatal(err)
	}
	if rp, err := r.replayTree(ctx, m1, m2, base); err != nil || rp.Conflict == "" || !slices.Equal(rp.Paths, []string{y}) {
		t.Fatalf("git alone finds no conflict, so this tests nothing: %+v %v", rp, err)
	}
	look, err := r.RevertTree(ctx, []string{m1}, m2)
	if err != nil || look.Conflict != "" || look.Paths != nil || look.Empty {
		t.Fatalf("%+v %v", look, err)
	}
	made, err := r.Revert(ctx, id3, []string{m1}, m2)
	if err != nil || made.Conflict != "" || made.Commit == "" || made.Tree != look.Tree {
		t.Fatalf("%+v %v, looked at it was %s", made, err, look.Tree)
	}
	sameMap(t, "reverted", treeFiles(t, r, made.Commit), map[string]string{
		y: add("  - T2\n"), st: "a\nb\nc\nd\ne2\n", "units/a/o.st": "o\n",
		".cuttle/requests/" + id1 + ".md": "rec\n", ".cuttle/requests/" + id2 + ".md": "rec\n",
	})
}

// A rebase of a request gets no second try, though its change is the same as that of the revert.
func TestARebaseIsLeftToGit(t *testing.T) {
	const y = "units/a/tags.yaml"
	one, two := before(plain, "alarms:", "  - T1\n"), before(plain, "alarms:", "  - T1\n  - T2\n")
	r, m0 := newRepo(t, map[string]string{y: one})
	dir := export(t, r, m0)
	write(t, dir, y, plain)
	in, err := r.Ingest(ctx, id1, m0, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	m1 := landed(t, r, id2, map[string]string{y: two})
	if rp, err := r.Rebase(ctx, id1, in.Commit, m1); err != nil || rp.Conflict == "" || rp.Commit != "" {
		t.Errorf("%+v %v", rp, err)
	}
}

// What the second try can't do for every file of the conflict stays git's conflict, word for word.
func TestTheConflictStaysGits(t *testing.T) {
	t.Parallel()
	const y = "units/a/tags.yaml"
	one, two := before(plain, "alarms:", "  - T1\n"), before(plain, "alarms:", "  - T1\n  - T2\n")
	big := func(s string) string { return s + "# " + strings.Repeat("x", 1<<20) + "\n" }
	many := func(s string) map[string]string {
		m := map[string]string{}
		for i := range maxItemsFiles + 1 {
			m[fmt.Sprintf("units/a/t%02d.yaml", i)] = s
		}
		return m
	}
	for _, c := range []struct {
		name         string
		base, m1, m2 map[string]string
	}{
		{"a program too", map[string]string{y: plain, "units/a/a.st": "a\n"}, map[string]string{y: one, "units/a/a.st": "b\n"}, map[string]string{y: two, "units/a/a.st": "c\n"}},
		{"a list in a file of another kind", map[string]string{"units/a/a.st": plain}, map[string]string{"units/a/a.st": one}, map[string]string{"units/a/a.st": two}},
		{"one of two YAML files", map[string]string{y: plain, "units/a/b.yaml": plain}, map[string]string{y: one, "units/a/b.yaml": strings.Replace(plain, "REAL", "INT", 1)}, map[string]string{y: two, "units/a/b.yaml": strings.Replace(plain, "REAL", "BOOL", 1)}},
		{"one of two YAML files, by another hunk", map[string]string{y: plain, "units/a/b.yaml": "a: 1\nb: 2\nc: 3\n" + plain}, map[string]string{y: one, "units/a/b.yaml": "a: 2\nb: 2\nc: 3\n" + one}, map[string]string{y: two, "units/a/b.yaml": "a: 3\nb: 2\nc: 3\n" + two}},
		{"a file that the change made", map[string]string{"units/a/a.st": "a\n"}, map[string]string{y: one}, map[string]string{y: two}},
		{"a large file", map[string]string{y: big(plain)}, map[string]string{y: big(one)}, map[string]string{y: big(two)}},
		{"many files", many(plain), many(one), many(two)},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, m0 := newRepo(t, c.base)
			m1 := landed(t, r, id1, c.m1)
			m2 := landed(t, r, id2, c.m2)
			git, err := r.replayTree(ctx, m1, m2, m0)
			if err != nil || git.Conflict == "" {
				t.Fatalf("no conflict: %+v %v", git, err)
			}
			got, err := r.RevertTree(ctx, []string{m1}, m2)
			if err != nil || got.Conflict != git.Conflict || !slices.Equal(got.Paths, git.Paths) || got.Tree != "" {
				t.Errorf("%+v %v, git says %+v", got, err, git)
			}
		})
	}
}

// What git merges clean is git's to the byte, whatever the change was; and what it doesn't is
// either its conflict or main without the items.
func TestRandomRevertsAreGitsWhenClean(t *testing.T) {
	t.Parallel()
	const y = tagsFile
	rnd := rand.New(rand.NewSource(2))
	r, main := newRepo(t, map[string]string{y: plain})
	n, clean, solved, stay := 0, 0, 0, 0
	edit := func(s string) string {
		n++
		l := strings.SplitAfter(strings.TrimSuffix(s, "\n"), "\n")
		l[len(l)-1] += "\n"
		at := 2 + rnd.Intn(len(l)-2)
		switch k := rnd.Intn(10); {
		case k < 7:
			l = slices.Insert(l, at, fmt.Sprintf("  - { name: N%d }\n", n))
		case k < 8 && len(l) > 6:
			l = slices.Delete(l, at, at+1)
		default:
			l[at] = fmt.Sprintf("  - { name: M%d }\n", n)
		}
		return strings.Join(l, "")
	}
	for range 120 {
		s0 := plain
		for range rnd.Intn(4) {
			s0 = edit(s0)
		}
		s1 := edit(s0)
		s2 := edit(s1)
		if rnd.Intn(2) == 0 {
			s2 = edit(s2)
		}
		c0 := commitOf(t, r, main, s0)
		c1 := commitOf(t, r, c0, s1)
		c2 := commitOf(t, r, c1, s2)
		main = c2
		git, err := r.replayTree(ctx, c1, c2, c0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := r.RevertTree(ctx, []string{c1}, c2)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case git.Conflict == "":
			clean++
			if got.Tree != git.Tree || got.Conflict != "" {
				t.Fatalf("git gives %+v, and this %+v, of\n%s\n%s\n%s", git, got, s0, s1, s2)
			}
		case got.Conflict == "":
			solved++
			// s1 is s0 and one line more, or git's conflict stays.
			l0, l1 := strings.SplitAfter(s0, "\n"), strings.SplitAfter(s1, "\n")
			added := slices.DeleteFunc(l1, func(x string) bool { return slices.Contains(l0, x) })
			if want := strings.Replace(s2, added[0], "", 1); len(added) != 1 || fileOf(t, r, got.Tree, y) != want {
				t.Fatalf("%q\n%s\nwant\n%s", added, fileOf(t, r, got.Tree, y), want)
			}
		default:
			stay++
			if got.Conflict != git.Conflict || !slices.Equal(got.Paths, git.Paths) {
				t.Fatalf("git says %+v, and this %+v", git, got)
			}
		}
	}
	t.Logf("%d clean, %d solved, %d stay", clean, solved, stay)
	if clean < 10 || solved < 10 || stay < 10 {
		t.Error("too few of a kind")
	}
}
