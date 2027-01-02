package builder

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
)

// memWS is an in-memory git for the builder's tests: commits are path →
// content snapshots with one parent. Its Ingest is a plain walk, with none
// of the hardening of the real one (step 3).
type memWS struct {
	mu      sync.Mutex
	commits map[string]*memCommit
	main    string
	merges  int
	stages  int
	drops   []string
	back    []string // the calls of Back
	// rebaseAdds is written into the next rebased tree: a merge that
	// carried a change to a path the reviewer never saw.
	rebaseAdds map[string]string
	keys       []KeyChange // what ManifestKeys answers
	// clashes is what CaseCollisions answers, by the commit changed to.
	clashes   func(to string) []CaseCollision
	homes     map[string]map[string]bool // what Homes answers
	others    bool                       // what OthersMayRun answers, with othersErr
	othersErr error
}

func (w *memWS) Homes(context.Context, string) (map[string]map[string]bool, error) {
	return w.homes, nil
}

func (w *memWS) OthersMayRun(context.Context, string) (bool, error) { return w.others, w.othersErr }

type memCommit struct {
	parent   string
	files    map[string]string
	message  string
	trailers [][2]string
}

func newMemWS(files map[string]string) *memWS {
	w := &memWS{commits: map[string]*memCommit{}}
	w.main = w.put("", files, "init", nil)
	return w
}

func treeOf(files map[string]string) string {
	keys := make([]string, 0, len(files))
	for k := range files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha1.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s\x00%s\x00", k, files[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (w *memWS) put(parent string, files map[string]string, msg string, tr [][2]string) string {
	c := &memCommit{parent: parent, files: files, message: msg, trailers: tr}
	id := treeOf(map[string]string{"\x00parent": parent, "\x00tree": treeOf(files), "\x00n": fmt.Sprint(len(w.commits))})
	w.commits[id] = c
	return id
}

func clone(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// commitOnMain is another writer's change landing on main (for rebases).
func (w *memWS) commitOnMain(change map[string]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	files := clone(w.commits[w.main].files)
	for k, v := range change {
		if v == "" {
			delete(files, k)
		} else {
			files[k] = v
		}
	}
	w.main = w.put(w.main, files, "other", nil)
}

func (w *memWS) file(commit, path string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.commits[commit].files[path]
}

func (w *memWS) Head(ctx context.Context) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.main, nil
}

func (w *memWS) Stays(_ context.Context, commit string) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []string{}
	for p := range w.commits[commit].files {
		if strings.HasPrefix(p, "units/") && Protected(p) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (w *memWS) Export(ctx context.Context, commit, dst string) error {
	w.mu.Lock()
	c, ok := w.commits[commit]
	w.mu.Unlock()
	if !ok {
		return fmt.Errorf("no commit %s", commit)
	}
	for p, v := range c.files {
		full := filepath.Join(dst, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(v), 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (w *memWS) Ingest(ctx context.Context, id, parent, dir string, refused []Refusal) (Ingested, error) {
	files := map[string]string{}
	questions, plan := "", ""
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if rel == "QUESTIONS.md" {
			questions = string(b)
			return nil
		}
		w.mu.Lock()
		_, own := w.commits[parent].files[rel]
		w.mu.Unlock()
		if rel == PlanFile && !own {
			if len(b) > MaxPlanFile { // as gitws has it
				refused = append(slices.Clone(refused), Refusal{Path: rel, Why: "over the size limit"})
				return nil
			}
			plan = string(b)
			return nil
		}
		files[rel] = string(b)
		return nil
	})
	if err != nil {
		return Ingested{}, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	pc := w.commits[parent]
	// A refused path keeps the parent's version, at or under it.
	for _, x := range refused {
		for k := range files {
			if k == x.Path || strings.HasPrefix(k, x.Path+"/") {
				delete(files, k)
			}
		}
		for k, v := range pc.files {
			if k == x.Path || strings.HasPrefix(k, x.Path+"/") {
				files[k] = v
			}
		}
	}
	changed := diffPaths(pc.files, files)
	if len(changed) == 0 {
		return Ingested{Commit: parent, Tree: treeOf(pc.files), Changed: []string{}, Refused: refused, Questions: questions, Plan: plan}, nil
	}
	c := w.put(parent, files, "round", nil)
	return Ingested{Commit: c, Tree: treeOf(files), Changed: changed, Refused: refused, Questions: questions, Plan: plan}, nil
}

func diffPaths(a, b map[string]string) []string {
	var out []string
	for k, v := range b {
		if av, ok := a[k]; !ok || av != v {
			out = append(out, k)
		}
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (w *memWS) Diff(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	a, b := w.commits[from], w.commits[to]
	if a == nil || b == nil {
		return nil, fmt.Errorf("diff %s..%s: no such commit", from, to)
	}
	var out []api.FileDiff
	for _, p := range diffPaths(a.files, b.files) {
		ch := api.Modified
		if _, ok := a.files[p]; !ok {
			ch = api.Added
		} else if _, ok := b.files[p]; !ok {
			ch = api.Deleted
		}
		out = append(out, api.FileDiff{Path: p, Change: ch, Unified: "-" + a.files[p] + "\n+" + b.files[p]})
	}
	return out, nil
}

// replay applies the change base→change onto onto: a path changed both
// ways, differently, conflicts.
func (w *memWS) replay(base, change, onto map[string]string) (map[string]string, string) {
	out := clone(onto)
	var conflicts []string
	for _, p := range diffPaths(base, change) {
		ov, oin := onto[p]
		bv, bin := base[p]
		cv, cin := change[p]
		if (ov != bv || oin != bin) && (ov != cv || oin != cin) {
			conflicts = append(conflicts, p)
			continue
		}
		if v, ok := change[p]; ok {
			out[p] = v
		} else {
			delete(out, p)
		}
	}
	if len(conflicts) > 0 {
		return nil, "CONFLICT (content): " + strings.Join(conflicts, ", ")
	}
	return out, ""
}

func (w *memWS) Rebase(ctx context.Context, id, commit, onto string) (Replayed, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	files, conflict := w.rebased(commit, onto)
	if conflict != "" {
		return Replayed{Conflict: conflict}, nil
	}
	for p, v := range w.rebaseAdds {
		files[p] = v
	}
	w.rebaseAdds = nil
	n := w.put(onto, files, "round", nil)
	return Replayed{Commit: n, Tree: treeOf(files)}, nil
}

// RebaseTree gives a tree that Export takes, as git's does.
func (w *memWS) RebaseTree(ctx context.Context, commit, onto string) (Replayed, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	files, conflict := w.rebased(commit, onto)
	if conflict != "" {
		return Replayed{Conflict: conflict}, nil
	}
	return Replayed{Tree: w.tree(files)}, nil
}

func (w *memWS) tree(files map[string]string) string {
	id := treeOf(files)
	w.commits[id] = &memCommit{files: files}
	return id
}

func (w *memWS) rebased(commit, onto string) (map[string]string, string) {
	c := w.commits[commit]
	// The request's change is against its base: walk to the first commit
	// that isn't a round of this request (the fake has one parent).
	base := c.parent
	for w.commits[base].message == "round" {
		base = w.commits[base].parent
	}
	return w.replay(w.commits[base].files, c.files, w.commits[onto].files)
}

func (w *memWS) Revert(ctx context.Context, id string, commits []string, onto string) (Replayed, error) {
	rp, files := w.undo(commits, onto)
	if rp.Conflict != "" {
		return rp, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	rp.Commit = w.put(onto, files, "round", nil)
	return rp, nil
}

func (w *memWS) RevertTree(ctx context.Context, commits []string, onto string) (Replayed, error) {
	rp, files := w.undo(commits, onto)
	if rp.Conflict == "" {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.tree(files)
	}
	return rp, nil
}

func (w *memWS) undo(commits []string, onto string) (Replayed, map[string]string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	files := w.commits[onto].files
	for i, commit := range commits {
		c := w.commits[commit]
		after := clone(c.files)
		delete(after, ".reef/requests/"+trailer(c, "Reef-Request")+".md")
		before := w.commits[c.parent].files
		var conflict string
		if files, conflict = w.replay(after, before, files); conflict != "" {
			return Replayed{Conflict: conflict, At: i, Paths: strings.Split(strings.TrimPrefix(conflict, "CONFLICT (content): "), ", ")}, nil
		}
	}
	return Replayed{Tree: treeOf(files), Empty: treeOf(files) == treeOf(w.commits[onto].files)}, files
}

func trailer(c *memCommit, key string) string {
	for _, t := range c.trailers {
		if t[0] == key {
			return t[1]
		}
	}
	return ""
}

func (w *memWS) Merged(ctx context.Context, id string) (string, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for c := w.main; c != ""; c = w.commits[c].parent {
		if trailer(w.commits[c], "Reef-Request") == id {
			if trailer(w.commits[c], "Reef-Approved-By") != "" {
				return c, true, nil
			}
		}
	}
	return "", false, nil
}

func (w *memWS) Merges(ctx context.Context, without string) ([]Merge, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if without != "" && w.commits[without] == nil {
		return nil, fmt.Errorf("no commit %s", without)
	}
	held := map[string]bool{}
	for c := without; c != ""; c = w.commits[c].parent {
		held[c] = true
	}
	var out []Merge
	for c := w.main; c != "" && !held[c]; c = w.commits[c].parent {
		if id := trailer(w.commits[c], "Reef-Request"); id != "" && trailer(w.commits[c], "Reef-Approved-By") != "" {
			out = append(out, Merge{ID: id, Commit: c})
		}
	}
	return out, nil
}

func (w *memWS) Touching(ctx context.Context, without string, paths []string) ([]Merge, error) {
	ms, err := w.Merges(ctx, without)
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.DeleteFunc(ms, func(m Merge) bool {
		c := w.commits[m.Commit]
		return !slices.ContainsFunc(diffPaths(w.commits[c.parent].files, c.files), func(p string) bool {
			return slices.ContainsFunc(paths, func(q string) bool { return p == q || strings.HasPrefix(p, q+"/") })
		})
	}), err
}

func (w *memWS) ByHand(_ context.Context, from, to string) (out []api.HandCommit, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.commits[from] == nil {
		return nil, errors.New("no such commit")
	}
	for at := to; at != from; at = w.commits[at].parent {
		c := w.commits[at]
		if slices.ContainsFunc(diffPaths(w.commits[c.parent].files, c.files), func(p string) bool { return !strings.HasPrefix(p, ".reef/") }) {
			out = append(out, api.HandCommit{Commit: at, Author: "Ana", Subject: c.message})
		}
	}
	return out, nil
}

// holds: c is old, or comes after it.
func (w *memWS) After(_ context.Context, c, old string) (bool, error) {
	w.mu.Lock()
	known := w.commits[c] != nil && w.commits[old] != nil
	w.mu.Unlock()
	if !known {
		return false, errors.New("no such commit")
	}
	return w.holds(c, old), nil
}

func (w *memWS) holds(c, old string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for ; c != "" && w.commits[c] != nil; c = w.commits[c].parent {
		if c == old {
			return true
		}
	}
	return false
}

func (w *memWS) Merge(ctx context.Context, m MergeSpec) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.main != m.Onto {
		return "", errors.New("main moved")
	}
	if treeOf(w.commits[m.Commit].files) != m.Tree {
		return "", errors.New("tree mismatch")
	}
	files := clone(w.commits[m.Commit].files)
	files[".reef/requests/"+m.ID+".md"] = string(m.Record)
	w.main = w.put(m.Onto, files, m.Message, m.Trailers)
	w.merges++
	return w.main, nil
}

// Stage builds the commit Merge would, with main left alone.
func (w *memWS) Stage(ctx context.Context, m MergeSpec) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.main != m.Onto {
		return "", errors.New("main moved")
	}
	if treeOf(w.commits[m.Commit].files) != m.Tree {
		return "", errors.New("tree mismatch")
	}
	files := clone(w.commits[m.Commit].files)
	files[".reef/requests/"+m.ID+".md"] = string(m.Record)
	w.stages++
	return w.put(m.Onto, files, m.Message, m.Trailers), nil
}

// DropStage counts the drop.
func (w *memWS) Replace(ctx context.Context, id, parent string, files map[string][]byte) (Ingested, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	pc := w.commits[parent]
	if pc == nil {
		return Ingested{}, fmt.Errorf("replace on %s: no such commit", parent)
	}
	next := clone(pc.files)
	for p, data := range files {
		if _, ok := next[p]; !ok {
			return Ingested{}, fmt.Errorf("replace: no file %s", p)
		}
		next[p] = string(data)
	}
	ing := Ingested{Commit: parent, Tree: treeOf(next), Changed: diffPaths(pc.files, next)}
	if len(ing.Changed) > 0 {
		ing.Commit = w.put(parent, next, "values of "+id, nil)
	}
	return ing, nil
}

func (w *memWS) Back(ctx context.Context, id, commit string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.back = append(w.back, id+" "+commit)
	return nil
}

func (w *memWS) DropStage(ctx context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.drops = append(w.drops, id)
	return nil
}

// Land moves main to the staged commit, and only to it.
func (w *memWS) Land(ctx context.Context, m MergeSpec, staged string) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.commits[staged]
	if c == nil || c.parent != m.Onto || w.main != m.Onto || c.message != m.Message {
		return "", errors.New("not the staged commit, or main moved")
	}
	w.main = staged
	w.merges++
	return staged, nil
}

func (w *memWS) Record(ctx context.Context, m MergeSpec) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.main != m.Onto {
		return "", errors.New("main moved")
	}
	files := clone(w.commits[w.main].files)
	files[".reef/requests/"+m.ID+".md"] = string(m.Record)
	w.main = w.put(m.Onto, files, m.Message, m.Trailers)
	return w.main, nil
}

func (w *memWS) File(ctx context.Context, commit, p string, max int64) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.commits[commit]
	if c == nil {
		return nil, fmt.Errorf("no commit %s", commit)
	}
	s, ok := c.files[p]
	if !ok {
		return nil, fs.ErrNotExist
	}
	if int64(len(s)) > max {
		return nil, ErrNotFile
	}
	return []byte(s), nil
}

// Declared: a unit has an output when a file of it says so in these words, and one tag file
// when its manifest has the line "tag-files: [<name>]". One that isn't there is unclear.
func (w *memWS) Declared(ctx context.Context, commit string) (Declared, error) {
	var d Declared
	files := w.commits[commit].files
	for p, v := range files {
		u := UnitOf(p)
		if strings.Contains(v, "role: output") && !slices.Contains(d.Outputs, u) {
			d.Outputs = append(d.Outputs, u)
		}
		if _, rest, ok := strings.Cut(v, "tag-files: ["); ok {
			name, _, _ := strings.Cut(rest, "]")
			f := "units/" + u + "/" + name
			d.TagFiles = append(d.TagFiles, f)
			if _, ok := files[f]; !ok {
				d.Unclear = append(d.Unclear, u)
			}
		}
	}
	return d, nil
}

func (w *memWS) ManifestKeys(ctx context.Context, from, to string) ([]KeyChange, error) {
	return append([]KeyChange{}, w.keys...), nil
}

func (w *memWS) CaseCollisions(ctx context.Context, from, to string) ([]CaseCollision, error) {
	if w.clashes == nil {
		return nil, nil
	}
	return w.clashes(to), nil
}

// fakeGate fails any unit whose export holds a file named FAIL.
type fakeGate struct {
	mu   sync.Mutex
	runs []GateSpec
	err  error                           // returned once by the next run: the gate couldn't run
	says func(GateSpec) []store.GateStep // instead of what it finds; nil from it: as it finds
}

func (g *fakeGate) Run(ctx context.Context, s GateSpec) ([]store.GateStep, error) {
	g.mu.Lock()
	if err := g.err; err != nil {
		g.err = nil
		g.mu.Unlock()
		return nil, err
	}
	g.runs = append(g.runs, s)
	says := g.says
	g.mu.Unlock()
	if says != nil {
		if st := says(s); st != nil {
			return st, nil
		}
	}
	ok := true
	diags := []store.Diagnostic{}
	filepath.WalkDir(s.Dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Name() == "FAIL" {
			ok = false
			rel, _ := filepath.Rel(s.Dir, p)
			diags = append(diags, store.Diagnostic{Severity: store.SevError, File: rel, Message: "FAIL present"})
		}
		return nil
	})
	return []store.GateStep{{Unit: strings.Join(s.Units, ","), Step: store.StepTest, OK: ok, ReqIDs: []string{}, Diagnostics: diags}}, nil
}

type fakeTwins struct {
	mu      sync.Mutex
	started map[string]int
	stopped map[string]int
	err     error // what Start fails with
	// entered, when set, makes Start say that it began and then wait until it
	// is let go or its context ends, as a real one waits for naut.
	entered chan string
	release chan struct{}
	ctxs    map[string]context.Context // what each running twin was started with
	specs   []contract.TwinSpec
	sets    []contract.TwinSet
	setErr  error
	ran     contract.TwinRan // what each start and each Set says
	onSet   func()
	onStart func(contract.TwinSpec) // before Start returns
	// most, when set, is how many requests have a twin at once, and big are those that there is no memory for.
	most  int
	has   map[string]bool
	big   map[string]bool
	free  int
	asked []string // who Place was asked for
	freed func()
}

func (t *fakeTwins) Start(ctx context.Context, s contract.TwinSpec) ([]contract.TwinLink, error) {
	t.mu.Lock()
	entered, release := t.entered, t.release
	t.mu.Unlock()
	if entered != nil {
		entered <- s.RequestID
		select {
		case <-release:
		case <-ctx.Done():
			return nil, &contract.TwinRefused{Unit: s.Units[0], Why: "the start was stopped."}
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ctxs == nil {
		t.ctxs = map[string]context.Context{}
	}
	t.ctxs[s.RequestID] = ctx
	t.started[s.RequestID]++
	t.specs = append(t.specs, s)
	if t.err != nil {
		return nil, t.err
	}
	if t.has == nil {
		t.has = map[string]bool{}
	}
	t.has[s.RequestID] = true
	if t.onStart != nil {
		t.mu.Unlock()
		t.onStart(s)
		t.mu.Lock()
	}
	return []contract.TwinLink{{Unit: s.Units[0], URL: "http://twin", Ran: t.ran}}, nil
}

// gone ends id's twin as the manager does when nobody uses it, and when each unit has ended.
func (t *fakeTwins) gone(id, why string) {
	t.mu.Lock()
	var tell func(contract.TwinNote)
	for _, s := range t.specs {
		if s.RequestID == id {
			tell = s.Gone
		}
	}
	t.mu.Unlock()
	tell(contract.TwinNote{Text: why})
	t.mu.Lock()
	delete(t.has, id)
	freed := t.freed
	t.mu.Unlock()
	if freed != nil {
		freed()
	}
}

func (t *fakeTwins) Set(ctx context.Context, s contract.TwinSet) (contract.TwinRan, error) {
	if err := ctx.Err(); err != nil {
		return contract.TwinRan{}, err
	}
	t.mu.Lock()
	t.sets = append(t.sets, s)
	on, ran, err := t.onSet, t.ran, t.setErr
	t.mu.Unlock()
	if on != nil {
		on()
	}
	return ran, err
}

func (t *fakeTwins) Place(s contract.TwinSpec) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.asked = append(t.asked, s.RequestID)
	if t.has[s.RequestID] {
		return nil
	}
	if t.most > 0 && len(t.has) >= t.most {
		return &contract.TwinRefused{Unit: s.Units[0], Wait: contract.WaitPlace, Why: fmt.Sprintf("at most %d.", t.most)}
	}
	if t.big[s.RequestID] {
		return &contract.TwinRefused{Unit: s.Units[0], Wait: contract.WaitMemory, Why: fmt.Sprintf("too little memory: %d.", t.free)}
	}
	return nil
}

func (t *fakeTwins) Stop(id string) error {
	t.mu.Lock()
	t.stopped[id]++
	had, freed := t.has[id], t.freed
	delete(t.has, id)
	t.mu.Unlock()
	if had && freed != nil {
		freed()
	}
	return nil
}

type fakeApplier struct {
	mu    sync.Mutex
	calls []contract.ApplyRequest
	fail  bool
}

func (a *fakeApplier) Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, req)
	var units []contract.UnitApply
	for u := range req.Changed {
		units = append(units, contract.UnitApply{Unit: u, Action: contract.ActionRestart, OK: !a.fail, Commit: req.Commit})
	}
	return contract.ApplyResult{Commit: req.Commit, OK: !a.fail, Units: units}, nil
}

type sink struct {
	mu     sync.Mutex
	events []Event
}

func (s *sink) Event(id string, round int, e Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

// ctxWriter writes a context.md naming the request, so scripts can check
// they see it.
type ctxWriter struct{}

func (ctxWriter) Build(ctx context.Context, r store.Request, tree, dir string) error {
	return os.WriteFile(filepath.Join(dir, "context.md"), []byte("context for "+r.ID+"\n"), 0o600)
}
