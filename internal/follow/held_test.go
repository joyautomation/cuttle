package follow

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/goahead"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/system"
)

// host is what the real reconciler starts and stops: controllers that a test makes up.
type host struct {
	p     *plant
	calls []string
	sick  string // the version on which tank isn't healthy
	no    string // the unit that can't be started
}

func (h *host) System(c string) (*system.System, error) { return h.p.system(c) }
func (h *host) Running() map[string]string              { return maps.Clone(h.p.runs) }
func (h *host) Start(_ context.Context, u, c string) error {
	h.calls = append(h.calls, "start "+u)
	if u == h.no {
		return errors.New("no")
	}
	h.p.runs[u] = c
	return nil
}
func (h *host) Stop(u string) error {
	h.calls = append(h.calls, "stop "+u)
	delete(h.p.runs, u)
	return nil
}
func (h *host) Relabel(u, c string) {
	if _, ok := h.p.runs[u]; ok {
		h.p.runs[u] = c
	}
}
func (h *host) Activate(context.Context, string, string) error { return reconcile.ErrNotActivatable }
func (h *host) Health(_ context.Context, u string) error {
	if u == "tank" && h.p.runs[u] == h.sick {
		return errors.New("sick")
	}
	return nil
}

// real is the reconciler that serve has, on that host.
type real struct {
	*reconcile.Reconciler
}

func (real) EndLeftovers(context.Context) {}
func (r real) Running() map[string]string { return r.Host.Running() }

func (b *box) real(f *Follower) *host {
	h := &host{p: b.plant}
	f.Plant = real{&reconcile.Reconciler{Host: h, Instance: "b", HealthWait: 20 * time.Millisecond, Changes: b.repo.Changes}}
	return h
}

// signA signs the next go-ahead: this box, b, on main, and a on the version commit.
func (b *box) signA(commit string) {
	b.t.Helper()
	sum, err := b.repo.FilesSum(ctx, commit)
	if err != nil {
		b.t.Fatal(err)
	}
	b.sign(func(r *goahead.Record) { r.Instances[0].Commit, r.Instances[0].Files = commit, sum })
}

// did gives what was done to the units since the last call.
func (h *host) did() string {
	s := strings.Join(h.calls, ", ")
	h.calls = nil
	return s
}

const sysPump = "version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: pump, on: b}, {unit: tank, on: b}]\nroles: [{role: builder, on: a}]\n"

// two is a box with the units pump and tank on its first version.
func two(t *testing.T) (*box, *Follower, *host, string) {
	t.Helper()
	b := newBox(t)
	v1 := b.version(map[string]string{"system.yaml": sysPump, "units/pump/nautilus.yaml": "name: pump\n"})
	b.sign(nil)
	b.fresh()
	f := b.open()
	h := b.real(f)
	f.Start(ctx)
	b.runs("pump="+v1, "tank="+v1)
	h.did()
	return b, f, h, v1
}

const tankRestarts = "stop tank, start tank"

// A go-ahead that brings another box further has this one on the version that it had. Its units run on,
// also one that went back from that version.
func TestAGoAheadForAnotherBoxTouchesNoUnitHere(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]bool{"its unit took the version": false, "its unit went back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, f, h, v1 := two(t)
			v2 := b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# two\n"})
			has, first := v2, tankRestarts
			if refused {
				h.sick = v2
				has, first = v1, tankRestarts+", "+tankRestarts
			}
			b.signA(v1)
			b.turn(f)
			b.runs("pump="+v2, "tank="+has)
			if got := h.did(); got != first {
				t.Errorf("the new version: %s", got)
			}
			b.signA(v2)
			b.turn(f)
			b.runs("pump="+v2, "tank="+has)
			if got := h.did(); got != "" {
				t.Errorf("the go-ahead for a: %s", got)
			}
			if n := f.News(); n.Number != b.last.Number || n.Refused+n.Trouble != "" {
				t.Errorf("news: %+v", n)
			}
		})
	}
}

// A new commit with the same files is how a version is tried again: only the unit that went back is restarted.
func TestTheSameFilesInANewCommitAreTriedAgain(t *testing.T) {
	t.Parallel()
	for _, well := range []bool{true, false} {
		b, f, h, v1 := two(t)
		v2 := b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# two\n"})
		h.sick = v2
		b.sign(nil)
		b.turn(f)
		b.runs("pump="+v2, "tank="+v1)
		h.did()
		v3 := b.version(nil)
		has, want := v3, tankRestarts
		if !well {
			h.sick = v3
			has, want = v1, tankRestarts+", "+tankRestarts
		}
		b.sign(nil)
		b.turn(f)
		b.runs("pump="+v3, "tank="+has)
		if got := h.did(); got != want {
			t.Errorf("well %v: %s", well, got)
		}
		if _, r := f.Obeys(); well != (len(r) == 0) || !well && r["tank"] != v3 {
			t.Errorf("well %v: refused %v", well, r)
		}
	}
}

// signSame signs the next go-ahead with the same version.
func (b *box) signSame(f *Follower) {
	b.t.Helper()
	b.sign(nil)
	b.turn(f)
	if n := f.News(); n.Number != b.last.Number || n.Refused+n.Trouble != "" {
		b.t.Errorf("news: %+v", n)
	}
}

// A unit that is down is tried at each next go-ahead, also one with the same version. That touches no other
// unit, and not the one that went back from the version either.
func TestAUnitThatIsDownIsTriedAtTheNextGoAhead(t *testing.T) {
	t.Parallel()
	pumpAndTank := map[string]string{"units/tank/nautilus.yaml": unitY + "# two\n", "units/pump/nautilus.yaml": "name: pump\n# two\n"}

	t.Run("its start failed", func(t *testing.T) {
		t.Parallel()
		b, _, h, v1 := two(t)
		b.plant.runs = map[string]string{}
		f := b.open()
		h = b.real(f)
		h.no = "tank"
		f.Start(ctx)
		b.runs("pump=" + v1)
		h.did()
		b.signSame(f)
		if got := h.did(); got != "start tank" {
			t.Errorf("while it can't start: %s", got)
		}
		h.no = ""
		b.signSame(f)
		b.runs("pump="+v1, "tank="+v1)
		if got := h.did(); got != "start tank" {
			t.Errorf("then: %s", got)
		}
		b.signSame(f)
		if got := h.did(); got != "" {
			t.Errorf("all run: %s", got)
		}
	})
	t.Run("so did its way back", func(t *testing.T) {
		t.Parallel()
		b, f, h, v1 := two(t)
		v2 := b.version(pumpAndTank)
		h.no = "tank"
		b.signSame(f)
		b.runs("pump=" + v2)
		h.did()
		h.no = ""
		b.signSame(f)
		b.runs("pump="+v2, "tank="+v1) // not on the version that it was tried on
		if got := h.did(); got != "stop tank, start tank" {
			t.Errorf("%s", got)
		}
		if _, r := f.Obeys(); len(r) != 1 || r["tank"] != v2 {
			t.Errorf("refused %v", r)
		}
		b.signSame(f)
		if got := h.did(); got != "" {
			t.Errorf("all run: %s", got)
		}
	})
	t.Run("another one went back", func(t *testing.T) {
		t.Parallel()
		b, f, h, v1 := two(t)
		v2 := b.version(pumpAndTank)
		h.sick, h.no = v2, "pump"
		b.signSame(f)
		b.runs("tank=" + v1)
		h.did()
		h.sick, h.no = "", ""
		b.signSame(f)
		b.runs("pump="+v1, "tank="+v1)
		if got := h.did(); got != "stop pump, start pump" {
			t.Errorf("%s", got)
		}
		if _, r := f.Obeys(); len(r) != 2 || r["tank"] != v2 || r["pump"] != v2 {
			t.Errorf("refused %v", r)
		}
	})
	t.Run("a new one", func(t *testing.T) {
		t.Parallel()
		b := newBox(t)
		f := b.open()
		h := b.real(f)
		h.sick = b.main
		f.Start(ctx)
		b.runs()
		h.did()
		h.sick = ""
		b.signSame(f)
		b.runs("tank=" + b.main)
		if _, r := f.Obeys(); len(r) != 0 {
			t.Errorf("refused %v", r)
		}
	})
}

// Where Cuttle had no room to try the version, the unit didn't refuse it: the next go-ahead and the next
// start try it.
func TestAVersionThatWasNotTriedIsNotRefused(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c1 := b.main
	f := b.start()
	c2 := b.version(map[string]string{"units/tank/x.st": "new"})
	b.plant.full = true
	b.signSame(f)
	not := func(f *Follower) {
		t.Helper()
		b.runs("tank=" + c1)
		if u, _ := b.saved().Units["tank"]; u != (unit{Good: c1}) {
			t.Errorf("saved: %+v", u)
		}
	}
	not(f)
	b.signSame(f)
	not(f)
	b.plant.runs = map[string]string{}
	f = b.start()
	not(f)
	b.plant.full = false
	b.signSame(f)
	b.runs("tank=" + c2)
	asked := len(b.plant.reqs)
	b.signSame(f)
	if len(b.plant.reqs) != asked {
		t.Error("it runs, and was applied again")
	}
}

// Another go-ahead with the same version is no sign that the units have it.
func TestTheSameVersionAgainBeforeTheUnitsHaveIt(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start()
	b.sign(nil) // while Cuttle is down
	b.plant.runs = map[string]string{}
	f := b.start()
	b.runs("tank=" + b.main)

	c1 := b.main
	c2 := b.version(map[string]string{"units/tank/x.st": "new"})
	b.plant.fails = errors.New("no")
	b.sign(nil)
	b.turn(f)
	b.sign(nil)
	b.turn(f)
	b.runs("tank=" + c1)
	b.plant.fails = nil
	b.turn(f)
	b.runs("tank=" + c2)
}
