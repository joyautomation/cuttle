package gap

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/joyautomation/reef/internal/purity"
)

var update = flag.Bool("update", false, "rewrite golden files")

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func runCase(t *testing.T, name string) *Report {
	t.Helper()
	dir := filepath.Join("testdata", name)
	at, err := os.ReadFile(filepath.Join(dir, "at"))
	if err != nil {
		t.Fatal(err)
	}
	var opts []Option
	if raw, err := os.ReadFile(filepath.Join(dir, "unit-trees.json")); err == nil {
		var ids map[string]string
		if err := json.Unmarshal(raw, &ids); err != nil {
			t.Fatal(err)
		}
		trees := map[string]UnitTree{}
		for u, id := range ids {
			trees[u] = UnitTree{ID: id}
		}
		opts = append(opts, WithUnitTrees(trees))
	}
	rep, err := Run(os.DirFS(filepath.Join(dir, "design")), os.DirFS(filepath.Join(dir, "captures")),
		os.DirFS(filepath.Join(dir, "results")), mustTime(t, strings.TrimSpace(string(at))), MaxAges{}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestGolden(t *testing.T) {
	cases := map[string]int{"allok": 0, "mixed": 1, "emptyplan": 1, "cuttle-held": 1, "switch-scope-full": 1, "switch-scope-declared": 1, "switch-green": 0, "switch-present-only": 0, "switch-unread": 0, "switch-green-stray-on-server": 0, "host-ok-stray-switch": 0, "switch-green-only-extras": 0, "switch-green-stale-capture": 1, "switch-green-test-failed": 1, "switch-green-test-none": 1, "switch-green-test-stale": 1, "incus-scope-full": 1, "incus-scope-declared": 1, "incus-guest-limits-host": 1, "wide-site": 1, "incus-guest-limits-cluster": 1, "webstax-vlan-list": 1, "webstax-vlan-range": 1, "webstax-vlan-list-named": 1, "webstax-vlan-name-absent": 1, "webstax-vlan-template-list": 1, "webstax-vlan-invalid-list": 1, "webstax-vlan-list-declared": 1, "webstax-vlan-list-after-block": 1, "fsos-vlan-list-like": 1, "webstax-vlan-list-children": 1, "reef-water": 1, "reef-unverified": 1, "reef-results": 1}
	for name, exit := range cases {
		t.Run(name, func(t *testing.T) {
			rep := runCase(t, name)
			if rep.ExitCode() != exit {
				t.Errorf("exit = %d, want %d", rep.ExitCode(), exit)
			}
			j, err := rep.JSON()
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{"want.txt": rep.Text(), "want.json": string(j)}
			for f, g := range got {
				p := filepath.Join("testdata", name, f)
				if *update {
					os.WriteFile(p, []byte(g), 0o644)
				}
				w, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				if string(w) != g {
					t.Errorf("%s differs from golden:\n%s", f, g)
				}
			}
			// byte-stable
			j2, _ := runCase(t, name).JSON()
			if string(j) != string(j2) {
				t.Error("output not stable across runs")
			}
		})
	}
}

// Specific behaviours, asserted directly so they fail on their own, not only against goldens.
func TestMixedStatuses(t *testing.T) {
	rep := runCase(t, "mixed")
	want := map[string][2]string{ // id -> status, freshness
		"baseline/t-none/result":                  {StatusUnobserved, None},
		"baseline/t-skip/result":                  {StatusUnobserved, None},
		"baseline/t-fail/result":                  {StatusFailed, Fresh},
		"baseline/t-block/result":                 {StatusBlocked, Fresh},
		"baseline/t-man/result":                   {StatusManual, None},
		"baseline/t-man-unsigned/result":          {StatusManual, Fresh},
		"baseline/t-stale/result":                 {StatusOK, Stale},
		"baseline/t-newest/result":                {StatusOK, Fresh},
		"baseline/t-future/result":                {StatusUnobserved, None},
		"baseline/x-9/result":                     {StatusUnexpected, Fresh},
		"baseline/results/run/2026-11-20t000000z": {StatusUnreadable, None},
	}
	got := map[string]Finding{}
	for _, f := range rep.Findings {
		got[f.ID] = f
	}
	for id, w := range want {
		f, ok := got[id]
		if !ok {
			t.Errorf("missing finding %s", id)
			continue
		}
		if f.Status != w[0] || f.Freshness != w[1] {
			t.Errorf("%s = %s/%s, want %s/%s", id, f.Status, f.Freshness, w[0], w[1])
		}
	}
	if got["baseline/t-stale/result"].Open != true {
		t.Error("stale ok must be open")
	}
	if got["baseline/x-9/result"].Open {
		t.Error("unexpected must not be open")
	}
	for i := 1; i < len(rep.Findings); i++ {
		if rep.Findings[i-1].ID >= rep.Findings[i].ID {
			t.Error("findings not sorted by ID")
		}
	}
}

func TestManualSignedIsOK(t *testing.T) {
	rep := runCase(t, "allok")
	for _, f := range rep.Findings {
		if f.Status != StatusOK || f.Open {
			t.Errorf("%s = %s open=%v", f.ID, f.Status, f.Open)
		}
	}
	if len(rep.Findings) != 2 {
		t.Errorf("want ok findings kept, got %d", len(rep.Findings))
	}
}

func TestEmptyPlanNeverDone(t *testing.T) {
	rep := runCase(t, "emptyplan")
	if rep.Summary.Open != 1 || rep.ExitCode() != 1 {
		t.Errorf("empty plan must be open: %+v", rep.Summary)
	}
}

func TestMaxAgeBoundary(t *testing.T) {
	d := withSite(fstest.MapFS{"tests.yaml": {Data: []byte("tests:\n - {id: a, mode: auto}\n")}})
	r := fstest.MapFS{"2026-12-01T000000Z/results.json": {Data: []byte(`{"results":[{"id":"a","status":"PASS","at":"2026-12-01T00:00:00Z"}]}`)}}
	for at, want := range map[string]string{"2026-12-07T23:59:59Z": Fresh, "2026-12-08T00:00:00Z": Stale} {
		rep, err := Run(d, fstest.MapFS{}, r, mustTime(t, at), MaxAges{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Findings[0].Freshness != want {
			t.Errorf("at %s: %s, want %s", at, rep.Findings[0].Freshness, want)
		}
	}
	rep, _ := Run(d, fstest.MapFS{}, r, mustTime(t, "2026-12-07T00:00:00Z"), MaxAges{Results: time.Hour})
	if rep.Findings[0].Freshness != Stale {
		t.Error("custom max age ignored")
	}
}

func TestDesignErrors(t *testing.T) {
	bad := map[string]string{
		"missing":   "",
		"dup":       "tests:\n - {id: a, mode: auto}\n - {id: a, mode: auto}\n",
		"mode":      "tests:\n - {id: a, mode: sometimes}\n",
		"noid":      "tests:\n - {mode: auto}\n",
		"unknown":   "tests:\n - {id: a, mode: auto, bogus: 1}\n",
		"caseclash": "tests:\n - {id: A, mode: auto}\n - {id: a, mode: auto}\n",
	}
	for name, y := range bad {
		d := withSite(fstest.MapFS{})
		if y != "" {
			d["tests.yaml"] = &fstest.MapFile{Data: []byte(y)}
		}
		_, err := Run(d, fstest.MapFS{}, fstest.MapFS{}, time.Now(), MaxAges{})
		if _, ok := err.(*DesignError); !ok {
			t.Errorf("%s: want DesignError, got %v", name, err)
		}
	}
}

func TestDesignHashChanges(t *testing.T) {
	a := withSite(fstest.MapFS{"tests.yaml": {Data: []byte("tests: []\n")}})
	b := withSite(fstest.MapFS{"tests.yaml": {Data: []byte("tests: []\n")}})
	b["notes.txt"] = &fstest.MapFile{Data: []byte("x")}
	da, _ := LoadDesign(a)
	db, _ := LoadDesign(b)
	if da.Hash == db.Hash || !strings.HasPrefix(da.Hash, "sha256:") {
		t.Error("hash must cover every design file")
	}
}

func TestCapturesNewestAtOrBefore(t *testing.T) {
	fsys := os.DirFS("testdata/caps/captures")
	const rf = "redfish-inventory/v1"
	caps, err := LoadCaptures(fsys, mustTime(t, "2026-12-12T12:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	// newest at-or-before is the unreachable one: no fallback to the older ok capture,
	// and the 12-13 capture is after --at.
	c, ok := caps.Newest(rf, "node1")
	if !ok || c.Outcome != "unreachable" || c.Err != nil || !strings.HasSuffix(c.Dir, "2026-12-12T080000Z") {
		t.Fatalf("node1 = %+v ok=%v", c, ok)
	}
	// folder says 08:00, capture.json says 09:00: unreadable, and still found
	if c, ok := caps.Newest(rf, "node2"); !ok || c.Err == nil {
		t.Errorf("taken_at mismatch must be an unreadable capture, got %+v ok=%v", c, ok)
	}
	// bad JSON: unreadable, found under the folder-derived key, target not rewritten
	if c, ok := caps.Newest(rf, "node3"); !ok || c.Err == nil || c.Target != "node3" {
		t.Errorf("bad json must be unreadable, got %+v ok=%v", c, ok)
	}
	// target in capture.json differs from the folder: unreadable, Target keeps the JSON value
	if c, ok := caps.Newest(rf, "node4"); !ok || c.Err == nil || c.Target != "other" || c.FolderTarget != "node4" {
		t.Errorf("target mismatch = %+v ok=%v", c, ok)
	}
	// a folder that is not YYYY-MM-DDTHHMMSSZ is unreadable and beats the valid one
	if c, ok := caps.Newest(rf, "node5"); !ok || c.Err == nil {
		t.Errorf("bad folder name = %+v ok=%v", c, ok)
	}
	if _, ok := caps.Newest("running-config/fsos/v1", "sw1"); !ok {
		t.Error("nested kind folder not found")
	}
	early, _ := LoadCaptures(fsys, mustTime(t, "2026-12-09T00:00:00Z"))
	if _, ok := early.Newest(rf, "node1"); ok {
		t.Error("capture after --at was used")
	}
	late, _ := LoadCaptures(fsys, mustTime(t, "2026-12-14T00:00:00Z"))
	if c, _ := late.Newest(rf, "node1"); c.Outcome != "ok" || !strings.HasSuffix(c.Dir, "2026-12-13T080000Z") {
		t.Errorf("late node1 = %+v", c)
	}
}

// withSite adds a minimal valid site.yaml to a design.
func withSite(d fstest.MapFS) fstest.MapFS {
	d["site.yaml"] = &fstest.MapFile{Data: []byte("argonaut: 1\nsite: {id: t}\n")}
	return d
}

func resultsFS(runs map[string]string) fstest.MapFS {
	m := fstest.MapFS{}
	for run, body := range runs {
		m[run+"/results.json"] = &fstest.MapFile{Data: []byte(body)}
	}
	return m
}

func baselineAt(t *testing.T, r fstest.MapFS, at string) map[string]Finding {
	t.Helper()
	d := withSite(fstest.MapFS{"tests.yaml": {Data: []byte("tests:\n - {id: a, mode: auto}\n")}})
	rep, err := Run(d, fstest.MapFS{}, r, mustTime(t, at), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]Finding{}
	for _, f := range rep.Findings {
		m[f.ID] = f
	}
	return m
}

func TestUnreadableRunPoisonsOlderPass(t *testing.T) {
	pass := `{"results":[{"id":"a","status":"PASS","at":"2026-12-10T00:00:00Z"}]}`
	r := resultsFS(map[string]string{"2026-12-10T000000Z": pass, "2026-12-11T000000Z": "{broken"})
	f := baselineAt(t, r, "2026-12-12T00:00:00Z")["baseline/a/result"]
	if f.Status != StatusUnreadable || !f.Open {
		t.Errorf("older pass beat an unreadable run: %+v", f)
	}
	// a newer readable result wins over the unreadable older run
	r["2026-12-11T120000Z/results.json"] = &fstest.MapFile{Data: []byte(`{"results":[{"id":"a","status":"PASS","at":"2026-12-11T12:00:00Z"}]}`)}
	if f := baselineAt(t, r, "2026-12-12T00:00:00Z")["baseline/a/result"]; f.Status != StatusOK {
		t.Errorf("newer pass = %+v", f)
	}
	// an unreadable run after --at does not count
	if f := baselineAt(t, resultsFS(map[string]string{"2026-12-10T000000Z": pass, "2026-12-11T000000Z": "{broken"}), "2026-12-10T12:00:00Z")["baseline/a/result"]; f.Status != StatusOK {
		t.Errorf("future unreadable run counted: %+v", f)
	}
}

func TestBadEntriesCountAsNewest(t *testing.T) {
	old := `{"results":[{"id":"a","status":"PASS","at":"2026-12-09T00:00:00Z"}]}`
	for name, body := range map[string]string{
		"bad at":   `{"results":[{"id":"a","status":"PASS","at":"yesterday"}]}`,
		"twice":    `{"results":[{"id":"a","status":"PASS","at":"2026-12-10T00:00:00Z"},{"id":"a","status":"PASS","at":"2026-12-10T00:00:00Z"}]}`,
		"twice-ci": `{"results":[{"id":"a","status":"PASS"},{"id":"A","status":"FAIL"}]}`,
	} {
		r := resultsFS(map[string]string{"2026-12-09T000000Z": old, "2026-12-10T000000Z": body})
		if f := baselineAt(t, r, "2026-12-12T00:00:00Z")["baseline/a/result"]; f.Status != StatusUnreadable {
			t.Errorf("%s: %+v", name, f)
		}
	}
	r := resultsFS(map[string]string{"2026-12-09T000000Z": old, "2026-12-10T000000Z": `{"results":[{"id":"a","status":"MAYBE","at":"2026-12-10T00:00:00Z"}]}`})
	if f := baselineAt(t, r, "2026-12-12T00:00:00Z")["baseline/a/result"]; f.Status != StatusUnreadable {
		t.Errorf("unknown status: %+v", f)
	}
}

func TestResultMatchedCaseInsensitively(t *testing.T) {
	d := withSite(fstest.MapFS{"tests.yaml": {Data: []byte("tests:\n - {id: HW-03, mode: auto}\n")}})
	r := resultsFS(map[string]string{"2026-12-10T000000Z": `{"results":[{"id":"hw-03","status":"PASS","at":"2026-12-10T00:00:00Z"}]}`})
	rep, err := Run(d, fstest.MapFS{}, r, mustTime(t, "2026-12-11T00:00:00Z"), MaxAges{})
	if err != nil || rep.Findings[0].Status != StatusOK || len(rep.Findings) != 1 {
		t.Errorf("%v %+v", err, rep)
	}
}

func TestResultTimesTruncatedToSeconds(t *testing.T) {
	r := resultsFS(map[string]string{"2026-12-10T000000Z": `{"results":[{"id":"a","status":"PASS","at":"2026-12-10T00:00:00.9Z"}]}`})
	f := baselineAt(t, r, "2026-12-10T00:00:00Z")["baseline/a/result"]
	if f.Status != StatusOK || f.Evidence[0].TakenAt != "2026-12-10T00:00:00Z" {
		t.Errorf("%+v", f)
	}
}

func TestOnlyCompactFolderTimeAccepted(t *testing.T) {
	r := resultsFS(map[string]string{"2026-12-10T00:00:00Z": `{"results":[{"id":"a","status":"PASS"}]}`})
	f := baselineAt(t, r, "2026-12-12T00:00:00Z")
	if f["baseline/a/result"].Status == StatusOK {
		t.Error("RFC 3339 folder name must not be accepted")
	}
}

func TestEverySubtestDirSurvivesClone(t *testing.T) {
	// git does not store empty directories: each testdata case needs a tracked file in every dir.
	filepath.WalkDir("testdata", func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			es, _ := os.ReadDir(p)
			if len(es) == 0 {
				t.Errorf("%s is empty and would vanish on a fresh clone", p)
			}
		}
		return nil
	})
}

func TestEscapeAndValidID(t *testing.T) {
	cases := map[string]string{
		"HW-03":     "hw-03",
		"a/b":       "a_2fb",
		"a..b":      "a._2eb",
		"+ip route": "_2bip_20route",
		"snake_x":   "snake_5fx",
		"":          "_",
		"é":         "_c3_a9",
	}
	for in, want := range cases {
		got := EscapeSegment(in)
		if got != want {
			t.Errorf("Escape(%q) = %q, want %q", in, got, want)
		}
		if !ValidID("x/" + got) {
			t.Errorf("escaped %q invalid", got)
		}
	}
	for _, bad := range []string{"", "A/b", "a b", "a..b", strings.Repeat("a", 201), "a/é", "a:b"} {
		if ValidID(bad) {
			t.Errorf("ValidID(%q) = true", bad)
		}
	}
	for _, ok := range []string{"baseline/hw-03/result", "a.b/c_d", strings.Repeat("a", 200)} {
		if !ValidID(ok) {
			t.Errorf("ValidID(%q) = false", ok)
		}
	}
}

func TestOverlongIDFolds(t *testing.T) {
	long := strings.Repeat("k", 300)
	id := BuildID("switch", "sw1", "config", long)
	id2 := BuildID("switch", "sw1", "config", long+"x")
	if len(id) != MaxIDLen || !ValidID(id) || id == id2 || id != BuildID("switch", "sw1", "config", long) {
		t.Errorf("fold: len=%d %s", len(id), id)
	}
	if !strings.HasPrefix(id, "switch/sw1/config/kkkk") || !strings.Contains(id[len(id)-13:], "-") {
		t.Errorf("fold shape: %s", id)
	}
	// a huge entity still yields a valid ID, and a short ID is untouched
	if id := BuildID("switch", long, "config", long); !ValidID(id) {
		t.Errorf("huge entity: %s", id)
	}
	if BuildID("a", "b", "c", "d") != "a/b/c/d" {
		t.Error("short ID changed")
	}
}

func TestOverlongTestIDDoesNotFailRun(t *testing.T) {
	long := strings.Repeat("a", 300)
	d := withSite(fstest.MapFS{"tests.yaml": {Data: []byte("tests:\n - {id: " + long + ", mode: auto}\n")}})
	rep, err := Run(d, fstest.MapFS{}, fstest.MapFS{}, mustTime(t, "2026-12-12T00:00:00Z"), MaxAges{})
	if err != nil || !ValidID(rep.Findings[0].ID) {
		t.Errorf("%v %v", err, rep)
	}
}

var purityRule = purity.Rule{
	Allow: map[string]bool{
		"bytes": true, "crypto/sha256": true, "encoding/hex": true, "encoding/json": true, "errors": true,
		"fmt": true, "io": true, "io/fs": true, "net/netip": true, "path": true, "sort": true, "strings": true, "strconv": true,
		"time": true, "unicode": true, "unicode/utf8": true, "gopkg.in/yaml.v3": true,
		"github.com/joyautomation/reef/internal/manifest": true,
		"github.com/joyautomation/reef/internal/swconf":   true,
		"github.com/joyautomation/reef/internal/yamlfile": true,
	},
	SelfPrefix: "github.com/joyautomation/reef/internal/gap",
	DepsArg:    "./...",
}

func TestPurityRuleCatchesViolations(t *testing.T) { purityRule.SelfTest(t) }

func TestPurity(t *testing.T) { purityRule.Check(t) }

func TestCaptureTieBreakAndBadNames(t *testing.T) {
	at := mustTime(t, "2026-12-12T00:00:00Z")
	same := mustTime(t, "2026-12-10T08:00:00Z")
	if !newerCapture(Capture{Dir: "k/t/b", TakenAt: same}, Capture{Dir: "k/t/a", TakenAt: same}) ||
		newerCapture(Capture{Dir: "k/t/a", TakenAt: same}, Capture{Dir: "k/t/b", TakenAt: same}) {
		t.Error("equal TakenAt must break ties by higher Dir")
	}
	// two bad-named folders for one (kind, target): deterministic, higher Dir wins, unreadable
	fsys := fstest.MapFS{
		"k/v1/t/2026-12-10T080000Z/capture.json": {Data: []byte(`{"kind":"k/v1","target":"t","taken_at":"2026-12-10T08:00:00Z","outcome":"ok"}`)},
		"k/v1/t/aaa/capture.json":                {Data: []byte(`{}`)},
		"k/v1/t/zzz/capture.json":                {Data: []byte(`{}`)},
	}
	caps, err := LoadCaptures(fsys, at)
	if err != nil {
		t.Fatal(err)
	}
	c, ok := caps.Newest("k/v1", "t")
	if !ok || c.Err == nil || c.Dir != "k/v1/t/zzz" {
		t.Errorf("bad names: %+v ok=%v", c, ok)
	}
	if len(caps.All()) != 1 {
		t.Errorf("want one entry per pair, got %d", len(caps.All()))
	}
}

func TestMalformedRunFolderNameMakesEveryTestUnreadable(t *testing.T) {
	d := withSite(fstest.MapFS{"tests.yaml": {Data: []byte("tests:\n - {id: a, mode: auto}\n - {id: b, mode: manual}\n")}})
	r := resultsFS(map[string]string{
		"2026-12-10T000000Z": `{"results":[{"id":"a","status":"PASS","at":"2026-12-10T00:00:00Z"},{"id":"b","status":"PASS","by":"x","at":"2026-12-10T00:00:00Z"}]}`,
	})
	r["not-a-time/results.json"] = &fstest.MapFile{Data: []byte(`{"results":[]}`)}
	rep, err := Run(d, fstest.MapFS{}, r, mustTime(t, "2026-12-11T00:00:00Z"), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"baseline/a/result", "baseline/b/result"} {
		for _, f := range rep.Findings {
			if f.ID == id && f.Status != StatusUnreadable {
				t.Errorf("%s = %s", id, f.Status)
			}
		}
	}
	if rep.Summary.Status[StatusUnreadable] != 3 { // two tests + the bad run
		t.Errorf("summary %+v", rep.Summary.Status)
	}
}

// A rendered template that writes an invalid VLAN list is a design error, so the same
// literal line on the switch can never match and pass.
func TestInvalidTemplateVlanListIsDesignError(t *testing.T) {
	for _, line := range []string{"vlan 9-3", "vlan 10,+5", "vlan 007,8"} {
		d := fstest.MapFS{}
		for _, n := range []string{"site.yaml", "tests.yaml"} {
			b, _ := os.ReadFile(filepath.Join("testdata", "webstax-vlan-list", "design", n))
			d[n] = &fstest.MapFile{Data: b}
		}
		d["switches/sw1.tmpl"] = &fstest.MapFile{Data: []byte("hostname sw1\n!\n" + line + "\n!\nend\n")}
		_, err := Run(d, fstest.MapFS{}, fstest.MapFS{}, time.Now(), MaxAges{})
		de, ok := err.(*DesignError)
		if !ok || !strings.Contains(err.Error(), "sw1") || !strings.Contains(err.Error(), line) {
			t.Errorf("%q: want DesignError naming sw1 and the line, got %v (%T)", line, err, de)
		}
	}
}

// `by` is on a baseline finding's evidence only when the result has a signer (allok signs, mixed's
// results have an empty by): the golden files hold it, and this says so on purpose.
func TestEvidenceByOnlyWhenSigned(t *testing.T) {
	for dir, want := range map[string]bool{"allok": true, "mixed": false} {
		b, err := os.ReadFile("testdata/" + dir + "/want.json")
		if err != nil {
			t.Fatal(err)
		}
		if has := strings.Contains(string(b), `"by":`); has != want {
			t.Errorf("%s: by present = %v, want %v", dir, has, want)
		}
	}
}
