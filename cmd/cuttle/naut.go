package main

import (
	"fmt"
	"os"
	"sync"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/gate"
)

// nautWatch keeps the units on the naut that the checks use: the file that --naut led to when
// serve started. It only chooses and tells. It never keeps a unit from starting.
type nautWatch struct {
	flag   string // --naut as given
	checks string // the file it led to at the start, resolved
	start  gate.Seen
	logf   func(format string, a ...any)

	mu   sync.Mutex
	ran  bool   // a unit was started from another file than the checks looked at
	said string // the last line logged, so that each is logged once
}

func newNautWatch(flag, checks string, logf func(string, ...any)) *nautWatch {
	return &nautWatch{flag: flag, checks: checks, start: gate.See(checks), logf: logf}
}

// pick is serve.NautHost.Pick: the checks' file, and what --naut leads to now when that file
// is gone, can't be executed or just failed to. A relative --naut is looked up from serve's
// own folder, as at the start, not from the unit's.
func (w *nautWatch) pick(failed string) string {
	p := w.choose(failed)
	if !w.start.Same(gate.See(p)) {
		w.mu.Lock()
		w.ran = true
		w.mu.Unlock()
	}
	w.moved()
	return p
}

func (w *nautWatch) choose(failed string) string {
	if fi, err := os.Stat(w.checks); failed != w.checks && err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
		return w.checks
	}
	if now, err := realPath(w.flag); err == nil {
		return now
	}
	return w.checks // there is nothing else; the supervisor tries again
}

// moved says how the naut differs from the one at the start: "" for not at all.
func (w *nautWatch) moved() string {
	units := w.choose("")
	now, err := realPath(w.flag)
	if err != nil {
		now = "nothing that can be run"
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	kind, line := "", ""
	switch {
	case w.ran || !w.start.Same(gate.See(units)):
		kind = api.NautChanged
		line = fmt.Sprintf("the naut that was checked when Cuttle started, %s, is gone or was replaced, or a unit couldn't be started from it. A unit that starts now runs %s, which those checks may not have looked at.", w.checks, units)
	case err != nil || !w.start.Same(gate.See(now)):
		kind = api.NautRepointed
		line = fmt.Sprintf("--naut no longer leads to %s, but to %s. Units and checks go on with the old one.", w.checks, now)
	}
	if line != "" && line != w.said {
		w.logf("cuttle serve: WARNING: %s What to do: restart cuttle serve, which restarts the units too. Until then, failed checks can't be approved.", line)
	}
	w.said = line
	return kind
}
