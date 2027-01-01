package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// checkSystem is system.CheckChange, a variable so a test can force a panic.
var checkSystem = system.CheckChange

// suiteFiles lists the acceptance suites of a unit the way naut test finds
// them (acceptance.DiscoverSuites): any file ending _test.yaml, at any depth,
// skipping directories whose name starts with a dot. Symlinks are not
// followed (fs.WalkDir lists a link as a non-directory entry, and naut's
// os.DirFS would open it; the gate lists it too so a linked suite counts as
// one and naut test then decides).
func suiteFiles(udir string) ([]string, error) {
	var out []string
	err := fs.WalkDir(os.DirFS(udir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && strings.HasPrefix(path.Base(p), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), builder.SuiteSuffix) {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

// isSuitePath says whether a changed repo path is, to naut test, a suite of
// unit u.
func isSuitePath(u, p string) bool { return builder.IsSuite(p) && builder.UnitOf(p) == u }

// testEvent is the part of one `naut test -json` line the gate reads.
type testEvent struct {
	Type        string `json:"type"`        // "" for a test case; "requirement" for a coverage line
	Requirement string `json:"requirement"` // its ID, on a coverage line
	Failed      int    `json:"failed"`
	Suite       string `json:"suite"`
	Name        string `json:"name"`
	Passed      *bool  `json:"passed"`
	Status      string `json:"status"`
}

// newNeedsTest tells the agent, and a person, what a unit that the change adds is missing.
const newNeedsTest = "This unit is new, and a new unit needs a test that naut runs: put right the suite file that is named above, if one is, or add a file <something>_test.yaml to the unit, with a test for each thing that the request says it does"

// maxFailed is how many failed cases of a unit the card lists.
const maxFailed = 50

// testStep runs naut test on one unit. changed is every path the change
// touches; export is the export root. A revert may take suites away: Cuttle makes its
// content, and it is what was there before. isNew: the change adds the unit, and no revert
// does, so it must have a test case.
func (g *Gate) testStep(ctx context.Context, unit, udir, export string, changed []string, isNew, revert bool) (store.GateStep, error) {
	step := store.GateStep{Unit: unit, Step: store.StepTest, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
	add := func(sev store.DiagSeverity, id, msg string) {
		step.Diagnostics = append(step.Diagnostics, store.Diagnostic{Severity: sev, ID: id, Message: msg})
		if sev == store.SevError {
			step.OK = false
		}
	}
	step.OK = true
	// A suite the change deleted or renamed away is how an agent turns a
	// failing test green. A path that was a suite and is not there now fails,
	// whether or not other suites remain.
	for _, p := range changed {
		if revert || !isSuitePath(unit, p) {
			continue
		}
		if fi, err := os.Lstat(filepath.Join(export, filepath.FromSlash(path.Clean(p)))); err != nil || !fi.Mode().IsRegular() {
			add(store.SevError, "cuttle/tests-removed", "the change removes or renames the test suite "+clip(p, 200))
		}
	}
	suites, err := suiteFiles(udir)
	if err != nil {
		return step, fmt.Errorf("gate: list suites of %s: %w", unit, err)
	}
	if len(suites) == 0 {
		const none = "the unit has no *_test.yaml suites, so nothing was tested"
		if isNew {
			add(store.SevError, "cuttle/no-tests", none+". "+newNeedsTest)
		} else if step.OK {
			add(store.SevWarning, "cuttle/no-tests", none)
		}
		return step, nil
	}
	o, bad, err := g.exec(ctx, unit, udir, store.StepTest, "test", "-json", "-fail-on-skip", ".")
	if err != nil {
		return step, err
	}
	if bad != nil {
		bad.Diagnostics = append(step.Diagnostics, bad.Diagnostics...)
		return *bad, nil
	}
	seen := map[string]int{}
	n, failed := 0, 0
	saysFailed, others := 0, 0 // cases that naut says failed and that are listed; any other that didn't pass
	dec := json.NewDecoder(bytes.NewReader([]byte(o.out)))
	var parseErr error
	for dec.More() {
		var ev testEvent
		if err := dec.Decode(&ev); err != nil {
			parseErr = err
			break
		}
		if ev.Type != "" {
			// A requirement coverage line (naut test -json prints one per
			// requirement after the cases). The cases decide; a line that
			// counts failures can only add one.
			if ev.Failed > 0 {
				failed++
				add(store.SevError, "cuttle/test-failed", clip(fmt.Sprintf("%s: %d failed", strings.TrimSpace(ev.Type+" "+ev.Requirement), ev.Failed), 500))
			}
			continue
		}
		n++
		seen[path.Clean(ev.Suite)]++
		if ev.Status != "passed" || ev.Passed == nil || !*ev.Passed {
			failed++
			if ev.Status == "failed" && ev.Passed != nil && !*ev.Passed && failed <= maxFailed {
				saysFailed++
			} else {
				others++
			}
			if failed <= maxFailed {
				add(store.SevError, "cuttle/test-failed", clip(fmt.Sprintf("%s: %s: %s", ev.Suite, ev.Name, orStr(ev.Status, "no status")), 500))
			}
		}
	}
	if parseErr != nil {
		add(store.SevError, "cuttle/no-json", fmt.Sprintf("naut test -json gave output the gate cannot read (exit %d)%s", o.code, o.detail))
		return step, nil
	}
	if n == 0 {
		msg := fmt.Sprintf("naut test ran no test case although the unit has %d suite file(s) (exit %d)%s", len(suites), o.code, o.detail)
		if isNew {
			msg += ". " + newNeedsTest
		}
		add(store.SevError, "cuttle/nothing-tested", msg)
		return step, nil
	}
	// A suite file the change touched must still hold test cases.
	for _, p := range changed {
		if !isSuitePath(unit, p) {
			continue
		}
		rel := strings.TrimPrefix(path.Clean(p), "units/"+unit+"/")
		if fi, err := os.Lstat(filepath.Join(udir, filepath.FromSlash(rel))); err == nil && fi.Mode().IsRegular() && seen[rel] == 0 {
			add(store.SevError, "cuttle/suite-empty", "the test suite "+clip(rel, 200)+" has no test cases")
		}
	}
	if o.code != 0 {
		if step.OK {
			add(store.SevError, "cuttle/not-clean", fmt.Sprintf("naut test exited %d with every test case reported passed%s", o.code, o.detail))
		} else if failed == 0 {
			step.Diagnostics = append(step.Diagnostics, store.Diagnostic{Severity: store.SevError, ID: "cuttle/not-clean", Message: fmt.Sprintf("naut test exited %d%s", o.code, o.detail)})
		}
	}
	// naut test ends with 1 after failed tests; a crash and a wrong call end with 2.
	step.Finished = !step.OK && o.code == 1 && saysFailed > 0 && others == 0
	return step, nil
}

func orStr(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// hasHMI says whether the unit may have an operator screen naut hmi build
// would build.
func hasHMI(udir string) bool { return screenFile(udir) != "" }

// screenFile names what says that the unit may have a screen: a server.hmi in
// the manifest (the app may live anywhere), an hmi/ directory, a *.mimic.json
// or a plant.yaml beside the manifest. When the manifest cannot be read the
// answer is yes: the build is the safer thing to run, and it fails if there is
// nothing to build.
func screenFile(udir string) string {
	m, err := readScreenKeys(udir)
	if err != nil {
		return "nautilus.yaml, which cuttle can't read"
	}
	if hmi := m.Server.HMI; hmi != "" { // first: with it naut looks for nothing else
		return "server.hmi in nautilus.yaml, " + name(hmi)
	}
	if fi, err := os.Lstat(filepath.Join(udir, "hmi")); err == nil && fi.IsDir() {
		return "hmi/"
	}
	if m := findMimic(udir); m != "" {
		return name(m)
	}
	if _, err := os.Lstat(filepath.Join(udir, "plant.yaml")); err == nil {
		return "plant.yaml"
	}
	return ""
}

// screenKeys are the keys of a unit's manifest that name what its screen comes
// from: all that this package reads of a manifest. Both are strings, as in naut's
// own struct, so a number or a boolean there is the text that stands there (1e3 is
// no 1000, and true is a file name). Never read one as any.
type screenKeys struct {
	Server struct {
		HMI string `yaml:"hmi"`
	} `yaml:"server"`
	Plant string `yaml:"plant"`
}

func readScreenKeys(udir string) (m screenKeys, err error) {
	data, err := os.ReadFile(filepath.Join(udir, "nautilus.yaml"))
	if err != nil {
		return m, err
	}
	err = yamlfile.Unmarshal(data, &m)
	return m, err
}

// screenFolder is the folder that server.hmi names, "" for none.
func screenFolder(udir string) string {
	m, _ := readScreenKeys(udir)
	return m.Server.HMI
}

// plantFile is the plant model that the unit's manifest names, "" for none.
func plantFile(udir string) string {
	m, _ := readScreenKeys(udir)
	return m.Plant
}

// isProject: dir, a folder of the unit, is a project of its own.
func isProject(udir, dir string) bool {
	_, err := os.Stat(filepath.Join(udir, filepath.FromSlash(dir), "nautilus.yaml"))
	return err == nil
}

// findMimic finds a *.mimic.json at any depth, the way naut does: not in a
// directory that starts with a dot, in node_modules, build or dist, or in a
// project of its own (a nautilus.yaml below the unit's). "" when there is none.
// A walk error counts as one, by the name it happened at.
func findMimic(udir string) string {
	found := ""
	fs.WalkDir(os.DirFS(udir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			found = p
			return fs.SkipAll
		}
		if d.IsDir() {
			if p == "." {
				return nil
			}
			n := d.Name()
			if strings.HasPrefix(n, ".") || n == "node_modules" || n == "build" || n == "dist" || isProject(udir, p) {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".mimic.json") {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// hmiStep runs naut hmi build (no npm, no network: it builds in process).
// It has no JSON form yet: exit status decides, and the lines it prints are
// the diagnostics. built is all that it printed on stdout, unread.
func (g *Gate) hmiStep(ctx context.Context, unit, udir string) (step store.GateStep, built string, err error) {
	step = store.GateStep{Unit: unit, Step: store.StepHMIBuild, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
	o, bad, err := g.exec(ctx, unit, udir, store.StepHMIBuild, "hmi", "build", ".")
	if err != nil {
		return step, "", err
	}
	if bad != nil {
		return *bad, "", nil
	}
	lines := strings.Split(strings.TrimSpace(o.out+"\n"+o.stderr), "\n")
	done := false
	for _, l := range lines {
		l = strings.TrimSpace(clip(l, 500))
		if l == "" {
			continue
		}
		if strings.HasPrefix(l, "built ") {
			done = true
		}
		sev := store.SevInfo
		switch {
		case strings.HasPrefix(l, "warning:"):
			sev = store.SevWarning
		case o.code != 0:
			sev = store.SevError
		}
		if len(step.Diagnostics) < maxDiags {
			step.Diagnostics = append(step.Diagnostics, store.Diagnostic{Severity: sev, ID: "naut/hmi-build", Message: l})
		}
	}
	step.OK = o.code == 0 && done
	if !step.OK && !hasErrorDiag(step.Diagnostics) {
		step.Diagnostics = append(step.Diagnostics, store.Diagnostic{Severity: store.SevError, ID: "cuttle/not-clean",
			Message: fmt.Sprintf("naut hmi build did not report a build (exit %d)%s", o.code, o.detail)})
	}
	return step, o.out, nil
}

// systemStep runs cuttle check (internal/system) on the export of the change ch.
func systemStep(export string, ch system.Change) (step store.GateStep, err error) {
	step = store.GateStep{Step: store.StepCuttleCheck, ReqIDs: []string{}, Diagnostics: []store.Diagnostic{}}
	// A panic in the check, on a file the agent shaped, is a failing verdict
	// the agent can read, not a crash of the builder.
	defer func() {
		if r := recover(); r != nil {
			step.OK, step.Finished = false, false
			step.Diagnostics = append(step.Diagnostics, store.Diagnostic{Severity: store.SevError, ID: "cuttle/check-panic", Message: clip(fmt.Sprint("cuttle check panicked: ", r), 300)})
			err = nil
		}
	}()
	fs, err := checkSystem(export, ch)
	if err != nil {
		return step, fmt.Errorf("gate: cuttle check: %w", err)
	}
	for _, f := range fs {
		sev := store.SevError
		if f.Warning {
			sev = store.SevWarning
		}
		if f.Note {
			sev = store.SevInfo
		}
		d := store.Diagnostic{Severity: sev, ID: f.ID, File: clip(f.File, 500), Message: clip(f.Message, maxMessage)}
		if f.Warning && f.Reader != "" {
			d.Link = &store.LinkPair{Reader: f.Reader, Owner: f.Owner}
		}
		step.Diagnostics = append(step.Diagnostics, d)
	}
	step.OK = system.Errors(fs) == 0
	step.Finished = !step.OK // more findings than it lists are an error of their own
	return step, nil
}
