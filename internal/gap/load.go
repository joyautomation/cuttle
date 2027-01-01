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
// every file in the folder. Any problem with the design is one *DesignError that lists every
// problem found in both files, so exit 2 says everything to fix at once.
func LoadDesign(fsys fs.FS) (*Design, error) {
	site, ages, problems := loadSite(fsys)
	tests, tprobs := loadTests(fsys)
	problems = append(problems, tprobs...)
	var rendered map[string]string
	if site != nil {
		problems = append(problems, checkCovers(site, tests)...)
		problems = append(problems, cableDesignProblems(site)...)
		var rp []string
		rendered, rp = renderSwitches(fsys, site)
		problems = append(problems, rp...)
	}
	if len(problems) > 0 {
		return nil, &DesignError{errors.New(strings.Join(problems, "\n  "))}
	}
	h, err := hashTree(fsys)
	if err != nil {
		return nil, &DesignError{err}
	}
	return &Design{Site: site, Tests: tests, MaxAge: ages, Hash: h, SwitchConfig: rendered}, nil
}

// loadTests reads tests.yaml and returns every problem with it.
func loadTests(fsys fs.FS) ([]Test, []string) {
	raw, err := fs.ReadFile(fsys, "tests.yaml")
	if err != nil {
		return nil, []string{"tests.yaml: " + err.Error()}
	}
	var tf testsFile
	if err := yamlfile.Check(raw); err != nil {
		return nil, []string{"tests.yaml: " + err.Error()}
	}
	dec, err := yamlfile.Decoder(raw)
	if err != nil {
		return nil, []string{"tests.yaml: " + err.Error()}
	}
	dec.KnownFields(true)
	if err := dec.Decode(&tf); err != nil && !errors.Is(err, io.EOF) {
		return nil, []string{"tests.yaml: " + err.Error()}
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
	return tf.Tests, probs
}

// hashTree hashes file paths and contents in sorted path order.
func hashTree(fsys fs.FS) (string, error) {
	h := sha256.New()
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(b))
		h.Write(b)
		return nil
	})
	if err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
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

	When time.Time `json:"-"` // parsed At, or the run time when At is bad or empty
	File string    `json:"-"` // results.json path relative to the results root
	Bad  string    `json:"-"` // non-empty: the entry is unreadable, and why
}

type resultsFile struct {
	Run     string   `json:"run"`
	Site    string   `json:"site"`
	Results []Result `json:"results"`
}

// Results is the newest result per test, plus the unreadable runs.
type Results struct {
	Newest     map[string]Result // keyed by EscapeSegment(id)
	Unreadable []string          // run folder names whose results.json is bad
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

// LoadResults reads results/<run-at>/results.json for runs at or before at. For each test the
// newest result (by its own time, then run folder name) wins; results timed after at are
// ignored. Bad evidence never lets older evidence win: a bad entry still counts as the newest
// for its test, a test seen twice in one run is bad, and an unreadable run poisons every
// older result (see Results.PoisonedAt). A folder whose name is not a valid time is an
// unreadable run of unknown time, which poisons everything.
func LoadResults(fsys fs.FS, at time.Time) (*Results, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	out := &Results{Newest: map[string]Result{}}
	runOf := map[string]string{}
	poison := func(name string, t time.Time) {
		out.Unreadable = append(out.Unreadable, name)
		if !out.HasPoison || t.After(out.PoisonedAt) {
			out.PoisonedAt, out.HasPoison = t, true
		}
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		runTime, ok := parseStamp(e.Name())
		if !ok {
			poison(e.Name(), at.Add(time.Second)) // unknown time: older than it is everything
			continue
		}
		if runTime.After(at) {
			continue
		}
		file := path.Join(e.Name(), "results.json")
		raw, err := fs.ReadFile(fsys, file)
		var rf resultsFile
		if err != nil || json.Unmarshal(raw, &rf) != nil {
			poison(e.Name(), runTime)
			continue
		}
		var batch []Result
		runBad := false
		for _, r := range rf.Results {
			if r.ID == "" {
				runBad = true // cannot be attributed to a test
				continue
			}
			r.File = file
			r.When = runTime
			if r.At != "" {
				if t, err := time.Parse(time.RFC3339, r.At); err == nil {
					r.When = t.UTC().Truncate(time.Second)
				} else {
					r.Bad = "bad at: " + r.At
				}
			}
			if r.When.After(at) {
				continue
			}
			batch = append(batch, r)
		}
		if runBad {
			poison(e.Name(), runTime)
		}
		for _, r := range batch {
			key := EscapeSegment(r.ID)
			if dupInRun(batch, key) {
				r.Bad = "test appears twice in one run"
			}
			cur, have := out.Newest[key]
			if !have || r.When.After(cur.When) || (r.When.Equal(cur.When) && e.Name() > runOf[key]) {
				out.Newest[key] = r
				runOf[key] = e.Name()
			}
		}
	}
	sort.Strings(out.Unreadable)
	return out, nil
}

func dupInRun(batch []Result, key string) bool {
	n := 0
	for _, r := range batch {
		if EscapeSegment(r.ID) == key {
			n++
		}
	}
	return n > 1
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

// LoadCaptures walks captures/<kind...>/<target>/<taken-at>/capture.json. Capture identity
// comes from the folder names: the last folder is the time (YYYY-MM-DDTHHMMSSZ), the one
// before it the target, the rest the kind path. For each (kind path, target) the newest
// capture at or before at wins whatever its outcome and whether or not it can be read, so a
// bad capture never lets an older one win. A bad capture.json, a kind, target or taken_at that
// disagrees with the folders, or a folder whose name is not a valid time, is unreadable (a
// folder with a bad name is treated as the newest of its pair, since its time is unknown).
func LoadCaptures(fsys fs.FS, at time.Time) (*Captures, error) {
	c := &Captures{byKey: map[string]Capture{}, fsys: fsys}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "capture.json" {
			return nil
		}
		dir := path.Dir(p)
		parts := strings.Split(dir, "/")
		if len(parts) < 3 {
			return nil // needs kind/target/taken-at
		}
		cp := Capture{
			Dir:          dir,
			FolderKind:   strings.Join(parts[:len(parts)-2], "/"),
			FolderTarget: parts[len(parts)-2],
		}
		cp.Kind, cp.Target = cp.FolderKind, cp.FolderTarget
		folderTime, ok := parseStamp(parts[len(parts)-1])
		if ok && folderTime.After(at) {
			return nil
		}
		if !ok {
			cp.Err = fmt.Errorf("folder name %q is not YYYY-MM-DDTHHMMSSZ", parts[len(parts)-1])
		} else {
			cp.TakenAt = folderTime
			raw, rerr := fs.ReadFile(fsys, p)
			var cj captureJSON
			switch {
			case rerr != nil:
				cp.Err = rerr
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
					cp.Err = fmt.Errorf("taken_at %s disagrees with folder %s", cj.TakenAt, parts[len(parts)-1])
				case cj.Kind != cp.FolderKind:
					cp.Err = fmt.Errorf("kind %q disagrees with folder %q", cj.Kind, cp.FolderKind)
				case cj.Target != cp.FolderTarget:
					cp.Err = fmt.Errorf("target %q disagrees with folder %q", cj.Target, cp.FolderTarget)
				}
			}
		}
		c.all = append(c.all, cp)
		key := capKey(cp.FolderKind, cp.FolderTarget)
		if prev, have := c.byKey[key]; have && !newerCapture(cp, prev) {
			return nil
		}
		c.byKey[key] = cp
		return nil
	})
	if err != nil {
		return nil, err
	}
	return c, nil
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
		return nil, MaxAges{}, []string{"site.yaml: " + err.Error()}
	}
	m, err := manifest.Load(bytes.NewReader(raw))
	if err != nil {
		return nil, MaxAges{}, []string{"site.yaml: " + err.Error()}
	}
	m.ReadScreens(fsys)
	var problems []string
	for _, f := range manifest.Check(m, nil) {
		if f.Level == manifest.Error {
			problems = append(problems, fmt.Sprintf("site.yaml: %s: %s", f.Path, f.Msg))
		}
	}
	problems = append(problems, designProblems(fsys, m)...)
	return m, maxAgesOf(m), problems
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
			if sw.Config != "" {
				if !fs.ValidPath(sw.Config) {
					out = append(out, fmt.Sprintf("site.yaml: devices.%s.switch.config: %q is not a path inside the design folder", id, sw.Config))
				} else if st, err := fs.Stat(fsys, sw.Config); err != nil {
					out = append(out, fmt.Sprintf("site.yaml: devices.%s.switch.config: %q is not in the design folder", id, sw.Config))
				} else if !st.Mode().IsRegular() {
					out = append(out, fmt.Sprintf("site.yaml: devices.%s.switch.config: %q is not a file", id, sw.Config))
				}
			}
		}
	}
	out = append(out, cuttleProblems(fsys, m)...)
	sort.Strings(out)
	return out
}

// cuttleProblems holds every plc.cuttle to cuttle/system.yaml: the instance must be an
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
			sys, sysErr = manifest.ReadSystem(fsys)
			loaded = true
		}
		at := "site.yaml: devices." + id + ".plc.cuttle"
		if sysErr != nil {
			out = append(out, at+": "+sysErr.Error())
			continue
		}
		hi, hu := sys.Has(p.Cuttle.Instance, p.Cuttle.Unit)
		if !hi {
			out = append(out, fmt.Sprintf("%s.instance: %q is not an instance in cuttle/system.yaml", at, p.Cuttle.Instance))
		}
		if !hu {
			out = append(out, fmt.Sprintf("%s.unit: %q is not an assigned unit in cuttle/system.yaml", at, p.Cuttle.Unit))
		}
		if st, err := fs.Stat(fsys, manifest.CuttleUnitDir(p.Cuttle.Unit)); err != nil || !st.IsDir() {
			out = append(out, fmt.Sprintf("%s.unit: %s is not a folder of the design", at, manifest.CuttleUnitDir(p.Cuttle.Unit)))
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
		case "cuttle-instance":
			a.CuttleInstance = d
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
// execute is a design problem (exit 2); a missing file was already reported.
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
