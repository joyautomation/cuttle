package gitws

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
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
	// nodeWeight is what a node of a YAML file counts in MaxYAML, when that is more than the
	// file's bytes: aliases let a small file be as much work as a large one.
	nodeWeight = 4
	// refusedWeight is the least that a changed file which is refused counts: it may have been
	// read nearly to its end, however small it is.
	refusedWeight = 1 << 20
)

// weight is what a unit YAML file counts in MaxYAML; k is what sensitive found in it.
func weight(data []byte, k keys) int {
	return max(len(data), nodeWeight*k.spent)
}

// readUnitYAML reads the agent's changed unit YAML files and says why each that doesn't read
// doesn't. Every one is parsed again by ManifestKeys, so the tree that would result may not weigh
// more than MaxYAML: tooMuch, and no more of them are read then. A tree that weighs no more
// than main does passes, if main is past it already.
func (r *Repo) readUnitYAML(w *walker, base map[string]entry, named map[string]string, onMain map[string]int) (map[string]error, bool) {
	had, has := 0, 0
	var paths []string
	for p, n := range onMain {
		had += n
		if f, ok := w.files[p]; ok && f.data == nil {
			has += n // unchanged
		} else if _, is := under(named, p); !ok && (is || builder.Protected(p) || w.keptAt(p) || Skip(p)) {
			has += n // main's stays
		}
	}
	for p, f := range w.files {
		if isUnitYAML(p) && f.data != nil {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	errs := map[string]error{}
	for _, p := range paths {
		old, was := base[p]
		if _, is := under(named, p); is || builder.Protected(p) || was && !exported(p, old) {
			has += onMain[p] // refused whatever it says
			continue
		}
		data := w.files[p].data
		// What reads the file later goes by yamlfile's rule, so it must hold here.
		err := yamlfile.Check(data)
		var k keys
		if err == nil {
			k, err = sensitive(data)
		}
		n := weight(data, k)
		if err != nil {
			errs[p], n = err, max(n, refusedWeight, onMain[p]) // main's stays
		}
		has += n
		if int64(has) > r.MaxYAML && has > had {
			return errs, true
		}
	}
	return errs, int64(has) > r.MaxYAML && has > had
}

// whyUnitYAML is the refusal's words for a unit YAML file that doesn't read.
func whyUnitYAML(err error) string {
	switch {
	case errors.Is(err, yamlfile.ErrSameKey):
		return "a unit YAML file that has the same key twice in one mapping"
	case errors.Is(err, yamlfile.ErrTooManyKeys):
		return "a unit YAML file that has too many keys in one mapping, or in several large ones (2,000 in one is the most)"
	case errors.Is(err, errYAML), errors.Is(err, yamlfile.ErrTooLarge):
		return "a unit YAML file that is too large or too deep to check, counting what its aliases repeat"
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
func (r *Repo) Ingest(ctx context.Context, id, parent, dir string, refused []builder.Refusal) (builder.Ingested, error) {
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
	w, err := r.walk(dir, base, refused)
	if err != nil {
		return builder.Ingested{}, err
	}
	// Files the parent's sensitive keys name are protected like
	// AGENTS.md: a password file is the key's meaning.
	yml, err := r.unitYAML(ctx, parent)
	if err != nil {
		return builder.Ingested{}, err
	}
	named, onMain := map[string]string{}, map[string]int{}
	for m, data := range yml {
		k, err := sensitive(data)
		onMain[m] = weight(data, k)
		for p, why := range pointedBy(m, k, err) {
			named[p] = why
		}
	}
	read, tooMuch := r.readUnitYAML(w, base, named, onMain)
	refused = w.refused
	changes := map[string]entry{}
	var changed []string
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
			if err := read[p]; err != nil {
				refused = append(refused, builder.Refusal{Path: p, Why: whyUnitYAML(err)})
				continue
			}
			if tooMuch {
				refused = append(refused, builder.Refusal{Path: p, Why: fmt.Sprintf("a unit YAML file, and they would be more than %d MiB together, counting what is slow to read", r.MaxYAML>>20)})
				continue
			}
		}
		if !had || old.oid != f.oid { // a mode change alone needs no new blob
			if err := r.writeBlob(ctx, f.data, f.oid); err != nil {
				return builder.Ingested{}, err
			}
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
