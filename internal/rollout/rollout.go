// Package rollout decides how a change goes from one instance to the next: whether the builder
// waits, names more instances in a go-ahead, or stops. It reads and signs nothing itself.
//
// How far a change got is what the go-ahead that landed says, never what the builder remembers.
//
// An instance's report can do two things here: let the next instance have the change, or stop it. One that
// lies can wave its own bad result through. It can't sign, bring the change to an instance out of its
// turn, or have a change count as applied.
package rollout

import (
	"maps"
	"slices"
	"time"
)

// Unwatched is how long Next may not have been asked before a window starts again: nobody
// looked at the instance in between.
const Unwatched = time.Minute

// Plan is a change on its way to the instances.
type Plan struct {
	Commit string
	// Boxes are all instances that Commit declares, in the order in which they get it.
	Boxes []Box
	// Window is how long an instance must be well with the change before the next one gets it, and
	// Grace how long it may take to become well, or be silent, before the change stops there.
	Window, Grace time.Duration
	// Least is Window for the Back ones: they go back to what they ran well before.
	Least time.Duration
}

// Box is one instance of a Plan.
type Box struct {
	Name string `json:"name"`
	// New: the version that the others come from doesn't declare it, so the first go-ahead with
	// the change names it already.
	New bool `json:"new,omitempty"`
	// Runs are its units that the change starts or alters, and Stops those that it takes away, against
	// what the instance ran, and not what was signed for it, when this try of the change began. They
	// are saved then and stay as they are: worked out again, one that has the change by now would have
	// nothing to do, and nobody would wait for it. With neither nobody does.
	Runs  []string `json:"runs,omitempty"`
	Stops []string `json:"stops,omitempty"`
	// Ran is the version that each of Runs ran before the change, where the instance itself said that the
	// unit was healthy with it. A later revert that gives it those files again goes by that.
	Ran map[string]string `json:"ran,omitempty"`
	// Back: the change is a revert, and this instance has what it takes out. These come before the others
	// (the builder's own first), and one that doesn't get well keeps none of the rest of them on the bad change. It
	// stops the change once all of them were named.
	Back bool `json:"back,omitempty"`
	// Without: a person said to go on without waiting for it.
	Without bool `json:"without,omitempty"`
	// Knows is the hold there that a person had read of when they approved the change or tried it again.
	Knows *Hold `json:"knows,omitempty"`
}

// Hold is a person's "Go back" at an instance: it stays on what it ran before Left until somebody lets go there, or
// a go-ahead has other files for it.
type Hold struct {
	By   string    `json:"by"`
	At   time.Time `json:"at"` // by the clock there
	Left string    `json:"left"`
}

// KnownHold is a hold that a card showed to the person who let a change go.
type KnownHold struct {
	Name string `json:"name"`
	Hold
}

// Is reports whether h and o are the same click.
func (h *Hold) Is(o *Hold) bool {
	return h != nil && o != nil && h.By == o.By && h.Left == o.Left && h.At.Equal(o.At)
}

func (b Box) touched() bool { return len(b.Runs)+len(b.Stops) > 0 }

// Landed is the go-ahead that the git server took last.
type Landed struct {
	Term, Number uint64
	Hash         string
	Commits      map[string]string // by instance
}

// Seen is what is known of an instance now. For the builder's own it is what its units do.
type Seen struct {
	CanReport bool      // it has a token
	Heard     bool      // lately, since this Cuttle started
	At        time.Time // of its last report, zero: none is known
	Twice     bool      // two programs report as it
	OK        bool      // it says that nothing is wrong with it
	Boot      string
	// Of the go-ahead that it obeys.
	Term, Number uint64
	Hash         string
	Units        map[string]Unit
	// Held: a person holds its units on what they ran before a version. HoldUnread: it can't read whether that is so,
	// and runs nothing new.
	Held       *Hold
	HoldUnread bool
	// Blocked is why the change may not go there as things are: HeldThere or Unread, "" for nothing. The builder
	// works it out, as it takes the files.
	Blocked Why
}

// Unit is one unit of Seen.
type Unit struct {
	Commit  string // "": it is down
	Healthy bool
	Refused string // the version that it didn't take
}

// Why is the reason for a stop.
type Why string

const (
	ByHand    Why = "by-hand"
	OwnFailed Why = "own-failed" // the builder's own units didn't take it. Next never says this
	NoToken   Why = "no-token"   // it can't report
	Silent    Why = "silent"     // it wasn't heard for Grace
	NotTaken  Why = "not-taken"  // it is heard, and didn't get to the change within Grace
	Refused   Why = "refused"    // a unit didn't take the change and went back
	Unwell    Why = "unwell"     // a unit was well with the change, and isn't any more
	WentBack  Why = "went-back"  // it had obeyed the go-ahead, and obeys another one
	Twice     Why = "twice"
	NotSigned Why = "not-signed" // its go-ahead was refused for good. Next never says this
	Disagrees Why = "disagrees"  // the go-ahead names an instance before its turn
	HeldThere Why = "held"       // a person went back there, and nobody who let the change go knew of it, or it doesn't end that
	Unread    Why = "hold-unread"
)

// Stop is where and why a change stopped. It is saved with the request before anything else is signed.
type Stop struct {
	Box  string `json:"box,omitempty"`
	Unit string `json:"unit,omitempty"`
	Why  Why    `json:"why"`
}

// CanGoOnWithout reports whether a person may have the change go on without waiting for b. Only
// one that nobody hears: what is known to be wrong is no silence. And none that loses a unit, as it
// may run that one still while the others count on its being gone.
func (s Stop) CanGoOnWithout(b Box) bool {
	return s.Box == b.Name && (s.Why == Silent || s.Why == NoToken) && len(b.Stops) == 0
}

// Do is what to do next.
type Do int

const (
	Wait  Do = iota
	Bring    // sign a go-ahead that brings Step.Boxes to the change too
	Halt     // save Step.Stop
	Done     // each instance has the change, and those that were waited for are well
)

// Step is Next's answer.
type Step struct {
	Do    Do
	Boxes []string // with Bring: those that may have it now. With Wait: those that are waited for
	Stop  Stop
	Left  time.Duration // with Wait: of the window; the whole of it while one isn't well
	// Unheard, with Done: those that have the change and that nobody hears now, so nobody knows how they do.
	Unheard []string
	// Unwell, with Done: those that a person left out, that are heard now, and that don't run the change or aren't well
	// with it. Nobody waited for them, so nothing else would say it.
	Unwell []Ill
}

// Ill is what is wrong at the end with an instance that nobody waited for.
type Ill struct {
	Name string `json:"name"`
	Unit string `json:"unit,omitempty"`
	What What   `json:"what"`
	// Runs is the version that Unit runs, with OtherVersion.
	Runs string `json:"runs,omitempty"`
}

// What is the kind of an Ill.
type What string

const (
	OtherVersion What = "other-version" // Unit runs another version than the change
	UnitDown     What = "down"          // Unit doesn't run
	UnitUnwell   What = "unwell"        // Unit runs the change and isn't healthy
	StillRuns    What = "still-runs"    // Unit runs, and the change takes it away
	InTrouble    What = "trouble"       // its units are well, and it says itself that something is wrong
)

// Watch remembers since when each instance is well. It isn't saved: after a start of the builder
// the windows of the instances that are waited for begin again. The zero value is ready.
type Watch struct {
	commit string
	asked  time.Time
	of     map[string]*watched
	down   map[string]time.Time // since when one that had its window has a unit that runs nothing
}

type watched struct {
	well    time.Time // since when, zero: it isn't
	ill     time.Time // since when it isn't well
	hash    string    // of the go-ahead that it obeyed when it was well
	boot    string
	wasWell bool
	since   time.Time // when it was first looked at, in this phase
	more    bool      // the phase: Back ones that still run the bad change were left
}

// Next says what comes next for p, whose change hasn't stopped. now has to be a time with a
// monotonic clock.
func (w *Watch) Next(now time.Time, p Plan, landed Landed, seen map[string]Seen) Step {
	if w.commit != p.Commit || now.Sub(w.asked) > Unwatched {
		w.commit, w.of, w.down = p.Commit, map[string]*watched{}, map[string]time.Time{}
	}
	w.asked = now

	has := func(b Box) bool { return landed.Commits[b.Name] == p.Commit }
	var turn []Box // those that are waited for, in order
	var all []string
	for _, b := range p.Boxes {
		all = append(all, b.Name)
		if b.touched() {
			turn = append(turn, b)
		}
	}
	// One that the change takes out has to be let go too, or the go-ahead names it for ever.
	for _, n := range slices.Sorted(maps.Keys(landed.Commits)) {
		if !slices.Contains(all, n) {
			all = append(all, n)
		}
	}
	if len(landed.Commits) == 0 { // nobody has a version to stay on
		return Step{Do: Bring, Boxes: all}
	}
	// Of the Back ones one that is blocked comes last: it keeps nobody on the bad change.
	if i := slices.IndexFunc(turn, func(b Box) bool { return b.Back }); i >= 0 {
		j := i
		for j < len(turn) && turn[j].Back {
			j++
		}
		rank := func(b Box) int {
			switch {
			case has(b):
				return 0
			case seen[b.Name].Blocked == "":
				return 1
			}
			return 2
		}
		slices.SortStableFunc(turn[i:j], func(a, b Box) int { return rank(a) - rank(b) })
	}
	next := slices.IndexFunc(turn, func(b Box) bool { return !has(b) })
	if next < 0 {
		next = len(turn)
	}
	for _, b := range turn[next:] {
		if has(b) && !b.New {
			return Step{Do: Halt, Stop: Stop{Box: b.Name, Why: Disagrees}}
		}
	}

	// The last one that got it, and the new ones around it: they had it before their turn. Those
	// before were well for their window, or the last one wouldn't have it.
	from := next
	for from > 0 {
		from--
		if !turn[from].New {
			break
		}
	}
	moreBack := next < len(turn) && turn[next].Back
	if from < next && turn[from].Back && !moreBack {
		// The last of them has it. Those that were passed on the way count again, before anybody else.
		from = slices.IndexFunc(turn, func(b Box) bool { return b.Back })
	}
	step := Step{Do: Wait}
	for _, b := range turn[from:next] {
		if b.Without {
			continue
		}
		q := p
		if b.Back {
			q.Window = p.Least
		}
		if b.Back && moreBack {
			q.Grace = p.Window
			if !seen[b.Name].Heard {
				q.Grace = p.Least
			}
		}
		left, stop := w.look(now, q, landed, b, seen[b.Name], moreBack)
		if stop != nil && b.Back && moreBack {
			continue // the next one runs the bad change still
		}
		if stop != nil {
			return Step{Do: Halt, Stop: *stop}
		}
		if left > 0 {
			step.Boxes, step.Left = append(step.Boxes, b.Name), max(step.Left, left)
		}
	}
	if len(step.Boxes) > 0 {
		return step
	}
	if !moreBack { // else the next one runs the bad change still
		for i, b := range turn {
			if !has(b) {
				continue
			}
			stop, down := against(p.Commit, landed, b, seen[b.Name], i < from && !b.Without)
			if stop != nil {
				return Step{Do: Halt, Stop: *stop}
			}
			if down == "" {
				delete(w.down, b.Name)
				continue
			}
			if w.down[b.Name].IsZero() {
				w.down[b.Name] = now
			}
			if now.Sub(w.down[b.Name]) >= p.Grace {
				return Step{Do: Halt, Stop: Stop{b.Name, down, Unwell}}
			}
			step.Boxes, step.Left = append(step.Boxes, b.Name), p.Window
		}
	}
	if len(step.Boxes) > 0 {
		return step
	}
	if next < len(turn) {
		if why := seen[turn[next].Name].Blocked; why != "" {
			return Step{Do: Halt, Stop: Stop{Box: turn[next].Name, Why: why}}
		}
	}
	switch {
	case next < len(turn) && slices.ContainsFunc(turn[next+1:], func(b Box) bool { return !has(b) }):
		return Step{Do: Bring, Boxes: []string{turn[next].Name}}
	case len(landed.Commits) != len(p.Boxes) || slices.ContainsFunc(p.Boxes, func(b Box) bool { return !has(b) }):
		// The last one that is waited for, and all that have nothing to do for it.
		return Step{Do: Bring, Boxes: all}
	}
	step = Step{Do: Done}
	for _, b := range turn {
		if s := seen[b.Name]; !s.Heard || s.Twice {
			step.Unheard = append(step.Unheard, b.Name)
		} else if x := ill(p.Commit, b, s); b.Without && x != nil {
			step.Unwell = append(step.Unwell, *x)
		}
	}
	return step
}

// against is what speaks against going on, of an instance that has the change and isn't waited for: it had its window, or it
// got the change before its turn. passed: it was well with it. One that isn't heard now says nothing. down is a unit of one
// that passed which runs no version: so says an instance that just started again, too, so it has Grace to come up.
func against(commit string, landed Landed, b Box, s Seen, passed bool) (stop *Stop, down string) {
	if !s.Heard || s.Twice {
		return nil, ""
	}
	for _, u := range b.Runs {
		if s.Units[u].Refused == commit {
			return &Stop{b.Name, u, Refused}, ""
		}
	}
	if s.Term > landed.Term || s.Term == landed.Term && (s.Number > landed.Number || s.Number == landed.Number && s.Hash != landed.Hash) {
		return &Stop{b.Name, "", WentBack}, ""
	}
	if !passed {
		return nil, ""
	}
	if s.Blocked != "" {
		return &Stop{b.Name, "", s.Blocked}, ""
	}
	for _, u := range b.Runs {
		switch s.Units[u].Commit {
		case commit:
		case "":
			down = u
		default:
			return &Stop{b.Name, u, Unwell}, ""
		}
	}
	for _, u := range b.Stops {
		if s.Units[u].Commit != "" {
			return &Stop{b.Name, u, Unwell}, ""
		}
	}
	return nil, down
}

// ill is the first thing that b says is wrong with it, nil when it runs commit and is well.
func ill(commit string, b Box, s Seen) *Ill {
	for _, u := range b.Runs {
		switch x := s.Units[u]; {
		case x.Commit == "":
			return &Ill{Name: b.Name, Unit: u, What: UnitDown}
		case x.Commit != commit:
			return &Ill{Name: b.Name, Unit: u, What: OtherVersion, Runs: x.Commit}
		case !x.Healthy:
			return &Ill{Name: b.Name, Unit: u, What: UnitUnwell}
		}
	}
	for _, u := range b.Stops {
		if s.Units[u].Commit != "" {
			return &Ill{Name: b.Name, Unit: u, What: StillRuns}
		}
	}
	if !s.OK {
		return &Ill{Name: b.Name, What: InTrouble}
	}
	return nil
}

// look is how long b has to be well still, or why the change stops there.
func (w *Watch) look(now time.Time, p Plan, landed Landed, b Box, s Seen, more bool) (left time.Duration, stop *Stop) {
	x := w.of[b.Name]
	if x == nil {
		x = &watched{ill: now, since: now, more: more}
		w.of[b.Name] = x
	}
	if x.more != more {
		x.more, x.since = more, now
	}
	halt := func(why Why, unit string) (time.Duration, *Stop) { return 0, &Stop{b.Name, unit, why} }
	late := func(why Why, unit string) (time.Duration, *Stop) {
		if !x.well.IsZero() {
			x.well, x.ill = time.Time{}, now
		}
		// One that is well now and then gets a new grace each time, but not for ever.
		if now.Sub(x.ill) >= p.Grace || now.Sub(x.since) >= p.Grace+2*p.Window {
			return halt(why, unit)
		}
		return p.Window, nil
	}
	switch {
	case !s.CanReport:
		return halt(NoToken, "")
	case s.Twice:
		return halt(Twice, "")
	case !s.Heard:
		return late(Silent, "")
	case s.Blocked != "":
		return halt(s.Blocked, "")
	case s.Hash != landed.Hash || s.Term != landed.Term || s.Number != landed.Number:
		if x.wasWell && x.hash == landed.Hash || s.Term > landed.Term || s.Term == landed.Term && s.Number >= landed.Number {
			return halt(WentBack, "")
		}
		return late(NotTaken, "")
	}
	bad := ""
	for _, u := range b.Runs {
		switch at := s.Units[u]; {
		case at.Refused == p.Commit:
			return halt(Refused, u)
		case bad == "" && (at.Commit != p.Commit || !at.Healthy):
			bad = u
		}
	}
	for _, u := range b.Stops {
		if bad == "" && s.Units[u].Commit != "" {
			bad = u
		}
	}
	switch {
	case bad != "" && x.wasWell && (x.boot == s.Boot || s.Units[bad].Commit != ""): // else it starts its units still
		return halt(Unwell, bad)
	case bad != "" || !s.OK:
		return late(NotTaken, bad)
	}
	if x.well.IsZero() || x.boot != s.Boot { // one that started again has its units started again
		if x.wasWell && now.Sub(x.since) >= p.Grace+2*p.Window {
			return halt(NotTaken, "")
		}
		x.well = now
	}
	x.wasWell, x.hash, x.boot = true, s.Hash, s.Boot
	return max(p.Window-now.Sub(x.well), 0), nil
}
