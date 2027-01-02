package gap

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/manifest"
	"github.com/joyautomation/reef/internal/swconf"
	"github.com/joyautomation/reef/internal/yamlfile"
)

// DesignError means the design cannot be loaded or is invalid (exit 2).
type DesignError struct{ Err error }

func (e *DesignError) Error() string { return "design: " + e.Err.Error() }
func (e *DesignError) Unwrap() error { return e.Err }

// Test is one baseline test from tests.yaml.
type Test struct {
	ID     string   `yaml:"id"`
	Title  string   `yaml:"title"`
	Covers []string `yaml:"covers"`
	Mode   string   `yaml:"mode"`
}

// Definition is the hash of what the test is: its id, title and mode, and what it covers in the order written, each as
// its length in bytes, a colon, its bytes and a comma (docs/GAP-REPORT.md section 2, "Results folder").
func (t Test) Definition() string {
	h := sha256.New()
	for _, s := range append([]string{"reef.test/v1", t.ID, t.Title, t.Mode, strconv.Itoa(len(t.Covers))}, t.Covers...) {
		fmt.Fprintf(h, "%d:%s,", len(s), s)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// isOf says whether the result was given for the test as it is defined now, and if not, why.
func (r Result) isOf(t Test) (bool, string) {
	var d string
	if json.Unmarshal(r.Definition, &d) != nil || d == "" {
		return false, "the result does not count: it does not say for which definition of the test it was given"
	}
	return d == t.Definition(), "the result does not count: it was given for another definition of this test"
}

// Design is what the checks need from the design folder: the site manifest, the baseline
// tests and the per-site maximum ages.
type Design struct {
	Site   *manifest.Manifest
	Tests  []Test
	MaxAge MaxAges
	Hash   string
	// SwitchConfig is each switch's desired running-config, rendered from its template and
	// intent, by device ID. Only switches that declare a config template are here.
	SwitchConfig map[string]string
}

type testsFile struct {
	Tests []Test `yaml:"tests"`
}

// LoadDesign reads site.yaml (checked with the manifest rules) and tests.yaml, and hashes
// the design's files (hash.go). Any problem with the design is one *DesignError that lists every
// problem found in both files, so exit 2 says everything to fix at once.
func LoadDesign(fsys fs.FS) (*Design, error) {
	fsys = withoutGit{fsys}
	d, err := readDesign(fsys)
	if err != nil {
		return nil, err
	}
	if d.Hash, err = hashDesign(fsys, d.Site.Format(), namedFiles(d.Site)); err != nil {
		return nil, &DesignError{errors.New(said(err))}
	}
	return d, nil
}

// readDesign is LoadDesign without the hash.
func readDesign(fsys fs.FS) (*Design, error) {
	site, ages, problems := loadSite(fsys)
	tests, tprobs := loadTests(fsys, site != nil && site.Format() == manifest.FormatReef)
	problems = append(problems, tprobs...)
	var rendered map[string]string
	if site != nil {
		problems = append(problems, printables(checkCovers(site, tests))...)
		problems = append(problems, printables(cableDesignProblems(site))...)
		var rp []string
		rendered, rp = renderSwitches(fsys, site)
		problems = append(problems, printables(rp)...)
	}
	if len(problems) > 0 {
		return nil, &DesignError{errors.New(strings.Join(problems, "\n  "))}
	}
	return &Design{Site: site, Tests: tests, MaxAge: ages, SwitchConfig: rendered}, nil
}

// withoutGit is a design folder without git's own folder or file, at any depth: nothing in it is part of the
// design, and git writes there. A file in it can't be named as one of the design either.
type withoutGit struct{ fsys fs.FS }

func (w withoutGit) has(name string) bool {
	for _, p := range strings.Split(name, "/") {
		if p == ".git" {
			return false
		}
	}
	return true
}

func (w withoutGit) Open(name string) (fs.File, error) {
	if !w.has(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return w.fsys.Open(name)
}

func (w withoutGit) ReadDir(name string) ([]fs.DirEntry, error) {
	if !w.has(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	all, err := fs.ReadDir(w.fsys, name)
	if err != nil {
		return nil, err
	}
	var out []fs.DirEntry
	for _, e := range all {
		if w.has(e.Name()) {
			out = append(out, e)
		}
	}
	return out, nil
}

// loadTests reads tests.yaml and returns every problem with it. A `reef: 1` design without one has no tests, which
// the report says.
func loadTests(fsys fs.FS, reef bool) ([]Test, []string) {
	bad := func(err error) ([]Test, []string) { return nil, []string{"tests.yaml: " + said(err)} }
	raw, err := fs.ReadFile(fsys, "tests.yaml")
	if reef && errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return bad(err)
	}
	var tf testsFile
	if err := manifest.CheckYAML(raw); err != nil {
		return bad(err)
	}
	dec, err := yamlfile.Decoder(raw)
	if err != nil {
		return bad(err)
	}
	dec.KnownFields(true)
	if err := dec.Decode(&tf); err != nil && !errors.Is(err, io.EOF) {
		return bad(err)
	}
	if err := yamlfile.Exact(raw, &tf, reef); err != nil {
		return bad(err)
	}
	var probs []string
	seen := map[string]bool{}
	seenEsc := map[string]string{}
	for i, t := range tf.Tests {
		switch {
		case t.ID == "":
			probs = append(probs, fmt.Sprintf("tests.yaml: test %d has no id", i+1))
			continue
		case seen[t.ID]:
			probs = append(probs, fmt.Sprintf("tests.yaml: duplicate test id %q", t.ID))
		case seenEsc[EscapeSegment(t.ID)] != "":
			probs = append(probs, fmt.Sprintf("tests.yaml: test ids %q and %q escape to the same ID", seenEsc[EscapeSegment(t.ID)], t.ID))
		}
		if t.Mode != "auto" && t.Mode != "manual" {
			probs = append(probs, fmt.Sprintf("tests.yaml: test %q: mode must be auto or manual, got %q", t.ID, t.Mode))
		}
		seen[t.ID] = true
		seenEsc[EscapeSegment(t.ID)] = t.ID
	}
	return tf.Tests, printables(probs)
}

// stampLayout is the only valid folder-name time format (GAP-REPORT.md section 2).
const stampLayout = "2006-01-02T150405Z"

func parseStamp(s string) (time.Time, bool) {
	t, err := time.Parse(stampLayout, s)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// ---- results ----

// Result is one entry of results.json.
type Result struct {
	ID       string   `json:"id"`
	Status   string   `json:"status"`
	At       string   `json:"at"`
	By       string   `json:"by"`
	Detail   string   `json:"detail"`
	Evidence []string `json:"evidence"`
	// Definition is the hash of the test's definition when it ran (Test.Definition). It counts in `reef: 1` only, so
	// that anything may be there in a result for another design.
	Definition json.RawMessage `json:"definition"`

	When time.Time `json:"-"` // parsed At, or the run time when At is bad or empty
	File string    `json:"-"` // results.json path relative to the results root
	Bad  string    `json:"-"` // non-empty: the entry is unreadable, and why

	run  time.Time // the run folder's time
	late bool      // it is bad as At is after the judged time
}

type resultsFile struct {
	Run     string    `json:"run"`
	Site    string    `json:"site"`
	Results *[]Result `json:"results"` // nil: there is no such list
}

// BadRun is an entry of the results folder that cannot be read as a run.
type BadRun struct {
	Name string // in the results folder
	File string // what the finding names as evidence
	Why  string
}

// Results is the newest result per test, plus the unreadable runs.
type Results struct {
	Newest     map[string]Result // keyed by EscapeSegment(id)
	Unreadable []BadRun          // by name
	// PoisonedAt is the time of the newest unreadable run at or before --at; HasPoison says
	// whether there is one. A test whose newest readable result is older than it is unreadable.
	PoisonedAt time.Time
	HasPoison  bool
}

// Lookup returns the newest result for a test ID, matched case-insensitively via escaping.
func (r *Results) Lookup(id string) (Result, bool) {
	v, ok := r.Newest[EscapeSegment(id)]
	return v, ok
}

// Poisoned says whether an unreadable run may hold a newer result than v: v is dated before that run, or is
// of an earlier one.
func (r *Results) Poisoned(v Result) bool {
	return r.HasPoison && (v.When.Before(r.PoisonedAt) || v.run.Before(r.PoisonedAt))
}

// temporary says that a name in the captures or the results folder is nobody's evidence: whoever writes a
// capture or a run does it in a folder with a dot before its name, and renames that at the end.
func temporary(name string) bool { return strings.HasPrefix(name, ".") }

// LoadResults reads results/<run-at>/results.json for runs at or before at. For each test the
// newest result (by its own time, then run folder name) wins. Bad evidence never lets older evidence
// win: a bad entry counts before every result that isn't newer than it (see hides), one dated after at is
// bad, a test seen twice in one run is bad, and an unreadable run poisons every older result (see
// Results.Poisoned). A link or a
// file where a run's folder belongs is an unreadable run. One whose name is not a valid time is of unknown
// time, which poisons everything.
func LoadResults(fsys fs.FS, at time.Time) (*Results, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	out := &Results{Newest: map[string]Result{}}
	bad := map[string][]Result{} // by test, the bad entries in the order of their runs
	poison := func(name, file, why string, t time.Time) {
		out.Unreadable = append(out.Unreadable, BadRun{name, file, why})
		if !out.HasPoison || t.After(out.PoisonedAt) {
			out.PoisonedAt, out.HasPoison = t, true
		}
	}
	const unread = "results.json cannot be read"
	for _, e := range entries {
		name := e.Name()
		if temporary(name) {
			continue
		}
		runTime, ok := parseStamp(name)
		if e.Type().IsRegular() && !ok && name != "results.json" {
			continue // a text beside the runs
		}
		file := path.Join(name, "results.json")
		if !ok {
			runTime = at.Add(time.Second) // unknown time: older than it is everything
		} else if runTime.After(at) {
			continue
		}
		if !e.IsDir() {
			poison(name, name, "not a run's folder", runTime)
			continue
		}
		if !ok {
			poison(name, file, unread, runTime)
			continue
		}
		raw, err := fs.ReadFile(fsys, file)
		var rf resultsFile
		if err != nil || json.Unmarshal(raw, &rf) != nil {
			poison(name, file, unread, runTime)
			continue
		}
		if rf.Results == nil {
			poison(name, file, "results.json has no list of results", runTime)
			continue
		}
		times := map[string]int{} // how often the run has each test
		nameless := false
		for _, r := range *rf.Results {
			times[EscapeSegment(r.ID)]++
			nameless = nameless || r.ID == "" // cannot be attributed to a test
		}
		if nameless {
			poison(name, file, unread, runTime)
		}
		for _, r := range *rf.Results {
			if r.ID == "" {
				continue
			}
			key := EscapeSegment(r.ID)
			r.File, r.When, r.run = file, runTime, runTime
			if r.At != "" {
				if t, err := time.Parse(time.RFC3339, r.At); err == nil {
					r.When = t.UTC().Truncate(time.Second)
				} else {
					r.Bad = "bad at: " + r.At
				}
			}
			if r.When.After(at) {
				r.Bad, r.late = "dated after the time judged at", true
			}
			if times[key] > 1 {
				r.Bad = "test appears twice in one run"
			}
			if r.Bad != "" {
				bad[key] = append(bad[key], r)
			} else if cur, have := out.Newest[key]; !have || !r.When.Before(cur.When) {
				out.Newest[key] = r
			}
		}
	}
	for key, rs := range bad {
		good, have := out.Newest[key]
		for _, r := range rs { // the last one that counts is named
			if !have || r.hides(good) {
				out.Newest[key] = r
			}
		}
	}
	return out, nil
}

// hides says whether r, a bad entry, counts before good. Its own time proves nothing, so good has to be newer
// than it in every way: of a later run, and dated after r's run and r's own time. One dated after the judged time
// may be newer than all.
func (r Result) hides(good Result) bool {
	return r.late || good.run.Before(r.run) || !good.When.After(r.run) || !good.When.After(r.When)
}

// ---- captures ----

// Capture is one capture.json plus where it sits.
type Capture struct {
	Dir          string // relative to the captures root, ends in the taken-at folder
	FolderKind   string // kind path from the folder names
	FolderTarget string // target from the folder names
	Kind         string
	Target       string
	TakenAt      time.Time // from the folder name when it is valid
	Outcome      string
	Error        string
	Files        []string
	Version      string
	Collector    string
	Source       string // the address the collector reached (capture.json "source")
	StandIn      bool   // capture.json "stand_in": true, a stand-in made it; absent means real
	Err          error  // non-nil: the capture is unreadable
	itself       bool   // Dir itself is the evidence: it is a link or a file where a folder belongs, or cannot be read
}

// Envelope is the file that stands for the whole capture as evidence: its capture.json, or what is in the
// place of its folder.
func (c Capture) Envelope() string {
	if c.itself {
		return c.Dir
	}
	return c.Dir + "/capture.json"
}

type captureJSON struct {
	Kind      string   `json:"kind"`
	Version   string   `json:"version"`
	Collector string   `json:"collector"`
	Target    string   `json:"target"`
	Source    string   `json:"source"`
	TakenAt   string   `json:"taken_at"`
	Outcome   string   `json:"outcome"`
	Error     string   `json:"error"`
	Files     []string `json:"files"`
	StandIn   bool     `json:"stand_in"`
}

// Captures indexes the newest capture per (kind path, target) taken from the folder names.
type Captures struct {
	byKey map[string]Capture
	all   []Capture // every capture at or before the judged time, for History
	fsys  fs.FS
}

// ReadFile reads one raw file of a capture. The name must be one the capture lists, a plain
// file name with no folders, so a capture.json cannot point outside its own folder.
func (c *Captures) ReadFile(cp Capture, name string) ([]byte, error) {
	listed := false
	for _, f := range cp.Files {
		if f == name {
			listed = true
		}
	}
	if !listed || c.fsys == nil || strings.Contains(name, "/") || !fs.ValidPath(name) {
		return nil, fmt.Errorf("%s: not in the capture", name)
	}
	return fs.ReadFile(c.fsys, path.Join(cp.Dir, name))
}

func capKey(kind, target string) string { return kind + "\x00" + target }

// Newest returns the newest capture (any outcome, readable or not) for the folder-derived
// kind path and target. ok is false when there is none.
func (c *Captures) Newest(kind, target string) (Capture, bool) {
	cp, ok := c.byKey[capKey(kind, target)]
	return cp, ok
}

// History returns every capture of a kind and target (target matched case-insensitively, as
// lookupCapture does) taken at or before the judged time, oldest first.
func (c *Captures) History(kind, target string) []Capture {
	var out []Capture
	for _, cp := range c.all {
		if cp.FolderKind == kind && strings.EqualFold(cp.FolderTarget, target) {
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return newerCapture(out[j], out[i]) })
	return out
}

// All returns the selected captures sorted by Dir.
func (c *Captures) All() []Capture {
	out := make([]Capture, 0, len(c.byKey))
	for _, cp := range c.byKey {
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dir < out[j].Dir })
	return out
}

// versionAt is the index in parts of the kind's last part, its version (v1, v2, also V1), or -1. A kind has a name
// before it.
func versionAt(parts []string) int {
	for i, p := range parts {
		if i > 0 && len(p) > 1 && (p[0] == 'v' || p[0] == 'V') && strings.Trim(p[1:], "0123456789") == "" {
			return i
		}
	}
	return -1
}

// LoadCaptures walks captures/<kind...>/<target>/<taken-at>/. Capture identity comes from the folder
// names: a kind ends with its version, below it are the targets, and below each target the times
// (YYYY-MM-DDTHHMMSSZ). For each (kind path, target) the newest folder at or before at wins whatever it
// holds, so a bad capture never lets an older one win. One with no readable capture.json, with a kind,
// target or taken_at that disagrees with the folders, or with a name that is not a valid time, is
// unreadable, and so is a link or a file in the place of a target's or a time's folder (one with a bad name
// is treated as the newest of its pair, since its time is unknown). A link above those says of no target
// what it hides, so it is an error.
func LoadCaptures(fsys fs.FS, at time.Time) (*Captures, error) {
	c := &Captures{byKey: map[string]Capture{}, fsys: fsys}
	if err := c.walk(nil, at); err != nil {
		return nil, err
	}
	return c, nil
}

// walk reads the folder that parts name.
func (c *Captures) walk(parts []string, at time.Time) error {
	dir := path.Join(append([]string{"."}, parts...)...)
	version := versionAt(parts)
	targets := version >= 0 && len(parts) == version+1
	times := version >= 0 && len(parts) == version+2
	entries, err := fs.ReadDir(c.fsys, dir)
	if err != nil {
		if times {
			c.addBad(parts, time.Time{}, true, fmt.Errorf("the target's folder cannot be read: %s", reason(err)))
			return nil
		}
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if temporary(name) {
			continue
		}
		p := append(parts[:len(parts):len(parts)], name)
		stamp, stamped := parseStamp(name)
		file := e.Type().IsRegular()
		switch {
		case times && e.IsDir(), !targets && e.IsDir() && len(p) > 2 && versionAt(p) < 0 && (stamped || c.hasEnvelope(p)):
			c.add(p, at)
		case e.IsDir():
			if err := c.walk(p, at); err != nil {
				return err
			}
		case times && file && name == "capture.json":
			c.addBad(parts, time.Time{}, false, errors.New("capture.json is in the target's folder, not in one with its time"))
		case times && (stamped || !file):
			if !stamped || !stamp.After(at) {
				c.addBad(p, stamp, true, errors.New("not a folder, and no link is followed"))
			}
		case targets && !file:
			c.addBad(p, time.Time{}, true, errors.New("the target's folder is not a folder, and no link is followed"))
		case !file || targets && name == "capture.json":
			return fmt.Errorf("%s is not a folder of a kind or a target, and no link is followed", path.Join(p...))
		}
	}
	return nil
}

// hasEnvelope: a kind with no version has its times where there is a capture.json.
func (c *Captures) hasEnvelope(parts []string) bool {
	_, err := fs.Stat(c.fsys, path.Join(append(parts[:len(parts):len(parts)], "capture.json")...))
	return !errors.Is(err, fs.ErrNotExist)
}

// addBad adds an unreadable capture for what parts name: a target, or a time of one.
func (c *Captures) addBad(parts []string, taken time.Time, itself bool, why error) {
	n := versionAt(parts) + 1
	kind, target := strings.Join(parts[:n], "/"), parts[n]
	c.keep(Capture{Dir: path.Join(parts...), FolderKind: kind, FolderTarget: target, Kind: kind, Target: target, TakenAt: taken,
		Err: why, itself: itself})
}

// add reads the capture in the folder that parts name.
func (c *Captures) add(parts []string, at time.Time) {
	n := len(parts)
	dir, name := path.Join(parts...), parts[n-1]
	cp := Capture{Dir: dir, FolderKind: strings.Join(parts[:n-2], "/"), FolderTarget: parts[n-2]}
	cp.Kind, cp.Target = cp.FolderKind, cp.FolderTarget
	folderTime, ok := parseStamp(name)
	if ok && folderTime.After(at) {
		return
	}
	if !ok {
		cp.Err = fmt.Errorf("folder name %q is not YYYY-MM-DDTHHMMSSZ", name)
		c.keep(cp)
		return
	}
	cp.TakenAt = folderTime
	raw, err := fs.ReadFile(c.fsys, cp.Envelope())
	var cj captureJSON
	switch {
	case errors.Is(err, fs.ErrNotExist):
		cp.Err = errors.New("no capture.json: the collection did not finish")
	case err != nil:
		cp.Err = fmt.Errorf("capture.json: %s", reason(err))
	case json.Unmarshal(raw, &cj) != nil:
		cp.Err = fmt.Errorf("capture.json is not valid JSON")
	default:
		cp.Version, cp.Collector, cp.Source, cp.StandIn = cj.Version, cj.Collector, cj.Source, cj.StandIn
		cp.Outcome, cp.Error, cp.Files = cj.Outcome, cj.Error, cj.Files
		cp.Kind, cp.Target = cj.Kind, cj.Target
		t, terr := time.Parse(time.RFC3339, cj.TakenAt)
		switch {
		case terr != nil:
			cp.Err = fmt.Errorf("taken_at: %v", terr)
		case !t.UTC().Equal(folderTime):
			cp.Err = fmt.Errorf("taken_at %s disagrees with folder %s", cj.TakenAt, name)
		case cj.Kind != cp.FolderKind:
			cp.Err = fmt.Errorf("kind %q disagrees with folder %q", cj.Kind, cp.FolderKind)
		case cj.Target != cp.FolderTarget:
			cp.Err = fmt.Errorf("target %q disagrees with folder %q", cj.Target, cp.FolderTarget)
		}
	}
	c.keep(cp)
}

func (c *Captures) keep(cp Capture) {
	c.all = append(c.all, cp)
	key := capKey(cp.FolderKind, cp.FolderTarget)
	if prev, have := c.byKey[key]; !have || newerCapture(cp, prev) {
		c.byKey[key] = cp
	}
}

// newerCapture orders by time, then folder path. A capture with a bad folder name (zero
// time) beats everything: its real time is unknown, so it must not be skipped.
func newerCapture(a, b Capture) bool {
	az, bz := a.TakenAt.IsZero(), b.TakenAt.IsZero()
	switch {
	case az && !bz:
		return true
	case bz && !az:
		return false
	case !a.TakenAt.Equal(b.TakenAt):
		return a.TakenAt.After(b.TakenAt)
	}
	return a.Dir > b.Dir
}

// loadSite reads and validates site.yaml. The manifest is returned whenever it could be
// loaded, even if it has problems, so tests.yaml can still be checked against it.
func loadSite(fsys fs.FS) (*manifest.Manifest, MaxAges, []string) {
	raw, err := fs.ReadFile(fsys, "site.yaml")
	if err != nil {
		return nil, MaxAges{}, []string{"site.yaml: " + said(err)}
	}
	m, err := manifest.Load(bytes.NewReader(raw))
	if err != nil {
		return nil, MaxAges{}, []string{"site.yaml: " + said(err)}
	}
	m.ReadScreens(fsys)
	var problems []string
	for _, f := range manifest.Check(m, nil) {
		if f.Level == manifest.Error {
			problems = append(problems, fmt.Sprintf("site.yaml: %s: %s", f.Path, f.Msg))
		}
	}
	problems = append(problems, designProblems(fsys, m)...)
	return m, maxAgesOf(m), printables(problems)
}

// designProblems are the rules that need the design folder or the gap ID rules: names that
// escape to the same ID segment, and switch templates that are not there.
func designProblems(fsys fs.FS, m *manifest.Manifest) []string {
	var out []string
	collide := func(where string, names []string) {
		seen := map[string]string{}
		sort.Strings(names)
		for _, n := range names {
			e := EscapeSegment(n)
			if p, ok := seen[e]; ok {
				out = append(out, fmt.Sprintf("site.yaml: %s: %q and %q escape to the same ID segment %q", where, p, n, e))
			}
			seen[e] = n
		}
	}
	reef := m.Format() == manifest.FormatReef
	var ids []string
	for _, e := range m.Entities() {
		ids = append(ids, e.ID)
	}
	collide("entity ids", ids)
	keys := func(n int, f func(add func(string))) []string {
		var k []string
		f(func(s string) { k = append(k, s) })
		return k
	}
	for id, d := range m.Devices {
		if b := d.BMC; b != nil {
			collide("devices."+id+".bmc.firmware", keys(0, func(a func(string)) {
				for k := range b.Firmware {
					a(k)
				}
			}))
			collide("devices."+id+".bmc.bios", keys(0, func(a func(string)) {
				for k := range b.BIOS {
					a(k)
				}
			}))
		}
		if sw := d.Switch; sw != nil {
			collide("devices."+id+".switch.ports", keys(0, func(a func(string)) {
				for k := range sw.Ports {
					a(k)
				}
			}))
			if sw.Config != "" && !reef { // in `reef: 1` siteFileProblems looks
				if !fs.ValidPath(sw.Config) {
					out = append(out, fmt.Sprintf("site.yaml: devices.%s.switch.config: %q is not a path inside the design folder", id, sw.Config))
				} else if st, err := fs.Stat(fsys, sw.Config); err != nil && !errors.Is(err, fs.ErrNotExist) {
					out = append(out, fmt.Sprintf("site.yaml: devices.%s.switch.config: %q cannot be read: %s", id, sw.Config, reason(err)))
				} else if err != nil {
					out = append(out, fmt.Sprintf("site.yaml: devices.%s.switch.config: %q is not in the design folder", id, sw.Config))
				} else if !st.Mode().IsRegular() {
					out = append(out, fmt.Sprintf("site.yaml: devices.%s.switch.config: %q is not a file", id, sw.Config))
				}
			}
		}
	}
	if reef {
		out = append(out, siteFileProblems(fsys, m)...)
	}
	out = append(out, cuttleProblems(fsys, m)...)
	sort.Strings(out)
	return out
}

// siteFileProblems holds a `reef: 1` design to its folder site/: each file that the site manifest names is there, and
// nothing else is.
func siteFileProblems(fsys fs.FS, m *manifest.Manifest) []string {
	var out []string
	named := map[string]bool{}
	for _, n := range m.NamedFiles() {
		at := fmt.Sprintf("site.yaml: %s: %q ", n.At, n.File)
		if !fs.ValidPath(n.File) || !strings.HasPrefix(n.File, manifest.SiteDir+"/") {
			out = append(out, at+"is not a path in the folder "+manifest.SiteDir+"/, where every file that the design names lies")
			continue
		}
		named[n.File] = true
		if st, err := fs.Stat(fsys, n.File); errors.Is(err, fs.ErrNotExist) {
			out = append(out, at+"is not in the design folder")
		} else if err != nil {
			out = append(out, at+"cannot be read: "+reason(err))
		} else if !st.Mode().IsRegular() {
			out = append(out, at+"is not a file")
		}
	}
	err := fs.WalkDir(fsys, manifest.SiteDir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case p == manifest.SiteDir && errors.Is(err, fs.ErrNotExist):
			return nil
		case err != nil:
			out = append(out, fmt.Sprintf("%s cannot be read: %s", p, reason(err)))
			return fs.SkipDir
		case !d.IsDir() && !named[p]:
			out = append(out, p+": nothing in site.yaml names this file")
		}
		return nil
	})
	if err != nil {
		out = append(out, manifest.SiteDir+" cannot be read: "+reason(err))
	}
	return out
}

// cuttleProblems holds every plc.cuttle to system.yaml: the instance must be an
// instance it declares and the unit an assigned unit, and the unit's folder must be there.
func cuttleProblems(fsys fs.FS, m *manifest.Manifest) []string {
	var out []string
	var sys *manifest.System
	var sysErr error
	loaded := false
	for _, id := range sortedDeviceIDs(m) {
		p := m.Devices[id].PLC
		if p == nil || p.Cuttle == nil || !manifest.ValidCuttleName(p.Cuttle.Instance) || !manifest.ValidCuttleName(p.Cuttle.Unit) {
			continue // a bad name was reported by the manifest check
		}
		if !loaded {
			sys, sysErr = manifest.ReadSystem(fsys, m.Format())
			loaded = true
		}
		at := "site.yaml: devices." + id + ".plc.cuttle"
		if sysErr != nil {
			out = append(out, at+": "+sysErr.Error())
			continue
		}
		hi, hu := sys.Has(p.Cuttle.Instance, p.Cuttle.Unit)
		if !hi {
			out = append(out, fmt.Sprintf("%s.instance: %q is not an instance in %s", at, p.Cuttle.Instance, m.Format().SystemFile()))
		}
		if !hu {
			out = append(out, fmt.Sprintf("%s.unit: %q is not an assigned unit in %s", at, p.Cuttle.Unit, m.Format().SystemFile()))
		}
		dir := m.Format().UnitDir(p.Cuttle.Unit)
		if st, err := fs.Stat(fsys, dir); err != nil || !st.IsDir() {
			out = append(out, fmt.Sprintf("%s.unit: %s is not a folder of the design", at, dir))
		}
	}
	return out
}

// maxAgesOf reads site.max-age; a bad value was already reported by the manifest check.
func maxAgesOf(m *manifest.Manifest) MaxAges {
	var a MaxAges
	for k, v := range m.Site.MaxAge {
		d, err := manifest.ParseAge(v)
		if err != nil {
			continue
		}
		switch k {
		case "results":
			a.Results = d
		case "redfish-inventory":
			a.RedfishInventory = d
		case "running-config":
			a.RunningConfig = d
		case "naut-check":
			a.NautCheck = d
		case "logix-diff":
			a.LogixDiff = d
		case "reef.instance":
			a.Instance = d
		case "incus-inventory":
			a.IncusInventory = d
		case "kube-inventory":
			a.KubeInventory = d
		case "port-look":
			a.PortLook = d
		}
	}
	return a
}

// checkCovers: every test covers only entities the design declares (matched
// case-insensitively, like the rest of the design names).
func checkCovers(m *manifest.Manifest, tests []Test) []string {
	known := map[string]bool{}
	for _, e := range m.Entities() {
		known[strings.ToLower(e.ID)] = true
	}
	var bad []string
	for _, t := range tests {
		for _, c := range t.Covers {
			if !known[strings.ToLower(c)] {
				bad = append(bad, fmt.Sprintf("tests.yaml: test %q covers %q, which site.yaml does not declare", t.ID, c))
			}
		}
	}
	return bad
}

// renderSwitches renders every declared switch template. A template that does not parse or
// execute is a design problem (exit 2); a file that designProblems could not find was already reported.
func renderSwitches(fsys fs.FS, m *manifest.Manifest) (map[string]string, []string) {
	out := map[string]string{}
	var probs []string
	for _, id := range sortedDeviceIDs(m) {
		sw := m.Devices[id].Switch
		if sw == nil || sw.Config == "" || !fs.ValidPath(sw.Config) {
			continue
		}
		raw, err := fs.ReadFile(fsys, sw.Config)
		if err != nil {
			if st, serr := fs.Stat(fsys, sw.Config); serr == nil && st.Mode().IsRegular() {
				probs = append(probs, fmt.Sprintf("site.yaml: devices.%s.switch.config: %q cannot be read: %s", id, sw.Config, reason(err)))
			}
			continue
		}
		text, err := swconf.Render(string(raw), swconf.FromIntent(id, sw))
		if err != nil {
			probs = append(probs, fmt.Sprintf("site.yaml: devices.%s.switch.config: %s does not render: %v", id, sw.Config, err))
			continue
		}
		if m.Devices[id].Switch.OS == "lantronix-webstax" {
			for _, h := range invalidVlanLists(swconf.Parse(text)) {
				probs = append(probs, fmt.Sprintf("site.yaml: devices.%s.switch.config: %s renders %q, which is not a valid VLAN list (ids 1-4094 as plain digits, ranges ascending)", id, sw.Config, h))
			}
		}
		out[id] = text
	}
	return out, probs
}
