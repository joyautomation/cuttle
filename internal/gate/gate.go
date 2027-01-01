package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// Limits on what one naut check may hand back. The output comes from a
// process that rendered the agent's files, so it is bounded and cleaned.
const (
	DefaultTimeout = 5 * time.Minute
	maxOutput      = 4 << 20
	maxDiags       = 200
	maxMessage     = 2000
	// SchemaVersion is the naut check --json schema this gate understands.
	SchemaVersion = 1
)

// Gate is the gate It implements
// builder.Gate.
//
// Per touched unit: naut check, then naut test, then (if the unit has an operator
// screen) naut hmi build. The agent gets all that is wrong in one go: the tests run
// too when the check failed by rules alone (compiled), and the build whatever the tests
// said. A step that can't run is there as one that didn't pass and wasn't run (notRun).
// A revert goes on only after a failure that a person could override
// (store.CanOverride), so that they know whether the unit still builds. A change
// to system.yaml runs all of these on every assigned unit. Then the screens of
// the units whose build passed are opened in the browser (open.go), also after a failed test. Then cuttle check
// on the whole system, in this process. An empty change gets one passing step
// with an info line saying nothing was checked.
type Gate struct {
	// Naut is the host path of the naut binary. It is bound read-only into
	// the sandbox.
	Naut string
	// Runner starts the sandboxed process (profile Gate).
	Runner sandbox.Runner
	// Scratch is a host directory of the builder's own where each run gets
	// a scratch dir (the sandbox's only writable path).
	Scratch string
	// Timeout is per unit, default DefaultTimeout.
	Timeout time.Duration
	// Browser is what the gate can open screens in; nil: nothing.
	Browser *Browser
	// Logf gets what a card doesn't say: why no screens could be opened, with
	// the paths of this machine. May be nil.
	Logf func(format string, a ...any)

	left atomic.Int32 // the runs that Keep counts
}

// Idle says that nothing of an earlier run is alive any more, as far as this gate
// knows. While it is false, another run adds to what is left: up to 2 GiB each. What
// is left can't change another run's verdict: it has the export to read, a folder of
// its own to write, and no network. This is kept in memory only: a new serve
// starts idle, whatever the last one left.
func (g *Gate) Idle() bool { return g.left.Load() == 0 }

// slowScope is how long what is left of a run may take to end before the log says so:
// systemd can take a moment to end the scope of a run that went well.
const slowScope = 10 * time.Second

// Keep counts what is left of a run until it is gone, a run for this gate that
// something else started included. what names the run in the log. l may be nil.
func (g *Gate) Keep(l *sandbox.Left, what string) {
	if l == nil {
		return
	}
	g.left.Add(1)
	logf := g.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	go func() {
		said := false
		for from := time.Now(); !l.Gone(); time.Sleep(200 * time.Millisecond) {
			if !said && time.Since(from) >= slowScope {
				said = true
				logf("gate: %s: something of %s is still alive. Until it has ended, no checks start but a revert's", what, l)
			}
		}
		g.left.Add(-1)
		if said {
			logf("gate: %s: %s has ended", what, l)
		}
	}()
}

var _ builder.Gate = (*Gate)(nil)

// checkOut is the part of naut check --json that the gate reads (schema 1:
// machine-output.md). Unknown fields are ignored. ok is read when present: a
// future naut that reports it as false fails the gate. A complete of false fails
// it too, and only a complete of true lets a person approve a failed check, both
// but for the one case in incomplete.go.
type checkOut struct {
	Schema      *int    `json:"schema"`
	OK          *bool   `json:"ok"`
	Complete    *bool   `json:"complete"`
	Files       *int    `json:"files"`
	Errors      *int    `json:"errors"`
	Diagnostics *[]diag `json:"diagnostics"`
	// Whether naut looked at the screens (render.go). A naut older than
	// ea0e27f35 doesn't say.
	Render        *string   `json:"render"`
	RenderSkipped []skipped `json:"render_skipped"`
	// The rules that the unit switches off and that would have spoken of a
	// screen. A naut older than 33aedb696 doesn't say.
	Silenced *[]silenced `json:"silenced"`
}

// checkArgs is the whole command line of a check. Nothing of the unit goes
// into it: the render stays on. The IDs that store.OnlyRules lets through were
// judged for these arguments: with others naut gives some another severity.
var checkArgs = []string{"check", "--json", "."}

type diag struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Severity string `json:"severity"`
	ID       string `json:"id"`
	Message  string `json:"message"`
}

// Run implements builder.Gate. An error means the gate could not run (a
// fault: the builder retries); a failing check is a step with OK false.
func (g *Gate) Run(ctx context.Context, spec builder.GateSpec) (steps []store.GateStep, err error) {
	// The gate reads files the agent shaped (system.yaml, manifests) in this
	// process. A panic on one is a failing verdict, not a crash of the builder.
	defer func() {
		if r := recover(); r != nil {
			steps, err = []store.GateStep{{Step: store.StepCuttleCheck, OK: false, ReqIDs: []string{},
				Diagnostics: []store.Diagnostic{{Severity: store.SevError, ID: "cuttle/check-panic", Message: clip(fmt.Sprint("the gate panicked: ", r), 300)}}}}, nil
		}
	}()
	before := readNaut(g.Naut)
	steps, err = g.run(ctx, spec, before.commit == store.NautPin)
	from := before.during(readNaut(g.Naut))
	for i := range steps {
		if !steps[i].OK { // on a failed step only: nobody asks it of one that passed
			steps[i].Naut = from
		}
	}
	return steps, err
}

func (g *Gate) run(ctx context.Context, spec builder.GateSpec, pinned bool) ([]store.GateStep, error) {
	if g.Naut == "" || g.Runner == nil || g.Scratch == "" {
		return nil, errors.New("gate: Naut, Runner and Scratch are required")
	}
	if !filepath.IsAbs(g.Naut) || !filepath.IsAbs(spec.Dir) {
		return nil, errors.New("gate: the naut binary and the export must be absolute paths")
	}
	var steps []store.GateStep
	checked := map[string]bool{} // units naut check actually ran on
	browser := &probe{}
	var toOpen []firstRun
	var assigned map[string]bool
	if len(spec.Changed) > 0 || len(spec.Units) > 0 {
		assigned, _ = assignedUnits(spec.Dir) // an error leaves nil: every removed unit stays unchecked
	}
	// A change to system.yaml can move, add or reassign units without
	// touching their files, so every assigned unit that exists is checked too.
	units := append([]string(nil), spec.Units...)
	if assigned != nil && slices.Contains(spec.Changed, "system.yaml") {
		have := map[string]bool{}
		for _, u := range units {
			have[u] = true
		}
		var extra []string
		for u := range assigned {
			if have[u] || !validUnit(u) {
				continue
			}
			is, err := unitPresent(spec.Dir, u)
			if err != nil {
				return nil, err
			}
			if is {
				extra = append(extra, u)
			}
		}
		sort.Strings(extra)
		units = append(units, extra...)
	}
	for _, u := range units {
		if !validUnit(u) {
			// The agent's tree holds a unit directory that breaks the name
			// rule: a verdict the agent can read and fix, not a fault.
			steps = append(steps, store.GateStep{Unit: clip(u, 100), Step: store.StepCheck, ReqIDs: []string{},
				Diagnostics: []store.Diagnostic{{Severity: store.SevError, ID: "cuttle/bad-unit-name", Message: fmt.Sprintf("the unit name %q breaks the unit name rule", clip(u, 100))}}})
			continue
		}
		udir := filepath.Join(spec.Dir, "units", u)
		fi, err := os.Lstat(udir)
		if errors.Is(err, fs.ErrNotExist) {
			continue // the change removed the unit: nothing of it to check
		}
		if err != nil {
			return nil, fmt.Errorf("gate: unit %s: %w", u, err)
		}
		if !fi.IsDir() { // a file or a link where the unit directory should be
			steps = append(steps, store.GateStep{Unit: u, Step: store.StepCheck, ReqIDs: []string{},
				Diagnostics: []store.Diagnostic{{Severity: store.SevError, ID: "cuttle/unit-not-a-directory", Message: "units/" + u + " is not a plain directory"}}})
			continue
		}
		step, said, err := g.check(ctx, u, udir, spec.Revert, browser, pinned)
		if err != nil {
			return nil, err
		}
		checked[u] = true
		steps = append(steps, step)
		at := len(steps) - 1
		if !goesOn(step, spec.Revert) && (spec.Revert || !said.compiled) {
			if !spec.Revert { // a person overrides exactly the steps that a revert has
				const why = "naut check has to get through the unit first"
				steps = append(steps, notRun(u, store.StepTest, "naut test", why))
				if hasHMI(udir) {
					steps = append(steps, notRun(u, store.StepHMIBuild, "naut hmi build", why))
				}
			}
			continue // test and hmi build on a unit that does not check say nothing new
		}
		ts := store.GateStep{OK: true}
		if !spec.Look {
			if ts, err = g.testStep(ctx, u, udir, spec.Dir, spec.Changed, !spec.Revert && slices.Contains(spec.Added, u), spec.Revert); err != nil {
				return nil, err
			}
			steps = append(steps, ts)
		}
		if hasHMI(udir) && !said.prebuilt() { // naut hmi build refuses a screen built elsewhere
			if spec.Revert && !goesOn(ts, true) {
				steps = append(steps, store.GateStep{Unit: u, Step: store.StepHMIBuild, OK: false, ReqIDs: []string{},
					Diagnostics: []store.Diagnostic{{Severity: store.SevInfo, ID: skippedID, Message: "naut hmi build was skipped because naut test failed"}}})
				continue
			}
			hs, built, err := g.hmiStep(ctx, u, udir)
			if err != nil {
				return nil, err
			}
			steps = append(steps, hs)
			if hs.OK && said.render == "no-browser" && g.Browser != nil {
				toOpen = append(toOpen, firstRun{unit: u, udir: udir, check: at, left: said.left, second: said.second, built: built})
			}
		}
	}
	opened, err := g.openAll(ctx, spec, toOpen)
	if err != nil {
		return nil, err
	}
	for i, f := range toOpen {
		// The check said that nobody looked at the screens, and naut that it had no
		// browser. The unit's step for them says now what became of that, so the card
		// has it once.
		c := &steps[f.check]
		c.Diagnostics = slices.DeleteFunc(c.Diagnostics, func(d store.Diagnostic) bool { return d.ID == ScreensNotChecked || d.ID == notRendered })
		steps = append(steps, opened[i])
	}
	// A suite file the change deletes or renames away fails, whatever else
	// the change touches. It may go only together with its whole unit (staysWhy). A revert
	// may take it away alone: it takes away what the reverted change added.
	if !spec.Revert {
		gone := map[string][]string{}
		var order []string
		for _, p := range spec.Changed {
			u := builder.UnitOf(p)
			if u == "" || !validUnit(u) || !isSuitePath(u, p) {
				continue
			}
			if is, err := unitPresent(spec.Dir, u); err != nil {
				return nil, err
			} else if is {
				continue
			}
			if _, ok := gone[u]; !ok {
				order = append(order, u)
			}
			gone[u] = append(gone[u], p)
		}
		sort.Strings(order)
		for _, u := range order {
			why := staysWhy(spec, u, assigned)
			if why == "" {
				continue
			}
			steps = append(steps, store.GateStep{Unit: u, Step: store.StepTest, OK: false, ReqIDs: []string{},
				Diagnostics: []store.Diagnostic{{Severity: store.SevError, ID: "cuttle/tests-removed",
					Message: "the change removes the test suite " + clip(gone[u][0], 200) + " with everything else in units/" + u + ": " + why}}})
		}
	}
	// Every changed path must lie in a unit that was checked. A path outside
	// units/, or in a unit that was removed, is not covered by naut check, and
	// one checked unit must not make the whole change green.
	// system.yaml and runner-labels.yaml are covered by cuttle check, which runs below on any
	// non-empty change. A unit the change removed is covered only when
	// system.yaml no longer assigns it.
	if len(spec.Changed) > 0 || len(spec.Units) > 0 {
		ch := system.Change{Added: spec.Added, Unkept: spec.Unkept, Links: spec.Links}
		if spec.Revert { // it can bring back a unit that nobody ran before either, and one that kept nothing
			ch = system.Change{Revert: true, Links: spec.Links}
		}
		cs, err := systemStep(spec.Dir, ch)
		if err != nil {
			return nil, err
		}
		var linked []store.Diagnostic
		if !spec.Look {
			if linked, err = g.linksOf(ctx, spec); err != nil {
				return nil, err
			}
		}
		if len(linked) > 0 {
			cs.Diagnostics = append(cs.Diagnostics, linked...)
			if slices.ContainsFunc(linked, func(d store.Diagnostic) bool { return d.Severity == store.SevError }) {
				cs.OK, cs.Finished = false, true
			}
		}
		if !spec.Revert && hasID([]store.GateStep{cs}, system.IDSchema) { // cuttle check ends there
			cs.Diagnostics = append(cs.Diagnostics, store.Diagnostic{Severity: store.SevInfo, ID: skippedID,
				Message: "cuttle check couldn't read system.yaml, so it didn't look at any unit: its rules for units were NOT checked"})
		}
		steps = append(steps, cs)
	}
	var unchecked []string
	for _, p := range spec.Changed {
		if c := path.Clean(p); c == "system.yaml" || c == system.LabelsFile {
			continue
		}
		u := builder.UnitOf(p)
		if u != "" && checked[u] {
			continue
		}
		if u != "" && validUnit(u) && assigned != nil && !assigned[u] {
			if is, err := unitPresent(spec.Dir, u); err != nil {
				return nil, err
			} else if !is {
				continue
			}
		}
		unchecked = append(unchecked, p)
	}
	if len(unchecked) > 0 {
		shown := unchecked
		if len(shown) > 20 {
			shown = shown[:20]
		}
		for i := range shown {
			shown[i] = clip(shown[i], 200)
		}
		msg := "changes that neither naut check nor cuttle check covers (outside units/ and the system file, or in a unit that is gone but still assigned): " + strings.Join(shown, ", ")
		if len(unchecked) > len(shown) {
			msg += fmt.Sprintf(" and %d more", len(unchecked)-len(shown))
		}
		steps = append(steps, store.GateStep{Step: store.StepCheck, OK: false, ReqIDs: []string{},
			Diagnostics: []store.Diagnostic{{Severity: store.SevError, ID: "cuttle/unchecked", Message: msg}}})
	}
	if len(steps) == 0 {
		if len(spec.Changed) == 0 {
			return []store.GateStep{{Step: store.StepCheck, OK: true, ReqIDs: []string{},
				Diagnostics: []store.Diagnostic{{Severity: store.SevInfo, ID: "cuttle/nothing-to-check", Message: "the change is empty, so naut check had nothing to run"}}}}, nil
		}
		return nil, errors.New("gate: nothing to report") // unreachable: a non-empty change with no checked unit is unchecked above
	}
	return steps, nil
}

// goesOn says whether the unit's next step runs after this one. It is no question here
// whether naut is the pinned one: what the next step finds is worth knowing anyway.
func goesOn(s store.GateStep, revert bool) bool { return s.OK || revert && s.OnlyRules() }

// skippedID is the finding of a step, or a part of one, that wasn't run.
const skippedID = "cuttle/skipped"

// notRun is a step that couldn't run because of what failed before it. It isn't OK, so
// nobody takes it for one that passed.
func notRun(unit string, name store.GateStepName, what, why string) store.GateStep {
	return store.GateStep{Unit: unit, Step: name, ReqIDs: []string{},
		Diagnostics: []store.Diagnostic{{Severity: store.SevInfo, ID: skippedID, Message: what + " was NOT run: " + why + ". Nothing is known of what it would say"}}}
}

func hasID(steps []store.GateStep, id string) bool {
	return slices.ContainsFunc(steps, func(s store.GateStep) bool {
		return slices.ContainsFunc(s.Diagnostics, func(d store.Diagnostic) bool { return d.ID == id })
	})
}

// staysWhy is why the change doesn't count as taking the unit u away, whose tests may then not
// go, "" when it does. The caller knows that nothing is left at units/<u>. assigned is nil when
// system.yaml can't be read.
func staysWhy(spec builder.GateSpec, u string, assigned map[string]bool) string {
	switch {
	case !slices.Contains(spec.Removed, u):
		return "it held no unit, as it had no nautilus.yaml, so its tests can't go with one"
	case assigned == nil:
		return "system.yaml can't be read, so it isn't known whether the unit is still assigned"
	case assigned[u]:
		return "system.yaml still assigns the unit " + u + ". To take a unit away, take out its line under assign too"
	case len(spec.Added) > 0:
		// A new name for the unit, with weaker tests, would look just like this.
		return "it also adds the unit " + clip(spec.Added[0], 100) + ", and a unit under a new name must not lose its tests that way. Take " + u + " away first, and add the new unit in a second request"
	}
	return ""
}

// unitPresent reports whether anything is at units/<u>. An answer other than yes and "does not exist" is an
// error: nothing may be judged by it.
func unitPresent(export, u string) (bool, error) {
	_, err := os.Lstat(filepath.Join(export, "units", u))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("gate: unit %s: %w", u, err)
	}
	return true, nil
}

// assignedUnits is system.AssignedUnits, a variable so a test can force a panic.
var assignedUnits = system.AssignedUnits

// unitRe is the unit name rule
var unitRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func validUnit(u string) bool { return unitRe.MatchString(u) }

// timeoutID is the finding of a run that was stopped for its time.
const timeoutID = "cuttle/timeout"

// outcome is one sandboxed naut run, before anyone reads its output.
type outcome struct {
	code   int
	out    string
	stderr string
	detail string // "; stderr: ..." or ""
}

func (g *Gate) timeout() time.Duration {
	if g.Timeout == 0 {
		return DefaultTimeout
	}
	return g.Timeout
}

// exec runs `naut <args>` on one unit in the gate sandbox. A returned step
// (non-nil) is a failing verdict already (timeout, output too large); a
// non-nil error is a fault.
func (g *Gate) exec(ctx context.Context, unit, udir string, name store.GateStepName, args ...string) (*outcome, *store.GateStep, error) {
	if err := os.MkdirAll(g.Scratch, 0o700); err != nil {
		return nil, nil, err
	}
	scratch, err := os.MkdirTemp(g.Scratch, runPrefix)
	if err != nil {
		return nil, nil, err
	}
	defer removeAll(scratch)

	return g.finish(ctx, g.Runner, sandbox.Spec{
		Profile:   sandbox.Gate,
		Argv:      append([]string{"/cuttle-bin/naut"}, args...),
		Dir:       "/work",
		Env:       map[string]string{"HOME": "/scratch", "TMPDIR": "/scratch"},
		ReadOnly:  []sandbox.Bind{{Src: g.Naut, Dst: "/cuttle-bin/naut"}, {Src: udir, Dst: "/work"}},
		ReadWrite: []sandbox.Bind{{Src: scratch, Dst: "/scratch"}},
	}, unit, name, args)
}

// finish starts the spec, which runs `naut <args>`, and waits for its end. The
// result is exec's. A run that is stopped, by ctx or for its time, holds it up for
// DefaultGrace and StopLimit at most: what is left then is Keep's.
func (g *Gate) finish(ctx context.Context, r sandbox.Runner, spec sandbox.Spec, unit string, name store.GateStepName, args []string) (*outcome, *store.GateStep, error) {
	step := store.GateStep{Unit: unit, Step: name, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
	fail := func(id, msg string) (*outcome, *store.GateStep, error) {
		step.OK = false
		step.Diagnostics = append(step.Diagnostics, store.Diagnostic{Severity: store.SevError, ID: id, Message: msg})
		return nil, &step, nil
	}
	var out, errb limited
	out.max, errb.max = maxOutput, 64<<10
	timeout := g.timeout()
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	spec.Stdout, spec.Stderr = &out, &errb
	h, err := r.Start(cctx, spec)
	if err != nil {
		return nil, nil, fmt.Errorf("gate: start naut %s: %w", args[0], err)
	}
	type waited struct {
		code int
		err  error
	}
	ch := make(chan waited, 1)
	go func() { c, e := h.Wait(); ch <- waited{c, e} }()
	var w waited
	select {
	case w = <-ch:
		g.Keep(sandbox.Rest(h), "naut "+args[0])
	case <-cctx.Done():
		// From here on neither h nor out and errb may be waited for or read: what is
		// left may hold them.
		l, _ := sandbox.End(h, sandbox.DefaultGrace, sandbox.StopLimit)
		g.Keep(l, "naut "+args[0])
		if ctx.Err() != nil {
			return nil, nil, ctx.Err() // the builder is shutting down: not a verdict
		}
		return fail(timeoutID, fmt.Sprintf("naut %s ran longer than %s and was stopped", args[0], timeout))
	}
	if ctx.Err() != nil {
		return nil, nil, ctx.Err() // shutting down: a killed run is not a verdict
	}
	if w.err != nil {
		return nil, nil, fmt.Errorf("gate: wait for naut %s: %w", args[0], w.err)
	}
	if out.over {
		return fail("cuttle/output-too-large", fmt.Sprintf("naut %s printed more than 4 MiB", args[0]))
	}
	o := &outcome{code: w.code, out: out.buf.String(), stderr: errb.buf.String()}
	if e := strings.TrimSpace(clip(o.stderr, 500)); e != "" {
		o.detail = "; stderr: " + e
	}
	return o, nil, nil
}

// checkSaid is what a check said besides its findings, most of it about the unit's
// screens.
type checkSaid struct {
	// compiled: the check got through the unit, and nothing but rules failed in it, or a
	// screen. The tests and the build have something to say then.
	compiled bool
	render   string    // naut's word
	left     []skipped // as naut gave it
	second   bool      // not complete for a second project alone (incomplete.go)
}

// prebuilt says that the unit's screen was built elsewhere, so there is nothing
// of it for naut to build.
func (s checkSaid) prebuilt() bool {
	return slices.ContainsFunc(s.left, func(x skipped) bool { return x.Reason == "prebuilt" })
}

// check runs naut check on one unit.
func (g *Gate) check(ctx context.Context, unit, udir string, revert bool, browser *probe, pinned bool) (step store.GateStep, said checkSaid, err error) {
	step = store.GateStep{Unit: unit, Step: store.StepCheck, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
	fail := func(id, msg string) (store.GateStep, checkSaid, error) {
		step.OK = false
		step.Diagnostics = append(step.Diagnostics, store.Diagnostic{Severity: store.SevError, ID: id, Message: msg})
		return step, said, nil
	}
	o, bad, err := g.exec(ctx, unit, udir, store.StepCheck, checkArgs...)
	if err != nil {
		return step, said, err
	}
	if bad != nil {
		return *bad, said, nil
	}
	detail := o.detail
	var res checkOut
	dec := json.NewDecoder(strings.NewReader(o.out))
	err = dec.Decode(&res)
	if err == nil {
		var extra json.RawMessage
		if e := dec.Decode(&extra); e != io.EOF {
			err = errors.New("trailing data")
		}
	}
	if err != nil || res.Schema == nil || *res.Schema != SchemaVersion || res.Files == nil || res.Errors == nil || res.Diagnostics == nil {
		return fail("cuttle/no-json", fmt.Sprintf("naut check --json gave no complete schema-%d JSON (exit %d)%s", SchemaVersion, o.code, detail))
	}
	if *res.Files == 0 {
		return fail("cuttle/nothing-checked", "naut check compiled no files in this unit"+detail)
	}
	hasErr, listed := *res.Errors != 0, 0
	diags := make([]store.Diagnostic, 0, len(*res.Diagnostics))
	for _, d := range *res.Diagnostics {
		sev := store.DiagSeverity(d.Severity)
		switch sev {
		case store.SevError, store.SevWarning, store.SevInfo:
		default:
			sev = store.SevError // an unknown severity is never read as harmless
		}
		if sev == store.SevError {
			hasErr = true
			listed++
		}
		id := clip(d.ID, 200)
		if id != d.ID { // what clip leaves can be an ID that naut didn't give: quoted, it is none
			id = clip(strconv.Quote(d.ID), 200)
		}
		diags = append(diags, store.Diagnostic{
			Severity: sev, ID: id, File: clip(d.File, 500), Line: d.Line, Message: clip(d.Message, maxMessage),
		})
	}
	step.Diagnostics = diags
	// naut check ends with 1 after errors; a crash and a wrong call end with 2. That as
	// many errors are listed as counted proves only that the output is naut's and whole:
	// naut counts the ones it lists. That it looked at everything, the screens apart, is
	// what naut says with complete, and no word about that is a no.
	// The one reason for a complete of false that a unit passes, and a revert can be
	// approved, with (incomplete.go). Errors other than rules' would be another.
	var own bool
	var below []string
	incomplete := res.Complete != nil && !*res.Complete
	if incomplete {
		own, below = projectsIn(udir)
	}
	excused := pinned && own && len(below) > 0
	ran := hasErr && o.code == 1 && listed == *res.Errors
	step.Finished = ran && res.Complete != nil && *res.Complete
	if ran && excused {
		step.Finished = true // OnlyRules asks for a finished run, and then of every error
		step.Finished = step.OnlyRules()
	}
	// With errors the step fails as it is, and naut may have stopped before the screens.
	// It didn't if only rules failed: what is wrong with the screens must be said then.
	// The agent gets it in one go, and an override of a revert's errors would take it along
	// unseen.
	said.compiled = step.OnlyRules() || !hasErr && o.code == 0 && (res.OK == nil || *res.OK) && (!incomplete || excused)
	notice := ""
	if !hasErr || step.OnlyRules() {
		var problem string
		notice, problem, err = g.screens(ctx, udir, &res, browser)
		if err != nil {
			return step, said, err
		}
		if problem != "" {
			hasErr = true
			diags = append(diags, store.Diagnostic{Severity: store.SevError, ID: screensFailed, Message: clip(problem, maxMessage)})
		}
	}
	if problem := switchedOff(res.Silenced); problem != "" {
		hasErr = true
		diags = append(diags, store.Diagnostic{Severity: store.SevError, ID: warningsOff, Message: clip(problem, maxMessage)})
	}
	var lost []store.Diagnostic
	if revert {
		lost = lostTags(diags)
	}
	// Errors first, so the cap never hides one.
	rank := map[store.DiagSeverity]int{store.SevError: 0, store.SevWarning: 1, store.SevInfo: 2}
	sort.SliceStable(diags, func(i, j int) bool { return rank[diags[i].Severity] < rank[diags[j].Severity] })
	if len(diags) > maxDiags {
		more := len(diags) - maxDiags
		if diags[maxDiags].Severity == store.SevError {
			step.Finished = false // an error isn't listed: one of naut's, or the gate's own
		}
		diags = append(diags[:maxDiags], store.Diagnostic{Severity: store.SevInfo, ID: "cuttle/truncated", Message: fmt.Sprintf("%d more diagnostics not shown", more)})
	}
	if notice != "" { // the first of the warnings, put in after the cut, which can't hide it then
		at := slices.IndexFunc(diags, func(d store.Diagnostic) bool { return d.Severity != store.SevError })
		if at < 0 {
			at = len(diags)
		}
		diags = slices.Insert(diags, at, store.Diagnostic{Severity: store.SevWarning, ID: ScreensNotChecked, Message: clip(notice, maxMessage)})
	}
	if excused { // before the other warnings, and after the cut too
		at := slices.IndexFunc(diags, func(d store.Diagnostic) bool { return d.Severity != store.SevError })
		if at < 0 {
			at = len(diags)
		}
		diags = slices.Insert(diags, at, belowNotice(below))
	}
	diags = append(diags, lost...) // after the cut too
	step.Diagnostics = diags
	// Pass only if every signal agrees: exit 0, no errors, and ok and
	// complete not false (an incomplete check proves nothing), but for excused.
	step.OK = o.code == 0 && !hasErr && (res.OK == nil || *res.OK) && (!incomplete || excused)
	switch {
	case incomplete && !excused && o.code == 0 && *res.Errors == 0: // said however else the step fails
		step.Diagnostics = append(step.Diagnostics, store.Diagnostic{Severity: store.SevError, ID: "cuttle/not-clean", Message: clip(whyIncomplete(own, below, pinned), maxMessage)})
	case !step.OK && !hasErrorDiag(step.Diagnostics):
		step.Diagnostics = append(step.Diagnostics, store.Diagnostic{Severity: store.SevError, ID: "cuttle/not-clean",
			Message: fmt.Sprintf("naut check did not pass cleanly (exit %d, ok and complete as reported)%s", o.code, detail)})
	}
	said.left, said.second = res.RenderSkipped, excused
	if res.Render != nil {
		said.render = *res.Render
	}
	return step, said, nil
}

// clip drops control characters and caps the length.
func clip(s string, n int) string {
	var b strings.Builder
	k := 0
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			continue
		}
		if k++; k > n {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

// limited is a writer that keeps at most max bytes and notes an overflow.
type limited struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); len(p) > room {
		if room > 0 {
			l.buf.Write(p[:room])
		}
		l.over = true
		return len(p), nil
	}
	return l.buf.Write(p)
}

func hasErrorDiag(ds []store.Diagnostic) bool {
	for _, d := range ds {
		if d.Severity == store.SevError {
			return true
		}
	}
	return false
}
