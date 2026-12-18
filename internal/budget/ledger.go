// Package budget is the instance's daily spend ledger: one
// ledger per instance, shared by every model-proxy session, so rounds that
// run at the same time draw from one amount and can't each see all of it.
//
// The day is UTC. What is spent today is saved to a file after every
// change (written to a temp file, fsynced, renamed, the directory
// fsynced), so a restart, a crash or a resume doesn't reset it. The file
// holds spent plus the reservations in flight: a crash with a request on
// the wire leaves it counted at its whole reservation, the same as a
// response that ends without its usage.
//
// A ledger that can't be read, or whose file doesn't parse, fails closed:
// it refuses every hold with the error, and never starts from $0. The
// file is left as it is for a person to look at.
package budget

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// MinRoundMicro is the least a round may start with ($0.50): below it the
// day counts as used up, because the model proxy would refuse the first
// turn anyway (it needs the input and 4096 output tokens).
const MinRoundMicro = 500_000

// ErrExhausted is the day's budget being used up (errors.Is).
var ErrExhausted = errors.New("daily budget used up")

// ExhaustedError says so in plain words.
type ExhaustedError struct{ CapUSD float64 }

func (e *ExhaustedError) Error() string {
	return fmt.Sprintf("daily budget of $%s used; resets at 00:00 UTC", usd(e.CapUSD))
}
func (e *ExhaustedError) Is(t error) bool { return t == ErrExhausted }

func usd(v float64) string {
	if v == math.Trunc(v) {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.2f", v)
}

// brokenError is why a ledger refuses everything. Error has the detail
// (a path, an OS error) for the log; Short is what a person sees on the
// card and in GET /instance.
type brokenError struct {
	Short string
	err   error
}

func (e *brokenError) Error() string { return e.Short + ": " + e.err.Error() }
func (e *brokenError) Unwrap() error { return e.err }

// Reason is err in a few plain words for the card and the status: no path
// and no OS error (those go to the log).
func Reason(err error) string {
	var b *brokenError
	if errors.As(err, &b) {
		return b.Short
	}
	return err.Error()
}

// Ledger is the shared daily meter. Its methods are safe for concurrent
// use.
type Ledger struct {
	path string
	cap  int64 // micro-dollars a day
	now  func() time.Time

	mu      sync.Mutex
	day     string // the UTC day spent belongs to, 2006-01-02
	spent   int64  // charged today
	held    int64  // reserved and not yet charged (in memory)
	broken  error  // the file couldn't be read, parsed or written
	noWrite bool   // opened unreadable, corrupt or from the future: never written over
	changed chan struct{}
	// Logf gets the detail of what broke the ledger; default log.Printf.
	Logf func(format string, args ...any)
}

type file struct {
	Day string `json:"day"`
	// SpentMicroUSD is spent plus held at the time of the write.
	SpentMicroUSD int64 `json:"spent_micro_usd"`
}

// Open reads the ledger at path (a missing file is a day with nothing
// spent). capUSD must be above 0: there is no unlimited. now defaults to
// time.Now. A file that can't be read or parsed doesn't fail Open: the
// ledger comes back broken, and refuses every hold (Err says why).
func Open(path string, capUSD float64, now func() time.Time) (*Ledger, error) {
	if !(capUSD > 0) || math.IsInf(capUSD, 0) || capUSD > 1e6 {
		return nil, fmt.Errorf("budget: the daily budget must be above 0 dollars (and is never unlimited), got %v", capUSD)
	}
	if now == nil {
		now = time.Now
	}
	l := &Ledger{path: path, cap: micro(capUSD), now: now, changed: make(chan struct{}), Logf: log.Printf}
	l.day = dayOf(now())
	dir := filepath.Dir(path)
	if stale, _ := filepath.Glob(filepath.Join(dir, ".ledger-*")); len(stale) > 0 {
		for _, f := range stale { // a write that a crash cut off
			os.Remove(f)
		}
	}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		l.breakWith(true, "the spend ledger can't be read; no new rounds: fix the file's permissions or path, then restart Cuttle", err)
	default:
		var f file
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		switch err := dec.Decode(&f); {
		case err != nil || f.SpentMicroUSD < 0 || !validDay(f.Day) || dec.More():
			if err == nil {
				err = errors.New("not a ledger")
			}
			l.breakWith(true, "the spend ledger is corrupt; no new rounds: a person fixes or removes the file, then restarts Cuttle", fmt.Errorf("%s: %v", path, err))
		case f.Day > l.day:
			// The clock is behind the ledger: reading it as a new day
			// would forget what was spent. Never roll backwards.
			l.breakWith(true, "the clock is behind the spend ledger's day; no new rounds: set the clock right (or a person fixes the ledger file), then restart Cuttle",
				fmt.Errorf("%s: ledger day %s, clock day %s", path, f.Day, l.day))
		case f.Day == l.day:
			l.spent = f.SpentMicroUSD
		}
	}
	if l.broken == nil {
		// A test write: a ledger that can't be written fails closed now,
		// not after it has granted a hold it can't keep.
		l.mu.Lock()
		l.save()
		l.mu.Unlock()
	}
	return l, nil
}

// breakWith makes the ledger refuse everything, with a short reason for
// people and the detail for the log. noWrite: the file is a person's to
// look at and is never written over.
func (l *Ledger) breakWith(noWrite bool, short string, err error) {
	if l.broken != nil {
		return
	}
	l.broken = &brokenError{Short: short, err: err}
	l.noWrite = l.noWrite || noWrite
	if l.Logf != nil {
		l.Logf("cuttle: budget: %s: %v", short, err)
	}
}

func validDay(d string) bool {
	_, err := time.Parse("2006-01-02", d)
	return err == nil
}

func dayOf(t time.Time) string { return t.UTC().Format("2006-01-02") }

func micro(v float64) int64 { return int64(math.Ceil(v*1e6 - 1e-6)) }

// roll starts a new day when the UTC date moved. l.mu is held. In-flight
// holds stay: they settle into the new day.
func (l *Ledger) roll() {
	if d := dayOf(l.now()); d > l.day { // never backwards: a clock stepped back keeps today's spend
		l.day, l.spent = d, 0
		l.save()
		l.signal()
	}
}

func (l *Ledger) signal() {
	close(l.changed)
	l.changed = make(chan struct{})
}

// save writes the file, and breaks the ledger if it can't: spend that
// can't be kept is spend that could be lost. A ledger opened unreadable,
// corrupt or from the future never writes. l.mu is held.
func (l *Ledger) save() error {
	if l.noWrite {
		return l.broken
	}
	b, _ := json.Marshal(file{Day: l.day, SpentMicroUSD: l.spent + l.held})
	if err := writeAtomic(l.path, append(b, '\n')); err != nil {
		l.breakWith(false, "the spend ledger can't be written; no new rounds: make the state directory writable and its disk not full, then restart Cuttle", fmt.Errorf("%s: %w", l.path, err))
		return l.broken
	}
	return nil
}

// syncFile and syncDir are the two fsyncs of a write; tests see them.
var (
	syncFile = (*os.File).Sync
	syncDir  = (*os.File).Sync
)

// writeAtomic writes data to a temp file in path's directory, syncs it,
// renames it over path and syncs the directory, so a crash leaves the old
// ledger or the new one, never a torn one.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".ledger-*")
	if err != nil {
		return err
	}
	name := f.Name()
	ok := false
	defer func() {
		if !ok {
			os.Remove(name)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := syncFile(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return syncDir(d)
}

// Err is why the ledger refuses everything, or nil.
func (l *Ledger) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.broken
}

// CapMicro is the day's cap.
func (l *Ledger) CapMicro() int64 { return l.cap }

// Free is what a new hold may take now: the cap less today's spend and
// the holds in flight, never below 0. It is 0 when the ledger is broken.
func (l *Ledger) Free() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	return l.free()
}

func (l *Ledger) free() int64 {
	if l.broken != nil {
		return 0
	}
	return max(0, l.cap-l.spent-l.held)
}

// Start is what a new round may start with: Free, or an error when that
// is under MinRoundMicro (an *ExhaustedError) or the ledger is broken.
func (l *Ledger) Start() (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	if l.broken != nil {
		return 0, l.broken
	}
	f := l.free()
	if f < MinRoundMicro {
		return 0, &ExhaustedError{CapUSD: float64(l.cap) / 1e6}
	}
	return f, nil
}

// Hold reserves n micro-dollars for a request, atomically: it fails (with
// ErrExhausted, or the ledger's error) unless n fits in what is free.
func (l *Ledger) Hold(n int64) error {
	if n < 0 {
		return errors.New("budget: negative hold")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	if l.broken != nil {
		return l.broken
	}
	if n > l.free() {
		return &ExhaustedError{CapUSD: float64(l.cap) / 1e6}
	}
	l.held += n
	if err := l.save(); err != nil {
		l.held -= n // a reservation that can't be kept is not granted
		return err
	}
	return nil
}

// Settle ends a hold of held micro-dollars: charged of it becomes spend
// (charged may be above held when a response ran past its reservation),
// and the rest is credited back. Call it once per hold; it is the caller's
// job to say how much of the hold is still outstanding.
func (l *Ledger) Settle(held, charged int64) {
	l.Charge(min(held, charged), charged)
	l.Release(held - min(held, charged))
}

// Charge turns part of a hold into spend: d micro-dollars of spend, of
// which fromHold were reserved (and stop being held).
func (l *Ledger) Charge(fromHold, d int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	l.held -= fromHold
	l.spent += d
	l.save()
	l.signal()
}

// Release credits back a hold (or the rest of one) that wasn't used.
func (l *Ledger) Release(n int64) {
	if n == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	l.held -= n
	l.save()
	l.signal()
}

// InFlight is what is reserved and not yet charged.
func (l *Ledger) InFlight() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held
}

// Changed returns a channel that closes the next time the ledger's
// numbers change (a charge, a release, a new day), for a request waiting
// on other rounds' holds.
func (l *Ledger) Changed() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changed
}

// Status is the ledger as GET /instance shows it.
type Status struct {
	Day          string  `json:"day"` // UTC, 2006-01-02
	CapUSD       float64 `json:"cap_usd"`
	SpentUSD     float64 `json:"spent_usd"` // charged today, plus what is in flight
	RemainingUSD float64 `json:"remaining_usd"`
	ResetsAt     string  `json:"resets_at"` // RFC 3339, 00:00 UTC
	Exhausted    bool    `json:"exhausted"` // no new round can start
	Error        string  `json:"error,omitempty"`
}

// Status reports the day.
func (l *Ledger) Status() Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	now := l.now().UTC()
	reset := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	s := Status{Day: l.day, CapUSD: float64(l.cap) / 1e6, SpentUSD: float64(l.spent+l.held) / 1e6,
		RemainingUSD: float64(l.free()) / 1e6, ResetsAt: reset.Format(time.RFC3339),
		Exhausted: l.broken != nil || l.free() < MinRoundMicro}
	if l.broken != nil {
		s.Error = Reason(l.broken)
	}
	return s
}
