package gitws

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/builder"
)

// Git calls it a conflict when a later change touched a YAML list right beside the items that a
// revert takes out. A revert gets a second try there. The items that the change added, and that
// main still has as they were, are left out of both, and git merges what remains. So whatever
// isn't a whole added item is still git's to decide, and what git merges clean at first is never
// looked at here.

const (
	maxItemsFile  = 1 << 20 // a larger file stays a conflict
	maxItemsFiles = 50      // and so do more files than this
	maxYAMLDepth  = 64
)

// revertTree is the tree of onto without what the change from parent to commit did, or git's
// conflict. Every revert goes through here, so one that is only looked at says what one that is
// made does.
func (r *Repo) revertTree(ctx context.Context, commit, onto, parent string) (builder.Replayed, error) {
	git, err := r.replayTree(ctx, commit, onto, parent)
	if err != nil || git.Conflict == "" || len(git.Paths) == 0 || len(git.Paths) > maxItemsFiles {
		return git, err
	}
	for _, p := range git.Paths {
		if ext := strings.ToLower(path.Ext(p)); ext != ".yaml" && ext != ".yml" {
			return git, nil
		}
	}
	less, main := map[string]entry{}, map[string]entry{} // the files without the items
	lists := map[string][]*addedList{}
	for _, p := range git.Paths {
		var data [3][]byte
		var mode string
		for i, c := range []string{parent, commit, onto} {
			if data[i], mode, err = r.itemsFile(ctx, c, p); err != nil {
				return builder.Replayed{}, err
			}
			if data[i] == nil {
				return git, nil
			}
			if i == 1 {
				less[p] = entry{mode: mode}
			}
		}
		c, m, ls, ok := takeItems(data[0], data[1], data[2])
		if !ok {
			return git, nil
		}
		lists[p] = ls
		if less[p], err = r.blobEntry(ctx, less[p].mode, c); err != nil {
			return builder.Replayed{}, err
		}
		if main[p], err = r.blobEntry(ctx, mode, m); err != nil {
			return builder.Replayed{}, err
		}
	}
	lessCommit, err := r.withFiles(ctx, commit, less)
	if err != nil {
		return builder.Replayed{}, err
	}
	mainCommit, err := r.withFiles(ctx, onto, main)
	if err != nil {
		return builder.Replayed{}, err
	}
	rp, err := r.replayTree(ctx, lessCommit, mainCommit, parent)
	if err != nil {
		return builder.Replayed{}, err
	}
	if rp.Conflict != "" {
		return git, nil
	}
	for _, p := range git.Paths {
		data, _, err := r.itemsFile(ctx, rp.Tree, p)
		if err != nil {
			return builder.Replayed{}, err
		}
		if data == nil || !holdsLists(data, lists[p]) {
			return git, nil
		}
	}
	return rp, nil
}

// itemsFile is a file and its mode; nil when it isn't there, is no file, or is too large.
func (r *Repo) itemsFile(ctx context.Context, commit, p string) ([]byte, string, error) {
	out, err := r.run(ctx, nil, nil, "ls-tree", "-z", "--full-tree", "--end-of-options", commit, p)
	if err != nil {
		return nil, "", err
	}
	mode, _, _ := strings.Cut(string(out), " ")
	if badPath(p) != "" {
		return nil, "", nil
	}
	data, err := r.File(ctx, commit, p, maxItemsFile)
	if errors.Is(err, builder.ErrNotFile) || errors.Is(err, fs.ErrNotExist) {
		return nil, "", nil
	}
	return data, mode, err
}

func (r *Repo) blobEntry(ctx context.Context, mode string, data []byte) (entry, error) {
	oid := r.blobID(data)
	return entry{mode: mode, oid: oid}, r.writeBlob(ctx, data, oid)
}

// withFiles is a commit, on no branch, of c's tree with files in it: older gits merge only
// commits. Its date is fixed, so that a look made again adds nothing to the repo.
func (r *Repo) withFiles(ctx context.Context, c string, files map[string]entry) (string, error) {
	tree, err := r.writeTree(ctx, c, files)
	if err != nil {
		return "", err
	}
	out, err := r.run(ctx, []string{"GIT_AUTHOR_DATE=1000000000 +0000", "GIT_COMMITTER_DATE=1000000000 +0000"}, []byte("without list items\n"), "commit-tree", tree, "-F", "-")
	return strings.TrimSpace(string(out)), err
}

// addedList is a list that the change added items to: in the change's file, in the parent's and
// in main's.
type addedList struct {
	path      []string // its keys
	c, p, m   *yaml.Node
	was, have []*yaml.Node // the items: in c, and the same ones in m
	left      string       // what m's list says without them
}

// takeItems gives change and main without the list items that the change from parent to change
// added. ok is false when there are none, when a list with such items was changed in another way
// too, when main hasn't got each of them once and as it was, or when it can't be told.
func takeItems(parent, change, main []byte) (less, rest []byte, lists []*addedList, ok bool) {
	p, ok1 := readItems(parent)
	c, ok2 := readItems(change)
	m, ok3 := readItems(main)
	if !ok1 || !ok2 || !ok3 || !addedItems(p, c, m, nil, &lists) || len(lists) == 0 {
		return nil, nil, nil, false
	}
	pl, cl, ml := splitLines(parent), splitLines(change), splitLines(main)
	cutC, cutM := make([]bool, len(cl)), make([]bool, len(ml))
	gone := map[*yaml.Node]bool{}
	for _, l := range lists {
		blocks := make([]block, len(l.was))
		for i, n := range l.was {
			if blocks[i], ok = itemLines(cl, l.c, n); !ok {
				return nil, nil, nil, false
			}
		}
		cf, ct, ok1 := listLines(cl, l.c)
		pf, pt, ok2 := listLines(pl, l.p)
		if !ok1 || !ok2 {
			return nil, nil, nil, false
		}
		for i := range blocks {
			blocks[i] = blocks[i].plus(-cf)
		}
		if !withComments(cl[cf:ct], pl[pf:pt], blocks) {
			return nil, nil, nil, false
		}
		for i, b := range blocks {
			b = b.plus(cf)
			at, ok := itemLines(ml, l.m, l.have[i])
			at.from -= b.item - b.from // the comments that came with it
			if !ok || at.from < 0 || !slices.EqualFunc(cl[b.from:b.to], ml[at.from:at.to], bytes.Equal) {
				return nil, nil, nil, false
			}
			// A comment that somebody put there later would move on to the next item.
			if at.from > 0 && isComment(ml[at.from-1]) && (b.from == 0 || !bytes.Equal(ml[at.from-1], cl[b.from-1])) {
				return nil, nil, nil, false
			}
			if !cut(cutC, b) || !cut(cutM, at) {
				return nil, nil, nil, false
			}
			gone[l.was[i]], gone[l.have[i]] = true, true
		}
	}
	less, rest = without(cl, cutC), without(ml, cutM)
	// What was cut are lines. Whether that was the items and no more is read from what is left.
	for _, x := range []struct {
		was *yaml.Node
		is  []byte
	}{{c, less}, {m, rest}} {
		if n, ok := readItems(x.is); !ok || !sameBut(x.was, n, gone) {
			return nil, nil, nil, false
		}
	}
	return less, rest, lists, true
}

// holdsLists says whether each list is in data, and is main's without the items.
func holdsLists(data []byte, lists []*addedList) bool {
	n, ok := readItems(data)
	if !ok {
		return false
	}
	for _, l := range lists {
		at := n
		for _, k := range l.path {
			if at = valueOf(at, k); at == nil {
				return false
			}
		}
		if at.Kind != yaml.SequenceNode || strings.Join(canons(at), "") != l.left {
			return false
		}
	}
	return true
}

// readItems reads a file that takeItems can work on: one document, without anchors, aliases,
// tabs and keys that are there twice, and with plain line ends.
func readItems(data []byte) (*yaml.Node, bool) {
	if !bytes.HasSuffix(data, []byte("\n")) || bytes.ContainsAny(data, "\t\r\u0085\u2028\u2029\ufeff") {
		return nil, false
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, more yaml.Node
	if dec.Decode(&doc) != nil || !errors.Is(dec.Decode(&more), io.EOF) {
		return nil, false
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || !plainNode(doc.Content[0], 0) {
		return nil, false
	}
	return doc.Content[0], true
}

func plainNode(n *yaml.Node, depth int) bool {
	if depth > maxYAMLDepth || n.Kind == yaml.AliasNode || n.Anchor != "" {
		return false
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || seen[k.Value] {
				return false
			}
			seen[k.Value] = true
		}
	}
	return !slices.ContainsFunc(n.Content, func(x *yaml.Node) bool { return !plainNode(x, depth+1) })
}

// canon is the same for two nodes that say the same.
func canon(n *yaml.Node) string {
	var b strings.Builder
	var add func(n *yaml.Node)
	add = func(n *yaml.Node) {
		b.WriteString(strconv.Itoa(int(n.Kind)) + n.ShortTag() + strconv.Quote(n.Value) + "(")
		for _, x := range n.Content {
			add(x)
		}
		b.WriteString(")")
	}
	add(n)
	return b.String()
}

// addedItems collects the lists that c has more items in than p. Lists are told by their keys
// alone, so one inside an item of another list isn't looked at: items above may have gone. It is
// false when the change did more to such a list than to add items, or when main hasn't got each
// of these exactly once. Any other difference is left to git.
func addedItems(p, c, m *yaml.Node, at []string, out *[]*addedList) bool {
	switch {
	case canon(p) == canon(c):
		return true
	case p.Kind == yaml.MappingNode && c.Kind == yaml.MappingNode:
		if m == nil || m.Kind != yaml.MappingNode {
			m = &yaml.Node{Kind: yaml.MappingNode}
		}
		for i := 0; i < len(c.Content); i += 2 {
			k := c.Content[i].Value
			if pv := valueOf(p, k); pv != nil && !addedItems(pv, c.Content[i+1], valueOf(m, k), append(slices.Clone(at), k), out) {
				return false
			}
		}
		return true
	case p.Kind != yaml.SequenceNode || c.Kind != yaml.SequenceNode:
		return true
	}
	ps, cs := canons(p), canons(c)
	if len(ps) == len(cs) || !slices.ContainsFunc(cs, func(s string) bool { return !slices.Contains(ps, s) }) && len(cs) < len(ps) {
		return true // items were changed, or only taken out
	}
	if m == nil || m.Kind != yaml.SequenceNode {
		return false
	}
	ms := canons(m)
	l := &addedList{path: at, p: p, c: c, m: m}
	was, mine := 0, map[int]bool{} // that all of ps are there is seen in the lines
	for i, s := range cs {
		if was < len(ps) && ps[was] == s {
			was++
			continue
		}
		if count(cs, s) != 1 || count(ms, s) != 1 {
			return false
		}
		j := slices.Index(ms, s)
		mine[j] = true
		l.was, l.have = append(l.was, c.Content[i]), append(l.have, m.Content[j])
	}
	for j, s := range ms {
		if !mine[j] {
			l.left += s
		}
	}
	*out = append(*out, l)
	return true
}

func valueOf(m *yaml.Node, key string) *yaml.Node {
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func canons(list *yaml.Node) []string {
	out := make([]string, len(list.Content))
	for i, x := range list.Content {
		out[i] = canon(x)
	}
	return out
}

func count(ss []string, s string) (n int) {
	for _, x := range ss {
		if x == s {
			n++
		}
	}
	return n
}

func splitLines(data []byte) [][]byte {
	l := bytes.SplitAfter(data, []byte("\n"))
	return l[:len(l)-1] // readItems: the last line has its end
}

// cut marks the lines of b. It is false when one is marked already.
func cut(lines []bool, b block) bool {
	for i := b.from; i < b.to; i++ {
		if lines[i] {
			return false
		}
		lines[i] = true
	}
	return true
}

func without(lines [][]byte, cut []bool) []byte {
	var out []byte
	for i, l := range lines {
		if !cut[i] {
			out = append(out, l...)
		}
	}
	return out
}

// block is lines [from, to) of a file: an item from line item on, and the comments and empty
// lines above that came with it.
type block struct{ from, item, to int }

// itemLines are the lines of node, an item of list. It must start its own line, with its dash,
// which no item of a list written as [a, b] does. Its last line is the last one that is further in
// than the dash.
func itemLines(lines [][]byte, list, node *yaml.Node) (block, bool) {
	at, in := node.Line-1, list.Column-1
	if at < 0 || at >= len(lines) || indent(lines[at]) != in || !bytes.HasPrefix(lines[at][in:], []byte("- ")) {
		return block{}, false
	}
	end := at + 1
	for i := at + 1; i < len(lines); i++ {
		if isEmpty(lines[i]) {
			continue
		}
		if indent(lines[i]) <= in {
			if isComment(lines[i]) {
				continue // it belongs to the item only if more of the item follows
			}
			break
		}
		end = i + 1
	}
	return block{at, at, end}, true
}

func indent(l []byte) int     { return len(l) - len(bytes.TrimLeft(l, " ")) }
func isEmpty(l []byte) bool   { return len(bytes.TrimSpace(l)) == 0 }
func isComment(l []byte) bool { return bytes.HasPrefix(bytes.TrimLeft(l, " \t"), []byte("#")) }
func isBetween(l []byte) bool { return isEmpty(l) || isComment(l) }

func (b block) plus(n int) block { return block{b.from + n, b.item + n, b.to + n} }

// listLines are the lines [from, to) of a list, with the comments and empty lines around it.
func listLines(lines [][]byte, list *yaml.Node) (from, to int, ok bool) {
	if len(list.Content) == 0 {
		return 0, 0, false
	}
	first, ok1 := itemLines(lines, list, list.Content[0])
	last, ok2 := itemLines(lines, list, list.Content[len(list.Content)-1])
	if !ok1 || !ok2 {
		return 0, 0, false
	}
	from, to = first.from, last.to
	for from > 0 && isBetween(lines[from-1]) {
		from--
	}
	for to < len(lines) && isBetween(lines[to]) {
		to++
	}
	return from, to, true
}

// withComments moves the start of each block up over the comments and empty lines that came with
// it, so that the lines of change without the blocks are those of parent, byte for byte. It is false
// when that can't be. A block begins at the line item, and from is what is found.
func withComments(change, parent [][]byte, blocks []block) bool {
	type place struct{ block, line int }
	dead := map[place]bool{}
	var fit func(n, c, p int) bool // the rest, from line c of change and p of parent, before block n
	fit = func(n, c, p int) bool {
		if n == len(blocks) {
			return slices.EqualFunc(change[c:], parent[p:], bytes.Equal)
		}
		if dead[place{n, p}] {
			return false
		}
		b := &blocks[n]
		top := b.item
		for top > c && isBetween(change[top-1]) {
			top--
		}
		for from := top; from <= b.item; from++ {
			k := from - c
			if p+k > len(parent) || !slices.EqualFunc(change[c:from], parent[p:p+k], bytes.Equal) {
				break
			}
			if fit(n+1, b.to, p+k) {
				b.from = from
				return true
			}
		}
		dead[place{n, p}] = true
		return false
	}
	return fit(0, 0, 0)
}

// sameBut says whether b is a without the nodes of gone.
func sameBut(a, b *yaml.Node, gone map[*yaml.Node]bool) bool {
	if a.Kind != b.Kind || a.ShortTag() != b.ShortTag() || a.Value != b.Value {
		return false
	}
	i := 0
	for _, x := range a.Content {
		if gone[x] {
			continue
		}
		if i == len(b.Content) || !sameBut(x, b.Content[i], gone) {
			return false
		}
		i++
	}
	return i == len(b.Content)
}
