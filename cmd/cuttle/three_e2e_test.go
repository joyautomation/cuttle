package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
	"github.com/joyautomation/cuttle/internal/store"
)

const threeSystem = "version: 1\ninstances: [{name: a}, {name: b}, {name: c}]\n" +
	"assign: [{unit: lift, on: a}, {unit: well, on: b}, {unit: tank, on: c}]\nroles: [{role: builder, on: a}]\n"

// trio is three built Cuttles: the builder a, and b (well) and c (tank), which follow it and run what is signed first.
type trio struct {
	*pair    // a and b
	c        *pair
	onB, onC func() int // the edits that each runs
	bProc    *proc
	restart  func(window string) *client // kills the builder, and starts it with that window
}

func newTrio(t *testing.T, bStaysWell bool) *trio {
	t.Helper()
	return newTrioOf(t, threeSystem, []string{"well", "tank"}, bStaysWell)
}

// newTrioOf is newTrio with that system, whose agent edits all of these units.
func newTrioOf(t *testing.T, system string, units []string, bStaysWell bool) *trio {
	t.Helper()
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPairOf(t, system, units, "--runner-addr", addr)
	jar, _ := cookiejar.New(nil)
	q := *p
	q.name, q.unit, q.state, q.jar = "c", "tank", filepath.Join(p.tmp, "c-state"), jar
	w := &trio{pair: p, c: &q}
	var pages []*client
	for _, x := range []*pair{p, &q} {
		x.reports(addr)
		x.add(true, x.name, x.name+".join")
		x.join()
		if x == &q || bStaysWell {
			x.staysWell() // c always, so that it is b that stops a second change
		}
		f, c := x.follow()
		if x == p {
			w.bProc = f
		}
		pages = append(pages, c)
	}
	w.onB, w.onC = func() int { return p.edits(pages[0]) }, func() int { return q.edits(pages[1]) }
	waitFor(t, "both to run what is signed first", 60*time.Second, func() bool { return w.onB() == 0 && w.onC() == 0 })
	w.restart = func(window string) *client {
		t.Helper()
		syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
		<-p.builder.done
		p.session = nil
		p.env = []string{"CUTTLE_TEST_ROLLOUT_TIMES=window=" + window + ",least=1s,grace=40s,look=200ms"}
		p.startBuilder()
		return p.login(p.origin, p.frontToken)
	}
	return w
}

func (w *trio) revert(c *client, id string) string {
	w.t.Helper()
	st, out := c.do("POST", "/_cuttle/api/requests/"+id+"/revert", "application/json", strings.NewReader("{}"))
	var made api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(out, &made) != nil {
		w.t.Fatalf("revert: %d %s", st, out)
	}
	w.approveID(c, made.ID)
	return made.ID
}

// A change of both their units runs on b first, and goes on to c after a kill of the builder in between. The next one b
// refuses, so c never gets it. Its revert is approved, and b, which was told of the bad change, and c end on the revert.
func TestAChangeGoesFromOneInstanceToTheNext(t *testing.T) {
	p := newTrio(t, false)
	onB, onC, restart := p.onB, p.onC, p.restart
	a := restart("10s")
	id, _ := p.approve(a)
	waitFor(t, "b to run the change", 90*time.Second, func() bool {
		if onC() == 1 {
			t.Fatal("c runs it before b")
		}
		return onB() == 1
	})
	if o := a.detail(id).Rollout; !o.Open() || slices.Contains(o.Has, "c") {
		t.Fatalf("while b is looked at: %+v", o)
	}
	// Of b's window of 10 s: c isn't told of it a moment after b runs it.
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		if o := a.detail(id).Rollout; slices.Contains(o.Has, "c") || onC() == 1 {
			t.Fatalf("c was told before b's window was over: %+v", o)
		}
	}
	a = restart("2s")
	waitFor(t, "c to run it too", 90*time.Second, func() bool { return onC() == 1 })
	waitFor(t, "its end", 60*time.Second, func() bool { o := a.detail(id).Rollout; return !o.Open() })
	if o := a.detail(id).Rollout; o.End != store.RolloutDone || len(o.Tries) != 1 || len(o.Unheard) != 0 {
		t.Errorf("%+v", o)
	}

	bad, _ := p.approve(a)
	waitFor(t, "b to refuse the second", 90*time.Second, func() bool { return a.detail(bad).Rollout.Stopped() })
	if s := a.detail(bad).Rollout.Stop; s.Box != "b" || s.Unit != "well" || s.Why != rollout.Refused {
		t.Errorf("%+v", s)
	}
	rv := p.revert(a, bad)
	waitFor(t, "the revert to be everywhere", 2*time.Minute, func() bool {
		if onC() == 2 {
			t.Fatal("c runs the bad change")
		}
		o := a.detail(rv).Rollout
		return o != nil && !o.Open()
	})
	if o := a.detail(rv).Rollout; o.End != store.RolloutDone || !slices.Equal(o.Has, []string{"a", "b", "c"}) {
		t.Errorf("the revert: %+v", o)
	}
	if o := a.detail(bad).Rollout; o.End != store.RolloutReverted {
		t.Errorf("the bad change: %+v", o)
	}
	if b, c := onB(), onC(); b != 1 || c != 1 {
		t.Errorf("b has %d edits and c %d", b, c)
	}
}

// b has its window behind it, and its machine starts again while c is looked at: that stops nothing. Then a person sees on b
// what the next change does and has it reverted while b is looked at: c never runs it, and the change stands still from the approval on.
func TestARebootAndARevertDuringAWindow(t *testing.T) {
	p := newTrio(t, true)
	a := p.restart("30s") // b has to be back and heard within c's window
	id, _ := p.approve(a)
	waitFor(t, "c to run the change", 90*time.Second, func() bool { return p.onC() == 1 })
	if o := a.detail(id).Rollout; !o.Open() {
		t.Fatalf("c has no window: %+v", o)
	}
	syscall.Kill(-p.bProc.cmd.Process.Pid, syscall.SIGKILL)
	<-p.bProc.done
	_, page := p.follow()
	p.onB = func() int { return p.edits(page) }
	waitFor(t, "b to be back", 60*time.Second, func() bool { return p.onB() == 1 })
	waitFor(t, "the end", 90*time.Second, func() bool { return !a.detail(id).Rollout.Open() || a.detail(id).Rollout.Stopped() })
	if o := a.detail(id).Rollout; o.End != store.RolloutDone || o.Stop != nil || len(o.Tries) != 1 || len(o.Unheard) != 0 {
		t.Errorf("%+v %+v", o, o.Stop)
	}

	a = p.restart("10m")
	bad, _ := p.approve(a)
	waitFor(t, "b to run the second", 90*time.Second, func() bool { return p.onB() == 2 })
	rv := p.revert(a, bad)
	if s := a.detail(bad).Rollout.Stop; s == nil || s.Why != rollout.ByHand || s.Revert != rv {
		t.Errorf("after the approval of its revert: %+v", s)
	}
	waitFor(t, "the revert to be everywhere", 2*time.Minute, func() bool {
		if p.onC() == 2 {
			t.Fatal("c runs the bad change")
		}
		o := a.detail(rv).Rollout
		return o != nil && !o.Open()
	})
	if o, h := a.detail(rv).Rollout, a.detail(bad).Rollout; o.End != store.RolloutDone || h.End != store.RolloutReverted {
		t.Errorf("the revert %+v, the change %+v", o, h)
	}
	waitFor(t, "b to run what was before", 30*time.Second, func() bool { return p.onB() == 1 && p.onC() == 1 })
}
