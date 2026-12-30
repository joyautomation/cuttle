package gitws

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// entry is one blob in a tree.
type entry struct {
	mode string
	oid  string
}

// exported reports whether Export writes this entry: a regular file with
// a name Cuttle accepts, outside .cuttle/. Ingest leaves every entry that
// isn't exported as it is, since the agent never saw it.
func exported(p string, e entry) bool {
	return (e.mode == modeFile || e.mode == modeExec) && !inCuttle(p) && badPath(p) == ""
}

// lsTree lists every blob in commit's tree, recursively.
func (r *Repo) lsTree(ctx context.Context, commit string) (map[string]entry, error) {
	out, err := r.run(ctx, nil, nil, "ls-tree", "-r", "-z", "--full-tree", "--end-of-options", commit)
	if err != nil {
		return nil, err
	}
	m := map[string]entry{}
	for _, rec := range bytes.Split(out, []byte{0}) {
		if len(rec) == 0 {
			continue
		}
		meta, p, ok := bytes.Cut(rec, []byte{'\t'})
		f := strings.Fields(string(meta))
		if !ok || len(f) != 3 {
			return nil, fmt.Errorf("gitws: ls-tree: bad line %q", rec)
		}
		m[string(p)] = entry{mode: f[0], oid: f[2]}
	}
	return m, nil
}

// File implements builder.Workspace: one file's bytes at commit. The size
// is read from the tree before the blob is, so a huge one is never loaded.
func (r *Repo) File(ctx context.Context, commit, p string, max int64) ([]byte, error) {
	if err := checkOID("commit", commit); err != nil {
		return nil, err
	}
	if why := badPath(p); why != "" {
		return nil, fmt.Errorf("gitws: file %q: %s", p, why)
	}
	out, err := r.run(ctx, nil, nil, "ls-tree", "-l", "-z", "--full-tree", "--end-of-options", commit, p)
	if err != nil {
		return nil, err
	}
	for _, rec := range bytes.Split(out, []byte{0}) {
		meta, name, ok := bytes.Cut(rec, []byte{'\t'})
		if !ok || string(name) != p {
			continue
		}
		f := strings.Fields(string(meta)) // mode, type, id, size ("-" for a tree)
		if len(f) != 4 {
			return nil, fmt.Errorf("gitws: ls-tree: bad line %q", rec)
		}
		if f[0] != modeFile && f[0] != modeExec {
			return nil, builder.ErrNotFile
		}
		n, err := strconv.ParseInt(f[3], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("gitws: ls-tree: bad line %q", rec)
		}
		if n > max {
			return nil, builder.ErrNotFile
		}
		var data []byte
		err = r.catBlobs(ctx, []string{p}, map[string]entry{p: {mode: f[0], oid: f[2]}}, func(_ string, _ entry, b []byte) error {
			data = b
			return nil
		})
		return data, err
	}
	return nil, fs.ErrNotExist
}

// treeOf is commit's tree id.
func (r *Repo) treeOf(ctx context.Context, commit string) (string, error) {
	return r.line(ctx, "rev-parse", "--verify", "--end-of-options", commit+"^{tree}")
}

// writeTree makes a tree from base's tree with changes applied: a path to
// an entry, or to a zero entry to remove it. base may be "" for an empty
// tree.
func (r *Repo) writeTree(ctx context.Context, base string, changes map[string]entry) (string, error) {
	idx, done, err := r.tempIndex()
	if err != nil {
		return "", err
	}
	defer done()
	env := []string{"GIT_INDEX_FILE=" + idx}
	if base != "" {
		if _, err := r.run(ctx, env, nil, "read-tree", "--end-of-options", base); err != nil {
			return "", err
		}
	} else if _, err := r.run(ctx, env, nil, "read-tree", "--empty"); err != nil {
		return "", err
	}
	if len(changes) > 0 {
		keys := make([]string, 0, len(changes))
		for p := range changes {
			keys = append(keys, p)
		}
		sort.Strings(keys)
		var in bytes.Buffer
		for _, p := range keys {
			e := changes[p]
			if e.oid == "" {
				fmt.Fprintf(&in, "0 %s\t%s\x00", strings.Repeat("0", len(r.blobID(nil))), p)
			} else {
				fmt.Fprintf(&in, "%s %s\t%s\x00", e.mode, e.oid, p)
			}
		}
		if _, err := r.run(ctx, env, in.Bytes(), "update-index", "-z", "--index-info"); err != nil {
			return "", err
		}
	}
	out, err := r.run(ctx, env, nil, "write-tree")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// commitTree makes a commit of tree with one parent (or none) and
// Cuttle's own message.
func (r *Repo) commitTree(ctx context.Context, tree, parent, msg string) (string, error) {
	args := []string{"commit-tree", tree}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	args = append(args, "-F", "-")
	out, err := r.run(ctx, nil, []byte(msg), args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// writeBlob stores data and checks git agrees on its id.
func (r *Repo) writeBlob(ctx context.Context, data []byte, want string) error {
	out, err := r.run(ctx, nil, data, "hash-object", "-w", "--no-filters", "-t", "blob", "--stdin")
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(string(out)); got != want {
		return fmt.Errorf("gitws: blob id %s, expected %s", got, want)
	}
	return nil
}

// bulkDirs starts the names of the dirs, under objects, that a batched write makes and removes.
const bulkDirs = "tmp_objdir-bulk-fsync-"

// writeBlobs stores each of blobs, which are contents by their ids, and checks that git agrees
// on the ids. One git does all of them, out of a pack made here, so that no name of the agent's
// reaches it. It puts them on the disk with one flush: a git and a flush for each content held
// the builder for minutes. setRef syncs each object as ever before a ref names it.
func (r *Repo) writeBlobs(ctx context.Context, blobs map[string][]byte) error {
	if len(blobs) == 0 {
		return nil
	}
	ids := sortedKeys(blobs)
	pack, err := r.blobPack(ctx, ids, blobs)
	if err != nil {
		return err
	}
	r.blobMu.Lock()
	defer r.blobMu.Unlock()
	// The last -c wins over Durable's. Objects are loose files, as ever.
	if _, err := r.run(ctx, nil, pack, "-c", "core.fsyncMethod=batch", "unpack-objects", "-q"); err != nil {
		r.dropBulkDirs() // a git that was killed leaves what it had written
		return err
	}
	out, err := r.run(ctx, nil, []byte(strings.Join(ids, "\n")+"\n"), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return err
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(got) != len(ids) {
		return fmt.Errorf("gitws: git wrote %d blobs of %d", len(got), len(ids))
	}
	for i, id := range ids {
		if got[i] == id+" blob" {
			continue
		}
		// git takes a file that a power cut left empty for the object, and doesn't write it
		// again. setRef refuses that one, and says why.
		if _, err := os.Stat(filepath.Join(r.dir, "objects", id[:2], id[2:])); err != nil {
			return fmt.Errorf("gitws: git has no blob %s: %q", id, got[i])
		}
	}
	return nil
}

// blobPack is a version 2 pack of the blobs, in the order of ids.
func (r *Repo) blobPack(ctx context.Context, ids []string, blobs map[string][]byte) ([]byte, error) {
	var pack bytes.Buffer
	size := 32
	for _, data := range blobs {
		size += len(data) + len(data)>>10 + 32 // zlib adds a little to what it can't compress
	}
	pack.Grow(size) // a buffer that doubles would take twice that for a moment
	pack.WriteString("PACK")
	pack.Write(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 2), uint32(len(ids))))
	z := zlib.NewWriter(&pack)
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data := blobs[id]
		// The type, 3 for a blob, and the size: 4 bits of it in the first byte, then 7 in each.
		c, n := byte(3<<4|len(data)&15), len(data)>>4
		for ; n > 0; n >>= 7 {
			pack.WriteByte(c | 0x80)
			c = byte(n & 0x7f)
		}
		pack.WriteByte(c)
		z.Reset(&pack)
		if _, err := z.Write(data); err != nil {
			return nil, err
		}
		if err := z.Close(); err != nil {
			return nil, err
		}
	}
	h := r.hash()
	h.Write(pack.Bytes())
	return h.Sum(pack.Bytes()), nil
}

// dropBulkDirs removes what a batched write that didn't end has left.
func (r *Repo) dropBulkDirs() {
	left, _ := os.ReadDir(filepath.Join(r.dir, "objects"))
	for _, e := range left {
		if strings.HasPrefix(e.Name(), bulkDirs) {
			os.RemoveAll(filepath.Join(r.dir, "objects", e.Name()))
		}
	}
}

// setRef points refs/heads/<name> at commit. With old set, only if it
// is at old now (compare and swap). All that commit needs is on the disk
// before the ref moves, and the ref before setRef returns. So no record of
// ours names a commit that a power cut can take away. base is a commit that
// commit comes after, or "": it saves syncs. A ref that isn't at old is ErrMoved.
func (r *Repo) setRef(ctx context.Context, name, commit, base, old string) error {
	if err := r.syncObjects(ctx, commit, base); ctx.Err() != nil {
		return fmt.Errorf("gitws: stopped while commit %s was being put on the disk, no ref was moved: %w", commit, ctx.Err())
	} else if err != nil {
		return err
	}
	args := []string{"update-ref", "--no-deref", "refs/heads/" + name, commit}
	if old != "" {
		args = append(args, old)
	}
	if _, err := r.run(ctx, nil, nil, args...); err != nil && old != "" {
		return errors.Join(ErrMoved, err)
	} else if err != nil {
		return err
	}
	r.durable[commit] = true
	r.syncRef(name)
	return nil
}

func checkID(id string) error {
	if !store.ValidID(id) {
		return fmt.Errorf("gitws: request id %q", id)
	}
	return nil
}

const (
	// A file counts in MaxYAML as one for each bytesWeight of its bytes, which are cheap to read,
	// or as more where that says too little of the work: nodeWeight for each node, as aliases let a small file be as much as a large one, and one
	// for each pairsWeight pairs of keys, which are what a decode costs.
	bytesWeight = 2
	nodeWeight  = 8
	pairsWeight = 100
	// unreadWeight is the least that a file which doesn't read counts toward what is read of one
	// change, not toward its total: it may have been read nearly to its end, however small it is.
	unreadWeight = 2 << 20
	// maxUnread is how much of that one change may have: sixteen small files that don't read.
	maxUnread = 16 * unreadWeight
)

// weight is what a unit YAML file counts in MaxYAML; k is what sensitive found in it.
func weight(data []byte, k keys) int {
	return max(len(data)/bytesWeight, nodeWeight*k.spent, k.pairs/pairsWeight)
}

// unitRead is what readUnitYAML found.
type unitRead struct {
	errs    map[string]error // why a file doesn't read
	found   map[string]keys  // what is in one that doesn't
	tooMuch string           // why no unit YAML of the change is taken, "" when they are
}

// readUnitYAML reads the agent's changed unit YAML files. Every one is parsed again by
// ManifestKeys, so the tree that would result may not weigh more than MaxYAML, unless it weighs
// no more than main does. What is read of one change is bounded too, the files that don't read
// among them.
func (r *Repo) readUnitYAML(ctx context.Context, w *walker, base map[string]entry, named map[string]string, onMain map[string]keys) unitRead {
	// keptOfMain says whether main's version of p stays, whatever the agent's tree has.
	keptOfMain := func(p string) bool {
		old, was := base[p]
		_, is := under(named, p)
		return was && (is || builder.Protected(p) || !exported(p, old))
	}
	had, has := 0, 0
	for p, k := range onMain {
		had += k.spent
		// Unchanged, or main's version stays whatever the agent did. A changed one is
		// counted as it is read below, and a deleted one not at all.
		f, ok := w.files[p]
		if keptOfMain(p) || ok && f.data == nil || !ok && (w.keptAt(p) || Skip(p)) {
			has += k.spent
		}
	}
	var paths []string
	for p, f := range w.files {
		if _, is := under(named, p); isUnitYAML(p) && f.data != nil && !is && !builder.Protected(p) && !keptOfMain(p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	out := unitRead{errs: map[string]error{}, found: map[string]keys{}}
	sizes := map[string]int{}
	// read is what the files that read weigh, unread what those cost that don't.
	read, unread, all := 0, 0, true
	for i, p := range paths {
		if ctx.Err() != nil {
			return out // the caller sees it, and nothing of this is used
		}
		if unread >= maxUnread {
			out.tooMuch = "a unit YAML file that isn't taken: too much of this change doesn't read to look at all of it. Put those files right first"
			return out
		}
		if int64(read) > max(r.MaxYAML, int64(had)) {
			all = false
			for _, q := range paths[i:] {
				sizes[q] = w.files[q].size / bytesWeight
			}
			break
		}
		data := w.files[p].data
		// What reads the file later goes by yamlfile's rule, so it must hold here.
		err := yamlfile.Check(data)
		var k keys
		if err == nil {
			k, err = sensitive(data)
		} else if errors.Is(err, yamlfile.ErrTooManyKeys) {
			// One that main has over the bound already can still be made smaller.
			// One that doesn't read anyway is refused for that, as its keys aren't counted.
			var serr error
			if k, serr = sensitive(data); errors.Is(serr, errKeyTwice) {
				err = yamlfile.ErrSameKey
			} else if serr != nil {
				err = serr
			} else if notWorse(k, onMain[p]) {
				err = nil
			}
		}
		n := weight(data, k)
		if err != nil {
			out.errs[p], out.found[p] = err, k
			unread += max(len(data), unreadWeight)
			has += onMain[p].spent // main's stays
			continue
		}
		sizes[p] = n
		read += n
		has += n
	}
	if !all || int64(has) > r.MaxYAML && has > had {
		out.tooMuch = r.tooMuch(has, all, sizes)
	}
	return out
}

// notWorse says whether k, over the bound on keys, is no further over it than main's file was.
func notWorse(k, main keys) bool {
	return k.largest <= max(main.largest, yamlfile.MaxKeys) && k.pairs <= max(main.pairs, yamlfile.MaxPairs)
}

// tooMuch is the refusal's words for a change that takes the units' YAML past MaxYAML. total is
// the weight of the tree that would result, if all of the change was read.
func (r *Repo) tooMuch(total int, all bool, sizes map[string]int) string {
	mib := func(n int) string { return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MiB" }
	weigh := "would weigh more than " + mib(int(r.MaxYAML))
	if all {
		weigh = "would weigh " + mib(total)
	}
	paths := sortedKeys(sizes)
	sort.SliceStable(paths, func(i, j int) bool { return sizes[paths[i]] > sizes[paths[j]] })
	var largest []string
	for _, p := range paths[:min(len(paths), 2)] {
		largest = append(largest, shown(p)+" ("+mib(sizes[p])+")")
	}
	return "a unit YAML file, and the units' YAML files " + weigh + " together (a file weighs half its bytes, or more where it is slow to read): " +
		mib(int(r.MaxYAML)) + " is the most. Make them smaller or take some out; the largest of this change: " + strings.Join(largest, ", ")
}

// whyUnitYAML is the refusal's words for a unit YAML file that doesn't read.
func whyUnitYAML(err error, k keys) string {
	switch {
	case errors.Is(err, yamlfile.ErrSameKey):
		return "a unit YAML file that has the same key twice in one mapping"
	case errors.Is(err, yamlfile.ErrTooManyKeys) && k.largest > yamlfile.MaxKeys:
		return fmt.Sprintf("a unit YAML file with a mapping of %d keys, and %d is the most: split it or take keys out", k.largest, yamlfile.MaxKeys)
	case errors.Is(err, yamlfile.ErrTooManyKeys):
		return fmt.Sprintf("a unit YAML file with large mappings that are too much work together: the squares of their key counts, also through aliases, may add up to %d million. Make the mappings smaller or repeat them less", yamlfile.MaxPairs/1000000)
	case errors.Is(err, yamlfile.ErrTagLines):
		return "a unit YAML file with more than 100 %TAG lines, or one over 100 bytes (in a comment or a text too): take them out"
	case errors.Is(err, errYAML), errors.Is(err, yamlfile.ErrTooLarge):
		return "a unit YAML file that is too large or too deep to check, counting what its aliases repeat: 2,000,000 nodes and 200 levels are the most, so write it shorter or without aliases"
	}
	return "a unit YAML file that doesn't parse"
}

// Ingest implements builder.Workspace. It reads the agent's tree at dir
// with no-follow opens and builds a commit on req/<id> whose parent is
// parent,:
//
//   - symlinks, devices, FIFOs, hard links, unreadable entries, any .git
//     or .gitmodules component, bad names and files over the size limit are
//     refused;
//   - a change to a protected path (builder.Protected) or anything under
//     .cuttle/ is refused;
//   - whatever is refused keeps the parent's version, so a refusal never
//     reads as a deletion; neither does anything Export never wrote;
//   - a QUESTIONS.md at any depth is read out, never committed.
//
// Ingest's refused are paths already refused before the walk: a runner's
// unsent paths and the files its upload refused. Each keeps the
// parent's version, as a path the walk refuses does, and is flagged.
//
// One that takes longer than IngestTimeout is builder.ErrSlowIngest, and no ref is moved.
func (r *Repo) Ingest(ctx context.Context, id, parent, dir string, refused []builder.Refusal) (builder.Ingested, error) {
	in, cancel := context.WithTimeout(ctx, r.IngestTimeout)
	defer cancel()
	ing, err := r.ingest(in, id, parent, dir, refused)
	// Not when the caller stops: that round is taken in again at the next start.
	if err != nil && ctx.Err() == nil && errors.Is(in.Err(), context.DeadlineExceeded) {
		return builder.Ingested{}, fmt.Errorf("%w (%v)", builder.ErrSlowIngest, err)
	}
	return ing, err
}

func (r *Repo) ingest(ctx context.Context, id, parent, dir string, refused []builder.Refusal) (builder.Ingested, error) {
	if err := checkID(id); err != nil {
		return builder.Ingested{}, err
	}
	if err := checkOID("parent", parent); err != nil {
		return builder.Ingested{}, err
	}
	base, err := r.lsTree(ctx, parent)
	if err != nil {
		return builder.Ingested{}, err
	}
	w, err := r.walk(ctx, dir, base, refused)
	if err != nil {
		return builder.Ingested{}, err
	}
	// Files the parent's sensitive keys name are protected like
	// AGENTS.md: a password file is the key's meaning.
	yml, err := r.unitYAML(ctx, parent)
	if err != nil {
		return builder.Ingested{}, err
	}
	named, onMain := map[string]string{}, map[string]keys{}
	for m, data := range yml {
		k, err := sensitive(data)
		k.spent = weight(data, k)
		onMain[m] = k
		for p, why := range pointedBy(m, k, err) {
			named[p] = why
		}
	}
	read := r.readUnitYAML(ctx, w, base, named, onMain)
	if err := ctx.Err(); err != nil {
		return builder.Ingested{}, err
	}
	refused = w.refused
	changes := map[string]entry{}
	var changed []string
	blobs := map[string][]byte{}
	for p, f := range w.files {
		old, had := base[p]
		if had && old.mode == f.mode && old.oid == f.oid {
			continue
		}
		if had && !exported(p, old) {
			// Something Export didn't write (a symlink or submodule on
			// main): the agent can't have meant to replace it.
			refused = append(refused, builder.Refusal{Path: p, Why: "replaces an entry the agent wasn't given"})
			continue
		}
		if savedValues(p) {
			refused = append(refused, builder.Refusal{Path: p, Why: "a name that a Mac or Windows disk takes for retain.json, a unit's saved values"})
			continue
		}
		if builder.Protected(p) || inCuttle(p) {
			refused = append(refused, builder.Refusal{Path: p, Why: "a protected path"})
			continue
		}
		if _, ok := under(named, p); ok {
			refused = append(refused, builder.Refusal{Path: p, Why: "a file a manifest's protected key names"})
			continue
		}
		if isUnitYAML(p) && f.data != nil {
			// One that doesn't parse protects nothing it names, and
			// ManifestKeys can't compare it. The why is
			// fixed: the parse error holds the agent's text.
			if err := read.errs[p]; err != nil {
				refused = append(refused, builder.Refusal{Path: p, Why: whyUnitYAML(err, read.found[p])})
				continue
			}
			if read.tooMuch != "" {
				refused = append(refused, builder.Refusal{Path: p, Why: read.tooMuch})
				continue
			}
		}
		if !had || old.oid != f.oid { // a mode change alone needs no new blob
			blobs[f.oid] = f.data
		}
		changes[p] = entry{mode: f.mode, oid: f.oid}
		changed = append(changed, p)
	}
	for p, e := range base {
		if _, ok := w.files[p]; ok || !exported(p, e) || path.Base(p) == "QUESTIONS.md" {
			continue
		}
		if w.keptAt(p) || Skip(p) {
			continue
		}
		if _, ok := under(named, p); builder.Protected(p) || ok {
			refused = append(refused, builder.Refusal{Path: p, Why: "a protected path deleted"})
			continue
		}
		changes[p] = entry{}
		changed = append(changed, p)
	}
	// A file where a kept entry's directory is, or a directory where a
	// kept file is, would make git drop the kept entry: refuse it.
	kept := map[string]entry{}
	keptDirs := map[string]bool{}
	for p, e := range base {
		if _, ok := changes[p]; !ok {
			kept[p] = e
			for d := path.Dir(p); d != "."; d = path.Dir(d) {
				keptDirs[d] = true
			}
		}
	}
	changed = changed[:0]
	for p, e := range changes {
		clash := e.oid != "" && keptDirs[p]
		for d := path.Dir(p); d != "." && e.oid != "" && !clash; d = path.Dir(d) {
			_, clash = kept[d]
		}
		if clash {
			delete(changes, p)
			refused = append(refused, builder.Refusal{Path: p, Why: "would replace a path that is kept"})
			continue
		}
		changed = append(changed, p)
	}
	if err := r.writeBlobs(ctx, blobs); err != nil {
		return builder.Ingested{}, err
	}
	sort.Strings(changed)
	sort.Slice(refused, func(i, j int) bool { return refused[i].Path < refused[j].Path })
	ing := builder.Ingested{Changed: []string{}, Refused: refused, Skipped: []string{}, Unexpected: []string{}}
	for _, p := range w.skipped {
		ing.Skipped = append(ing.Skipped, shown(p))
	}
	for _, p := range w.unexpected {
		ing.Unexpected = append(ing.Unexpected, shown(p))
	}
	sort.Strings(ing.Skipped)
	sort.Strings(ing.Unexpected)
	if len(changed) > 0 {
		ing.Changed = changed
	}
	ing.Questions = joinQuestions(w.questions)
	if len(changes) == 0 {
		ing.Commit = parent
		ing.Tree, err = r.treeOf(ctx, parent)
		return ing, err
	}
	tree, err := r.writeTree(ctx, parent, changes)
	if err != nil {
		return builder.Ingested{}, err
	}
	// Check the tree is exactly the parent's kept entries plus changes.
	got, err := r.lsTree(ctx, tree)
	if err != nil {
		return builder.Ingested{}, err
	}
	for p, e := range kept {
		if got[p] != e {
			return builder.Ingested{}, fmt.Errorf("gitws: ingest would lose %q", shown(p))
		}
	}
	for p, e := range changes {
		if got[p] != e {
			return builder.Ingested{}, fmt.Errorf("gitws: ingest didn't write %q", shown(p))
		}
	}
	if len(got) != len(kept)+len(changes)-deletions(changes) {
		return builder.Ingested{}, errors.New("gitws: ingest wrote an entry it wasn't given")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c, err := r.commitTree(ctx, tree, parent, "Round of request "+id+"\n")
	if err != nil {
		return builder.Ingested{}, err
	}
	if err := r.setRef(ctx, "req/"+id, c, parent, ""); err != nil {
		return builder.Ingested{}, err
	}
	ing.Commit, ing.Tree = c, tree
	return ing, nil
}

// Export implements builder.Workspace. It writes commit's regular files
// to dst, which must be missing or empty, as plain files (0644 or 0755)
// with no .git. Symlinks, submodules, names Cuttle refuses and .cuttle/
// are left out: the agent, the gate, the twin and the units never see
// Cuttle's records.
func (r *Repo) Export(ctx context.Context, commit, dst string) error {
	if err := checkOID("commit", commit); err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	if ents, err := os.ReadDir(dst); err != nil {
		return err
	} else if len(ents) > 0 {
		return fmt.Errorf("gitws: export to %s: not empty", dst)
	}
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	ents, err := r.lsTree(ctx, commit)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(ents))
	for p, e := range ents {
		if exported(p, e) {
			keys = append(keys, p)
		}
	}
	sort.Strings(keys)
	return r.catBlobs(ctx, keys, ents, func(p string, e entry, data []byte) error {
		if d := path.Dir(p); d != "." {
			if err := root.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
		perm := os.FileMode(0o644)
		if e.mode == modeExec {
			perm = 0o755
		}
		f, err := root.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			return err
		}
		return f.Close()
	})
}

// catBlobs reads blobs through one cat-file --batch, in keys' order.
func (r *Repo) catBlobs(ctx context.Context, keys []string, ents map[string]entry, fn func(p string, e entry, data []byte) error) error {
	if len(keys) == 0 {
		return nil
	}
	var in bytes.Buffer
	for _, p := range keys {
		in.WriteString(ents[p].oid + "\n")
	}
	argv := r.argv("cat-file", "--batch")
	cmd := exec.CommandContext(ctx, r.git, argv...)
	cmd.Env = r.env(nil)
	cmd.Dir = r.work()
	if r.trace != nil {
		r.trace(append([]string{r.git}, argv...), cmd.Env, cmd.Dir)
	}
	cmd.Stdin = &in
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	br := bufio.NewReader(out)
	var ferr error
	for _, p := range keys {
		hdr, err := br.ReadString('\n')
		if err != nil {
			ferr = err
			break
		}
		f := strings.Fields(hdr)
		if len(f) != 3 || f[1] != "blob" {
			ferr = fmt.Errorf("gitws: cat-file: %q", strings.TrimSpace(hdr))
			break
		}
		n, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil || n < 0 || n > 1<<31 {
			ferr = fmt.Errorf("gitws: cat-file: size %q", f[2])
			break
		}
		data := make([]byte, n+1)
		if _, err := io.ReadFull(br, data); err != nil {
			ferr = err
			break
		}
		if err := fn(p, ents[p], data[:n]); err != nil {
			ferr = err
			break
		}
	}
	if ferr != nil {
		cmd.Process.Kill()
	}
	werr := cmd.Wait()
	if ferr != nil {
		return ferr
	}
	if werr != nil {
		return errors.Join(werr, errors.New(strings.TrimSpace(errb.String())))
	}
	return nil
}

func deletions(changes map[string]entry) int {
	n := 0
	for _, e := range changes {
		if e.oid == "" {
			n++
		}
	}
	return n
}

// joinQuestions makes one text of every QUESTIONS.md the agent left. The top
// level one comes first and stands as it is; one in a folder follows under a
// line naming where it was, in path order. Nothing is committed from them.
func joinQuestions(qs []walked) string {
	sort.SliceStable(qs, func(i, j int) bool {
		ti, tj := qs[i].path == "QUESTIONS.md", qs[j].path == "QUESTIONS.md"
		if ti != tj {
			return ti
		}
		return qs[i].path < qs[j].path
	})
	var b strings.Builder
	for _, q := range qs {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		if q.path != "QUESTIONS.md" {
			b.WriteString("# From " + q.path + "\n\n") // a heading: SplitQuestions skips it
		}
		b.WriteString(string(q.data))
	}
	return strings.ToValidUTF8(b.String(), "�")
}
