package gap

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

const plcSite = `argonaut: 1
site: {id: t}
devices:
  plc1:
    kind: plc
    plc: {addr: 10.99.30.2, cuttle: {instance: lab-1, unit: unit-a}, logix: true}
  plc2:
    kind: plc
    unverified: "assumed"
    plc: {addr: 10.99.30.3, cuttle: {instance: lab-1, unit: unit-b}}
  plc3:
    kind: plc
    plc: {addr: 10.99.30.4, cuttle: {instance: lab-1, unit: unit-c}}
`

// The device IDs (plc1..3) differ from the unit names on purpose: a check that keyed a capture by
// the device would pass the lab's plc1/plc1 and fail here.
func plcDesign() fstest.MapFS { return plcDesignOf(plcSite) }

func plcDesignOf(site string) fstest.MapFS {
	return designFS(site, "tests:\n - {id: plc-01, mode: auto, covers: [plc1]}\n", map[string]string{
		"cuttle/system.yaml":                "version: 1\ninstances:\n  - name: lab-1\nassign:\n  - { unit: unit-a, on: lab-1 }\n  - { unit: unit-b, on: lab-1 }\n  - { unit: unit-c, on: lab-1 }\n",
		"cuttle/units/unit-a/nautilus.yaml": "name: a\n",
		"cuttle/units/unit-b/nautilus.yaml": "name: b\n",
		"cuttle/units/unit-c/nautilus.yaml": "name: c\n",
	})
}

type plcCap struct{ out, exit, source, outcome string }

func putPLC(m fstest.MapFS, kind, target, stamp string, c plcCap) {
	file := NautCheckFile
	if kind == LogixDiffKind {
		file = LogixDiffFile
	}
	if c.outcome == "" {
		c.outcome = "ok"
	}
	dir := kind + "/" + target + "/" + stamp + "/"
	taken := fmt.Sprintf("%s-%s-%sT%s:%s:%sZ", stamp[0:4], stamp[5:7], stamp[8:10], stamp[11:13], stamp[13:15], stamp[15:17])
	files := "[]"
	if c.outcome == "ok" {
		m[dir+file] = &fstest.MapFile{Data: []byte(c.out)}
		m[dir+ExitCodeFile] = &fstest.MapFile{Data: []byte(c.exit + "\n")}
		files = fmt.Sprintf(`[%q,%q]`, file, ExitCodeFile)
	}
	m[dir+"capture.json"] = &fstest.MapFile{Data: []byte(fmt.Sprintf(
		`{"kind":%q,"version":"1","collector":"t","target":%q,"source":%q,"taken_at":%q,"outcome":%q,"error":"","files":%s}`,
		kind, target, c.source, taken, c.outcome, files))}
}

func plcReport(t *testing.T, caps fstest.MapFS) map[string]Finding {
	t.Helper()
	rep, err := Run(plcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Finding{}
	for _, f := range rep.Findings {
		out[f.ID] = f
	}
	return out
}

const stamp = "2026-12-12T110000Z"

const cleanCheck = `{"schema":1,"files":3,"errors":0,"warnings":1,"infos":0,"diagnostics":[{"file":"a.st","line":2,"severity":"warning","id":"st/unused","message":"free text"}]}`

func brokenCheck(n int) string {
	d := ""
	for i := 0; i < n; i++ {
		d += `{"file":"broken.st","line":5,"col":6,"severity":"error","id":"st/compile","message":"x"},`
	}
	return `{"schema":1,"errors":1,"diagnostics":[` + d + `{"file":"Main/Run.ST","line":1,"severity":"error","id":"","message":"y"}]}`
}

func TestPLCCheckClean(t *testing.T) {
	caps := fstest.MapFS{}
	putPLC(caps, NautCheckKind, "unit-a", stamp, plcCap{cleanCheck, "0", "10.99.30.2", ""})
	got := plcReport(t, caps)
	f := want(t, got, "plc/unit-a/check", StatusOK, Fresh)
	if f.Open || f.Observed != "0 errors, 1 warning" || len(f.Tests) != 1 {
		t.Errorf("%+v", f)
	}
	for id := range got {
		if strings.HasPrefix(id, "plc/unit-a/check/") {
			t.Errorf("a warning opened %s", id)
		}
	}
	want(t, got, "plc/unit-a/logix", StatusUnobserved, None) // logix is on, nothing captured
	want(t, got, "plc/unit-b/check", StatusUnverified, None)
	want(t, got, "plc/unit-c/check", StatusUnobserved, None)
}

func TestPLCCheckErrorsOnePerDiagnostic(t *testing.T) {
	caps := fstest.MapFS{}
	putPLC(caps, NautCheckKind, "unit-a", stamp, plcCap{brokenCheck(2), "1", "10.99.30.2", ""})
	got := plcReport(t, caps)
	want(t, got, "plc/unit-a/check", StatusDiffers, Fresh)
	f := want(t, got, "plc/unit-a/check/broken.st_3a5_3ast_2fcompile", StatusDiffers, Fresh)
	if !f.Open || !strings.Contains(f.Observed, "(2 times)") || strings.Contains(f.Observed, "free text") {
		t.Errorf("%+v", f) // duplicates merged, no message text
	}
	want(t, got, "plc/unit-a/check/main_2frun.st_3a1_3a", StatusDiffers, Fresh)
}

func TestPLCCheckUnreadable(t *testing.T) {
	cases := map[string]plcCap{
		"schema 2":            {`{"schema":2,"diagnostics":[]}`, "0", "10.99.30.2", ""},
		"no schema":           {`{"diagnostics":[]}`, "0", "10.99.30.2", ""},
		"errors but exit 0":   {brokenCheck(1), "0", "10.99.30.2", ""},
		"exit 1 but no error": {cleanCheck, "1", "10.99.30.2", ""},
		"exit 2":              {cleanCheck, "2", "10.99.30.2", ""},
		"exit not a number":   {cleanCheck, "x", "10.99.30.2", ""},
		"unknown severity":    {`{"schema":1,"diagnostics":[{"severity":"fatal"}]}`, "1", "10.99.30.2", ""},
		"not json":            {`nope`, "0", "10.99.30.2", ""},
		"two objects":         {cleanCheck + cleanCheck, "0", "10.99.30.2", ""},
		"no source":           {cleanCheck, "0", "", ""},
	}
	for name, c := range cases {
		caps := fstest.MapFS{}
		putPLC(caps, NautCheckKind, "unit-a", stamp, c)
		f := want(t, plcReport(t, caps), "plc/unit-a/check", StatusUnreadable, Fresh)
		if !f.Open {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

func TestPLCCheckSourceStaleAndOutcome(t *testing.T) {
	caps := fstest.MapFS{}
	putPLC(caps, NautCheckKind, "unit-a", stamp, plcCap{cleanCheck, "0", "10.99.30.9", ""})
	want(t, plcReport(t, caps), "plc/unit-a/check", StatusDiffers, Fresh) // the wrong PLC is never ok

	caps = fstest.MapFS{}
	putPLC(caps, NautCheckKind, "unit-a", "2026-12-10T110000Z", plcCap{cleanCheck, "0", "10.99.30.2", ""})
	if f := want(t, plcReport(t, caps), "plc/unit-a/check", StatusOK, Stale); !f.Open {
		t.Errorf("a stale capture must be open: %+v", f)
	}

	caps = fstest.MapFS{}
	putPLC(caps, NautCheckKind, "unit-a", "2026-12-12T100000Z", plcCap{cleanCheck, "0", "10.99.30.2", ""})
	putPLC(caps, NautCheckKind, "unit-a", stamp, plcCap{outcome: "error", source: "10.99.30.2"})
	want(t, plcReport(t, caps), "plc/unit-a/check", StatusUnreachable, Fresh) // never falls back to the older ok
}

const logixOK = `{"schema":1,"ok":true,"complete":true,"summary":{},"items":[{"kind":"tag","name":"A","verdict":"SAME"},{"kind":"tag","name":"B","verdict":"EQUIVALENT-TEXT"}]}`
const logixChanged = `{"schema":1,"ok":false,"complete":true,"items":[{"kind":"routine","name":"Main/Run","verdict":"CHANGED"},{"kind":"tag","name":"A","verdict":"SAME"}]}`
const logixRefused = `{"schema":1,"ok":false,"complete":false,"cause":"free","items":[{"kind":"routine","name":"Main/R2","verdict":"REFUSED"},{"kind":"aoi","name":"X","verdict":"NOT-CARRIED"},{"kind":"tag","name":"T","verdict":"CHANGED"}]}`
const logixIncompleteNoItems = `{"schema":1,"ok":false,"complete":false,"cause":"could not render","items":[]}`

func TestPLCLogix(t *testing.T) {
	put := func(out, exit string) map[string]Finding {
		caps := fstest.MapFS{}
		putPLC(caps, LogixDiffKind, "unit-a", stamp, plcCap{out, exit, "10.99.30.2", ""})
		return plcReport(t, caps)
	}
	got := put(logixOK, "0")
	if f := want(t, got, "plc/unit-a/logix", StatusOK, Fresh); f.Open {
		t.Errorf("%+v", f)
	}
	got = put(logixChanged, "1")
	want(t, got, "plc/unit-a/logix", StatusDiffers, Fresh)
	want(t, got, "plc/unit-a/logix/routine_3amain_2frun", StatusDiffers, Fresh)
	got = put(logixRefused, "3")
	if f := want(t, got, "plc/unit-a/logix", StatusUnobserved, Fresh); !f.Open {
		t.Errorf("refused must be open: %+v", f)
	}
	want(t, got, "plc/unit-a/logix/routine_3amain_2fr2", StatusUnobserved, Fresh)
	want(t, got, "plc/unit-a/logix/aoi_3ax", StatusUnobserved, Fresh)
	want(t, got, "plc/unit-a/logix/tag_3at", StatusDiffers, Fresh)
	got = put(logixIncompleteNoItems, "3") // incomplete with no item: still open
	if f := want(t, got, "plc/unit-a/logix", StatusUnobserved, Fresh); !f.Open {
		t.Errorf("%+v", f)
	}
}

func TestPLCLogixUnreadable(t *testing.T) {
	cases := map[string][2]string{
		"ok true, exit 1":      {strings.Replace(logixChanged, `"ok":false`, `"ok":true`, 1), "1"},
		"ok false, exit 0":     {strings.Replace(logixOK, `"ok":true`, `"ok":false`, 1), "0"},
		"exit 0 incomplete":    {strings.Replace(logixOK, `"complete":true`, `"complete":false`, 1), "0"},
		"exit 0 with a change": {strings.Replace(logixChanged, `"ok":false`, `"ok":true`, 1), "0"},
		"exit 3 but complete":  {strings.Replace(logixRefused, `"complete":false`, `"complete":true`, 1), "3"},
		"exit 2":               {logixOK, "2"},
		"schema 2":             {strings.Replace(logixOK, `"schema":1`, `"schema":2`, 1), "0"},
		"unknown verdict":      {strings.Replace(logixOK, "SAME", "MAYBE", 1), "0"},
		"refused but complete": {strings.Replace(strings.Replace(logixRefused, `"complete":false`, `"complete":true`, 1), `"ok":false`, `"ok":true`, 1), "0"},
		"missing items":        {`{"schema":1,"ok":true,"complete":true}`, "0"},
	}
	for name, c := range cases {
		caps := fstest.MapFS{}
		putPLC(caps, LogixDiffKind, "unit-a", stamp, plcCap{c[0], c[1], "10.99.30.2", ""})
		if f := want(t, plcReport(t, caps), "plc/unit-a/logix", StatusUnreadable, Fresh); !f.Open {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

func TestPLCLogixOffIsIgnored(t *testing.T) {
	caps := fstest.MapFS{}
	putPLC(caps, LogixDiffKind, "unit-c", stamp, plcCap{logixOK, "0", "10.99.30.4", ""})
	got := plcReport(t, caps)
	f := want(t, got, "plc/unit-c/logix", StatusUnexpected, Fresh)
	if f.Open {
		t.Errorf("%+v", f)
	}
}

func TestPLCLongAndCollidingNames(t *testing.T) {
	long := strings.Repeat("Very/Long/Routine.Name", 20)
	out := fmt.Sprintf(`{"schema":1,"ok":false,"complete":true,"items":[{"kind":"routine","name":%q,"verdict":"CHANGED"},{"kind":"tag","name":"Ab","verdict":"CHANGED"},{"kind":"tag","name":"aB","verdict":"REFUSED"}]}`, long)
	out = strings.Replace(out, `"complete":true`, `"complete":false`, 1)
	caps := fstest.MapFS{}
	putPLC(caps, LogixDiffKind, "unit-a", stamp, plcCap{out, "3", "10.99.30.2", ""})
	got := plcReport(t, caps) // Run fails on a bad or duplicate ID
	n := 0
	for id := range got {
		if strings.HasPrefix(id, "plc/unit-a/logix/routine_") {
			n++
			if len(id) > MaxIDLen || !ValidID(id) {
				t.Errorf("bad ID %q", id)
			}
		}
	}
	if n != 1 {
		t.Errorf("long name findings: %d", n)
	}
	f := want(t, got, "plc/unit-a/logix/tag_3aab", StatusDiffers, Fresh) // merged, worst status
	if f.Observed != "CHANGED; REFUSED" {
		t.Errorf("%+v", f)
	}
}
