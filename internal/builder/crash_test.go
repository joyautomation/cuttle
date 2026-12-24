package builder

import (
	"context"
	"errors"
	"maps"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/store"
)

// frail is a host whose lift isn't healthy on a commit with a sick program. As on the real
// host, no unit takes a program while it runs.
type frail struct {
	*units
	dies bool // Cuttle ends the first time that it finds the lift sick
}

func (f *frail) Activate(context.Context, string, string) error { return reconcile.ErrNotActivatable }
func (f *frail) Health(_ context.Context, unit string) error {
	f.ws.mu.Lock()
	sick := unit == "lift" && strings.Contains(f.ws.commits[f.runs[unit]].files["units/lift/programs/main.st"], "sick")
	f.ws.mu.Unlock()
	if sick && f.dies {
		runtime.Goexit() // nothing after this line runs, as after a kill: no roll-back, no result
	}
	if sick {
		return errors.New("no scans")
	}
	return nil
}

// Cuttle dies while it waits for a changed unit to become healthy, and the unit never does.
// The next start puts the unit back on what it ran before, as Cuttle would have done.
func TestADeathInTheHealthWaitLeavesNoUnitDown(t *testing.T) {
	for name, dies := range map[string]bool{"control: Cuttle lives": false, "Cuttle dies": true} {
		t.Run(name, func(t *testing.T) {
			e := orderSetup(t)
			last := "" // instance.Instance notes this one after an apply that is OK everywhere
			serve := func(dies bool) *frail {
				h := &frail{&units{runs: map[string]string{}, ws: e.ws, got: map[string][]string{}}, dies}
				rec := &reconcile.Reconciler{Host: h, Instance: "dev-1", HealthWait: time.Millisecond,
					Changes: func(context.Context, string, string) (map[string][]string, error) { return nil, errors.New("not asked") }}
				e.b.Runs = rec.Runs
				e.b.Applier = applyFunc(func(q contract.ApplyRequest) (contract.ApplyResult, error) {
					res, err := rec.Apply(e.ctx, q)
					if err == nil && res.OK {
						last = q.Commit
					}
					return res, err
				})
				return h
			}
			start := func() StartPlan {
				head, err := e.ws.Head(e.ctx)
				e.ok(err)
				p, err := Start{Head: head, Last: last, List: e.st.List, Merges: func() ([]Merge, error) { return e.ws.Merges(e.ctx, "") },
					Holds: e.ws.holds, Wants: func(string, string) bool { return true }, Logf: t.Logf}.Plan(e.ctx)
				e.ok(err)
				res, err := e.b.Applier.Apply(e.ctx, p.Request())
				e.ok(err)
				e.b.Logf = t.Logf
				e.b.Started(p, res)
				return p
			}

			h := serve(dies)
			start()
			good := e.get(e.onPlant(lift("good"))).Merge
			if !maps.Equal(h.runs, map[string]string{"lift": good, "tank": good}) || last != good {
				t.Fatalf("before the change: %v, last %q", h.runs, last)
			}
			sick := e.inReview(lift("sick"))
			e.ok(e.approve(sick))
			ended := make(chan struct{})
			go func() { defer close(ended); e.b.Step(e.ctx) }()
			<-ended
			r := e.get(sick)
			if dies {
				if r.State != store.Applying || r.Apply != nil || h.runs["lift"] != r.Merge {
					t.Fatalf("it died in the health wait: %s, %+v, runs %v", r.State, r.Apply, h.runs)
				}
			} else if r.State != store.ApplyFailed || h.runs["lift"] != good {
				t.Fatalf("it put the lift back: %s, runs %v", r.State, h.runs)
			}

			for _, when := range []string{"the next start", "the start after that"} {
				h = serve(false)
				p := start()
				t.Logf("%s: on %s, back %v; runs %v", when, p.Commit, p.Back, h.runs)
				if h.runs["lift"] != good {
					t.Errorf("%s: the lift runs %q, want %s", when, h.runs["lift"], good)
				}
				e.ok(e.b.Recover(e.ctx))
				for i := 0; i < 5 && !e.get(sick).State.Terminal(); i++ {
					e.one()
				}
				r = e.want(sick, store.ApplyFailed)
				t.Logf("%s: the request's result: %+v", when, r.Apply)
				if h.runs["lift"] != good {
					t.Errorf("%s, after the change's own apply: the lift runs %q, want %s", when, h.runs["lift"], good)
				}
			}
		})
	}
}
