package builder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
)

// twinEnv is valuesEnv, whose request has a twin; a new start for values waits for nothing but the loop.
func twinEnv(t *testing.T) (e *env, s *Service, id string, put func(string)) {
	t.Helper()
	e, s, id, put = valuesEnv(t)
	e.b.twinWait = 0
	e.says("LevelSP/init", "50", "LevelSP/max", "100")
	if e.twins.started[id] != 1 {
		t.Fatalf("%d starts", e.twins.started[id])
	}
	return e, s, id, put
}

// says is what the twin says from here on, at a start and after a Set.
func (e *env) says(kv ...string) {
	e.twins.mu.Lock()
	defer e.twins.mu.Unlock()
	e.twins.ran = contract.TwinRan{Values: map[string]string{}}
	for i := 0; i < len(kv); i += 2 {
		e.twins.ran.Values[kv[i]] = kv[i+1]
	}
}

func (e *env) isDue(id string) bool {
	e.b.mu.Lock()
	defer e.b.mu.Unlock()
	_, due := e.b.twinDue[id]
	return due
}

func (e *env) twinState(l api.ValuesResponse, id string) string {
	if v := valueOf(l, id).Twin; v != nil {
		return v.State + v.Runs
	}
	return ""
}

func TestASetpointGoesToTheTwinThatRuns(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	commit := lastCommit(e.get(id))
	e.says("LevelSP/init", "62")
	e.twins.onSet = func() {
		if r := e.get(id); len(r.Values) != 1 {
			t.Error("the twin has it before it is saved")
		}
	}
	l := mustSet(t, e, s, id, levelSP, "62")
	if n := len(e.twins.sets); n != 1 {
		t.Fatalf("%d sets", n)
	}
	got := e.twins.sets[0]
	if len(got.Values) != 1 || got.Values[0] != (contract.TwinValue{ID: levelSP, Value: "62.0", Tag: "LevelSP", Type: "number"}) ||
		got.RequestID != id || got.Unit != "tank" || got.Commit != commit || got.Run != e.twins.specs[0].Run || got.Run == 0 {
		t.Errorf("%+v", got)
	}
	if e.twinState(l, levelSP) != "runs" || l.Twin != api.TwinRuns || e.isDue(id) {
		t.Errorf("%q %q", e.twinState(l, levelSP), l.Twin)
	}
	e.twins.onSet = nil
	e.says("LevelSP/init", "50")
	l = mustSet(t, e, s, id, levelSP, "null") // what the file says
	if got := e.twins.sets[1].Values; len(got) != 1 || got[0].Value != "50.0" || e.twinState(l, levelSP) != "" {
		t.Errorf("%+v, %q", got, e.twinState(l, levelSP))
	}
	if e.step(); e.twins.started[id] != 1 {
		t.Error("a new start")
	}
}

// What a running twin doesn't take comes with a new start, and then nothing of the call goes there before it.
func TestALimitNeedsANewStart(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	first := e.twins.ctxs[id]
	l := mustSet(t, e, s, id, levelSP, "110", levelMax, "120", high, "9s")
	if len(e.twins.sets) != 0 || l.Twin != api.TwinStarting || e.twinState(l, levelSP) != "due" || e.twinState(l, high) != "due" {
		t.Fatalf("%v, %q, %q", e.twins.sets, l.Twin, e.twinState(l, levelSP))
	}
	if first.Err() != nil || e.b.TwinLinks(id)[0].URL == "" {
		t.Error("the twin didn't run until the new start")
	}
	mustSet(t, e, s, id, levelSP, "111") // while one is due there is no other way in
	e.says("LevelSP/init", "111", "LevelSP/max", "120")
	e.step()
	if e.twins.started[id] != 2 || len(e.twins.sets) != 0 {
		t.Fatalf("%d starts, %v", e.twins.started[id], e.twins.sets)
	}
	spec, has := e.twins.specs[1], map[string]string{}
	for _, v := range spec.Values["tank"] {
		has[v.ID] = v.Value
	}
	if len(has) != 3 || has[levelSP] != "111.0" || has[levelMax] != "120" || has[high] != "9s" || spec.Run <= e.twins.specs[0].Run {
		t.Errorf("%+v", spec)
	}
	if first.Err() == nil || e.twins.ctxs[id].Err() != nil || e.twins.stopped[id] != 0 {
		t.Error("the context of the one before is open, or the new one's isn't; or it lost its place by a stop")
	}
	l = list(t, e, s, id)
	// naut says nothing of an alarm's delay, so nobody claims that it holds.
	if l.Twin != api.TwinRuns || e.twinState(l, levelSP) != "runs" || e.twinState(l, levelMax) != "runs" || e.twinState(l, high) != "unchecked" {
		t.Errorf("%q %q %q %q", l.Twin, e.twinState(l, levelSP), e.twinState(l, levelMax), e.twinState(l, high))
	}
}

// The twin doesn't take a value: one new start, and when it says another value then, that is said and starts nothing.
func TestATwinThatRunsAnotherValue(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.twins.setErr = errors.New("no")
	l := mustSet(t, e, s, id, levelSP, "62")
	if e.twinState(l, levelSP) != "due" || !e.isDue(id) {
		t.Fatalf("%q", e.twinState(l, levelSP))
	}
	e.step()
	e.step()
	l = list(t, e, s, id)
	if e.twins.started[id] != 2 || e.twinState(l, levelSP) != "other50" {
		t.Errorf("%d starts, %q", e.twins.started[id], e.twinState(l, levelSP))
	}
	// Also of a setpoint that nobody set: a value that the unit retains wins over the file's.
	e.twins.setErr = nil
	e.says("LevelSP/init", "62", "PumpSP/init", "8")
	if l = mustSet(t, e, s, id, levelSP, "63"); e.twinState(l, pump) != "other8" || e.twinState(l, levelSP) != "other62" {
		t.Errorf("%q %q", e.twinState(l, pump), e.twinState(l, levelSP))
	}
	e.says()
	if l = mustSet(t, e, s, id, levelSP, "64"); e.twinState(l, levelSP) != "unchecked" || e.twinState(l, pump) != "" {
		t.Errorf("nothing read back: %q", e.twinState(l, levelSP))
	}
}

func TestValuesWithNoTwin(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.twins.setErr = contract.ErrNoTwin // it idled out
	if l := mustSet(t, e, s, id, levelSP, "62"); valueOf(l, levelSP).Set == nil || e.isDue(id) {
		t.Errorf("%+v", l)
	}
	e.b.stopTwin(id)
	n := len(e.twins.sets)
	if l := mustSet(t, e, s, id, levelSP, "63", high, "7s"); l.Twin != api.TwinNone || e.twinState(l, levelSP) != "" || len(e.twins.sets) != n || e.isDue(id) {
		t.Errorf("%q, %v", l.Twin, e.twins.sets)
	}
}

// A value that is set while the twin starts anew isn't in what it starts with: it gets it afterwards.
func TestAValueDuringANewStart(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	mustSet(t, e, s, id, high, "9s")
	e.twins.mu.Lock()
	e.twins.entered, e.twins.release = make(chan string, 1), make(chan struct{})
	e.twins.mu.Unlock()
	done := make(chan struct{})
	go func() { e.b.Step(e.ctx); close(done) }() //nolint:errcheck // what it did is looked at
	<-e.twins.entered
	l := mustSet(t, e, s, id, levelSP, "62")
	if l.Twin != api.TwinStarting || e.b.TwinLinks(id)[0].URL != "" {
		t.Errorf("%q %+v", l.Twin, e.b.TwinLinks(id))
	}
	if got, err := s.StartTwin(e.ctx, front, id); err != nil || !got.Starts || e.isDue(id) {
		t.Errorf("a click meanwhile: %+v %v", got, err)
	}
	close(e.twins.release)
	<-done
	if len(e.twins.specs[1].Values["tank"]) != 1 || len(e.twins.sets) != 1 || e.twins.sets[0].Values[0].Value != "62.0" || e.twins.sets[0].Run != e.twins.specs[1].Run {
		t.Errorf("%+v, %+v", e.twins.specs[1], e.twins.sets)
	}
}

func TestANewStartWaitsForTheLastValue(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.b.twinWait = time.Hour
	mustSet(t, e, s, id, high, "9s")
	e.step()
	e.b.mu.Lock()
	next := e.b.nextTwin()
	e.b.mu.Unlock()
	if e.twins.started[id] != 1 || time.Until(next) < 50*time.Minute {
		t.Errorf("%d starts, next %v", e.twins.started[id], next)
	}
}

// A revert goes before the new start, and the twin runs on until then.
func TestARevertGoesBeforeANewStart(t *testing.T) {
	e := orderSetup(t)
	target := e.onPlant(lift("new"))
	x := e.inReview(over("x"))
	e.b.twinWait = 0
	e.hasTwin(x)
	n := e.twins.started[x]
	e.b.mu.Lock()
	run := e.b.twinNow[x]
	e.b.mu.Unlock()
	e.b.twinAgain(x, run)
	rv := e.revert(target)
	e.b.startTwinOf(e.ctx, e.get(x), e.b.twinDue[x])
	if e.twins.started[x] != n || !e.isDue(x) {
		t.Fatal("it didn't wait")
	}
	e.hasTwin(x)
	e.one()
	e.ok(e.approve(rv))
	for range 5 {
		if e.twins.started[x] == n {
			e.one()
		}
	}
	e.want(rv, store.Applied)
	if e.twins.started[x] != n+1 {
		t.Errorf("%d starts after the revert", e.twins.started[x]-n)
	}
	e.hasTwin(x)
}

// A start that is cut short because the request moved on is looked at again, as the one before it is gone.
func TestANewStartThatIsCutShort(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	mustSet(t, e, s, id, high, "9s")
	e.twins.mu.Lock()
	e.twins.entered, e.twins.release = make(chan string, 1), make(chan struct{})
	e.twins.mu.Unlock()
	done := make(chan struct{})
	go func() { e.b.startDue(e.ctx, nil, true); close(done) }()
	<-e.twins.entered
	to := func(st store.State) {
		t.Helper()
		if _, err := e.st.Transition(id, st, func(x *store.Request) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	to(store.Queued)
	e.b.Wake()
	<-done
	if !e.isDue(id) {
		t.Fatal("it is lost")
	}
	e.twins.mu.Lock()
	e.twins.entered = nil
	e.twins.mu.Unlock()
	if !e.b.startDue(e.ctx, nil, true) || e.twins.started[id] != 2 || e.b.TwinLinks(id)[0].URL == "" {
		t.Errorf("no start while the agent's round waits: %d", e.twins.started[id])
	}
}

func TestAnEndedRequestGetsNoNewStart(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.b.twinWait = time.Hour
	mustSet(t, e, s, id, high, "9s")
	e.b.stopTwin(id)
	if e.isDue(id) || e.twins.stopped[id] != 1 || e.twins.ctxs[id].Err() == nil || len(e.b.TwinLinks(id)) != 0 {
		t.Errorf("due %v, %d stops", e.isDue(id), e.twins.stopped[id])
	}
}

func TestAValueThatIsntInTheTwinsFiles(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	e.twins.ran.Left = map[string]string{high: "no such thing"}
	mustSet(t, e, s, id, high, "9s")
	e.step()
	if v := valueOf(list(t, e, s, id), high).Twin; v == nil || v.State != api.TwinValueLeft || v.Why != "no such thing" {
		t.Errorf("%+v", v)
	}
}

// After an end of reef serve no twin runs, and the gate's export may be gone.
func TestAPersonStartsTheTwin(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	mustSet(t, e, s, id, levelSP, "62")
	if got, err := s.StartTwin(e.ctx, front, id); err != nil || got.Starts {
		t.Fatalf("one runs: %+v %v", got, err)
	}
	forget := func() {
		e.b.mu.Lock()
		defer e.b.mu.Unlock()
		clear(e.b.twinOf)
		clear(e.b.twinNow)
		clear(e.b.twinEnd)
	}
	forget()
	if err := os.RemoveAll(filepath.Join(e.b.State, "export")); err != nil {
		t.Fatal(err)
	}
	told := 0
	was := e.b.TwinChanged
	e.b.TwinChanged = func(id string) { told++; was(id) }
	for range 2 {
		if got, err := s.StartTwin(e.ctx, front, id); err != nil || !got.Starts {
			t.Fatalf("%+v %v", got, err)
		}
	}
	e.step()
	spec := e.twins.specs[len(e.twins.specs)-1]
	if e.twins.started[id] != 2 || spec.Commit != lastCommit(e.get(id)) || strings.Join(spec.Units, ",") != "tank" || len(spec.Values["tank"]) != 1 {
		t.Fatalf("%d starts, %+v", e.twins.started[id], spec)
	}
	if _, err := os.Stat(filepath.Join(spec.ExportDir, "units", "tank", "nautilus.yaml")); err != nil {
		t.Error(err)
	}
	if told < 2 || e.b.TwinLinks(id)[0].URL == "" {
		t.Errorf("told %d times, %+v", told, e.b.TwinLinks(id))
	}
	// One of its units ended by itself: a person can have it again.
	e.b.twinEnded(id, e.b.twinNow[id], "tank", contract.TwinNote{Text: "ended"})
	if l := list(t, e, s, id); l.Twin != api.TwinNone || e.twinState(l, levelSP) != "" {
		t.Errorf("%q", l.Twin)
	}
	if got, err := s.StartTwin(e.ctx, front, id); err != nil || !got.Starts {
		t.Fatalf("%+v %v", got, err)
	}
	if e.step(); e.twins.started[id] != 3 {
		t.Error("no start")
	}
	// It can't start, and waiting wouldn't help: the card says so, and nothing tries again by itself.
	forget()
	e.twins.err = &contract.TwinRefused{Unit: "tank", Why: "no such unit."}
	s.StartTwin(e.ctx, front, id) //nolint:errcheck // as above
	e.step()
	e.step()
	if l := e.b.TwinLinks(id); e.twins.started[id] != 4 || len(l) != 1 || l[0].Notes[0].Text != noTwin+": no such unit." {
		t.Errorf("%d starts, %+v", e.twins.started[id], l)
	}
}

func TestWhenATwinCanBeStarted(t *testing.T) {
	e, s, id, _ := twinEnv(t)
	nobody := front
	nobody.User = ""
	if _, err := s.StartTwin(e.ctx, nobody, id); code(err) != api.CodeUnauthenticated {
		t.Errorf("nobody: %v", err)
	}
	if _, err := s.StartTwin(e.ctx, front, "r-20990101-0001"); code(err) != api.CodeNotFound {
		t.Errorf("no request: %v", err)
	}
	r := e.get(id)
	for st, ok := range map[store.State]bool{store.Review: true, store.Working: true, store.Queued: true, store.Questions: true, store.Gating: false, store.Approved: false, store.Rejected: false, store.Applied: false} {
		r.State = st
		if _, err := takesTwin(r); (err == nil) != ok {
			t.Errorf("%s: %v", st, err)
		}
	}
	fresh := e.create("another", "")
	if _, err := s.StartTwin(context.Background(), front, fresh); code(err) != api.CodeWrongState {
		t.Errorf("no change yet: %v", err)
	}
}
