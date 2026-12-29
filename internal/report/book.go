package report

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/runnerapi"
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
	// Known says whether the instance has a token.
	Known func(instance string) bool
	Logf  func(format string, a ...any)

	path string
	now  func() time.Time

	mu    sync.Mutex
	last  map[string]entry
	tried map[string]time.Time // when each token's last call came
	told  map[string]time.Time // when a refusal of an instance's was logged last

	saving sync.Mutex
}

// entry is the last good report of one instance.
type entry struct {
	Report Report    `json:"report"`
	At     time.Time `json:"at"`

	fresh bool      // taken since this Cuttle started, so At can be compared with now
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
	if err != nil || in.V != Form {
		b.Logf("WARNING: %s can't be used, so no instance counts as heard until it reports again: %v", b.path, err)
		return
	}
	if in.Instances != nil {
		b.last = in.Instances
	}
}

// Take takes a report that came with the token of the instance from.
func (b *Book) Take(ctx context.Context, from string, body io.Reader) error {
	err := b.take(ctx, from, body)
	var no *Refusal
	if errors.As(err, &no) && no.Status != http.StatusTooManyRequests {
		b.tell(from, no.Why)
	}
	return err
}

// tell logs a refusal, at most once a minute for each instance.
func (b *Book) tell(from, why string) {
	b.mu.Lock()
	now := b.now()
	was, ok := b.told[from]
	quiet := ok && now.Sub(was) < time.Minute
	if !quiet {
		b.told[from] = now
	}
	b.mu.Unlock()
	if !quiet {
		b.Logf("a report of %s is refused: %s", from, why)
	}
}

func (b *Book) take(ctx context.Context, from string, body io.Reader) error {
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
		return &Refusal{http.StatusUnprocessableEntity, "it is in a newer form than this Cuttle can read: update the builder"}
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
	if had && e.Report.Boot == p.Boot && p.Seq <= e.Report.Seq {
		b.mu.Unlock()
		return &Refusal{http.StatusConflict, "it is late or was here before"}
	}
	at := b.now()
	news := !had || !same(e.Report, p) || !e.fresh
	due := news || at.Sub(e.saved) >= saveEvery || at.Before(e.saved)
	b.last[from] = entry{Report: p, At: at, fresh: true, saved: e.saved}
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
		b.Logf("what the instances reported can't be saved: %v", err)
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

// News is each instance beside what was signed for it, by name. None when nothing is signed.
func (b *Book) News(ctx context.Context) []api.ReportedInstance {
	sg, err := b.Signed(ctx)
	if err != nil {
		return nil
	}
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
		e, had := last[n]
		r := api.ReportedInstance{Name: n, Heard: api.HeardNever, Out: !named, Newest: sg.Number, Newer: e.newer, Units: []api.ReportedUnit{}}
		if had && e.Report.V != 0 {
			r.Heard, r.Number, r.State, r.Cuttle, r.Naut = api.HeardOnce, e.Report.Obeys.Number, e.Report.State, e.Report.Cuttle, e.Report.Naut
			if at := e.At.Round(0).UTC().Truncate(time.Second); !at.After(now) {
				r.At = &at
			}
			if e.fresh && gap(now, e.At) < silentAfter {
				r.Heard = api.HeardNow
			}
			r.Units = b.units(ctx, n, commit, sg, e.Report.Units)
		}
		out = append(out, r)
	}
	return out
}

// units puts what the instance name says of its units beside the version that was signed for
// it. A unit is only ever shown as that instance's, whoever's it is.
func (b *Book) units(ctx context.Context, name, commit string, sg Signed, said []Unit) []api.ReportedUnit {
	at := commit
	if at == "" { // it is out: the version that the others run says whose a unit is
		at = sg.Commits[sg.Builder]
	}
	homes, err := b.Homes(ctx, at)
	if err != nil {
		b.tell(name, "the units of the version "+at+" can't be read: "+err.Error())
		return []api.ReportedUnit{}
	}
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
	slices.SortFunc(out, func(a, b api.ReportedUnit) int { return strings.Compare(a.Unit, b.Unit) })
	return out
}
