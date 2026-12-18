package builder

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/budget"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/treetar"
)

// testRunner plays a runner in-process for the builder's tests: it calls
// the Builder's six runnerapi.Server methods directly (the HTTP routes are
// the front's tests), runs an adapter on the round's tree, packs the tree,
// and uploads it. The real runner is internal/runner.
type testRunner struct {
	t       *testing.T
	b       *Builder
	adapter adapter.Adapter
	ledger  *budget.Ledger
	c       runnerapi.Caller
	process string
	model   string
	dir     string
	last    error // the last upload's answer, for tests that look
	// roundBudget is the runner's --round-budget-usd: an optional ceiling
	// on a round; 0 is none.
	roundBudget float64
	// leases is the take's lease shape (runnerapi.LeaseVersion, or 0 for
	// a runner from before it).
	leases int
}

const testNaut = "0.23.1-test"

func newTestRunner(t *testing.T, b *Builder, a adapter.Adapter, led *budget.Ledger) *testRunner {
	return &testRunner{t: t, b: b, adapter: a, ledger: led, model: "test-model", dir: t.TempDir(), process: strings.Repeat("ab", 16),
		c: runnerapi.Caller{TokenID: "rt-test", Name: "dev-box", Owner: "admin", Auth: runnerapi.AuthAPIKey}}
}

func (tr *testRunner) info() runnerapi.Runner {
	return runnerapi.Runner{Version: "test", Agent: tr.adapter.Name(), AgentVersion: "1", Auth: tr.c.Auth, Model: tr.model, NautVersion: testNaut}
}

// take long-polls for a lease while the test's goroutine steps the loop
// until the take is served. nil: no lease.
func (tr *testRunner) take(ctx context.Context) (*runnerapi.Lease, error) {
	wait := 2
	type res struct {
		l   *runnerapi.Lease
		err error
	}
	ch := make(chan res, 1)
	go func() {
		l, err := tr.b.Take(ctx, tr.c, runnerapi.TakeBody{WaitS: &wait, Process: tr.process, Runner: tr.info(), Leases: tr.leases})
		ch <- res{l, err}
	}()
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		tr.b.l.mu.Lock()
		n := len(tr.b.l.waiters)
		tr.b.l.mu.Unlock()
		if n > 0 {
			break
		}
		select {
		case r := <-ch:
			return r.l, r.err // refused before it waited
		default:
		}
	}
	if _, err := tr.b.Step(ctx); err != nil {
		tr.b.Logf("step: %v", err)
	}
	// Nothing taken: end the poll now.
	tr.b.l.mu.Lock()
	for _, w := range tr.b.l.waiters {
		if !w.claimed {
			w.gone = true
			close(w.done)
		}
	}
	tr.b.l.mu.Unlock()
	r := <-ch
	return r.l, r.err
}

// pending is the lease's round waiting for this runner: a gate-fix round
// (next-round) whose context.tar is ready.
func (tr *testRunner) pending() (*store.Request, bool) {
	all, _ := tr.b.Store.List()
	for _, r := range all {
		l := r.Latest()
		if r.State == store.Working && r.Lease != nil && r.Lease.Token == tr.c.TokenID && !endSaved(l) && r.Lease.ContextFetched == nil {
			if _, err := os.Stat(filepath.Join(tr.b.roundDir(r.ID, r.Lease.Round), "context.tar")); err == nil {
				return &r, true
			}
		}
	}
	return nil, false
}

// run does one round of a lease: context, the adapter, the upload.
func (tr *testRunner) run(ctx context.Context, lease string, n int) error {
	cf, err := tr.b.Context(ctx, tr.c, lease, n)
	if err != nil {
		return err
	}
	work := filepath.Join(tr.dir, fmt.Sprintf("%s-%d", lease, n))
	os.RemoveAll(work)
	err = untar(cf, work)
	cf.Close()
	if err != nil {
		return err
	}
	var job runnerapi.Job
	jb, err := os.ReadFile(filepath.Join(work, "job.json"))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(jb, &job); err != nil {
		return err
	}
	brief, _ := os.ReadFile(filepath.Join(work, "brief.md"))
	// Heartbeats while the agent runs, as the runner's own goroutine.
	stop := make(chan struct{})
	beats := make(chan struct{})
	go func() {
		defer close(beats)
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				tr.b.Heartbeat(ctx, tr.c, lease, runnerapi.HeartbeatBody{Round: n})
			}
		}
	}()
	defer func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
		<-beats
	}()
	tree := filepath.Join(work, "tree")
	os.MkdirAll(tree, 0o700)
	budgetUSD := job.BudgetLeftUSD
	if day := float64(tr.ledger.Free()) / 1e6; day < budgetUSD {
		budgetUSD = day
	}
	if tr.roundBudget > 0 && tr.roundBudget < budgetUSD {
		budgetUSD = tr.roundBudget
	}
	events := make(chan adapter.Event, 256)
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for e := range events {
			tr.b.Events(ctx, tr.c, lease, n, []runnerapi.Event{{At: e.At, Kind: e.Kind, Text: e.Text}})
		}
	}()
	res, aerr := tr.adapter.Run(ctx, adapter.Job{Dir: tree, Context: filepath.Join(work, "cuttle"), Brief: string(brief),
		Model: tr.model, BudgetUSD: budgetUSD, Timeout: tr.b.Timeout}, events)
	close(events)
	<-drained
	if ctx.Err() != nil {
		return ctx.Err() // a killed runner uploads nothing
	}
	result := runnerapi.Result{Agent: tr.adapter.Name(), AgentVersion: "1", Model: tr.model, Auth: tr.c.Auth,
		ExitCode: res.ExitCode, Turns: res.Turns, CostUSD: res.CostUSD, TimedOut: res.TimedOut, OverBudget: res.OverBudget,
		Final: res.Final, Unsent: []runnerapi.Unsent{}, Notes: []string{}}
	if aerr != nil && !res.TimedOut && !res.OverBudget {
		result.Error = runnerapi.CutText(aerr.Error(), 400)
	}
	body, err := packTree(tree, &result)
	if err != nil {
		return err
	}
	_, err = tr.b.Upload(ctx, tr.c, lease, n, runnerapi.UploadBody{R: bytes.NewReader(body)})
	tr.last = err
	var e *runnerapi.Error
	if errors.As(err, &e) && e.RoundEnded {
		return nil // the round ended without a tree: the loop takes it from here
	}
	return err
}

// untar unpacks a context.tar (Cuttle's own, so trusted here).
func untar(r io.Reader, dst string) error {
	t := tar.NewReader(r)
	for {
		h, err := t.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		p := filepath.Join(dst, filepath.FromSlash(h.Name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(h.Mode)&0o755|0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, t)
		f.Close()
		if err != nil {
			return err
		}
	}
}

// packTree is a small test packer: regular files under tree/, Skip paths
// and ELF files left out, symlinks and the rest in unsent. The real one is
// treetar.Pack (the runner's).
func packTree(dir string, res *runnerapi.Result) ([]byte, error) {
	type file struct {
		rel  string
		data []byte
		exec bool
	}
	var files []file
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if treetar.Skip(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			why := runnerapi.WhyOther
			if d.Type()&fs.ModeSymlink != 0 {
				why = runnerapi.WhySymlink
			}
			res.Unsent = append(res.Unsent, runnerapi.Unsent{Path: rel, Why: why})
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if treetar.IsELF(b) {
			return nil
		}
		fi, _ := d.Info()
		files = append(files, file{rel, b, fi.Mode()&0o100 != 0})
		return nil
	})
	if err != nil {
		return nil, err
	}
	res.Files, res.Bytes = len(files), 0
	for _, f := range files {
		res.Bytes += int64(len(f.data))
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	rb, _ := json.Marshal(res)
	tw.WriteHeader(&tar.Header{Name: treetar.ResultName, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(rb))})
	tw.Write(rb)
	for _, f := range files {
		mode := int64(0o644)
		if f.exec {
			mode = 0o755
		}
		tw.WriteHeader(&tar.Header{Name: treetar.TreeDir + "/" + f.rel, Typeflag: tar.TypeReg, Mode: mode, Size: int64(len(f.data))})
		tw.Write(f.data)
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// once does one piece of work: a loop step, else this runner's pending
// round, else a take and its round.
func (tr *testRunner) once(ctx context.Context) (bool, error) {
	did, err := tr.b.Step(ctx)
	if err != nil || did {
		return did, err
	}
	if r, ok := tr.pending(); ok {
		return true, tr.run(ctx, r.Lease.ID, r.Lease.Round)
	}
	l, err := tr.take(ctx)
	if err != nil {
		var e *runnerapi.Error
		if errors.As(err, &e) {
			return false, nil
		}
		return false, err
	}
	if l == nil {
		return false, nil
	}
	return true, tr.run(ctx, l.Lease, l.Round)
}

// upload takes a lease and runs its round to the upload, without stepping
// the loop after: the round's end is saved and the loop has yet to see it.
func (e *env) upload() {
	e.t.Helper()
	l, err := e.run.take(e.ctx)
	if err != nil || l == nil {
		e.t.Fatalf("take: %v %v", l, err)
	}
	if err := e.run.run(e.ctx, l.Lease, l.Round); err != nil {
		e.t.Fatalf("round: %v", err)
	}
	if r := e.get(l.Request); !endSaved(r.Latest()) {
		e.t.Fatalf("the round's end wasn't saved: %+v (%v)", r.Latest(), e.run.last)
	}
}

// serve plays the runner against a loop in Run: take, run the round, then
// heartbeat for a gate-fix round on the same lease, until ctx ends.
func (tr *testRunner) serve(ctx context.Context) {
	wait := 1
	for ctx.Err() == nil {
		l, err := tr.b.Take(ctx, tr.c, runnerapi.TakeBody{WaitS: &wait, Process: tr.process, Runner: tr.info()})
		if err != nil || l == nil {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		n := l.Round
		for ctx.Err() == nil {
			if err := tr.run(ctx, l.Lease, n); err != nil {
				break
			}
			next := 0
			for ctx.Err() == nil && next == 0 {
				time.Sleep(20 * time.Millisecond)
				a, err := tr.b.Heartbeat(ctx, tr.c, l.Lease, runnerapi.HeartbeatBody{Round: n})
				if err != nil || a.Status == runnerapi.StatusEnded {
					next = -1
				} else if a.Status == runnerapi.StatusNextRound {
					next = a.Round
				}
			}
			if next <= 0 {
				break
			}
			n = next
		}
	}
}
