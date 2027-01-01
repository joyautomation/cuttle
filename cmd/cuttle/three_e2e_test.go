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

// Three built Cuttles: the builder a, and b and c, which follow it. A change of both their units runs on b first, and
// goes on to c after a kill of the builder in between. The next one b refuses, so c never gets it. Its revert is
// approved, and b, which was told of the bad change, and c end on the revert.
func TestAChangeGoesFromOneInstanceToTheNext(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPairOf(t, threeSystem, []string{"well", "tank"}, "--runner-addr", addr)
	jar, _ := cookiejar.New(nil)
	q := *p
	q.name, q.unit, q.state, q.jar = "c", "tank", filepath.Join(p.tmp, "c-state"), jar
	var pages []*client
	for _, x := range []*pair{p, &q} {
		x.reports(addr)
		x.add(true, x.name, x.name+".join")
		x.join()
		if x == &q {
			x.staysWell() // so that it is b that stops the second change, and not c by itself
		}
		_, c := x.follow()
		pages = append(pages, c)
	}
	onB, onC := func() int { return p.edits(pages[0]) }, func() int { return q.edits(pages[1]) }
	waitFor(t, "both to run what is signed first", 60*time.Second, func() bool { return onB() == 0 && onC() == 0 })

	restart := func(window string) *client {
		t.Helper()
		syscall.Kill(-p.builder.cmd.Process.Pid, syscall.SIGKILL)
		<-p.builder.done
		p.session = nil
		p.env = []string{"CUTTLE_TEST_ROLLOUT_TIMES=window=" + window + ",least=1s,grace=40s,look=200ms"}
		p.startBuilder()
		return p.login(p.origin, p.frontToken)
	}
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
	st, out := a.do("POST", "/_cuttle/api/requests/"+bad+"/revert", "application/json", strings.NewReader("{}"))
	var made api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(out, &made) != nil {
		t.Fatalf("revert: %d %s", st, out)
	}
	p.approveID(a, made.ID)
	waitFor(t, "the revert to be everywhere", 2*time.Minute, func() bool {
		if onC() == 2 {
			t.Fatal("c runs the bad change")
		}
		o := a.detail(made.ID).Rollout
		return o != nil && !o.Open()
	})
	if o := a.detail(made.ID).Rollout; o.End != store.RolloutDone || !slices.Equal(o.Has, []string{"a", "b", "c"}) {
		t.Errorf("the revert: %+v", o)
	}
	if o := a.detail(bad).Rollout; o.End != store.RolloutReverted {
		t.Errorf("the bad change: %+v", o)
	}
	if b, c := onB(), onC(); b != 1 || c != 1 {
		t.Errorf("b has %d edits and c %d", b, c)
	}
}
