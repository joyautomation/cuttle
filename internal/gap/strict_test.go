package gap

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/joyautomation/reef/internal/swconf"
)

// A stand-in's capture counts for no layer of a site that is not the virtual lab's, whatever it shows.
func TestStandInsCountForNoLayerOffTheLab(t *testing.T) {
	seen := map[string]bool{}
	for _, name := range []string{"switch-green", "cable-basic", "cable-guest", "incus-guest-limits-host", "incus-guest-limits-cluster", "cuttle-held", "wide-site"} {
		dir := filepath.Join("testdata", name)
		at, err := os.ReadFile(filepath.Join(dir, "at"))
		if err != nil {
			t.Fatal(err)
		}
		caps := fstest.MapFS{}
		if err := fs.WalkDir(os.DirFS(filepath.Join(dir, "captures")), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(filepath.Join(dir, "captures", p))
			if d.Name() == "capture.json" {
				b = []byte(strings.Replace(string(b), "{", `{"stand_in":true,`, 1))
			}
			caps[p] = &fstest.MapFile{Data: b}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		rep, err := Run(os.DirFS(filepath.Join(dir, "design")), caps, os.DirFS(filepath.Join(dir, "results")), mustTime(t, strings.TrimSpace(string(at))), MaxAges{})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range rep.Findings {
			if f.Layer == "baseline" {
				continue
			}
			seen[f.Layer] = true
			switch f.Status {
			case StatusOK, StatusDiffers, StatusMissing:
				t.Errorf("%s: %s is %s from a stand-in: %s", name, f.ID, f.Status, f.Observed)
			}
		}
	}
	// The layers that no case above has.
	stand := func(m fstest.MapFS) fstest.MapFS {
		for p, f := range m {
			if strings.HasSuffix(p, "/capture.json") {
				f.Data = []byte(strings.Replace(string(f.Data), "{", `{"stand_in":true,`, 1))
			}
		}
		return m
	}
	caps := fstest.MapFS{}
	putPLC(caps, NautCheckKind, "unit-a", stamp, plcCap{cleanCheck, "0", "10.99.30.2", ""})
	putPLC(caps, LogixDiffKind, "unit-a", stamp, plcCap{logixOK, "0", "10.99.30.2", ""})
	putInv(caps, BMCKind, "node1", stamp, invCap{files: map[string]string{"Systems-1.json": `{"SerialNumber":"S1"}`}, source: "192.0.2.1"})
	putInv(caps, KubeKind, "kc", stamp, kubeCap(nodesDoc(node("w1", "True")), ver131))
	site := strings.Replace(strings.Replace(plcSite, "devices:\n", "devices:\n  node1: {kind: server, bmc: {addr: 192.0.2.1, serial: S1}}\n", 1), "logix: false", "logix: true", 1)
	got := appliedReport(t, plcDesignOf(site), stand(caps), treesA)
	want(t, got, "plc/unit-a/check", StatusUnobserved, Fresh)
	want(t, got, "bmc/node1/present", StatusUnobserved, Fresh)
	want(t, got, "bmc/node1/serial", StatusUnobserved, Fresh)
	want(t, invReportOf(t, invDesign(), stand(caps)), "kube/kc/present", StatusUnobserved, Fresh)
	for _, l := range []string{"switch", "link", "incus", "plc"} {
		if !seen[l] {
			t.Errorf("no finding of layer %s was looked at", l)
		}
	}
}

// Where several things of one file are bad, the one that is named doesn't change from run to run.
func TestTheSameBadFileGivesTheSameWords(t *testing.T) {
	var ms, guests []string
	for i := range 12 {
		ms = append(ms, fmt.Sprintf(`{"server_name":"m%d"}`, i))
		guests = append(guests, fmt.Sprintf("  g%d: {kind: vm, in: hv, incus: {autostart: 7x}}\n", i))
	}
	first, firstErr := "", ""
	for range 30 {
		got := incusReport(t, incusCap("["+strings.Join(ms, ",")+"]", inst3))
		o := got["incus/hv/member/n1"].Observed
		_, err := LoadDesign(designFS("argonaut: 1\nsite: {id: t}\nguests:\n"+strings.Join(guests, ""), "tests: []\n", nil))
		if err == nil {
			t.Fatal("the design loads")
		}
		if first == "" {
			first, firstErr = o, err.Error()
		}
		if o != first || err.Error() != firstErr {
			t.Fatalf("%q and %q, %q and %q", first, o, firstErr, err)
		}
	}
	if !strings.Contains(first, `"m0"`) || !strings.Contains(firstErr, "guests.g0.") {
		t.Errorf("%q %q", first, firstErr)
	}
}

// Findings that come from odd names in the folders never share an ID, which would end the whole report.
func TestStraysNeverEndTheReport(t *testing.T) {
	caps := fstest.MapFS{}
	for _, kind := range []string{"running-config/fsos/v1", "running-config/other/v1", "running-config/OTHER/v1", "running-config/other/v2"} {
		for _, target := range []string{"ghost", "GHOST", "sw1"} {
			putInv(caps, kind, target, stamp, invCap{source: "192.0.2.2"})
		}
	}
	putInv(caps, "running-config/fsos/v1", "alone", stamp, invCap{})
	for _, kind := range []string{"reef-instance", "reef-instance/v1", "reef-instance/v2", "reef.instance/v1", "reef.instance/v2", "cuttle-instance/v1", "cuttle-instance/v2"} {
		putInv(caps, kind, "stray", stamp, invCap{})
	}
	results := fstest.MapFS{}
	for _, run := range []string{"Old", "old", "OLD"} {
		results[run+"/results.json"] = &fstest.MapFile{Data: []byte("{}")}
	}
	d := designFS("argonaut: 1\nsite: {id: t}\ndevices:\n  sw1: {kind: switch, switch: {os: fsos, mgmt: 192.0.2.2}}\n", "tests: [{id: a, mode: auto}]\n", nil)
	rep, err := Run(d, caps, results, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Finding{}
	for _, f := range rep.Findings {
		got[f.ID] = f
	}
	for _, id := range []string{"switch/ghost/present/running-config_2ffsos_2fv1", "switch/ghost/present/running-config_2fother_2fv1", "switch/ghost/present/running-config_2fother_2fv2",
		"switch/sw1/present/running-config_2fother_2fv1", "switch/alone/present", "plc/stray/instance", "plc/stray/reef-instance", "plc/stray/reef-instance_2f", "plc/stray/reef-instance_2fv2", "plc/stray/reef.instance_2fv2", "plc/stray/cuttle-instance", "plc/stray/cuttle-instance_2fv2"} {
		if f, ok := got[id]; !ok || f.Status != StatusUnexpected || f.Open {
			t.Errorf("%s: %+v", id, f)
		}
	}
	if _, ok := got["switch/sw1/present"]; !ok {
		t.Error("the switch's own finding is gone")
	}
	if f := got["baseline/results/run/old"]; f.Status != StatusUnreadable || len(f.Evidence) != 3 {
		t.Errorf("%+v", f)
	}
}

// git's own folder is no part of the design, at any depth: it isn't hashed, and no file in it can be named.
func TestGitsFolderIsNoPartOfTheDesign(t *testing.T) {
	const site = "argonaut: 1\nsite: {id: t}\ndevices:\n  s: {kind: switch, switch: {os: fsos, config: %s}}\n"
	load := func(config string, more map[string]string) (*Design, error) {
		files := map[string]string{"s.tmpl": "hostname s\n"}
		for k, v := range more {
			files[k] = v
		}
		return LoadDesign(designFS(fmt.Sprintf(site, config), "tests: []\n", files))
	}
	plain, err := load("s.tmpl", nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, more := range map[string]map[string]string{
		"a repository":     {".git/index": "1", ".git/HEAD": "x"},
		"one further down": {"cuttle/.git/index": "1"},
		"a work tree":      {".git": "gitdir: /somewhere\n"},
	} {
		if d, err := load("s.tmpl", more); err != nil || d.Hash != plain.Hash {
			t.Errorf("%s: %v", name, err)
		}
	}
	if d, err := load("s.tmpl", map[string]string{".gitignore": "x"}); err != nil || d.Hash == plain.Hash {
		t.Errorf(".gitignore is a file of the design: %v", err)
	}
	if _, err := load(".git/s.tmpl", map[string]string{".git/s.tmpl": "hostname s\n"}); err == nil || !strings.Contains(err.Error(), "is not in the design folder") {
		t.Errorf("a template in .git: %v", err)
	}
}

// Only the first document of a file would be read, so a second one is refused, as is a file past the limit.
func TestADesignFileIsOneDocumentOfBoundedSize(t *testing.T) {
	more := "---\ntests: []\n"
	big := strings.Repeat("# a line of a comment\n", 200000)
	sys := string(plcDesign()["cuttle/system.yaml"].Data)
	tests := string(plcDesign()["tests.yaml"].Data)
	for name, c := range map[string]struct{ file, text, want string }{
		"site.yaml, two":     {"site.yaml", plcSite + more, "more than one YAML document"},
		"tests.yaml, two":    {"tests.yaml", tests + more, "more than one YAML document"},
		"system.yaml, two":   {"cuttle/system.yaml", sys + more, "more than one YAML document"},
		"site.yaml, large":   {"site.yaml", plcSite + big, "larger than 4 MiB"},
		"tests.yaml, large":  {"tests.yaml", tests + big, "larger than 4 MiB"},
		"system.yaml, large": {"cuttle/system.yaml", sys + big, "larger than 4 MiB"},
	} {
		d := plcDesign()
		d[c.file] = &fstest.MapFile{Data: []byte(c.text)}
		if _, err := LoadDesign(d); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestManyResultsInOneRun(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"results":[{"id":"a","status":"PASS"}`)
	for i := range 100000 {
		fmt.Fprintf(&b, `,{"id":"x%d","status":"PASS"}`, i)
	}
	b.WriteString("]}")
	began := time.Now()
	res, err := LoadResults(resultsFS(map[string]string{"2026-12-10T000000Z": b.String()}), mustTime(t, atBMC))
	if err != nil || len(res.Newest) != 100001 {
		t.Fatalf("%v, %d results", err, len(res.Newest))
	}
	if d := time.Since(began); d > 20*time.Second { // each against each took minutes
		t.Errorf("%v", d)
	}
}

// A short list can name every VLAN many times, in one line or in many.
func TestVlanListsAreBounded(t *testing.T) {
	all := strings.TrimSuffix(strings.Repeat("1-4094,", 1000), ",")
	if ids, ok := parseVlanList(all); !ok || len(ids) != 4094 {
		t.Errorf("%d ids, %v", len(ids), ok)
	}
	if ids, ok := parseVlanList("30,1-3,2"); !ok || fmt.Sprint(ids) != "[30 1 2 3]" {
		t.Errorf("%v %v", ids, ok)
	}
	many := strings.Repeat("vlan 1-4094\n", 1000)
	d := designFS("argonaut: 1\nsite: {id: t}\ndevices:\n  s: {kind: switch, switch: {os: lantronix-webstax, mgmt: 192.0.2.2, config: s.tmpl}}\n", "tests: []\n", map[string]string{"s.tmpl": "vlan 7,8\n"})
	caps := fstest.MapFS{}
	putInv(caps, switchKind(webstaxOS), "s", stamp, invCap{files: map[string]string{"running-config.txt": many}, source: "192.0.2.2"})
	rep, err := Run(d, caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	blocks, _ := expandVlanLists([]swconf.Block{{Header: "vlan 1-4094", Lines: strings.Split(strings.Repeat("x\n", 100), "\n")}})
	if len(blocks) != 1 {
		t.Errorf("a list past the limit gave %d blocks", len(blocks))
	}
	if rep.Summary.Open == 0 {
		t.Error("nothing is open")
	}
	d["s.tmpl"] = &fstest.MapFile{Data: []byte(many)}
	if _, err := LoadDesign(d); err == nil || !strings.Contains(err.Error(), "not a valid VLAN list") {
		t.Errorf("a template past the limit: %.200v", err)
	}
}

// Many blocks with one header are one block, and that costs no more than their lines.
func TestOneHeaderManyTimes(t *testing.T) {
	var b strings.Builder
	for i := range 50000 {
		fmt.Fprintf(&b, "interface x\n line %d\n", i)
	}
	began := time.Now()
	if m := ConfigBlocks(b.String()); len(m) != 1 || len(m["interface_20x"].Lines) != 50000 {
		t.Errorf("%d blocks", len(m))
	}
	if d := time.Since(began); d > 20*time.Second {
		t.Errorf("%v", d)
	}
}

func TestPrintable(t *testing.T) {
	for in, want := range map[string]string{
		"node-1 é 中 \"x\" \\": "node-1 é 中 \"x\" \\",
		"a\x1b[2J\n\t\x7f":    `a\x1b[2J\n\t\x7f`,
		"\u009b31m\u202e":     `\u009b31m\u202e`,
		"\x9b\xff":            `\x9b\xff`,
		"\U000e0001":          `\U000e0001`,
	} {
		if got := Printable(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := string(escapeJSON([]byte("{\n\"a\u009b\U000e0001é\"\n}"))); got != "{\n\"a\\u009b\\udb40\\udc01é\"\n}" {
		t.Errorf("%q", got)
	}
}
