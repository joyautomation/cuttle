package gap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func designFS(site, tests string, extra map[string]string) fstest.MapFS {
	d := fstest.MapFS{
		"site.yaml":  {Data: []byte(site)},
		"tests.yaml": {Data: []byte(tests)},
	}
	for k, v := range extra {
		d[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return d
}

const goodSite = "argonaut: 1\nsite: {id: t}\ndevices:\n  node1: {kind: server}\n  SW1: {kind: switch}\n"

func TestInvalidDesignIsDesignErrorListingFindings(t *testing.T) {
	cases := map[string]struct {
		d    fstest.MapFS
		want []string
	}{
		"no site.yaml":     {fstest.MapFS{"tests.yaml": {Data: []byte("tests: []\n")}}, []string{"site.yaml"}},
		"unknown key":      {designFS("argonaut: 1\nsite: {id: t}\nbogus: 1\n", "tests: []\n", nil), []string{"bogus"}},
		"manifest errors":  {designFS("argonaut: 1\nsite: {}\ndevices: {a: {kind: toaster}}\n", "tests: []\n", nil), []string{"site.id", "devices.a"}},
		"covers unknown":   {designFS(goodSite, "tests:\n - {id: t1, mode: auto, covers: [node1, node9]}\n", nil), []string{`covers "node9"`}},
		"id collision":     {designFS("argonaut: 1\nsite: {id: t}\ndevices:\n  A_b: {kind: server}\n  a_B: {kind: server}\n", "tests: []\n", nil), []string{"escape to the same ID"}},
		"firmware clash":   {designFS("argonaut: 1\nsite: {id: t}\ndevices:\n  n: {kind: server, bmc: {addr: 10.99.0.1, serial: S, firmware: {BIOS: '1', bios: '2'}}}\n", "tests: []\n", nil), []string{"escape to the same ID"}},
		"port clash":       {designFS("argonaut: 1\nsite: {id: t}\ndevices:\n  s: {kind: switch, switch: {os: fsos, vlans: {1: a}, ports: {P1: {mode: access, vlan: 1}, p1: {mode: access, vlan: 1}}}}\n", "tests: []\n", nil), []string{"escape to the same ID"}},
		"missing template": {designFS("argonaut: 1\nsite: {id: t}\ndevices:\n  s: {kind: switch, switch: {os: fsos, config: switches/s.tmpl}}\n", "tests: []\n", nil), []string{"switches/s.tmpl"}},
		"template escapes": {designFS("argonaut: 1\nsite: {id: t}\ndevices:\n  s: {kind: switch, switch: {os: fsos, config: ../x}}\n", "tests: []\n", nil), []string{"not a path inside"}},
		"bad max-age":      {designFS("argonaut: 1\nsite: {id: t, max-age: {results: forever}}\n", "tests: []\n", nil), []string{"site.max-age.results"}},
	}
	for name, c := range cases {
		_, err := LoadDesign(c.d)
		if _, ok := err.(*DesignError); !ok {
			t.Errorf("%s: want DesignError, got %v", name, err)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q missing from %q", name, w, err)
			}
		}
	}
	// every finding is listed, not only the first
	_, err := LoadDesign(designFS("argonaut: 1\nsite: {}\ndevices: {a: {kind: toaster}}\n", "tests: []\n", nil))
	if strings.Count(err.Error(), "site.yaml:") < 2 {
		t.Errorf("want both findings listed: %v", err)
	}
}

func TestCoversMatchCaseInsensitively(t *testing.T) {
	d := designFS(goodSite, "tests:\n - {id: t1, mode: auto, covers: [NODE1, sw1]}\n", nil)
	if _, err := LoadDesign(d); err != nil {
		t.Error(err)
	}
}

func TestMaxAgeFromSiteAndOverride(t *testing.T) {
	d := designFS("argonaut: 1\nsite: {id: t, max-age: {results: 2d, running-config: 12h, redfish-inventory: 3d}}\n", "tests: []\n", map[string]string{"switches/s.tmpl": "x"})
	ld, err := LoadDesign(d)
	if err != nil {
		t.Fatal(err)
	}
	want := MaxAges{Results: 48 * time.Hour, RunningConfig: 12 * time.Hour, RedfishInventory: 72 * time.Hour}
	if ld.MaxAge != want {
		t.Errorf("got %+v", ld.MaxAge)
	}
	// an explicit age wins over the design's
	got := MaxAges{Results: time.Hour}.overlay(ld.MaxAge)
	if got.Results != time.Hour || got.RunningConfig != 12*time.Hour {
		t.Errorf("overlay: %+v", got)
	}
}

func TestSiteMaxAgeReachesBaseline(t *testing.T) {
	d := designFS("argonaut: 1\nsite: {id: t, max-age: {results: 1h}}\n", "tests:\n - {id: a, mode: auto}\n", nil)
	r := resultsFS(map[string]string{"2026-12-01T000000Z": `{"results":[{"id":"a","status":"PASS","at":"2026-12-01T00:00:00Z"}]}`})
	rep, err := Run(d, fstest.MapFS{}, r, mustTime(t, "2026-12-01T02:00:00Z"), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Findings[0].Freshness != Stale {
		t.Errorf("design max-age ignored: %+v", rep.Findings[0])
	}
}

func TestReefKeysRoundTrip(t *testing.T) {
	site := `argonaut: 1
site: {id: t}
devices:
  n1:
    kind: server
    bmc: {addr: 10.99.99.11, serial: SIM-1, firmware: {bios: "1.9a"}, bios: {SecureBoot: Enabled}, power-restore: AlwaysOn, ntp: [10.99.10.1]}
  s1:
    kind: switch
    switch: {os: fsos, vlans: {10: mgmt}, ports: {"GigaEthernet0/1": {mode: access, vlan: 10}}, config: switches/s1.tmpl}
`
	ld, err := LoadDesign(designFS(site, "tests: []\n", map[string]string{"switches/s1.tmpl": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	b := ld.Site.Devices["n1"].BMC
	if b == nil || b.Serial != "SIM-1" || b.Firmware["bios"] != "1.9a" || b.BIOS["SecureBoot"] != "Enabled" || b.PowerRestore != "AlwaysOn" || b.NTP[0] != "10.99.10.1" {
		t.Errorf("bmc: %+v", b)
	}
	sw := ld.Site.Devices["s1"].Switch
	if sw == nil || sw.Vlans[10] != "mgmt" || sw.Ports["GigaEthernet0/1"].Vlan != 10 || sw.Config != "switches/s1.tmpl" {
		t.Errorf("switch: %+v", sw)
	}
}

// If a designs/ folder exists in the repo (the lab site), every design in it loads clean.
func TestRepoDesignsLoad(t *testing.T) {
	dirs, _ := filepath.Glob(filepath.Join("..", "..", "designs", "*"))
	for _, d := range dirs {
		if st, err := os.Stat(d); err != nil || !st.IsDir() {
			continue
		}
		if _, err := LoadDesign(os.DirFS(d)); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
}

func TestDesignProblemsAcrossFilesAreAllListed(t *testing.T) {
	d := designFS("argonaut: 1\nsite: {id: t, max-age: {bogus: 1d}}\ndevices:\n  s: {kind: switch, switch: {os: fsos, config: switches}}\n",
		"tests:\n - {id: a, mode: sometimes, covers: [ghost]}\n - {id: a, mode: auto}\n", map[string]string{"switches/s.tmpl": "x"})
	_, err := LoadDesign(d)
	if err == nil {
		t.Fatal("loaded")
	}
	msg := err.Error()
	for _, w := range []string{"site.max-age.bogus", `"switches" is not a file`, "mode must be auto or manual", `duplicate test id "a"`, `covers "ghost"`} {
		if !strings.Contains(msg, w) {
			t.Errorf("%q missing from:\n%s", w, msg)
		}
	}
	if strings.Count(msg, "site.max-age.bogus") != 1 {
		t.Errorf("an unknown max-age kind must give one error:\n%s", msg)
	}
	// covers is checked against the manifest even when the manifest has other problems, and a
	// broken tests.yaml does not hide site problems.
	_, err = LoadDesign(designFS("argonaut: 1\nsite: {}\n", "tests: [oops", nil))
	if err == nil || !strings.Contains(err.Error(), "site.id") || !strings.Contains(err.Error(), "tests.yaml") {
		t.Errorf("both files should be reported: %v", err)
	}
}
