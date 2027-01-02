package builder

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/unitvalue"
)

// The values that a person set, in the request's twin. They are saved first, and the twin follows: a setpoint's own
// value goes to the twin as it runs, anything else has the loop start it anew. Nothing that a twin says is ever saved,
// and that it says another value starts nothing: a program can write its own setpoint.

const (
	twinWait = 1500 * time.Millisecond // from the last value that a person set to the new start
	twinTell = 30 * time.Second        // for all that one call tells a twin
)

// given is a value that a twin was given, with what the files have in its place.
type given struct {
	contract.TwinValue
	file string
}

func (k keptValue) given() given {
	g := given{contract.TwinValue{ID: k.ID, Value: k.Value}, k.in.Now}
	if k.in.Kind == "setpoint" && k.in.Key == "init" && k.in.Type != unitvalue.Time {
		g.Tag, g.Type = k.in.Name, string(k.in.Type)
	}
	return g
}

// givenOf are the values of r that hold at commit in units, by unit and ID.
func (b *Builder) givenOf(ctx context.Context, r store.Request, commit string, units []string) (map[string]map[string]given, error) {
	kept, err := b.keptAt(ctx, r, commit, units)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]given{}
	for _, k := range kept {
		if out[k.Unit] == nil {
			out[k.Unit] = map[string]given{}
		}
		out[k.Unit][k.ID] = k.given()
	}
	return out, nil
}

func twinValues(of map[string]map[string]given) map[string][]contract.TwinValue {
	out := map[string][]contract.TwinValue{}
	for u, vs := range of {
		for _, g := range vs {
			out[u] = append(out[u], g.TwinValue)
		}
	}
	return out
}

// tellTwin brings the request's twin in line with the values that its record has now. It does nothing when the twin
// has them, when none runs, or when one is about to start, which reads the record then.
func (b *Builder) tellTwin(ctx context.Context, id string) {
	defer b.tellAlone(id)()
	ctx, cancel := context.WithTimeout(ctx, b.twinTell) // from here on: who waited has all of it
	defer cancel()
	b.mu.Lock()
	run := b.twinNow[id]
	_, due := b.twinDue[id]
	failed := b.twinFail[id]
	b.mu.Unlock()
	if run == nil && (failed == "" || due) {
		return
	}
	// Read under the lock: whoever comes later reads what is newer.
	r, err := b.Store.Get(id)
	if err != nil {
		b.Logf("builder: %s: twin: %v", id, err)
		return
	}
	if run == nil {
		b.tryAgain(r, failed)
		return
	}
	if lastCommit(r) != run.spec.Commit {
		return // its gate starts one anew
	}
	if due {
		b.twinAgain(id, run)
		return
	}
	want, err := b.givenOf(ctx, r, run.spec.Commit, run.spec.Units)
	if err != nil {
		b.Logf("builder: %s: the twin isn't told of the values that a person set: %v", id, err)
		if ctx.Err() != nil { // no time was left for it: a new start reads them
			b.twinAgain(id, run)
		}
		return
	}
	for _, unit := range run.spec.Units {
		b.mu.Lock()
		has := run.with[unit]
		b.mu.Unlock()
		send, live := changed(has, want[unit])
		if len(send) == 0 && live {
			continue
		}
		if !live {
			b.twinAgain(id, run)
			return
		}
		ran, err := b.Twins.Set(ctx, contract.TwinSet{RequestID: id, Commit: run.spec.Commit, Unit: unit, Run: run.spec.Run, Values: send})
		if errors.Is(err, contract.ErrUnitEnded) {
			continue // its card says so
		}
		if errors.Is(err, contract.ErrNoTwin) {
			b.twinGone(id, run, contract.TwinNote{Text: "This twin has stopped, so it no longer answers."})
			return
		}
		if err != nil {
			b.Logf("builder: %s: the twin of %s starts anew for the values: %v", id, unit, err)
			b.twinAgain(id, run)
			return
		}
		b.mu.Lock()
		ran.Left = run.ran[unit].Left
		run.with[unit], run.ran[unit] = want[unit], ran
		b.mu.Unlock()
	}
}

// tellLock has the callers of tellTwin for one request go one at a time.
type tellLock struct {
	sync.Mutex
	n int // who has it or waits for it, under Builder.mu
}

// tellAlone waits until nobody else tells the request's twin. Each caller reads the record after that.
func (b *Builder) tellAlone(id string) (done func()) {
	b.mu.Lock()
	l := b.tellOne[id]
	if l == nil {
		l = &tellLock{}
		b.tellOne[id] = l
	}
	l.n++
	b.mu.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		b.mu.Lock()
		defer b.mu.Unlock()
		if l.n--; l.n == 0 {
			delete(b.tellOne, id)
		}
	}
}

// tryAgain has the loop start r's twin after a start of commit that failed: a value is another one since.
func (b *Builder) tryAgain(r store.Request, commit string) {
	if at, err := takesTwin(r); err != nil || at != commit {
		return
	}
	b.mu.Lock()
	_, due := b.twinDue[r.ID]
	ok := !due && b.twinNow[r.ID] == nil && b.twinFail[r.ID] == commit
	if ok {
		b.twinDue[r.ID] = dueTwin{spec: contract.TwinSpec{RequestID: r.ID, Commit: commit}, fresh: true, at: time.Now().Add(b.twinWait)}
	}
	b.mu.Unlock()
	if ok {
		b.dropMoved(r, commit)
		b.Wake()
	}
}

// changed is what a twin that has these values needs to have those of want. live is false when one of them is
// nothing that a running twin takes: then none goes there.
func changed(has, want map[string]given) (send []contract.TwinValue, live bool) {
	live = true
	add := func(v given) {
		send = append(send, v.TwinValue)
		live = live && v.Tag != ""
	}
	for id, v := range want {
		if old, ok := has[id]; !ok || old.Value != v.Value {
			add(v)
		}
	}
	for id, v := range has {
		if _, ok := want[id]; !ok { // taken back: what the file says
			v.Value = v.file
			add(v)
		}
	}
	return send, live
}

// twinAgain has the loop start run's twin anew, twinWait from now. There is one such start for a request, and a value
// that is set meanwhile puts it off.
func (b *Builder) twinAgain(id string, run *twinRun) {
	b.mu.Lock()
	ok := b.twinNow[id] == run
	if ok {
		b.twinDue[id] = dueTwin{spec: run.spec, again: true, at: time.Now().Add(b.twinWait)}
	}
	b.mu.Unlock()
	if ok {
		b.Wake()
	}
}

// nextTwin is when the next start that waits for its time is due, zero for none. b.mu is held.
func (b *Builder) nextTwin() (next time.Time) {
	if b.twinsAt.After(time.Now()) {
		next = b.twinsAt
	}
	for _, d := range b.twinDue {
		if d.at.After(time.Now()) && (next.IsZero() || d.at.Before(next)) {
			next = d.at
		}
	}
	return next
}

// takesTwin says whether r is at a place where a person can have its twin started, or have it start with other values.
func takesTwin(r store.Request) (commit string, err error) {
	if commit, err = valuesOn(r); err == nil && r.State == store.Gating {
		err = &store.WrongStateError{State: r.Shown(), Why: "its checks run, and a twin starts after them"}
	}
	return commit, err
}

// twinExport is where freshSpec has the change's files.
func (b *Builder) twinExport(id string) string {
	return filepath.Join(b.State, "export", id, "twin")
}

// freshSpec is the twin of r's newest commit, from an export of its own: that of the gate may be gone.
func (b *Builder) freshSpec(ctx context.Context, r store.Request) (contract.TwinSpec, error) {
	commit := lastCommit(r)
	base := r.Base
	if r.ConflictBase != "" {
		base = r.ConflictBase // as in valueUnits
	}
	files, err := b.diffSince(ctx, base, commit)
	if err != nil {
		return contract.TwinSpec{}, err
	}
	dir := b.twinExport(r.ID)
	if err := errors.Join(os.RemoveAll(dir), os.MkdirAll(dir, 0o700)); err != nil {
		return contract.TwinSpec{}, err
	}
	if err := b.WS.Export(ctx, commit, dir); err != nil {
		return contract.TwinSpec{}, err
	}
	return contract.TwinSpec{RequestID: r.ID, Commit: commit, ExportDir: dir, Units: Units(pathsOf(files))}, nil
}

// StartTwin implements api.Service. The loop starts it: a revert, and what is on its way to the plant, go first.
func (s *Service) StartTwin(_ context.Context, c api.Caller, id string) (api.TwinStarts, error) {
	if err := only(c, authz.Front); err != nil {
		return api.TwinStarts{}, err
	}
	if err := person(c); err != nil {
		return api.TwinStarts{}, err
	}
	r, err := s.get(id)
	if err != nil {
		return api.TwinStarts{}, err
	}
	commit, err := takesTwin(r)
	if err != nil {
		return api.TwinStarts{}, err
	}
	if err := ownerOnly(c, &r, "starts its twin", "start its twin"); err != nil {
		return api.TwinStarts{}, err
	}
	b := s.Builder
	b.mu.Lock()
	run := b.twinNow[id]
	_, due := b.twinDue[id]
	due = due || b.twinBeing == id
	if !due && (run == nil || len(run.ended) > 0) {
		b.twinDue[id] = dueTwin{spec: contract.TwinSpec{RequestID: id, Commit: commit}, again: run != nil, fresh: true}
		due = true
	}
	b.mu.Unlock()
	if due {
		b.dropMoved(r, commit)
		b.Wake()
	}
	return api.TwinStarts{Starts: due}, nil
}

// twinView says in out what the request's twin runs with.
func (b *Builder) twinView(id string, out *api.ValuesResponse) {
	b.mu.Lock()
	defer b.mu.Unlock()
	run, due := b.twinNow[id], b.twinBeing == id
	if d, ok := b.twinDue[id]; ok {
		due = due || d.spec.Commit == out.Commit
	}
	out.Twin = api.TwinNone
	runs := run != nil && run.spec.Commit == out.Commit && slices.Contains(run.spec.Units, out.Unit)
	if _, ended := runEnded(run, out.Unit); runs && !ended {
		out.Twin = api.TwinRuns
	} else {
		runs = false
	}
	if due {
		out.Twin = api.TwinStarting
	}
	if d := b.twinDue[id]; due && !d.since.IsZero() {
		out.Twin = api.TwinWaits
	}
	if !runs {
		return
	}
	with, ran := run.with[out.Unit], run.ran[out.Unit]
	for i := range out.Values {
		v := &out.Values[i]
		want := v.Now
		if v.Set != nil {
			want = v.Set.Value
		}
		has := v.Now
		if g, ok := with[v.ID]; ok {
			has = g.Value
		}
		held, said := "", false
		if v.Kind == "setpoint" {
			held, said = ran.Values[v.Name+"/"+v.Key]
		}
		why, left := ran.Left[v.ID]
		switch {
		case !sameText(has, want) && due:
			v.Twin = &api.TwinValue{State: api.TwinValueDue}
		case left && v.Set != nil:
			v.Twin = &api.TwinValue{State: api.TwinValueLeft, Why: cutShown(why)}
		case said && !sameText(held, want):
			v.Twin = &api.TwinValue{State: api.TwinValueOther, Runs: held}
		case v.Set == nil:
		case said && sameText(has, want):
			v.Twin = &api.TwinValue{State: api.TwinValueRuns}
		default:
			v.Twin = &api.TwinValue{State: api.TwinValueUnchecked}
		}
	}
}

func runEnded(run *twinRun, unit string) (contract.TwinNote, bool) {
	if run == nil {
		return contract.TwinNote{}, false
	}
	n, ok := run.ended[unit]
	return n, ok
}

// sameText: 65 and 65.0 are the same value.
func sameText(a, b string) bool {
	if a == b {
		return true
	}
	x, errX := strconv.ParseFloat(a, 64)
	y, errY := strconv.ParseFloat(b, 64)
	return errX == nil && errY == nil && x == y
}

// againNote is the link of a twin that is being started anew.
func againNote(units []string) contract.TwinLink {
	return contract.TwinLink{Unit: unitNames(units), Notes: []contract.TwinNote{{Text: "The twin is starting."}}}
}

// failedLink is the card's link for a twin that didn't start.
func failedLink(units []string, err error) contract.TwinLink {
	var no *contract.TwinRefused
	if errors.As(err, &no) {
		return contract.TwinLink{Unit: no.Unit, Notes: []contract.TwinNote{{Text: noTwin + ": " + no.Why, Naut: no.Naut}}}
	}
	return contract.TwinLink{Unit: unitNames(units), Notes: []contract.TwinNote{{Text: noTwin + ": the log of reef serve says why."}}}
}
