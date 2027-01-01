package follow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/serve"
)

// A naut that answers as a healthy unit does, and saves only what the test has it save.
const standIn = `#!/usr/bin/env python3
import http.server, json, os
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        body = json.dumps({"scans": 5, "programs": []} if self.path == "/api/program" else {"tags": {}}).encode()
        self.send_response(200); self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body))); self.end_headers(); self.wfile.write(body)
host, port = os.environ["NAUTILUS_ADDR"].rsplit(":", 1)
http.server.ThreadingHTTPServer((host, int(port)), H).serve_forever()
`

// realPlant is the plant of cuttle serve: the reconciler and the host of the units' controllers.
type realPlant struct {
	*serve.NautHost
	t      *testing.T
	r      *reconcile.Reconciler
	sick   string // the version that is never well
	dies   string // the one whose health wait Cuttle is killed in, having saved values
	values string // that
	last   contract.UnitApply
}

func (p *realPlant) Health(ctx context.Context, unit string) error {
	switch p.Running()[unit] {
	case p.sick:
		return errors.New("sick")
	case p.dies:
		if p.values != "" {
			p.saves(p.values)
			p.SaveRetain()
		} else {
			p.setAside()
		}
		p.Sup.StopAll()
		panic(died{"health"})
	}
	return p.NautHost.Health(ctx, unit)
}

func (p *realPlant) Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	res, err := p.r.Apply(ctx, req)
	if len(res.Units) == 1 {
		p.last = res.Units[0]
	}
	return res, err
}

// setAside waits until what the unit had saved is out of the way of a version without a place.
func (p *realPlant) setAside() {
	p.t.Helper()
	for range 5000 {
		if _, err := os.Lstat(filepath.Join(p.StateDir, "retain", "tank.json")); errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	p.t.Fatal("this shows nothing: the saved file is still there")
}

// file is the saved file of the run.
func (p *realPlant) file() string {
	p.t.Helper()
	all, _ := filepath.Glob(filepath.Join(p.StateDir, "exports", "*", "units", "tank"))
	if len(all) != 1 {
		p.t.Fatalf("the files of %d runs are there", len(all))
	}
	return filepath.Join(all[0], "retain.json")
}

func (p *realPlant) saves(b string) {
	p.t.Helper()
	if err := os.WriteFile(p.file(), []byte(b), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

// processes gives what starts a cuttle serve on the box's state, with the real reconciler and the stand-in.
func (b *box) processes(port int) func() (*Follower, *realPlant) {
	t := b.t
	t.Helper()
	bin := filepath.Join(t.TempDir(), "naut")
	if err := os.WriteFile(bin, []byte(standIn), 0o755); err != nil {
		t.Fatal(err)
	}
	pool, err := serve.NewPool(port, port+50)
	if err != nil {
		t.Fatal(err)
	}
	return func() (*Follower, *realPlant) {
		f := b.open()
		repo := f.Repo.(*repoSteps)
		sup := serve.NewSupervisor(pool)
		t.Cleanup(sup.StopAll)
		p := &realPlant{t: t, NautHost: &serve.NautHost{Naut: bin, StateDir: b.state, Export: f.Export, Changes: repo.Changes, Gaps: repo.Gaps, Sup: sup, Ctx: ctx, Repeat: true}}
		p.r = &reconcile.Reconciler{Host: p, Instance: "b", Changes: repo.Changes, HealthWait: 20 * time.Second}
		f.Plant = p
		return f, p
	}
}

// An instance that follows another keeps the hashes of the last good version and the new one alone, so it
// can't read the files of one that Cuttle was killed in. V has its own values back all the same.
func TestOwnValuesPastAVersionThatWasCutOff(t *testing.T) {
	const with, without = "name: tank\nretain: {}\n", "name: tank\n"
	const own, others = `{"tags":{"SP":71.5}}`, `{"tags":{"SP":62}}`
	for name, x := range map[string]struct{ yaml, saves string }{
		"it has a place": {with, others},
		"it has none":    {without, ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBox(t)
			process := b.processes(19700)
			v := b.version(map[string]string{"units/tank/nautilus.yaml": with})
			b.sign(nil)
			f, p := process()
			f.Start(ctx)
			if p.Running()["tank"] != v {
				t.Fatalf("runs %v: %s", p.Running(), strings.Join(b.log, "\n"))
			}
			p.saves(own)

			p.dies = b.version(map[string]string{"units/tank/nautilus.yaml": x.yaml, "units/tank/x.st": "x"})
			p.values = x.saves
			b.sign(nil)
			if !b.turn(f) {
				t.Fatal("it wasn't killed")
			}
			cut := p.dies

			sick := b.version(map[string]string{"units/tank/nautilus.yaml": with, "units/tank/x.st": "y"})
			b.sign(nil)
			f, p = process()
			p.sick, p.r.HealthWait = sick, 700*time.Millisecond
			f.Start(ctx)
			if err := f.Export(ctx, cut, t.TempDir()); err == nil {
				t.Fatal("this shows nothing: its files can be read")
			}
			got, _ := os.ReadFile(p.file())
			if !p.last.RolledBack || p.Running()["tank"] != v || string(got) != own {
				t.Errorf("%+v, undone %+v, started on %s", p.last, p.last.Undone, got)
			}
		})
	}
}

// "Go back" with the reconciler of cuttle serve: the unit goes on with the values that are saved then, a start while it
// is held has it on the older version, and after the letting go it has the newest one.
func TestGoBackWithTheRealReconciler(t *testing.T) {
	const tank = "name: tank\nretain: {}\n"
	const first, then = `{"tags":{"SP":71.5}}`, `{"tags":{"SP":62}}`
	b := newBox(t)
	process := b.processes(19760)
	f, p := process()
	on := func(when, version, values string) {
		t.Helper()
		if got := p.Running()["tank"]; got != version {
			t.Fatalf("%s: runs %q, want %q: %+v\n%s", when, got, version, p.last, strings.Join(b.log, "\n"))
		}
		if got, _ := os.ReadFile(p.file()); string(got) != values {
			t.Errorf("%s: started on %s", when, got)
		}
	}
	v1 := b.version(map[string]string{"units/tank/nautilus.yaml": tank})
	b.sign(nil)
	f.Start(ctx)
	p.saves(first)
	v2 := b.version(map[string]string{"units/tank/nautilus.yaml": tank + "# two\n"})
	b.sign(nil)
	b.turn(f)
	on("the new version", v2, first)
	p.saves(then)

	b.must(b.goBack(f, v2))
	on("gone back", v1, then)
	if !p.last.OK || p.last.Action != contract.ActionRestart {
		t.Errorf("%+v", p.last)
	}
	p.Sup.StopAll()
	f, p = process()
	f.Start(ctx)
	on("a start while it is held", v1, then)
	b.must(b.letGo(f, v2))
	on("let go", v2, then)

	// The older version isn't well any more: the unit goes on with the one that it ran.
	p.sick, p.r.HealthWait = v1, 700*time.Millisecond
	b.must(b.goBack(f, v2))
	on("it can't go back", v2, then)
	if p.last.OK || !p.last.RolledBack || f.News().Held == nil {
		t.Errorf("%+v, held: %+v", p.last, f.News().Held)
	}
}
