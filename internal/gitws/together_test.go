package gitws

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/store"
)

// A chain is undone newest first, as one commit with no branch or commit between, and says which
// of it a conflict is about.
func TestSeveralAreUndoneAsOneCommit(t *testing.T) {
	const f, g = "units/a/a.st", "units/b/b.st"
	r, _ := newRepo(t, map[string]string{f: "a1\n", g: "b1\n"})
	m1 := landed(t, r, id1, map[string]string{f: "a2\n"})
	m2 := landed(t, r, id2, map[string]string{f: "a3\n", "units/a/new.st": "n\n"})
	m3 := landed(t, r, id3, map[string]string{g: "b2\n"})
	look, err := r.RevertTree(ctx, []string{m2, m1}, m3)
	if err != nil || look.Conflict != "" || look.Empty || look.Commit != "" {
		t.Fatalf("%+v %v", look, err)
	}
	made, err := r.Revert(ctx, id4, []string{m2, m1}, m3)
	if err != nil || made.Tree != look.Tree {
		t.Fatalf("%+v %v, looked at %s", made, err, look.Tree)
	}
	if p, err := r.line(ctx, "rev-parse", made.Commit+"^1"); err != nil || p != m3 {
		t.Errorf("its parent is %s, not main: %v", p, err)
	}
	files := treeFiles(t, r, made.Commit)
	if files[f] != "a1\n" || files[g] != "b2\n" || files["units/a/new.st"] != "" || files[".reef/requests/"+id2+".md"] == "" {
		t.Errorf("%q", files)
	}
	for i, l := range [][]string{{m1, m2}, {m3, m1}} {
		if rp, err := r.RevertTree(ctx, l, m3); err != nil || rp.Conflict == "" || rp.At != i || rp.Tree != "" {
			t.Errorf("%d: %+v %v", i, rp, err)
		}
	}
	if _, err := r.RevertTree(ctx, nil, m3); err == nil {
		t.Error("nothing to undo is no revert")
	}
	short, end := context.WithCancel(ctx)
	end()
	if _, err := r.RevertTree(short, []string{m2, m1}, m3); err == nil {
		t.Error("an answer after the time was over")
	}
}

// undoer is a builder on r with a store of its own.
type undoer struct {
	t   *testing.T
	r   *Repo
	b   *builder.Builder
	st  *store.File
	dir string
}

// patient lets each call to git finish, also when the time that a card has for its look is over. For a test of what a look finds:
// beside other tests a single git can take longer than that.
type patient struct{ builder.Workspace }

func (w patient) Head(ctx context.Context) (string, error) {
	return w.Workspace.Head(context.WithoutCancel(ctx))
}

func (w patient) Merges(ctx context.Context, without string) ([]builder.Merge, error) {
	return w.Workspace.Merges(context.WithoutCancel(ctx), without)
}

func (w patient) Touching(ctx context.Context, without string, paths []string) ([]builder.Merge, error) {
	return w.Workspace.Touching(context.WithoutCancel(ctx), without, paths)
}

func (w patient) Diff(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	return w.Workspace.Diff(context.WithoutCancel(ctx), from, to)
}

func (w patient) RevertTree(ctx context.Context, commits []string, onto string) (builder.Replayed, error) {
	return w.Workspace.RevertTree(context.WithoutCancel(ctx), commits, onto)
}

func newUndoer(t *testing.T, r *Repo) *undoer {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return &undoer{t, r, &builder.Builder{Store: st, WS: patient{r}, Logf: t.Logf, Now: time.Now}, st, dir}
}

// applied has the request id on main and on the plant.
func (p *undoer) applied(id string, files map[string]string) {
	p.t.Helper()
	base, _ := p.r.Head(ctx)
	m := landed(p.t, p.r, id, files)
	x := store.Request{ID: id, Title: id, State: store.Applied, Base: base, Merge: m, Rounds: []store.Round{{N: 1, Commit: m}}}
	x.Normalize()
	data, _ := json.Marshal(x)
	if err := os.WriteFile(filepath.Join(p.dir, id+".json"), data, 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *undoer) undo(id string) *api.Undo {
	p.t.Helper()
	x, err := p.st.Get(id)
	if err != nil {
		p.t.Fatal(err)
	}
	return p.b.Undo(ctx, x)
}

func together(u *api.Undo) string {
	var ids []string
	for _, x := range u.Together {
		ids = append(ids, x.ID)
	}
	return strings.Join(ids, " ")
}

// What has to go is found with real git: neither a later change to another place of the file, nor
// one that only the first guess needed.
func TestOnlyWhatIsInTheWayGoesOutToo(t *testing.T) {
	const f, g = "units/a/a.st", "units/a/b.st"
	lines := func(l ...string) string { return strings.Join(l, "\n\n\n\n\n\n") + "\n" }
	r, _ := newRepo(t, map[string]string{f: lines("one", "two", "three"), g: lines("one", "two")})
	p := newUndoer(t, r)
	applied := p.applied
	const y, z, w = id2, id3, id4
	applied(id1, map[string]string{f: lines("ONE", "two", "three")})
	applied(y, map[string]string{f: lines("one more", "two", "three")})
	applied(z, map[string]string{f: lines("one more", "two", "THREE"), g: lines("ONE", "two")}) // the newest in f, not in the way
	applied(w, map[string]string{g: lines("one again", "two")})                                 // in the way of z only
	u := p.undo(id1)
	if u.Unsure || !u.Overlap || together(u) != y+" "+id1 || len(u.Way) != 2 {
		t.Errorf("%+v", u)
	}
}

// Eight in a row on a plant of 2,000 files are found within the time that a card has for it.
func TestALongChainIsFoundInTime(t *testing.T) {
	const f = "units/a/a.st"
	files := map[string]string{f: "v\n"}
	for i := range 2000 {
		files[fmt.Sprintf("units/u%d/programs/p%d.st", i%40, i)] = fmt.Sprint(i, "\n")
	}
	r, _ := newRepo(t, files)
	p := newUndoer(t, r)
	p.b.WS = r // with the limit
	want := ""
	for i := range 8 {
		id := fmt.Sprintf("r-20261210-%04d", i+1)
		p.applied(id, map[string]string{f: fmt.Sprintf("v%d\n", i)})
		want = strings.TrimSpace(id + " " + want)
	}
	got := ""
	for n := 1; got == "" && n < 5; n++ { // on a slow machine a look goes on where the last one ended
		at := time.Now()
		got = together(p.undo(id1))
		t.Logf("look %d: %v", n, time.Since(at))
	}
	if got != want {
		t.Errorf("%q", got)
	}
	// The same steps give the same commits: looking at a card doesn't fill the repo.
	list := strings.Fields(want)
	var ms []string
	for _, id := range list {
		x, err := p.st.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, x.Merge)
	}
	head, _ := r.Head(ctx)
	count := func() string {
		s, err := r.line(ctx, "count-objects")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if _, err := r.RevertTree(ctx, ms, head); err != nil {
		t.Fatal(err)
	}
	before := count()
	r.undoSteps = nil
	if _, err := r.RevertTree(ctx, ms, head); err != nil || count() != before {
		t.Errorf("%s, then %s: %v", before, count(), err)
	}
}

// A person had git remove what nothing names, and with it what a look had kept: the next look
// makes it again.
func TestALookAfterAPrune(t *testing.T) {
	const f = "units/a/a.st"
	r, _ := newRepo(t, map[string]string{f: "a1\n"})
	m1 := landed(t, r, id1, map[string]string{f: "a2\n"})
	m2 := landed(t, r, id2, map[string]string{f: "a3\n"})
	m3 := landed(t, r, id3, map[string]string{f: "a4\n"})
	l := []string{m3, m2, m1}
	first, err := r.RevertTree(ctx, l, m3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.run(ctx, nil, nil, "gc", "--prune=now", "--quiet"); err != nil {
		t.Fatal(err)
	}
	if again, err := r.RevertTree(ctx, l, m3); err != nil || again.Tree != first.Tree {
		t.Errorf("%+v %v", again, err)
	}
}

// A revert of an older change in the same file stays: nobody has to have that change back.
func TestARevertOfAnOlderChangeIsNotOffered(t *testing.T) {
	const f = "units/a/a.st"
	lines := func(l ...string) string { return strings.Join(l, "\n\n\n\n\n\n") + "\n" }
	r, _ := newRepo(t, map[string]string{f: lines("one", "two", "three")})
	p := newUndoer(t, r)
	p.applied(id1, map[string]string{f: lines("ONE", "two", "three")})
	p.applied(id2, map[string]string{f: lines("ONE", "two", "THREE")})
	p.reverted(id3, id1)
	if u := p.undo(id2); u.Unsure || !u.Clean || len(u.Same) != 0 || len(u.Together) != 0 || len(u.Later) != 1 {
		t.Errorf("%+v", u)
	}
	p.applied(id4, map[string]string{f: lines("one", "TWO", "THREE")})
	if u := p.undo(id2); u.Unsure || together(u) != id4+" "+id2 || len(u.Back) != 0 {
		t.Errorf("with a change after it: %+v", u)
	}
}

// reverted has a revert of the request of on main and on the plant.
func (p *undoer) reverted(id, of string) {
	p.t.Helper()
	head, _ := p.r.Head(ctx)
	x, err := p.st.Get(of)
	if err != nil {
		p.t.Fatal(err)
	}
	rp, err := p.r.Revert(ctx, id, []string{x.Merge}, head)
	if err != nil || rp.Conflict != "" {
		p.t.Fatalf("%+v %v", rp, err)
	}
	m, err := p.r.Merge(ctx, builder.MergeSpec{ID: id, Onto: head, Commit: rp.Commit, Tree: rp.Tree, Record: []byte("rec\n"),
		Message: "m", Trailers: [][2]string{{"Reef-Request", id}, {"Reef-Approved-By", "admin"}}})
	if err != nil {
		p.t.Fatal(err)
	}
	q := store.Request{ID: id, Title: id, State: store.Applied, Base: head, Merge: m, RevertOf: store.Reverts(of), Rounds: []store.Round{{N: 1, Commit: rp.Commit}}}
	q.Normalize()
	data, _ := json.Marshal(q)
	if err := os.WriteFile(filepath.Join(p.dir, id+".json"), data, 0o600); err != nil {
		p.t.Fatal(err)
	}
}
