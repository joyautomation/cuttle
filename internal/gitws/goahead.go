package gitws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/joyautomation/cuttle/internal/goahead"
	"github.com/joyautomation/cuttle/internal/system"
)

// The builder's go-aheads: each is a commit whose tree is the record and its signature,
// and whose parents are the go-ahead before it and the commits that it names. Fetching
// that one commit brings all that an instance needs. The refs below keep them here.

// UnsignableError is a version that the builder doesn't sign: what of it reaches an
// instance could depend on who exports it.
type UnsignableError struct{ Why string }

func (e *UnsignableError) Error() string { return e.Why }

// FilesSum is the hash (goahead.Files) of what Export writes for commit. It refuses a
// commit with an entry that Export leaves out, other than Cuttle's own .cuttle/, and one
// that names a path twice.
func (r *Repo) FilesSum(ctx context.Context, commit string) (string, error) {
	if err := checkOID("commit", commit); err != nil {
		return "", err
	}
	// Not lsTree: its map holds a path once, however often the tree has it.
	out, err := r.run(ctx, nil, nil, "ls-tree", "-r", "-z", "--full-tree", "--end-of-options", commit)
	if err != nil {
		return "", err
	}
	ents, all := map[string]entry{}, map[string]bool{}
	var keys []string
	for _, rec := range strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		if rec == "" {
			continue
		}
		meta, p, ok := strings.Cut(rec, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 3 {
			return "", fmt.Errorf("gitws: ls-tree: bad line %q", rec)
		}
		if all[p] {
			return "", &UnsignableError{fmt.Sprintf("%q is in it twice", shown(p))}
		}
		all[p] = true
		switch f[0] {
		case modeFile, modeExec:
		case "120000":
			return "", &UnsignableError{fmt.Sprintf("%q is a symlink", shown(p))}
		case "160000":
			return "", &UnsignableError{fmt.Sprintf("%q is a submodule", shown(p))}
		default:
			return "", &UnsignableError{fmt.Sprintf("%q has the mode %s", shown(p), f[0])}
		}
		if why := badPath(p); why != "" {
			return "", &UnsignableError{fmt.Sprintf("the path %q has %s", shown(p), why)}
		}
		if inCuttle(p) {
			continue
		}
		keys, ents[p] = append(keys, p), entry{mode: f[0], oid: f[2]}
	}
	// A folder and a file can have one name in a tree that no git made.
	for p := range all {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			if all[d] {
				return "", &UnsignableError{fmt.Sprintf("%q is a file and a folder in it", shown(d))}
			}
		}
	}
	slices.Sort(keys)
	sum := goahead.NewFiles(len(keys))
	if err := r.catBlobs(ctx, keys, ents, func(p string, e entry, data []byte) error {
		return sum.Add(p, e.mode == modeExec, data)
	}); err != nil {
		return "", err
	}
	return sum.Sum()
}

// InstancesAt are the names of the instances in commit's system.yaml, in order.
func (r *Repo) InstancesAt(ctx context.Context, commit string) ([]string, error) {
	data, err := r.File(ctx, commit, "system.yaml", 1<<20)
	if err != nil {
		return nil, err
	}
	sys, err := system.Parse(data)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, i := range sys.Instances {
		names = append(names, i.Name)
	}
	slices.Sort(names)
	return names, nil
}

// goRefRe are the refs of the go-aheads, below goRefs.
var goRefRe = regexp.MustCompile(`^(?:go|pending|replaced-by|given-up/[1-9][0-9]{0,15})$`)

const goRefs = "refs/cuttle/"

// GoRefs are the go-ahead refs that are there, by their name below refs/cuttle/.
func (r *Repo) GoRefs(ctx context.Context) (map[string]string, error) {
	out, err := r.run(ctx, nil, nil, "for-each-ref", "--format=%(objectname) %(refname)", goRefs)
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		oid, name, _ := strings.Cut(l, " ")
		name = strings.TrimPrefix(name, goRefs)
		if goRefRe.MatchString(name) {
			if err := checkOID("go-ahead", oid); err != nil {
				return nil, err
			}
			refs[name] = oid
		}
	}
	return refs, nil
}

// SetGoRef puts the ref name on the go-ahead commit, which is on the disk with all that it
// needs before the ref is, and the ref before SetGoRef returns.
func (r *Repo) SetGoRef(ctx context.Context, name, commit string) error {
	if !goRefRe.MatchString(name) {
		return fmt.Errorf("gitws: go-ahead ref %q", name)
	}
	if err := checkOID("go-ahead", commit); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	base := ""
	if main, err := r.Head(ctx); err == nil && r.isDurable(ctx, main) {
		base = main
	}
	if err := r.syncObjects(ctx, commit, base); err != nil {
		return err
	}
	if _, err := r.run(ctx, nil, nil, "update-ref", "--no-deref", goRefs+name, commit); err != nil {
		return err
	}
	// Unlike a branch's, a go-ahead's place must be sure before it is pushed.
	for d := path.Dir(goRefs + name); d != "."; d = path.Dir(d) {
		if _, err := r.sync(filepath.Join(r.dir, d)); err != nil {
			return fmt.Errorf("gitws: syncing %s: %w", d, err)
		}
	}
	return nil
}

// DropGoRef removes the ref name. After a power cut it can be back.
func (r *Repo) DropGoRef(ctx context.Context, name string) error {
	if !goRefRe.MatchString(name) {
		return fmt.Errorf("gitws: go-ahead ref %q", name)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err := r.run(ctx, nil, nil, "update-ref", "--no-deref", "-d", goRefs+name)
	return err
}

// WriteGoAhead makes the commit of a go-ahead's two files. No ref names it yet.
func (r *Repo) WriteGoAhead(ctx context.Context, record, signature []byte, parents []string) (string, error) {
	changes := map[string]entry{}
	for name, data := range map[string][]byte{goahead.RecordFile: record, goahead.SignatureFile: signature} {
		oid := r.blobID(data)
		if err := r.writeBlob(ctx, data, oid); err != nil {
			return "", err
		}
		changes[name] = entry{mode: modeFile, oid: oid}
	}
	tree, err := r.writeTree(ctx, "", changes)
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", tree}
	for _, p := range parents {
		if err := checkOID("parent", p); err != nil {
			return "", err
		}
		args = append(args, "-p", p)
	}
	out, err := r.run(ctx, nil, []byte("Go-ahead\n"), append(args, "-F", "-")...)
	if err != nil {
		return "", err
	}
	c := string(bytes.TrimSpace(out))
	return c, checkOID("go-ahead", c)
}

// errNotGoAhead is a commit that isn't in a go-ahead's form.
var errNotGoAhead = errors.New("it isn't in the form of a go-ahead")

// maxGoList is more than git's list of a go-ahead's two files takes.
const maxGoList = 1 << 10

// ReadGoAhead gives the two files of the go-ahead commit, which must hold nothing else. The commit can be a
// server's, with anything in it, so that no more than the two is ever read. Whether they are to be believed is for
// goahead.Keys.
func (r *Repo) ReadGoAhead(ctx context.Context, commit string) (record, signature []byte, err error) {
	if err := checkOID("commit", commit); err != nil {
		return nil, nil, err
	}
	out, err := r.runFew(ctx, maxGoList, "ls-tree", "-l", "-z", "--full-tree", "--end-of-options", commit)
	if errors.Is(err, ErrTooMuch) {
		return nil, nil, errNotGoAhead
	}
	if err != nil {
		return nil, nil, err
	}
	ents := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(ents) != 2 {
		return nil, nil, errNotGoAhead
	}
	for _, e := range ents {
		meta, name, _ := strings.Cut(e, "\t")
		f := strings.Fields(meta) // mode, type, id, size ("-" for a tree)
		to, most := &record, goahead.MaxRecord
		switch name {
		case goahead.RecordFile:
		case goahead.SignatureFile:
			to, most = &signature, goahead.MaxSignature
		default:
			return nil, nil, errNotGoAhead
		}
		if len(f) != 4 || f[0] != modeFile || *to != nil {
			return nil, nil, errNotGoAhead
		}
		if n, err := strconv.Atoi(f[3]); err != nil || n > most {
			return nil, nil, errNotGoAhead
		}
		if err := checkOID("blob", f[2]); err != nil {
			return nil, nil, err
		}
		data, err := r.runFew(ctx, most, "cat-file", "blob", f[2])
		if err != nil {
			return nil, nil, err
		}
		*to = append([]byte{}, data...) // never nil: one file twice is no go-ahead
	}
	return record, signature, nil
}
