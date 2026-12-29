package gitws

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/yamlfile"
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

	// How far one revert looks for the comments that go with its items, in lines compared. It is
	// a count and no time: the same revert must end the same way whenever and wherever it is
	// looked at. An ordinary file needs about one for each line of its lists.
	maxItemSteps = 1 << 20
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
		if ext := strings.ToLower(path.Ext(p)); ext != ".yaml" && ext != ".yml" || inCuttle(p) {
			return git, nil
		}
	}
	rp, ok, err := r.withoutItems(ctx, commit, onto, parent, git.Paths)
	if !ok && err == nil {
		err = ctx.Err() // a look that was cut short knows nothing
	}
	if err != nil {
		return builder.Replayed{}, err
	}
	if !ok {
		return git, nil
	}
	return rp, nil
}

// withoutItems is revertTree's second try, for a conflict in paths. ok is false when git's conflict
// stays, and so it does when reading the YAML panics: a revert is made in goroutines of serve.
func (r *Repo) withoutItems(ctx context.Context, commit, onto, parent string, paths []string) (rp builder.Replayed, ok bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			r.logf("gitws: undoing list items of %s on %s: panic: %v\n%s", commit, onto, v, debug.Stack())
			rp, ok, err = builder.Replayed{}, false, nil
		}
	}()
	if r.onSecondTry != nil {
		r.onSecondTry()
	}
	t := newTaking(ctx)
	less, main := map[string]entry{}, map[string]entry{} // the files without the items
	lists := map[string][]*addedList{}
	for _, p := range paths {
		var data [3][]byte
		var mode string
		for i, c := range []string{parent, commit, onto} {
			if data[i], mode, err = r.itemsFile(ctx, c, p); err != nil {
				return builder.Replayed{}, false, err
			}
			if data[i] == nil {
				return builder.Replayed{}, false, nil
			}
			if i == 1 {
				less[p] = entry{mode: mode}
			}
		}
		c, m, ls, ok := t.takeItems(data[0], data[1], data[2])
		if !ok {
			return builder.Replayed{}, false, nil
		}
		lists[p] = ls
		if less[p], err = r.blobEntry(ctx, less[p].mode, c); err != nil {
			return builder.Replayed{}, false, err
		}
		if main[p], err = r.blobEntry(ctx, mode, m); err != nil {
			return builder.Replayed{}, false, err
		}
	}
	lessCommit, err := r.withFiles(ctx, commit, less)
	if err != nil {
		return builder.Replayed{}, false, err
	}
	mainCommit, err := r.withFiles(ctx, onto, main)
	if err != nil {
		return builder.Replayed{}, false, err
	}
	rp, err = r.replayTree(ctx, lessCommit, mainCommit, parent)
	if err != nil {
		return builder.Replayed{}, false, err
	}
	if rp.Conflict != "" {
		return builder.Replayed{}, false, nil
	}
	for _, p := range paths {
		data, _, err := r.itemsFile(ctx, rp.Tree, p)
		if err != nil {
			return builder.Replayed{}, false, err
		}
		if data == nil || !t.holdsLists(data, lists[p]) {
			return builder.Replayed{}, false, nil
		}
	}
	return rp, true, nil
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

// taking is the work of one second try, over all its files.
type taking struct {
	ctx   context.Context
	steps int // what is left of maxItemSteps
	keys  map[*yaml.Node]map[string]*yaml.Node
}

func newTaking(ctx context.Context) *taking {
	return &taking{ctx: ctx, steps: maxItemSteps, keys: map[*yaml.Node]map[string]*yaml.Node{}}
}

// spend is false when there are no n steps left, or nobody waits any more.
func (t *taking) spend(n int) bool {
	t.steps -= n
	return t.steps >= 0 && t.ctx.Err() == nil
}

// value is what key says in m, or nil.
func (t *taking) value(m *yaml.Node, key string) *yaml.Node {
	if m.Kind != yaml.MappingNode {
		return nil
	}
	if t.keys[m] == nil {
		t.keys[m] = make(map[string]*yaml.Node, len(m.Content)/2)
		for i := 0; i < len(m.Content); i += 2 {
			t.keys[m][m.Content[i].Value] = m.Content[i+1]
		}
	}
	return t.keys[m][key]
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
// too, when main hasn't got each of them once and as it was, when it can't be told, or when the
// steps or ctx ran out.
func (t *taking) takeItems(parent, change, main []byte) (less, rest []byte, lists []*addedList, ok bool) {
	p, ok1 := readItems(parent)
	c, ok2 := readItems(change)
	m, ok3 := readItems(main)
	if !ok1 || !ok2 || !ok3 || !t.addedItems(p, c, m, nil, &lists) || len(lists) == 0 {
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
		loose, ok := t.withComments(cl[cf:ct], pl[pf:pt], blocks)
		if !ok {
			return nil, nil, nil, false
		}
		ats := make([]block, len(blocks))
		for i, b := range blocks {
			if t.ctx.Err() != nil {
				return nil, nil, nil, false
			}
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
			blocks[i], ats[i] = b, at
		}
		// Which comments are whose can't be told there. It makes no difference where main still
		// has all of it in one piece: every way leaves the same.
		for _, x := range loose {
			b, at := block{from: blocks[x[0]].from, to: blocks[x[1]].to}, block{from: ats[x[0]].from, to: ats[x[1]].to}
			if at.from > at.to || !slices.EqualFunc(cl[b.from:b.to], ml[at.from:at.to], bytes.Equal) {
				return nil, nil, nil, false
			}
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
func (t *taking) holdsLists(data []byte, lists []*addedList) bool {
	n, ok := readItems(data)
	if !ok {
		return false
	}
	for _, l := range lists {
		at := n
		for _, k := range l.path {
			if at = t.value(at, k); at == nil {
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
	dec, err := yamlfile.Decoder(data)
	var doc, more yaml.Node
	if err != nil || dec.Decode(&doc) != nil || !errors.Is(dec.Decode(&more), io.EOF) {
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
func (t *taking) addedItems(p, c, m *yaml.Node, at []string, out *[]*addedList) bool {
	switch {
	case t.ctx.Err() != nil:
		return false
	case canon(p) == canon(c):
		return true
	case p.Kind == yaml.MappingNode && c.Kind == yaml.MappingNode:
		if m == nil || m.Kind != yaml.MappingNode {
			m = &yaml.Node{Kind: yaml.MappingNode}
		}
		for i := 0; i < len(c.Content); i += 2 {
			k := c.Content[i].Value
			if pv := t.value(p, k); pv != nil && !t.addedItems(pv, c.Content[i+1], t.value(m, k), append(slices.Clone(at), k), out) {
				return false
			}
		}
		return true
	case p.Kind != yaml.SequenceNode || c.Kind != yaml.SequenceNode:
		return true
	}
	ps, cs := canons(p), canons(c)
	inP, inC := counts(ps), counts(cs)
	if len(ps) == len(cs) || len(cs) < len(ps) && !slices.ContainsFunc(cs, func(s string) bool { return inP[s] == 0 }) {
		return true // items were changed, or only taken out
	}
	if m == nil || m.Kind != yaml.SequenceNode {
		return false
	}
	ms := canons(m)
	inM, where := counts(ms), make(map[string]int, len(ms))
	for j, s := range ms {
		where[s] = j
	}
	l := &addedList{path: at, p: p, c: c, m: m}
	was, mine := 0, map[int]bool{} // that all of ps are there is seen in the lines
	for i, s := range cs {
		if was < len(ps) && ps[was] == s {
			was++
			continue
		}
		if inC[s] != 1 || inM[s] != 1 {
			return false
		}
		j := where[s]
		mine[j] = true
		l.was, l.have = append(l.was, c.Content[i]), append(l.have, m.Content[j])
	}
	var left strings.Builder
	for j, s := range ms {
		if !mine[j] {
			left.WriteString(s)
		}
	}
	l.left = left.String()
	*out = append(*out, l)
	return true
}

func canons(list *yaml.Node) []string {
	out := make([]string, len(list.Content))
	for i, x := range list.Content {
		out[i] = canon(x)
	}
	return out
}

func counts(ss []string) map[string]int {
	n := make(map[string]int, len(ss))
	for _, s := range ss {
		n[s]++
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
// it, so that the lines of change without the blocks are those of parent, byte for byte. ok is false
// when that can't be. A block begins at the line item, and from is what is found.
//
// Between equal lines there can be more than one way to do that. The first block then gets as many
// as it can, and loose has the first and the last of each run of blocks that share such lines.
func (t *taking) withComments(change, parent [][]byte, blocks []block) (loose [][2]int, ok bool) {
	// Before a block, the lines of parent up to p are matched. After it, that can be any line
	// from least to most.
	type step struct{ p, least, most int }
	steps := make([][]step, len(blocks))
	at, c := []int{0}, 0
	for n, b := range blocks {
		top := b.item
		for top > c && isBetween(change[top-1]) {
			top--
		}
		seen, next := map[int]bool{}, []int(nil)
		for _, p := range at {
			k := 0
			for c+k < b.item && p+k < len(parent) && bytes.Equal(change[c+k], parent[p+k]) {
				k++
			}
			if !t.spend(k + 1) {
				return nil, false
			}
			if c+k < top {
				continue
			}
			steps[n] = append(steps[n], step{p, p + top - c, p + k})
			for q := p + top - c; q <= p+k; q++ {
				if !seen[q] {
					seen[q] = true
					next = append(next, q)
				}
			}
		}
		at, c = next, b.to
	}
	end := len(parent) - (len(change) - c)
	if !slices.Contains(at, end) || !slices.EqualFunc(change[c:], parent[end:], bytes.Equal) {
		return nil, false
	}
	// Back from the end: next[n] has only those p that lead there, with the least that comes after.
	next := make([]map[int]int, len(blocks)+1)
	next[len(blocks)] = map[int]int{end: end}
	for n := len(blocks) - 1; n >= 0; n-- {
		next[n] = map[int]int{}
		for _, s := range steps[n] {
			for q := s.least; q <= s.most; q++ {
				if _, ok := next[n+1][q]; ok {
					next[n][s.p] = q
					break
				}
			}
		}
	}
	p, first := 0, 0
	c = 0
	for n := range blocks {
		q := next[n][p]
		blocks[n].from = c + q - p
		p, c = q, blocks[n].to
		if len(next[n+1]) == 1 { // every way comes through here
			if n > first {
				loose = append(loose, [2]int{first, n})
			}
			first = n + 1
		}
	}
	return loose, true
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
