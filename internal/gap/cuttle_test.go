package gap

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/joyautomation/reef/internal/manifest"
)

const (
	treeA = "1111111111111111111111111111111111111111"
	treeB = "2222222222222222222222222222222222222222"
)

func instanceJSON(instance, unit, tree, apply, health string) string {
	return fmt.Sprintf(`{"schema":"reef.instance/v1","instance":%q,"units":[{"unit":%q,"commit":"c","tree":%q,"applied_at":"2026-12-12T10:00:00Z","apply_result":%q,"health":%q}],"requests":[]}`,
		instance, unit, tree, apply, health)
}

// putInstance writes a reef.instance/v1 capture; standIn adds the envelope's marker.
func putInstance(m fstest.MapFS, instance, stamp, doc string, standIn bool) {
	dir := InstanceKind + "/" + instance + "/" + stamp + "/"
	taken := fmt.Sprintf("%s-%s-%sT%s:%s:%sZ", stamp[0:4], stamp[5:7], stamp[8:10], stamp[11:13], stamp[13:15], stamp[15:17])
	m[dir+InstanceFile] = &fstest.MapFile{Data: []byte(doc)}
	mark := ""
	if standIn {
		mark = `,"stand_in":true`
	}
	m[dir+"capture.json"] = &fstest.MapFile{Data: []byte(fmt.Sprintf(
		`{"kind":%q,"version":"1","collector":"t","target":%q,"source":%q,"taken_at":%q,"outcome":"ok","error":"","files":[%q]%s}`,
		InstanceKind, instance, instance, taken, InstanceFile, mark))}
}

func appliedReport(t *testing.T, design fstest.MapFS, caps fstest.MapFS, trees map[string]UnitTree) map[string]Finding {
	t.Helper()
	rep, err := Run(design, caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{}, WithUnitTrees(trees))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Finding{}
	for _, f := range rep.Findings {
		out[f.ID] = f
	}
	return out
}

var treesA = map[string]UnitTree{"unit-a": {ID: treeA}}

func TestPLCAppliedPass(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", stamp, instanceJSON("lab-1", "unit-a", treeA, "ok", "ok"), false)
	f := want(t, appliedReport(t, plcDesign(), caps, treesA), "plc/unit-a/applied", StatusOK, Fresh)
	if f.Open || len(f.Tests) != 1 {
		t.Errorf("%+v", f)
	}
}

func TestPLCAppliedFailures(t *testing.T) {
	cases := map[string]struct {
		doc    string
		status string
	}{
		"unit not listed":    {instanceJSON("lab-1", "unit-x", treeA, "ok", "ok"), StatusMissing},
		"tree differs":       {instanceJSON("lab-1", "unit-a", treeB, "ok", "ok"), StatusDiffers},
		"unit stopped":       {instanceJSON("lab-1", "unit-a", "", "ok", "ok"), StatusDiffers},
		"apply failed":       {instanceJSON("lab-1", "unit-a", treeA, "failed", "ok"), StatusDiffers},
		"unhealthy":          {instanceJSON("lab-1", "unit-a", treeA, "ok", "degraded"), StatusDiffers},
		"empty apply result": {instanceJSON("lab-1", "unit-a", treeA, "", "ok"), StatusDiffers},
		"another instance":   {instanceJSON("lab-2", "unit-a", treeA, "ok", "ok"), StatusDiffers},
		"not json":           {"nope", StatusUnreadable},
		"no instance":        {`{"schema":"reef.instance/v1","units":[]}`, StatusUnreadable},
		"no schema":          {strings.Replace(instanceJSON("lab-1", "unit-a", treeA, "ok", "ok"), `"schema":"reef.instance/v1",`, "", 1), StatusUnreadable},
		"a null schema":      {strings.Replace(instanceJSON("lab-1", "unit-a", treeA, "ok", "ok"), `"reef.instance/v1"`, "null", 1), StatusUnreadable},
	}
	for name, c := range cases {
		caps := fstest.MapFS{}
		putInstance(caps, "lab-1", stamp, c.doc, false)
		f := want(t, appliedReport(t, plcDesign(), caps, treesA), "plc/unit-a/applied", c.status, Fresh)
		if !f.Open {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

func TestPLCAppliedNeverPassesWithoutADesignTree(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", stamp, instanceJSON("lab-1", "unit-a", treeA, "ok", "ok"), false)
	for name, trees := range map[string]map[string]UnitTree{
		"none given":   nil,
		"a problem":    {"unit-a": {Problem: "has changes that are not committed"}},
		"empty id":     {"unit-a": {}},
		"another unit": {"unit-b": {ID: treeA}},
	} {
		f := want(t, appliedReport(t, plcDesign(), caps, trees), "plc/unit-a/applied", StatusUnobserved, Fresh)
		if !f.Open {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

func TestPLCAppliedMissingStaleAndUnverified(t *testing.T) {
	got := appliedReport(t, plcDesign(), fstest.MapFS{}, treesA)
	want(t, got, "plc/unit-a/applied", StatusUnobserved, None)
	want(t, got, "plc/unit-b/applied", StatusUnverified, None)

	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", "2026-12-10T110000Z", instanceJSON("lab-1", "unit-a", treeA, "ok", "ok"), false)
	if f := want(t, appliedReport(t, plcDesign(), caps, treesA), "plc/unit-a/applied", StatusOK, Stale); !f.Open {
		t.Errorf("a stale capture must be open: %+v", f)
	}
}

const realSite = `argonaut: 1
site: {id: t}
devices:
  plc1:
    kind: plc
    plc: {addr: 192.0.2.5, cuttle: {instance: lab-1, unit: unit-a}}
`

// A stand-in capture counts only on the virtual lab site. Absent marker means a real capture.
func TestPLCAppliedStandIn(t *testing.T) {
	doc := instanceJSON("lab-1", "unit-a", treeA, "ok", "ok")
	run := func(design fstest.MapFS, standIn bool) Finding {
		caps := fstest.MapFS{}
		putInstance(caps, "lab-1", stamp, doc, standIn)
		return appliedReport(t, design, caps, treesA)["plc/unit-a/applied"]
	}
	labSite := strings.Replace(plcSite, "  plc3:", "  node9:\n    kind: server\n    bmc: {addr: 10.99.99.19, serial: SIM-N9-0001}\n  sw9:\n    kind: switch\n    switch: {os: fsos, mgmt: 10.99.10.9, hostkey: \""+manifest.LabSwitchHostKey("sw9")+"\", vlans: {1: a}}\n  plc3:", 1)
	if f := run(plcDesignOf(labSite), true); f.Status != StatusOK || f.Open {
		t.Errorf("stand-in on the lab site: %+v", f)
	}
	// 10.99.0.0/16 is private space a real site may use: addresses alone are not the lab.
	if f := run(plcDesign(), true); f.Status != StatusUnobserved {
		t.Errorf("stand-in on a PLC-only 10.99 site: %+v", f)
	}
	noKey := strings.Replace(labSite, manifest.LabSwitchHostKey("sw9"), manifest.LabSwitchHostKey("sw8"), 1)
	if f := run(plcDesignOf(noKey), true); f.Status != StatusUnobserved {
		t.Errorf("stand-in with a switch that lacks the lab key: %+v", f)
	}
	noSerial := strings.Replace(labSite, "SIM-N9-0001", "S9", 1)
	if f := run(plcDesignOf(noSerial), true); f.Status != StatusUnobserved {
		t.Errorf("stand-in with a BMC that lacks a lab serial: %+v", f)
	}
	f := run(plcDesignOf(realSite), true)
	if f.Status != StatusUnobserved || !f.Open || !strings.Contains(f.Observed, "stand-in") {
		t.Errorf("stand-in on another site: %+v", f)
	}
	if f := run(plcDesignOf(realSite), false); f.Status != StatusOK {
		t.Errorf("a real capture on another site: %+v", f)
	}
	// One real device makes the whole site not the lab's.
	mixed := strings.Replace(labSite, "SIM-N9-0001", "REAL-1", 1)
	if f := run(plcDesignOf(mixed), true); f.Status != StatusUnobserved {
		t.Errorf("stand-in on a mixed site: %+v", f)
	}
	// A stand-in that shows a wrong tree is a failure on the lab site, and nothing anywhere else.
	caps := fstest.MapFS{}
	putInstance(caps, "lab-1", stamp, instanceJSON("lab-1", "unit-a", treeB, "ok", "ok"), true)
	for site, status := range map[string]string{labSite: StatusDiffers, realSite: StatusUnobserved} {
		if f := appliedReport(t, plcDesignOf(site), caps, treesA)["plc/unit-a/applied"]; f.Status != status || !f.Open {
			t.Errorf("want %s: %+v", status, f)
		}
	}
}

func TestPLCAppliedUnexpectedInstance(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "other-9", stamp, instanceJSON("other-9", "unit-a", treeA, "ok", "ok"), false)
	f := want(t, appliedReport(t, plcDesign(), caps, treesA), "plc/other-9/instance", StatusUnexpected, Fresh)
	if f.Open {
		t.Errorf("%+v", f)
	}
}

func TestPLCCuttleDesignChecks(t *testing.T) {
	site := func(plc1, plc2 string) string {
		return "argonaut: 1\nsite: {id: t}\ndevices:\n  plc1: {kind: plc, plc: " + plc1 + "}\n  plc2: {kind: plc, plc: " + plc2 + "}\n"
	}
	a := "{addr: 10.99.30.2, cuttle: {instance: lab-1, unit: unit-a}}"
	b := "{addr: 10.99.30.3, cuttle: {instance: lab-1, unit: unit-b}}"
	cases := map[string]struct {
		site string
		want string
	}{
		"two PLCs on one unit":    {site(a, strings.Replace(b, "unit-b", "unit-a", 1)), "already the unit of plc1"},
		"instance not in system":  {site(a, strings.Replace(b, "lab-1", "lab-9", 1)), `"lab-9" is not an instance`},
		"unit not assigned":       {site(a, strings.Replace(b, "unit-b", "unit-z", 1)), `"unit-z" is not an assigned unit`},
		"unit name with a slash":  {site(a, strings.Replace(b, "unit-b", "../x", 1)), "is not a name"},
		"upper-case unit name":    {site(a, strings.Replace(b, "unit-b", "Unit-B", 1)), "is not a name"},
		"name over 63 characters": {site(a, strings.Replace(b, "unit-b", strings.Repeat("a", 64), 1)), "is not a name"},
		"logix without cuttle":    {site(a, "{addr: 10.99.30.3, logix: true}"), "needs plc.cuttle"},
		"the old project key":     {site(a, "{addr: 10.99.30.3, project: plc2}"), "project"},
		"the old tags key":        {site(a, "{addr: 10.99.30.3, tags: {}}"), "tags"},
	}
	for name, c := range cases {
		_, err := LoadDesign(plcDesignOf(c.site))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", name, c.want, err)
		}
	}
	// No cuttle/system.yaml at all.
	d := plcDesign()
	delete(d, "cuttle/system.yaml")
	if _, err := LoadDesign(d); err == nil || !strings.Contains(err.Error(), "system.yaml") {
		t.Errorf("no system.yaml: %v", err)
	}
	if _, err := LoadDesign(plcDesignOf(site(a, b))); err != nil {
		t.Errorf("a good design: %v", err)
	}
}

// A capture filed under a device's name (every capture before the cuttle layout was) must not
// collide with the finding of a unit of another name: Run fails on a duplicate ID.
func TestPLCCapturesUnderDeviceOrInstanceNamesDoNotCollide(t *testing.T) {
	caps := fstest.MapFS{}
	putPLC(caps, NautCheckKind, "plc1", stamp, plcCap{cleanCheck, "0", "10.99.30.2", ""})
	putPLC(caps, LogixDiffKind, "plc1", stamp, plcCap{logixOK, "0", "10.99.30.2", ""})
	putInstance(caps, "plc1", stamp, instanceJSON("plc1", "unit-a", treeA, "ok", "ok"), false)
	putInstance(caps, "unit-a", stamp, instanceJSON("unit-a", "unit-a", treeA, "ok", "ok"), false)
	got := appliedReport(t, plcDesign(), caps, treesA)
	want(t, got, "plc/unit-a/check", StatusUnobserved, None)
	want(t, got, "plc/unit-a/applied", StatusUnobserved, None)
	for _, id := range []string{"plc/plc1/check", "plc/plc1/logix", "plc/plc1/instance", "plc/unit-a/instance"} {
		if f := want(t, got, id, StatusUnexpected, Fresh); f.Open {
			t.Errorf("%+v", f)
		}
	}
}

// A unit listed twice is ambiguous: the last row must not decide.
func TestPLCAppliedDuplicateUnitNeverPasses(t *testing.T) {
	row := func(tree, apply string) string {
		return fmt.Sprintf(`{"unit":"unit-a","commit":"c","tree":%q,"applied_at":"2026-12-12T10:00:00Z","apply_result":%q,"health":"ok"}`, tree, apply)
	}
	for name, rows := range map[string][2]string{
		"bad then good": {row(treeB, "failed"), row(treeA, "ok")},
		"good then bad": {row(treeA, "ok"), row(treeB, "failed")},
		"both good":     {row(treeA, "ok"), row(treeA, "ok")},
	} {
		caps := fstest.MapFS{}
		putInstance(caps, "lab-1", stamp, `{"schema":"reef.instance/v1","instance":"lab-1","units":[`+rows[0]+","+rows[1]+`],"requests":[]}`, false)
		f := want(t, appliedReport(t, plcDesign(), caps, treesA), "plc/unit-a/applied", StatusDiffers, Fresh)
		if !f.Open {
			t.Errorf("%s: %+v", name, f)
		}
	}
}

// A file that says it is another schema is not read, even when its fields look the same.
func TestPLCAppliedOtherSchema(t *testing.T) {
	caps := fstest.MapFS{}
	doc := strings.Replace(instanceJSON("lab-1", "unit-a", treeA, "ok", "ok"), "reef.instance/v1", "cuttle.instance/v1", 1)
	putInstance(caps, "lab-1", stamp, doc, false)
	f := want(t, appliedReport(t, plcDesign(), caps, treesA), "plc/unit-a/applied", StatusUnreadable, Fresh)
	if !f.Open || !strings.Contains(f.Observed, "can't read") {
		t.Errorf("%+v", f)
	}
}

// unreadKinds are the kinds of an instance's capture that this version does not read.
var unreadKinds = []string{"cuttle-instance/v1", "cuttle-instance/v2", "cuttle-instance", "Cuttle-Instance/v1", "cuttle.instance/v1", "cuttle.instance/v3",
	"reef-instance/v1", "reef-instance/v2", "reef-instance", "reef.instance/v2", "reef.instance/v11", "reef.instance/V1", "Reef.Instance/v1", "reef.instance"}

// A capture of a kind this version does not read keeps the unit open: alone, and beside a good capture that is
// older than it, of the same time, or newer.
func TestPLCAppliedUnreadInstanceKind(t *testing.T) {
	for _, kind := range unreadKinds {
		for _, good := range []string{"", "2026-12-12T103000Z", stamp, "2026-12-12T113000Z"} {
			caps := fstest.MapFS{}
			if good != "" {
				putInstance(caps, "lab-1", good, instanceJSON("lab-1", "unit-a", treeA, "ok", "ok"), false)
				want(t, appliedReport(t, plcDesign(), caps, treesA), "plc/unit-a/applied", StatusOK, Fresh)
			}
			putUnread(caps, kind, "lab-1")
			got := appliedReport(t, plcDesign(), caps, treesA)
			f := want(t, got, "plc/unit-a/applied", StatusUnreadable, Fresh)
			if !f.Open || !strings.Contains(f.Observed, kind) || !strings.Contains(f.Observed, "can't read") {
				t.Errorf("%s, beside %q: %+v", kind, good, f)
			}
			for id, f := range got {
				if f.Status == StatusUnexpected {
					t.Errorf("%s: the declared instance is listed as unexpected too: %s", kind, id)
				}
			}
		}
	}
}

// One of a target the design does not declare is listed, as a stray reef.instance/v1 one is, each under an ID of its own.
func TestPLCUnreadInstanceKindOfAnotherTarget(t *testing.T) {
	caps := fstest.MapFS{}
	putInstance(caps, "lab-9", stamp, instanceJSON("lab-9", "unit-a", treeA, "ok", "ok"), false)
	for _, kind := range unreadKinds {
		putUnread(caps, kind, "lab-9")
	}
	got := appliedReport(t, plcDesign(), caps, treesA)
	for _, id := range []string{"cuttle-instance", "cuttle-instance_2fv2", "cuttle-instance_2f", "cuttle.instance", "cuttle.instance_2fv3", "reef-instance",
		"reef-instance_2fv2", "reef-instance_2f", "reef.instance_2fv2", "reef.instance_2fv11", "reef.instance_2f"} {
		want(t, got, "plc/lab-9/"+id, StatusUnexpected, Fresh)
	}
	// Spellings that escape alike are one finding.
	n := 0
	for id := range got {
		if id == "plc/lab-9/instance" || id == "plc/lab-9/reef.instance" || id == "plc/lab-9/reef.instance_2fv1" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d findings for reef.instance/v1 and its other spellings", n)
	}
}

func putUnread(m fstest.MapFS, kind, instance string) {
	m[kind+"/"+instance+"/"+stamp+"/capture.json"] = &fstest.MapFile{Data: []byte(fmt.Sprintf(
		`{"kind":%q,"version":"1","collector":"t","target":%q,"taken_at":"2026-12-12T11:00:00Z","outcome":"ok","files":[]}`,
		kind, instance))}
}
