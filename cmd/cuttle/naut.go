package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/gate"
)

// nautWatch keeps the units on the naut that the checks use: the file that --naut led to when
// serve started. It only chooses and tells. It never keeps a unit from starting.
//
// --naut may be on a disk that hangs. So it is compared with the start in a goroutine of its
// own, one at a time, and nobody waits for that but an approval of failed checks, and not long.
type nautWatch struct {
	flag   string // --naut as given
	checks string // the file it led to at the start, resolved
	start  gate.Seen
	logf   func(format string, a ...any)
	find   func(name string) (string, error) // realPath; a test gives one that hangs
	wait   time.Duration                     // how long Now waits

	mu      sync.Mutex
	ran     bool          // a unit was started from another file than the checks looked at
	kind    string        // what the last look found
	looking chan struct{} // closed when the look that runs now ends; nil when none runs

	said string // the last line logged, so that each is logged once; only the look uses it
}

func newNautWatch(flag, checks string, logf func(string, ...any)) *nautWatch {
	return &nautWatch{flag: flag, checks: checks, start: gate.See(checks), logf: logf, find: realPath, wait: 2 * time.Second}
}

// pick is serve.NautHost.Pick: the checks' file, and what --naut leads to now when that file
// is gone, can't be executed or just failed to. A relative --naut is looked up from serve's
// own folder, as at the start, not from the unit's.
func (w *nautWatch) pick(failed string) string {
	p := w.choose(failed)
	if p != w.checks || !w.start.Same(gate.See(p)) {
		w.mu.Lock()
		w.ran = true
		w.mu.Unlock()
	}
	w.look()
	return p
}

func (w *nautWatch) choose(failed string) string {
	if failed != w.checks && runnable(w.checks) {
		return w.checks
	}
	if now, err := w.find(w.flag); err == nil {
		return now
	}
	return w.checks // there is nothing else; the supervisor tries again
}

func runnable(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
}

// Moved says how the naut differed from the one at the start at the last look: "" for not at
// all. It waits for nothing, and has the next look made.
func (w *nautWatch) Moved() string {
	w.look()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.answer()
}

// Now is Moved from a look that began after the call. false: there was none in time.
func (w *nautWatch) Now(ctx context.Context) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, w.wait)
	defer cancel()
	done, started := w.look()
	if !started { // it may have looked before the call: the one after it
		select {
		case <-done:
			done, _ = w.look()
		case <-ctx.Done():
			return "", false
		}
	}
	select {
	case <-done:
	case <-ctx.Done():
		return "", false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.answer(), true
}

// answer is called with mu held.
func (w *nautWatch) answer() string {
	if w.ran {
		return api.NautChanged
	}
	return w.kind
}

// look starts a comparison, unless one runs: done is closed when it ends.
func (w *nautWatch) look() (done chan struct{}, started bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.looking != nil {
		return w.looking, false
	}
	done = make(chan struct{})
	w.looking = done
	go func() {
		w.compare()
		w.mu.Lock()
		w.looking = nil
		w.mu.Unlock()
		close(done)
	}()
	return done, true
}

func (w *nautWatch) compare() {
	units := w.choose("")
	now, err := w.find(w.flag)
	if err != nil {
		now = "nothing that can be run"
	}
	repointed := err != nil || !w.start.Same(gate.See(now))
	same, kept, some := w.start.Same(gate.See(units)), runnable(w.checks), runnable(units)

	w.mu.Lock()
	kind, line := "", ""
	switch {
	case w.ran || !kept || !same:
		kind = api.NautChanged
		line = fmt.Sprintf("the naut that was checked when Cuttle started, %s, is gone, was replaced or can't be run, or a unit couldn't be started from it.", w.checks)
		todo := "restart cuttle serve"
		switch {
		case !some:
			line += " There is no naut to start a unit from."
			todo = "make --naut lead to a file that can be run, then restart cuttle serve"
		case units == w.checks && same:
			line += " A unit was started from another file, which those checks may not have looked at."
		default:
			line += fmt.Sprintf(" A unit that starts now runs %s, which those checks may not have looked at.", units)
		}
		line += " What to do: " + todo + ", which restarts the units too."
	case repointed:
		kind = api.NautRepointed
		line = fmt.Sprintf("--naut no longer leads to %s, but to %s. Units and checks go on with the old one. What to do: restart cuttle serve, which restarts the units too.", w.checks, now)
	}
	w.kind = kind
	w.mu.Unlock()
	if line != "" && line != w.said {
		w.logf("cuttle serve: WARNING: %s Until then, failed checks can't be approved.", line)
	}
	w.said = line
}
