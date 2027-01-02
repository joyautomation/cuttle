package follow

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/system"
)

var ctx = context.Background()

const (
	sysV1 = "version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: tank, on: b}]\nroles: [{role: builder, on: a}]\n"
	unitY = "name: tank\n"
)

// box is a builder's repo, a git server and one following instance, b, with real git, real
// signatures and a real state folder. Only the units are made up.
type box struct {
	t           *testing.T
	key, other  *goahead.PrivateKey // the builder's, and one that nobody carried
	src, server string              // the builder's repo and the git server's
	repo        *gitws.Repo         // the builder's
	files       map[string]string   // the newest version
	main        string              // its commit
	last        goahead.Record      // the newest record, and its commit and hash
	lastC, prev string
	also        []goahead.PublicKey // other builders whose keys the box carries

	state string
	plant *plant
	down  bool // the git server doesn't answer
	cut   int  // so many fetches break off
	noGit int  // the read of a go-ahead, counted from now, for which git can't be run; 0 for none
	// behind is the go-ahead that the server gives, whatever it names; nil when it gives what it names.
	behind  *given
	looks   int      // so many times it was asked for one
	fetches int      // and for all that it has
	named   string   // what the server names, whatever it has; "" for what it has
	asked   []string // the versions whose system.yaml the repo gave
	exports []string // and those that were exported
	kill    string   // the step at which the process dies, "" for never
	log     []string
	argv    [][]string
	look    func(string) marker // a file system of the test's own
}

func newBox(t *testing.T) *box {
	t.Helper()
	d := t.TempDir()
	b := &box{t: t, src: filepath.Join(d, "src.git"), server: filepath.Join(d, "server.git"), state: filepath.Join(d, "state"),
		files: map[string]string{"system.yaml": sysV1, "units/tank/nautilus.yaml": unitY}}
	var err error
	if b.key, err = goahead.NewKey("a", ""); err != nil {
		t.Fatal(err)
	}
	if b.other, err = goahead.NewKey("a", b.key.System); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{b.src, b.server} {
		if err := gitws.Init(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if b.repo, err = gitws.Open(ctx, b.src, filepath.Join(d, "scratch"), nil); err != nil {
		t.Fatal(err)
	}
	b.version(nil)
	b.sign(nil)
	b.fresh()
	return b
}

// fresh is a box that has joined and never run.
func (b *box) fresh() {
	b.t.Helper()
	b.plant = &plant{b: b, runs: map[string]string{}, bad: map[string]bool{}}
	os.RemoveAll(b.state)
	os.Mkdir(b.state, 0o700)
	d := OpenDir(b.state)
	if b.look != nil {
		d.look = b.look
	}
	if _, err := d.Join(b.join(), JoinOpts{Now: time.Now()}); err != nil {
		b.t.Fatal(err)
	}
	if err := gitws.Init(ctx, OpenDir(b.state).Repo()); err != nil {
		b.t.Fatal(err)
	}
}

func (b *box) join() Join {
	return Join{System: b.key.System, Instance: "b", Builders: append([]goahead.PublicKey{b.key.Public()}, b.also...), Made: time.Now(), First: true,
		Last: Last{Term: b.last.Term, Number: b.last.Number, Hash: b.prev, Key: b.last.Key}}
}

func (b *box) git(dir string, args ...string) string {
	b.t.Helper()
	c := exec.Command("git", append([]string{"-c", "gc.auto=0", "-c", "maintenance.auto=false"}, args...)...) // or a fetch leaves git packing the repo beside the test
	c.Env = []string{"PATH=/usr/bin:/bin", "GIT_DIR=" + dir, "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
	out, err := c.CombinedOutput()
	if err != nil {
		b.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// version puts a new commit on the builder's main. A file that is "" goes.
func (b *box) version(change map[string]string) string {
	b.t.Helper()
	maps.Copy(b.files, change)
	work, index := b.t.TempDir(), filepath.Join(b.t.TempDir(), "i")
	for p, v := range b.files {
		if v == "" {
			delete(b.files, p)
			continue
		}
		p = filepath.Join(work, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(v), 0o644); err != nil {
			b.t.Fatal(err)
		}
	}
	run := func(a ...string) string {
		c := exec.Command("git", a...)
		c.Dir = work
		c.Env = []string{"PATH=/usr/bin:/bin", "GIT_DIR=" + b.src, "GIT_WORK_TREE=" + work, "GIT_INDEX_FILE=" + index, "HOME=/nonexistent",
			"GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}
		out, err := c.CombinedOutput()
		if err != nil {
			b.t.Fatalf("git %v: %v\n%s", a, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("add", "-A")
	args := []string{"commit-tree", run("write-tree"), "-m", "v"}
	if b.main != "" {
		args = append(args, "-p", b.main)
	}
	b.main = run(args...)
	run("update-ref", "refs/heads/main", b.main)
	return b.main
}

// record is the next go-ahead: every instance of the version on main runs it.
func (b *box) record() goahead.Record {
	b.t.Helper()
	sum, err := b.repo.FilesSum(ctx, b.main)
	if err != nil {
		b.t.Fatal(err)
	}
	names, err := b.repo.InstancesAt(ctx, b.main)
	if err != nil {
		b.t.Fatal(err)
	}
	r := goahead.Record{V: goahead.Format, System: b.key.System, Term: 1, Number: b.last.Number + 1, Builder: "a", Key: b.key.ID(), Prev: b.prev,
		At: time.Now().UTC().Format(time.RFC3339), Complete: true, Moves: []goahead.Move{}}
	slices.Sort(names)
	for _, n := range names {
		r.Instances = append(r.Instances, goahead.Instance{Name: n, Commit: b.main, Files: sum})
	}
	return r
}

// sign makes the next go-ahead, changed by change, and puts it on the server.
func (b *box) sign(change func(r *goahead.Record)) goahead.Record {
	b.t.Helper()
	r := b.record()
	if change != nil {
		change(&r)
	}
	rec, sig, err := b.key.Sign(r)
	if err != nil {
		b.t.Fatal(err)
	}
	c := b.put(rec, sig)
	b.last, b.lastC, b.prev = r, c, goahead.Hash(rec)
	return r
}

// put has the server's go-ahead be the two files, whatever is in them.
func (b *box) put(rec, sig []byte, parents ...string) string {
	b.t.Helper()
	if parents == nil {
		if b.lastC != "" {
			parents = append(parents, b.lastC)
		}
		parents = append(parents, b.main)
	}
	c, err := b.repo.WriteGoAhead(ctx, rec, sig, parents)
	if err != nil {
		b.t.Fatal(err)
	}
	b.serve(c)
	return c
}

func (b *box) serve(commit string) {
	b.git(b.server, "fetch", "-q", b.src, "+"+commit+":refs/reef/go")
}

type died struct{ at string }

// at is a step of the follower: the process may die there.
func (b *box) at(step string) {
	if b.kill == step {
		panic(died{step})
	}
}

// open is a new process on the box's state.
func (b *box) open() *Follower {
	b.t.Helper()
	d := OpenDir(b.state)
	d.step = func(s string) { b.at("save: " + s) }
	if b.look != nil {
		d.look = b.look
	}
	repo, err := gitws.OpenFollowing(ctx, d.Repo(), filepath.Join(b.state, "git"), nil)
	if err != nil {
		b.t.Fatal(err)
	}
	token := filepath.Join(b.t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("not-used-by-a-file-url\n"), 0o600); err != nil {
		b.t.Fatal(err)
	}
	rd, err := remote.NewReader("file://"+b.server, token, d.Repo(), filepath.Join(b.state, "remote"))
	if err != nil {
		b.t.Fatal(err)
	}
	f := &Follower{Dir: d, Server: &steps{b, rd}, Repo: &repoSteps{repo, b}, Own: repo, Plant: b.plant, Poll: time.Millisecond,
		Logf: func(s string, a ...any) { b.log = append(b.log, fmt.Sprintf(s, a...)) }}
	b.plant.export = f.Export
	b.plant.system = func(c string) (*system.System, error) {
		dir := b.t.TempDir()
		if err := f.Export(ctx, c, dir); err != nil {
			return nil, err
		}
		return system.Load(filepath.Join(dir, "system.yaml"))
	}
	if err := f.Open(); err != nil {
		b.t.Fatal(err)
	}
	return f
}

// start is a process that comes up. It gives nil when it died at b.kill.
func (b *box) start() *Follower {
	b.t.Helper()
	f := b.open()
	if b.dies(func() { f.Start(ctx) }) {
		return nil
	}
	return f
}

// turn is one more question to the server, with no wait after a failure.
func (b *box) turn(f *Follower) (died bool) {
	f.due = time.Time{}
	return b.dies(func() { f.turn(ctx) })
}

func (b *box) dies(f func()) (yes bool) {
	defer func() {
		if x := recover(); x != nil {
			if _, ok := x.(died); !ok {
				panic(x)
			}
			yes = true
			b.kill = ""
			b.plant.runs = map[string]string{} // its units end with it
		}
	}()
	f()
	return false
}

// runs fails unless the units run just that: "tank=<commit>".
func (b *box) runs(want ...string) {
	b.t.Helper()
	var got []string
	for u, c := range b.plant.runs {
		got = append(got, u+"="+c)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		b.t.Fatalf("the units run %v, want %v\n%s", got, want, strings.Join(b.log, "\n"))
	}
}

func (b *box) refused(f *Follower, words string) {
	b.t.Helper()
	if n := f.News(); !strings.Contains(n.Refused, words) || n.Refused == "" {
		b.t.Fatalf("refused: %q, want %q; trouble: %q", n.Refused, words, n.Trouble)
	}
}

func (b *box) saved() state {
	b.t.Helper()
	_, s, err := OpenDir(b.state).both()
	if err != nil {
		b.t.Fatal(err)
	}
	return s
}

var errDown = errors.New("the git server doesn't answer")

type given struct {
	commit   string
	rec, sig []byte
}

type steps struct {
	b *box
	r *remote.Reader
}

func (s *steps) Tip(ctx context.Context) (string, error) {
	s.b.at("asked")
	if s.b.down {
		return "", errDown
	}
	if s.b.named != "" {
		return s.b.named, nil
	}
	return s.r.Tip(ctx)
}

func (s *steps) Look(ctx context.Context) (string, []byte, []byte, error) {
	s.b.looks++
	if o := s.b.behind; o != nil {
		return o.commit, o.rec, o.sig, nil
	}
	c, r, g, err := s.r.Look(ctx)
	s.b.at("looked")
	return c, r, g, err
}

func (s *steps) Fetch(ctx context.Context) error {
	s.b.fetches++
	if s.b.cut > 0 {
		s.b.cut--
		return errDown
	}
	err := s.r.Fetch(ctx)
	s.b.at("fetched")
	return err
}

type repoSteps struct {
	*gitws.Repo
	b *box
}

func (r *repoSteps) ReadGoAhead(ctx context.Context, c string) (record, signature []byte, err error) {
	if r.b.noGit > 0 {
		if r.b.noGit--; r.b.noGit == 0 {
			return nil, nil, gitws.ErrNotRun
		}
	}
	return r.Repo.ReadGoAhead(ctx, c)
}

func (r *repoSteps) UnitsAt(ctx context.Context, c string) (map[string]map[string]bool, error) {
	r.b.asked = append(r.b.asked, c)
	return r.Repo.UnitsAt(ctx, c)
}

func (r *repoSteps) Export(ctx context.Context, c, dir string) error {
	r.b.exports = append(r.b.exports, c)
	return r.Repo.Export(ctx, c, dir)
}

func (r *repoSteps) KeepFetched(ctx context.Context, c string) error {
	r.b.at("checked")
	err := r.Repo.KeepFetched(ctx, c)
	r.b.at("kept")
	return err
}

// plant stands for the reconciler: it runs what system.yaml has on b, from the files that
// Export gives.
type plant struct {
	b     *box
	runs  map[string]string
	bad   map[string]bool // commits that no unit runs
	fails error           // what an apply gives in the place of a result
	full  bool            // the disk has no room, so nothing that runs is stopped
	reqs  []contract.ApplyRequest
	ended int
	// released are the units that were to be released, each time, and noCopy is why they aren't.
	released []string
	noCopy   error
	export   func(ctx context.Context, commit, dst string) error
	system   func(commit string) (*system.System, error)
}

func (p *plant) EndLeftovers(context.Context) { p.ended++ }

func (p *plant) Release(_ context.Context, u string) (reconcile.Released, error) {
	p.b.at("releasing")
	p.released = append(p.released, u)
	if p.noCopy != nil {
		return reconcile.Released{}, p.noCopy
	}
	delete(p.runs, u)
	p.b.at("released")
	return reconcile.Released{Values: goahead.NoValues}, nil
}
func (p *plant) Running() map[string]string { return maps.Clone(p.runs) }

// bring is an apply with To: it touches just those units.
func (p *plant) bring(req contract.ApplyRequest) (contract.ApplyResult, error) {
	res := contract.ApplyResult{Commit: req.Commit, OK: true}
	for _, u := range slices.Sorted(maps.Keys(req.To)) {
		x := contract.UnitApply{Unit: u, Action: contract.ActionStart, OK: !p.bad[req.To[u]], Commit: req.To[u]}
		if !x.OK {
			res.OK = false
			x.Commit = cmp.Or(p.runs[u], req.Back[u])
			x.RolledBack = x.Commit != ""
		}
		if x.Commit != "" {
			if err := p.export(ctx, x.Commit, p.b.t.TempDir()); err != nil {
				return contract.ApplyResult{}, err
			}
			p.runs[u] = x.Commit
		}
		res.Units = append(res.Units, x)
		p.b.at("applied one")
	}
	return res, nil
}

func (p *plant) Apply(_ context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	p.b.at("applying")
	p.reqs = append(p.reqs, req)
	if req.To != nil {
		return p.bring(req)
	}
	sys, err := p.system(req.Commit)
	if err = errors.Join(err, p.fails); err != nil {
		return contract.ApplyResult{}, err
	}
	res := contract.ApplyResult{Commit: req.Commit, OK: true}
	want := sys.UnitsOn("b")
	for u := range p.runs {
		if why := req.Leave[u]; why != "" && !slices.Contains(want, u) {
			res.OK = false
			res.Units = append(res.Units, contract.UnitApply{Unit: u, Action: contract.ActionStop, Untouched: true, RolledBack: true, Commit: p.runs[u], Error: why})
		} else if !slices.Contains(want, u) {
			delete(p.runs, u)
			res.Units = append(res.Units, contract.UnitApply{Unit: u, Action: contract.ActionStop, OK: true})
		}
	}
	for _, u := range want {
		x := contract.UnitApply{Unit: u, Action: contract.ActionStart, OK: true, Commit: req.Commit}
		back := req.Back[u]
		if s := req.Stay[u]; s != "" {
			x.OK, x.NotTried, x.Error, back = false, true, req.NotTried(u), s
		} else if was := cmp.Or(p.runs[u], back); p.full && was != "" && was != req.Commit {
			x.OK, x.Untouched, x.NotTried = false, p.runs[u] != "", p.runs[u] == ""
		} else if p.bad[req.Commit] {
			x.OK = false
		}
		run := req.Commit
		if !x.OK {
			res.OK = false
			if run = p.runs[u]; run == "" {
				run = back
			}
			x.Commit, x.RolledBack = run, run != ""
		}
		if run != "" {
			if err := p.export(ctx, run, p.b.t.TempDir()); err != nil {
				return contract.ApplyResult{}, err
			}
			p.runs[u] = run
		}
		res.Units = append(res.Units, x)
		p.b.at("applied one")
	}
	return res, nil
}
