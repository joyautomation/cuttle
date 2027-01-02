package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/runnerapi"
)

const (
	// silentAfter is how long an instance that reports every 15 s may say nothing.
	silentAfter = time.Minute
	// often is the least time between two reports of one instance.
	often = time.Second
	// saveEvery is how often the time of a report is saved that says nothing new.
	saveEvery = time.Minute

	bookFile = "reports.json"
	maxBook  = 32 << 20
)

// Signed is the go-ahead that the git server took last.
type Signed struct {
	System  string
	Builder string
	Term    uint64
	Number  uint64
	Commits map[string]string // by instance, the builder's own too
}

// Refusal is why a report isn't taken: the answer's status, and words for the builder's log
// and the answer.
type Refusal struct {
	Status int
	Why    string
}

func (r *Refusal) Error() string { return r.Why }

// Book is the last report of each instance, on the builder. Set the fields before the first call.
type Book struct {
	// Signed gives the newest go-ahead, or an error when there is none to compare with.
	Signed func(ctx context.Context) (Signed, error)
	// Homes gives the instance that each unit is on in a version.
	Homes func(ctx context.Context, commit string) (map[string]string, error)
	// After says whether a commit is old or comes after it, with an error for one that the
	// builder's repo doesn't have.
	After func(ctx context.Context, commit, old string) (bool, error)
	// Known says whether the instance has a token.
	Known func(instance string) bool
	Logf  func(format string, a ...any)

	path string
	now  func() time.Time

	mu      sync.Mutex
	last    map[string]entry
	tried   map[string]time.Time // when each token's last call came
	told    map[string]time.Time // when each kind of line was logged last
	afterOf map[[2]string]bool   // answers of After
	known   Signed               // the last one that could be read, for when none can be

	saving sync.Mutex
}

// entry is the last good report of one instance.
type entry struct {
	Report Report    `json:"report"`
	At     time.Time `json:"at"`
	// Sender is the address that Report came from, as box-serve saw it. Zero: not known.
	Sender netip.Addr `json:"sender,omitzero"`

	// Skew is how far the instance's clock was ahead of ours then.
	Skew time.Duration `json:"skew,omitempty"`
	// High is the newest go-ahead that it said it obeys, of those that were signed.
	High Obeys `json:"high"`

	prev  run       // the run of its serve before the one of Report
	twice time.Time // when prev was heard again
	back  time.Time // when it last obeyed an older one than High

	fresh bool      // taken since this Reef started, so At can be compared with now
	saved time.Time // when it was saved, zero: not yet
	newer bool      // a report in a newer form came after it
}

type book struct {
	V         int              `json:"v"`
	Instances map[string]entry `json:"instances"`
}

// Open reads what is saved in serve's state folder. A file that can't be used is no reason not
// to start: every instance is then one that was never heard.
func (b *Book) Open(state string) {
	b.path = filepath.Join(state, bookFile)
	if b.now == nil {
		b.now = time.Now
	}
	b.last, b.tried, b.told = map[string]entry{}, map[string]time.Time{}, map[string]time.Time{}
	f, err := os.Open(b.path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var in book
	if err == nil {
		defer f.Close()
		var data []byte
		if data, err = io.ReadAll(io.LimitReader(f, maxBook)); err == nil {
			err = json.Unmarshal(data, &in)
		}
	}
	for name, e := range in.Instances {
		if err == nil && e.Report.Instance != name {
			err = errors.New("an entry has the wrong name")
		}
		if err == nil {
			err = e.Report.check()
		}
	}
	if err == nil && in.V != Form {
		err = fmt.Errorf("it has form %d, and this Reef reads %d", in.V, Form)
	}
	if err != nil {
		b.Logf("WARNING: %s can't be used, so no instance counts as heard until it reports again: %v", b.path, err)
		return
	}
	if in.Instances != nil {
		b.last = in.Instances
	}
}

// Take takes a report that came with the token of the instance from, and from the address sender, zero when that isn't
// known.
func (b *Book) Take(ctx context.Context, from string, sender netip.Addr, body io.Reader) error {
	err := b.take(ctx, from, sender, body)
	var no *Refusal
	if errors.As(err, &no) && no.Status != http.StatusTooManyRequests {
		b.tell("refused "+from, "a report of %s is refused: %s", from, no.Why)
	}
	return err
}

// tell logs a line, at most once a minute for each kind.
func (b *Book) tell(kind, format string, a ...any) {
	b.mu.Lock()
	now := b.now()
	was, ok := b.told[kind]
	quiet := ok && now.Sub(was) < time.Minute
	if !quiet {
		b.told[kind] = now
	}
	b.mu.Unlock()
	if !quiet {
		b.Logf(format, a...)
	}
}

func (b *Book) take(ctx context.Context, from string, sender netip.Addr, body io.Reader) error {
	b.mu.Lock()
	now := b.now()
	was, ok := b.tried[from]
	if ok && now.Sub(was) < often {
		b.mu.Unlock()
		return &Refusal{http.StatusTooManyRequests, "one report a second is enough"}
	}
	b.tried[from] = now
	_, before := b.last[from]
	b.mu.Unlock()

	sg, err := b.Signed(ctx)
	if err != nil {
		return err
	}
	_, named := sg.Commits[from]
	switch {
	case from == sg.Builder:
		return &Refusal{http.StatusForbidden, "it is the builder's own name"}
	case !named && !before: // one that was taken out reports until its units have stopped
		return &Refusal{http.StatusForbidden, "the newest go-ahead doesn't name this instance"}
	}
	p, err := read(body)
	switch {
	case errors.Is(err, errNewer):
		b.mu.Lock()
		e := b.last[from]
		e.newer = true
		b.last[from] = e
		b.mu.Unlock()
		return &Refusal{http.StatusUnprocessableEntity, "it is in a newer form than this Reef can read: update the builder"}
	case errors.Is(err, runnerapi.ErrBodyTooLarge):
		return &Refusal{http.StatusRequestEntityTooLarge, "it is too large"}
	case err != nil:
		return &Refusal{http.StatusBadRequest, err.Error()}
	case p.System != sg.System:
		return &Refusal{http.StatusForbidden, "it is from an instance of another system"}
	case p.Instance != from:
		return &Refusal{http.StatusForbidden, "it is from another instance than its token is for"}
	}

	b.mu.Lock()
	e, had := b.last[from]
	if had && e.late(p) {
		b.mu.Unlock()
		return &Refusal{http.StatusConflict, "it is late or was here before"}
	}
	at := b.now()
	news := !had || !same(e.Report, p) || !e.fresh || e.Sender != sender
	due := news || at.Sub(e.saved) >= saveEvery || at.Before(e.saved)
	n := e.next(p, at, sg)
	n.Sender = sender // of this report: what was known of the one before says nothing of it
	b.last[from] = n
	if !named && len(p.Units) == 0 {
		delete(b.last, from) // it is out and has stopped: nothing more to say of it
		due = true
	}
	b.mu.Unlock()
	if due {
		b.save()
	}
	return nil
}

// same says whether two reports differ only in when they were made.
func same(a, b Report) bool {
	b.Seq, b.Sent = a.Seq, a.Sent
	return reflect.DeepEqual(a, b)
}

// ErrNoneSigned is Signed's error while there is no go-ahead yet.
var ErrNoneSigned = errors.New("report: no go-ahead yet")

// UnitsOf are the units that the newest go-ahead gives an instance that follows this builder.
// An instance that it doesn't name is refused, and so is the builder's own name. With no
// go-ahead that can be read, nothing is known of any.
func (b *Book) UnitsOf(ctx context.Context, instance string) (map[string]bool, error) {
	sg, err := b.Signed(ctx)
	if errors.Is(err, ErrNoneSigned) {
		return nil, &api.Error{Code: api.CodeNoGoAhead, Message: "the builder has no go-ahead yet, so it doesn't know this instance's units"}
	}
	if err != nil {
		return nil, fmt.Errorf("the newest go-ahead can't be read: %w", err)
	}
	commit, named := sg.Commits[instance]
	if !named || instance == sg.Builder {
		return nil, &api.Error{Code: api.CodeWrongInstance, Message: "the newest go-ahead doesn't name this instance as one that follows"}
	}
	its := map[string]bool{}
	if commit == "" { // named, and nothing is signed for it yet
		return its, nil
	}
	homes, err := b.Homes(ctx, commit)
	if err != nil {
		return nil, fmt.Errorf("the units of the version %s can't be read: %w", commit, err)
	}
	for u, on := range homes {
		if on == instance {
			its[u] = true
		}
	}
	return its, nil
}

// save writes what is known now. That it fails loses only what a restart would show.
func (b *Book) save() {
	b.saving.Lock()
	defer b.saving.Unlock()
	b.mu.Lock()
	out := book{V: Form, Instances: map[string]entry{}}
	at := b.now()
	for n, e := range b.last {
		if e.Report.V == 0 {
			continue // never a report that could be read
		}
		e.saved = at
		b.last[n], out.Instances[n] = e, e
	}
	b.mu.Unlock()
	data, err := json.Marshal(out)
	if err == nil {
		err = replace(b.path, data)
	}
	if err != nil {
		b.tell("save", "what the instances reported can't be saved: %v", err)
	}
}

func replace(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-reports-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// gap is how long ago t was. The larger of what the two clocks say: a wall clock that is set
// back hides no silence, and the other one stands still while the machine sleeps.
func gap(now, t time.Time) time.Duration { return max(now.Sub(t), now.Round(0).Sub(t.Round(0))) }

// heardAt is t, a time of this run of Reef, by the wall clock as it is now: one that was set
// back since would put it in the future.
func heardAt(now, t time.Time) time.Time {
	if !t.Round(0).After(now.Round(0)) {
		return t
	}
	return now.Round(0).Add(-gap(now, t))
}

// signed is the newest go-ahead, or the last one that could be read and false.
func (b *Book) signed(ctx context.Context) (Signed, bool) {
	sg, err := b.Signed(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	if err != nil {
		return b.known, false
	}
	b.known = sg
	return sg, true
}

// News is each instance beside what was signed for it, by name. When that can't be read, it is
// what each says by itself. None while nothing was ever signed or reported.
func (b *Book) News(ctx context.Context) []api.ReportedInstance {
	sg, ok := b.signed(ctx)
	b.mu.Lock()
	now, last := b.now(), maps.Clone(b.last)
	b.mu.Unlock()
	names := slices.Collect(maps.Keys(last))
	for n := range sg.Commits {
		if n != sg.Builder && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	var out []api.ReportedInstance
	for _, n := range names {
		commit, named := sg.Commits[n]
		if n == sg.Builder || !named && !b.Known(n) {
			continue
		}
		named = named || !ok // nobody can say that it is out
		e, had := last[n]
		r := api.ReportedInstance{Name: n, Heard: api.HeardNever, Out: !named, Newest: sg.Number, Newer: e.newer, Unread: !ok, Units: []api.ReportedUnit{}}
		if had && e.Report.V != 0 {
			r.Number, r.State, r.Reef, r.Naut = e.Report.Obeys.Number, e.Report.State, e.Report.Reef, e.Report.Naut
			r.Heard, r.At = e.heard(now)
			r.Twice, r.Back, r.ClockOff = e.isTwice(now), e.isBack(now), e.clockOff()
			if h := e.Report.Held; h != nil {
				r.Held = &api.ReportedHold{By: h.By, At: h.At, Left: h.Left}
			}
			r.HoldUnread = e.Report.HoldUnread
			var homes map[string]string
			if ok {
				homes = b.homes(ctx, commit, sg)
			}
			if r.Unread = homes == nil; r.Unread {
				r.Units = alone(e.Report.Units)
			} else {
				r.Units = units(n, commit, homes, e.Report.Units)
			}
			b.unknownTo(ctx, commit, r.Units)
		}
		out = append(out, r)
	}
	return out
}

// homes gives the instance that each unit is on in commit, the version signed for an instance.
// nil: it can't be read.
func (b *Book) homes(ctx context.Context, commit string, sg Signed) map[string]string {
	if commit == "" { // it is out: the version that the others run says whose a unit is
		commit = sg.Commits[sg.Builder]
	}
	homes, err := b.Homes(ctx, commit)
	switch {
	case err != nil:
		b.tell("units", "the units of the version %s can't be read: %v", commit, err)
		return nil
	case homes == nil:
		return map[string]string{}
	}
	return homes
}

// alone is what an instance says of its units, with nothing to compare it with.
func alone(said []Unit) []api.ReportedUnit {
	out := []api.ReportedUnit{}
	for _, u := range said {
		x := api.ReportedUnit{Unit: u.Unit, Commit: u.Commit, State: api.ReportedAlone}
		switch {
		case u.Commit == "":
			x.State = api.ReportedDown
		case !u.Healthy:
			x.State = api.ReportedAloneUnhealthy
		}
		out = append(out, x)
	}
	slices.SortFunc(out, byUnit)
	return out
}

func byUnit(a, b api.ReportedUnit) int { return strings.Compare(a.Unit, b.Unit) }

// units puts what the instance name says of its units beside the version that was signed for
// it. A unit is only ever shown as that instance's, whoever's it is.
func units(name, commit string, homes map[string]string, said []Unit) []api.ReportedUnit {
	out := []api.ReportedUnit{}
	seen := map[string]bool{}
	for _, u := range said {
		seen[u.Unit] = true
		x := api.ReportedUnit{Unit: u.Unit, Commit: u.Commit}
		switch on := homes[u.Unit]; {
		case on != name || commit == "":
			if u.Commit == "" {
				continue // not its own, and it doesn't run it
			}
			x.State, x.On = api.ReportedExtra, on
		case u.Commit == "":
			x.State = api.ReportedDown
		case u.Commit == commit && u.Healthy:
			x.State = api.ReportedRuns
		case u.Commit == commit:
			x.State = api.ReportedUnhealthy
		case u.Refused == commit:
			x.State = api.ReportedRefused
		default:
			x.State = api.ReportedOther
		}
		out = append(out, x)
	}
	for u, on := range homes {
		if on == name && commit != "" && !seen[u] {
			out = append(out, api.ReportedUnit{Unit: u, State: api.ReportedDown})
		}
	}
	slices.SortFunc(out, byUnit)
	return out
}
