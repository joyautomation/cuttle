package gitws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/builder"
)

// Head implements builder.Workspace.
func (r *Repo) Head(ctx context.Context) (string, error) {
	return r.line(ctx, "rev-parse", "--verify", "--end-of-options", "refs/heads/main^{commit}")
}

// Diff implements builder.Workspace: the blobs changed from one commit to
// another, each with its own patch. No external diff, textconv or rename
// detection runs.
func (r *Repo) Diff(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	if err := checkOID("from", from); err != nil {
		return nil, err
	}
	if err := checkOID("to", to); err != nil {
		return nil, err
	}
	names, err := r.changedPaths(ctx, from, to)
	if err != nil {
		return nil, err
	}
	out := []api.FileDiff{}
	for _, c := range names {
		patch, err := r.run(ctx, nil, nil, "diff-tree", "-r", "-p", "--no-renames", "--no-ext-diff", "--no-textconv",
			"--no-color", "--full-index", from, to, "--", c.path)
		if err != nil {
			return nil, err
		}
		fd := api.FileDiff{Path: c.path, Change: c.change}
		if bytes.Contains(patch, []byte("\nBinary files ")) || bytes.Contains(patch, []byte("\nGIT binary patch")) {
			fd.Binary = true
		} else {
			if len(patch) > maxUnified {
				patch = append(bytes.ToValidUTF8(patch[:maxUnified], nil), builder.DiffCut...)
			}
			fd.Unified = strings.ToValidUTF8(string(patch), "�")
		}
		out = append(out, fd)
	}
	return out, nil
}

// Changes lists the paths that differ between two commits, by unit
// (reconcile.Reconciler.Changes).
func (r *Repo) Changes(ctx context.Context, from, to string) (map[string][]string, error) {
	if err := checkOID("from", from); err != nil {
		return nil, err
	}
	if err := checkOID("to", to); err != nil {
		return nil, err
	}
	cs, err := r.changedPaths(ctx, from, to)
	if err != nil {
		return nil, err
	}
	paths := make([]string, len(cs))
	for i, c := range cs {
		paths[i] = c.path
	}
	return builder.ChangedByUnit(paths), nil
}

type changedPath struct {
	path   string
	change api.Change
}

// changedPaths lists the paths changed between two commits, with no
// rename detection.
func (r *Repo) changedPaths(ctx context.Context, from, to string) ([]changedPath, error) {
	raw, err := r.run(ctx, nil, nil, "diff-tree", "-r", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", "--raw", from, to)
	if err != nil {
		return nil, err
	}
	var out []changedPath
	recs := bytes.Split(raw, []byte{0})
	for i := 0; i+1 < len(recs); i += 2 {
		meta := strings.Fields(string(recs[i]))
		if len(meta) != 5 {
			return nil, fmt.Errorf("gitws: diff-tree: %q", recs[i])
		}
		c := api.Modified
		switch meta[4] {
		case "A":
			c = api.Added
		case "D":
			c = api.Deleted
		}
		out = append(out, changedPath{path: string(recs[i+1]), change: c})
	}
	return out, nil
}

// mergeTree merges ours and theirs over base in memory, writing no work
// tree. It returns the tree, or the conflict.
func (r *Repo) mergeTree(ctx context.Context, base, ours, theirs string) (string, conflict, error) {
	out, err := r.run(ctx, nil, nil, "merge-tree", "--write-tree", "--name-only", "--merge-base="+base, ours, theirs)
	if err != nil && exitCode(err) != 1 {
		return "", conflict{}, err
	}
	tree, rest, _ := strings.Cut(string(out), "\n")
	tree = strings.TrimSpace(tree)
	if err := checkOID("merged tree", tree); err != nil {
		return "", conflict{}, err
	}
	if err == nil {
		return tree, conflict{}, nil
	}
	files, msgs, _ := strings.Cut(rest, "\n\n")
	var lines []string
	for _, l := range strings.Split(msgs, "\n") {
		if strings.HasPrefix(l, "CONFLICT") {
			lines = append(lines, l)
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "CONFLICT in: "+strings.Join(strings.Fields(files), ", "))
	}
	var paths []string
	for _, l := range strings.Split(files, "\n") {
		if strings.HasPrefix(l, `"`) { // git's quoting of a name with odd characters
			q, err := strconv.Unquote(l)
			if err != nil {
				continue
			}
			l = q
		}
		if l != "" {
			paths = append(paths, l)
		}
	}
	return "", conflict{strings.ToValidUTF8(strings.Join(lines, "\n"), "�"), paths}, nil
}

// conflict is why a merge didn't apply, and the files that it is about, as far as git names
// them. Without a text there is none.
type conflict struct {
	text  string
	paths []string
}

// pathwise checks a merge path by path, as if git had no rename
// detection (merge-tree has no switch for it in git 2.43):
// a path only one side changed is that side's, a path neither changed is
// the base's, and a path one side deleted and the other changed is a
// conflict. A merge that moved a change to another path, another unit
// even, fails here and goes back as a conflict. Attributes can't sway it
// either. .reef/ is left to keepReef.
func (r *Repo) pathwise(ctx context.Context, base, ours, theirs, merged string) (conflict, error) {
	var t [4]map[string]entry
	for i, c := range []string{base, ours, theirs, merged} {
		m, err := r.lsTree(ctx, c)
		if err != nil {
			return conflict{}, err
		}
		t[i] = m
	}
	b, o, th, m := t[0], t[1], t[2], t[3]
	all := map[string]bool{}
	for _, x := range t {
		for p := range x {
			if !inReef(p) {
				all[p] = true
			}
		}
	}
	bad := map[string]string{} // what is said behind the path
	for p := range all {
		be, bok := b[p]
		oe, ook := o[p]
		te, tok := th[p]
		me, mok := m[p]
		oc := ook != bok || oe != be
		tc := tok != bok || te != be
		want, wok := be, bok
		switch {
		case oc && tc:
			if ook == tok && oe == te {
				want, wok = oe, ook
			} else if !ook || !tok {
				bad[p] = " (changed on one side, deleted on the other)"
				continue
			} else {
				if !mok {
					bad[p] = ""
				}
				continue // a content merge of both
			}
		case oc:
			want, wok = oe, ook
		case tc:
			want, wok = te, tok
		}
		if mok != wok || me != want {
			bad[p] = ""
		}
	}
	if len(bad) == 0 {
		return conflict{}, nil
	}
	paths := slices.Sorted(maps.Keys(bad))
	said := make([]string, len(paths))
	for i, p := range paths {
		said[i] = shown(p + bad[p])
	}
	return conflict{"CONFLICT (the merge moved changes between paths, or lost one): " + strings.Join(said, ", "), paths}, nil
}

// keepReef gives tree the .reef/ of commit from: a replay never adds,
// changes or deletes a record file.
func (r *Repo) keepReef(ctx context.Context, tree, from string) (string, error) {
	have, err := r.lsTree(ctx, tree)
	if err != nil {
		return "", err
	}
	want, err := r.lsTree(ctx, from)
	if err != nil {
		return "", err
	}
	changes := map[string]entry{}
	for p, e := range have {
		if inReef(p) {
			if w, ok := want[p]; !ok {
				changes[p] = entry{}
			} else if w != e {
				changes[p] = w
			}
		}
	}
	for p, e := range want {
		if _, ok := have[p]; inReef(p) && !ok {
			changes[p] = e
		}
	}
	if len(changes) == 0 {
		return tree, nil
	}
	return r.writeTree(ctx, tree, changes)
}

// Rebase implements builder.Workspace. The request's change is everything
// from where its rounds left main (the merge base of commit and onto) to
// commit, so every round is replayed, not just the last.
func (r *Repo) Rebase(ctx context.Context, id, commit, onto string) (builder.Replayed, error) {
	if err := checkID(id); err != nil {
		return builder.Replayed{}, err
	}
	rp, err := r.RebaseTree(ctx, commit, onto)
	if err != nil {
		return builder.Replayed{}, err
	}
	return r.keepReplay(ctx, id, onto, "Rebase of request "+id+" onto "+onto[:12]+"\n", rp, err)
}

// RebaseTree implements builder.Workspace: what Rebase would make, and no ref moves.
func (r *Repo) RebaseTree(ctx context.Context, commit, onto string) (builder.Replayed, error) {
	if err := checkOID("commit", commit); err != nil {
		return builder.Replayed{}, err
	}
	if err := checkOID("onto", onto); err != nil {
		return builder.Replayed{}, err
	}
	base, err := r.line(ctx, "merge-base", commit, onto)
	if err != nil {
		return builder.Replayed{}, err
	}
	return r.replayTree(ctx, base, onto, commit)
}

// Revert implements builder.Workspace: the commits' changes undone, on onto, as one commit.
// The record files of the reverted requests stay.
func (r *Repo) Revert(ctx context.Context, id string, commits []string, onto string) (builder.Replayed, error) {
	if err := checkID(id); err != nil {
		return builder.Replayed{}, err
	}
	rp, err := r.revertAll(ctx, commits, onto, false)
	return r.keepReplay(ctx, id, onto, "Revert (request "+id+")\n", rp, err)
}

// revertAll undoes one commit after the other, each on what the one before left, or gives the
// first conflict and which commit it is about. What is between two is a commit that nothing
// names: git 2.43 merges over a commit, and not over a tree. It has a fixed date, so that the same
// steps give the same commits, however often a card is looked at.
//
// A card tries many lists that begin alike, so each step of a list is kept (undoSteps). It can't
// change: it is made from two commits. A look whose time was over goes on from there the next time.
// Only a look uses them: what is made is made from what git has now.
func (r *Repo) revertAll(ctx context.Context, commits []string, onto string, look bool) (rp builder.Replayed, err error) {
	if len(commits) == 0 {
		return builder.Replayed{}, errors.New("gitws: no commit to revert")
	}
	if look {
		defer func() {
			if err != nil && ctx.Err() == nil { // git can have removed a commit that a step is about
				r.stepMu.Lock()
				r.undoSteps = nil
				r.stepMu.Unlock()
			}
		}()
	}
	for i, c := range commits {
		if i > 0 {
			const date = "2000-01-01T00:00:00Z"
			out, err := r.run(ctx, []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, []byte("Between two reverts\n"),
				"commit-tree", rp.Tree, "-p", onto, "-F", "-")
			if err != nil {
				return builder.Replayed{}, err
			}
			onto = strings.TrimSpace(string(out))
		}
		step := [2]string{onto, c}
		r.stepMu.Lock()
		kept, ok := r.undoSteps[step]
		r.stepMu.Unlock()
		if ok && look {
			rp = kept
		} else {
			parent, err := r.undone(ctx, c, onto)
			if err != nil {
				return builder.Replayed{}, err
			}
			if rp, err = r.revertTree(ctx, c, onto, parent); err != nil {
				return builder.Replayed{}, err
			}
			r.stepMu.Lock()
			if r.undoSteps == nil || len(r.undoSteps) >= 1024 {
				r.undoSteps = map[[2]string]builder.Replayed{}
			}
			r.undoSteps[step] = rp
			r.stepMu.Unlock()
		}
		if rp.Conflict != "" {
			rp.At = i
			return rp, nil
		}
	}
	return rp, nil
}

// undone checks what a revert is made of, and gives the commit it goes back to.
func (r *Repo) undone(ctx context.Context, commit, onto string) (string, error) {
	if err := checkOID("commit", commit); err != nil {
		return "", err
	}
	if err := checkOID("onto", onto); err != nil {
		return "", err
	}
	return r.line(ctx, "rev-parse", "--verify", "--end-of-options", commit+"^1")
}

// RevertTree implements builder.Workspace.
func (r *Repo) RevertTree(ctx context.Context, commits []string, onto string) (builder.Replayed, error) {
	look := len(commits) > 1
	rp, err := r.revertAll(ctx, commits, onto, look)
	if err != nil && look && ctx.Err() == nil { // what the kept steps are about can be gone; now none is kept
		rp, err = r.revertAll(ctx, commits, onto, look)
	}
	if err != nil || rp.Conflict != "" {
		return rp, err
	}
	have, err := r.treeOf(ctx, onto)
	if err != nil {
		return builder.Replayed{}, err
	}
	rp.Empty = rp.Tree == have
	return rp, nil
}

// keepReplay commits what replayTree or revertTree gave for onto, on req/<id>.
func (r *Repo) keepReplay(ctx context.Context, id, onto, msg string, rp builder.Replayed, err error) (builder.Replayed, error) {
	if err != nil || rp.Conflict != "" {
		return rp, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c, err := r.commitTree(ctx, rp.Tree, onto, msg)
	if err != nil {
		return builder.Replayed{}, err
	}
	if err := r.setRef(ctx, "req/"+id, c, onto, ""); err != nil {
		return builder.Replayed{}, err
	}
	rp.Commit = c
	return rp, nil
}

// replayTree merges base→theirs onto onto: the tree, or the conflict.
func (r *Repo) replayTree(ctx context.Context, base, onto, theirs string) (builder.Replayed, error) {
	tree, c, err := r.mergeTree(ctx, base, onto, theirs)
	if err != nil || c.text != "" {
		return builder.Replayed{Conflict: c.text, Paths: c.paths}, err
	}
	if c, err = r.pathwise(ctx, base, onto, theirs, tree); err != nil || c.text != "" {
		return builder.Replayed{Conflict: c.text, Paths: c.paths}, err
	}
	if tree, err = r.keepReef(ctx, tree, onto); err != nil {
		return builder.Replayed{}, err
	}
	return builder.Replayed{Tree: tree}, nil
}

// Merged implements builder.Workspace: the commit on main's first-parent
// line whose trailers (Reef's own: no agent text is ever in a message)
// name the request and its approver.
func (r *Repo) Merged(ctx context.Context, id string) (string, bool, error) {
	if err := checkID(id); err != nil {
		return "", false, err
	}
	all, err := r.Merges(ctx, "")
	if err != nil {
		return "", false, err
	}
	for _, m := range all {
		if m.ID == id {
			return m.Commit, true, nil
		}
	}
	return "", false, nil
}

// Merges implements builder.Workspace: the commits on main that name a request and who
// approved it.
func (r *Repo) Merges(ctx context.Context, without string) ([]builder.Merge, error) {
	return r.merges(ctx, "refs/heads/main", without, nil)
}

// MergesBetween is Merges for the version to, which needn't be main, down to from.
func (r *Repo) MergesBetween(ctx context.Context, from, to string) ([]builder.Merge, error) {
	if err := checkOID("to", to); err != nil {
		return nil, err
	}
	return r.merges(ctx, to, from, nil)
}

// ByHand implements builder.Workspace.
func (r *Repo) ByHand(ctx context.Context, from, to string) ([]api.HandCommit, error) {
	if err := checkOID("from", from); err != nil {
		return nil, err
	}
	if err := checkOID("to", to); err != nil {
		return nil, err
	}
	out, err := r.run(ctx, nil, nil, "log", "--first-parent", "--no-show-signature", "-z", "--format=%H%n%P%n%an%n%s", to, "^"+from)
	if err != nil {
		return nil, err
	}
	var all []api.HandCommit
	for _, rec := range strings.Split(string(out), "\x00") {
		f := strings.SplitN(rec, "\n", 4)
		if len(f) != 4 {
			continue
		}
		c := api.HandCommit{Commit: f[0], Author: clean(f[2]), Subject: clean(f[3])}
		if parent, _, _ := strings.Cut(f[1], " "); parent != "" {
			paths, err := r.changedPaths(ctx, parent, c.Commit)
			if err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(paths, func(p changedPath) bool { return !strings.HasPrefix(p.path, ".reef/") }) {
				continue
			}
		}
		all = append(all, c)
	}
	return all, nil
}

// Touching implements builder.Workspace.
func (r *Repo) Touching(ctx context.Context, without string, paths []string) ([]builder.Merge, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	return r.merges(ctx, "refs/heads/main", without, append([]string{"--"}, paths...)) // literal: env says so
}

func (r *Repo) merges(ctx context.Context, of, without string, specs []string) ([]builder.Merge, error) {
	revs := []string{of}
	if without != "" {
		if !oidPattern.MatchString(without) {
			return nil, errors.New("gitws: bad commit")
		}
		revs = append(revs, "^"+without)
	}
	out, err := r.run(ctx, nil, nil, append([]string{"log", "--first-parent", "--no-show-signature",
		"--format=%H%x00%(trailers:key=Reef-Request,valueonly,separator=%x01)%x00%(trailers:key=Reef-Approved-By,valueonly,separator=%x01)%x1e"}, append(revs, specs...)...)...)
	if err != nil {
		return nil, err
	}
	var all []builder.Merge
	for _, rec := range strings.Split(string(out), "\x1e") {
		f := strings.Split(strings.TrimSpace(rec), "\x00")
		if len(f) != 3 || strings.TrimSpace(f[2]) == "" {
			continue
		}
		for _, v := range strings.Split(f[1], "\x01") {
			if v = strings.TrimSpace(v); v != "" {
				all = append(all, builder.Merge{ID: v, Commit: f[0]})
			}
		}
	}
	return all, nil
}

var trailerKey = regexp.MustCompile(`^[A-Z][A-Za-z0-9-]{0,40}$`)

// clean makes text safe for one line of a commit message: valid UTF-8, no
// control characters, single spaces.
func clean(s string) string {
	s = strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f || unicode.In(c, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return c
	}, strings.ToValidUTF8(s, ""))
	return strings.Join(strings.Fields(s), " ")
}

// message is Reef's commit message: one subject line and the trailers,
// with Reef-Request: <id> first.
func message(id, subject string, trailers [][2]string) (string, error) {
	var b strings.Builder
	subject = clean(subject)
	if subject == "" {
		subject = "Request " + id
	}
	b.WriteString(subject + "\n\nReef-Request: " + id + "\n")
	for _, t := range trailers {
		k, v := t[0], clean(t[1])
		if !trailerKey.MatchString(k) {
			return "", fmt.Errorf("gitws: trailer key %q", k)
		}
		if k == "Reef-Request" {
			if v != id {
				return "", fmt.Errorf("gitws: trailer Reef-Request %q for request %s", v, id)
			}
			continue
		}
		if v == "" {
			continue
		}
		b.WriteString(k + ": " + v + "\n")
	}
	return b.String(), nil
}

// ErrMoved is Merge or Record finding main no longer at Onto.
var ErrMoved = errors.New("gitws: main moved")

// Merge implements builder.Workspace. It refuses unless main is at Onto,
// Commit's tree is the gated Tree, and Commit descends from Onto (so the
// change gated is the change merged). The new commit's tree is Commit's,
// with main's .reef/ plus the record file.
func (r *Repo) Merge(ctx context.Context, m builder.MergeSpec) (string, error) {
	tree, err := r.mergeInputs(ctx, m)
	if err != nil {
		return "", err
	}
	return r.onMain(ctx, m, tree)
}

// mergeInputs is every check of Merge, and the tree before the record file:
// shared by Merge, Stage and Land, so none of them is looser than another.
func (r *Repo) mergeInputs(ctx context.Context, m builder.MergeSpec) (string, error) {
	if err := checkID(m.ID); err != nil {
		return "", err
	}
	for _, x := range [][2]string{{"onto", m.Onto}, {"commit", m.Commit}, {"tree", m.Tree}} {
		if err := checkOID(x[0], x[1]); err != nil {
			return "", err
		}
	}
	approved := false
	for _, t := range m.Trailers {
		// The name as it will be written: one that cleans to nothing
		// would leave the merge without the trailer.
		approved = approved || t[0] == "Reef-Approved-By" && clean(t[1]) != ""
	}
	if !approved {
		return "", errors.New("gitws: merge without Reef-Approved-By")
	}
	tree, err := r.treeOf(ctx, m.Commit)
	if err != nil {
		return "", err
	}
	if tree != m.Tree {
		return "", fmt.Errorf("gitws: commit %s has tree %s, not the gated %s", m.Commit, tree, m.Tree)
	}
	if _, err := r.run(ctx, nil, nil, "merge-base", "--is-ancestor", m.Onto, m.Commit); err != nil {
		if exitCode(err) == 1 {
			return "", fmt.Errorf("gitws: commit %s isn't on top of %s", m.Commit, m.Onto)
		}
		return "", err
	}
	return r.keepReef(ctx, tree, m.Onto)
}

// Stage implements builder.Workspace: the commit Merge would put on main,
// built and kept at refs/heads/reef-stage/<id>, with main left alone.
func (r *Repo) Stage(ctx context.Context, m builder.MergeSpec) (string, error) {
	tree, err := r.mergeInputs(ctx, m)
	if err != nil {
		return "", err
	}
	if tree, err = r.withRecord(ctx, m, tree); err != nil {
		return "", err
	}
	msg, err := message(m.ID, m.Message, m.Trailers)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	head, err := r.Head(ctx)
	if err != nil {
		return "", err
	}
	if head != m.Onto {
		return "", ErrMoved
	}
	c, err := r.commitTree(ctx, tree, m.Onto, msg)
	if err != nil {
		return "", err
	}
	if err := r.setRef(ctx, "reef-stage/"+m.ID, c, m.Onto, ""); err != nil {
		return "", err
	}
	return c, nil
}

// Holds reports whether commit is old or comes after it. What can't be read is a no.
func (r *Repo) Holds(ctx context.Context, commit, old string) bool {
	if checkOID("commit", commit) != nil || checkOID("commit", old) != nil {
		return false
	}
	_, err := r.run(ctx, nil, nil, "merge-base", "--is-ancestor", old, commit)
	return err == nil
}

// After is Holds for who must tell a no from a git that couldn't look, such as for a commit that
// the repo doesn't have.
func (r *Repo) After(ctx context.Context, commit, old string) (bool, error) {
	if err := errors.Join(checkOID("commit", commit), checkOID("commit", old)); err != nil {
		return false, err
	}
	_, err := r.run(ctx, nil, nil, "merge-base", "--is-ancestor", old, commit)
	if exitCode(err) == 1 && ctx.Err() == nil {
		return false, nil
	}
	return err == nil, err
}

// Common is the newest version that both a and b have, "" when they have none, or when the repo lacks one of the two.
func (r *Repo) Common(ctx context.Context, a, b string) (string, error) {
	if !r.HasCommit(ctx, a) || !r.HasCommit(ctx, b) {
		return "", ctx.Err()
	}
	oid, err := r.line(ctx, "merge-base", a, b)
	if exitCode(err) == 1 && ctx.Err() == nil {
		return "", nil
	}
	return oid, err
}

// Date is when commit was made, in RFC 3339.
func (r *Repo) Date(ctx context.Context, commit string) (string, error) {
	if err := checkOID("commit", commit); err != nil {
		return "", err
	}
	out, err := r.run(ctx, nil, nil, "show", "-s", "--format=%cI", "--end-of-options", commit)
	return strings.TrimSpace(string(out)), err
}

// HasCommit reports whether the repo holds oid as a commit.
func (r *Repo) HasCommit(ctx context.Context, oid string) bool {
	if checkOID("commit", oid) != nil {
		return false
	}
	_, err := r.run(ctx, nil, nil, "cat-file", "-e", oid+"^{commit}")
	return err == nil
}

// Back implements builder.Workspace.
func (r *Repo) Back(ctx context.Context, id, commit string) error {
	if err := checkID(id); err != nil {
		return err
	}
	if err := checkOID("commit", commit); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.setRef(ctx, "req/"+id, commit, "", "")
}

// DropStage implements builder.Workspace: the staged ref of a request that
// ended is deleted. A ref that isn't there is fine. Nothing is synced: after
// a power cut the ref can be back, on a whole commit, and Stage overwrites it.
func (r *Repo) DropStage(ctx context.Context, id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err := r.run(ctx, nil, nil, "update-ref", "-d", "refs/heads/reef-stage/"+id)
	return err
}

// Land implements builder.Workspace: main moves to the staged commit, and
// to nothing else. Every check of Merge runs again, the staged commit must
// be exactly the one Merge would build now (one parent, Onto; the same
// tree; the same message), and main must still be at Onto. A fast-forward
// by construction: no new commit is made, so the commit CI saw is the one
// on main.
func (r *Repo) Land(ctx context.Context, m builder.MergeSpec, staged string) (string, error) {
	if err := checkOID("staged", staged); err != nil {
		return "", err
	}
	tree, err := r.mergeInputs(ctx, m)
	if err != nil {
		return "", err
	}
	if tree, err = r.withRecord(ctx, m, tree); err != nil {
		return "", err
	}
	msg, err := message(m.ID, m.Message, m.Trailers)
	if err != nil {
		return "", err
	}
	out, err := r.run(ctx, nil, nil, "cat-file", "commit", staged)
	if err != nil {
		return "", err
	}
	head, body, _ := strings.Cut(string(out), "\n\n")
	var parents []string
	gotTree := ""
	for _, l := range strings.Split(head, "\n") {
		switch k, v, _ := strings.Cut(l, " "); k {
		case "tree":
			gotTree = v
		case "parent":
			parents = append(parents, v)
		}
	}
	if len(parents) != 1 || parents[0] != m.Onto || gotTree != tree ||
		strings.TrimRight(body, "\n") != strings.TrimRight(msg, "\n") {
		return "", fmt.Errorf("gitws: %s is not the commit to land for %s", staged, m.ID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, err := r.Head(ctx)
	if err != nil {
		return "", err
	}
	if cur != m.Onto {
		return "", ErrMoved
	}
	if err := r.setRef(ctx, "main", staged, m.Onto, m.Onto); err != nil {
		return "", err
	}
	return staged, nil
}

// Record implements builder.Workspace: main's tree plus the record file.
func (r *Repo) Record(ctx context.Context, m builder.MergeSpec) (string, error) {
	if err := checkID(m.ID); err != nil {
		return "", err
	}
	if err := checkOID("onto", m.Onto); err != nil {
		return "", err
	}
	tree, err := r.treeOf(ctx, m.Onto)
	if err != nil {
		return "", err
	}
	return r.onMain(ctx, m, tree)
}

// withRecord is tree plus the request's record file.
func (r *Repo) withRecord(ctx context.Context, m builder.MergeSpec, tree string) (string, error) {
	oid := r.blobID(m.Record)
	if err := r.writeBlob(ctx, m.Record, oid); err != nil {
		return "", err
	}
	return r.writeTree(ctx, tree, map[string]entry{".reef/requests/" + m.ID + ".md": {mode: modeFile, oid: oid}})
}

// onMain commits tree plus the record file on Onto, and moves main there
// only if it is still at Onto.
func (r *Repo) onMain(ctx context.Context, m builder.MergeSpec, tree string) (string, error) {
	msg, err := message(m.ID, m.Message, m.Trailers)
	if err != nil {
		return "", err
	}
	if tree, err = r.withRecord(ctx, m, tree); err != nil {
		return "", err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	head, err := r.Head(ctx)
	if err != nil {
		return "", err
	}
	if head != m.Onto {
		return "", ErrMoved
	}
	c, err := r.commitTree(ctx, tree, m.Onto, msg)
	if err != nil {
		return "", err
	}
	if err := r.setRef(ctx, "main", c, m.Onto, m.Onto); err != nil {
		return "", err
	}
	return c, nil
}
