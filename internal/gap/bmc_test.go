package gap

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

const bmcSite = `argonaut: 1
site: {id: t, max-age: {redfish-inventory: 7d}}
devices:
  node1:
    kind: server
    bmc:
      addr: 10.99.99.11
      serial: SIM-N1-0001
      firmware: {bios: "1.9a", bmc: "01.06.07"}
      bios: {SecureBoot: Enabled}
      power-restore: AlwaysOn
      ntp: [10.99.10.1, 10.99.10.2]
  node2:
    kind: server
    unverified: "assumed"
    bmc: {addr: 10.99.99.12, serial: SIM-N2-0001}
`

func bmcDesign() fstest.MapFS {
	return designFS(bmcSite, "tests:\n - {id: hw-01, mode: auto, covers: [node1]}\n", nil)
}

type rf struct {
	serial, bios, bmc, secure, restore string
	ntp                                []string
	skip                               map[string]bool // raw files to leave out
	bad                                map[string]bool // raw files to corrupt
	outcome, errText                   string
	source                             string // "" = the design address; "-" = no source
	rawNTP, rawBIOS, rawFW, rawSys     string // raw JSON overrides
}

func goodRF() rf {
	return rf{serial: "SIM-N1-0001", bios: "1.9a", bmc: "01.06.07", secure: "Enabled", restore: "AlwaysOn", ntp: []string{"10.99.10.1", "10.99.10.2"}}
}

// putCapture writes one capture folder under captures/redfish-inventory/v1/<target>/<stamp>/.
func putCapture(m fstest.MapFS, target, stamp string, r rf) {
	dir := "redfish-inventory/v1/" + target + "/" + stamp + "/"
	outcome := r.outcome
	if outcome == "" {
		outcome = "ok"
	}
	taken := fmt.Sprintf("%s-%s-%sT%s:%s:%sZ", stamp[0:4], stamp[5:7], stamp[8:10], stamp[11:13], stamp[13:15], stamp[15:17])
	var files []string
	put := func(name, body string) {
		if r.skip[name] {
			return
		}
		files = append(files, name)
		if r.bad[name] {
			body = "{not json"
		}
		m[dir+name] = &fstest.MapFile{Data: []byte(body)}
	}
	if outcome == "ok" || outcome == "partial" {
		ntp := `"` + strings.Join(r.ntp, `","`) + `"`
		if len(r.ntp) == 0 {
			ntp = ""
		}
		sys := fmt.Sprintf(`{"SerialNumber":%q}`, r.serial)
		if r.rawSys != "" {
			sys = r.rawSys
		}
		put("Systems-1.json", sys)
		fw := fmt.Sprintf(`{"Members":[{"Id":"BIOS","Version":%q},{"Id":"BMC","Version":%q}]}`, r.bios, r.bmc)
		if r.rawFW != "" {
			fw = r.rawFW
		}
		bios := fmt.Sprintf(`{"Attributes":{"SecureBoot":%q,"PowerRestorePolicy":%q}}`, r.secure, r.restore)
		if r.rawBIOS != "" {
			bios = r.rawBIOS
		}
		if r.rawNTP != "" {
			ntp = r.rawNTP
		}
		put("FirmwareInventory.json", fw)
		put("Bios.json", bios)
		put("Managers-1.json", fmt.Sprintf(`{"NTP":{"NTPServers":[%s]}}`, ntp))
	}
	source := r.source
	switch source {
	case "":
		source = "10.99.99.11"
	case "-":
		source = ""
	}
	fl := "[]"
	if len(files) > 0 {
		fl = `["` + strings.Join(files, `","`) + `"]`
	}
	m[dir+"capture.json"] = &fstest.MapFile{Data: []byte(fmt.Sprintf(
		`{"kind":"redfish-inventory/v1","version":"1","collector":"t","target":%q,"source":%q,"taken_at":%q,"outcome":%q,"error":%q,"files":%s}`,
		target, source, taken, outcome, r.errText, fl))}
}

func bmcReport(t *testing.T, caps fstest.MapFS, at string) map[string]Finding {
	t.Helper()
	rep, err := Run(bmcDesign(), caps, fstest.MapFS{}, mustTime(t, at), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Finding{}
	for _, f := range rep.Findings {
		out[f.ID] = f
	}
	return out
}

func want(t *testing.T, got map[string]Finding, id, status, fresh string) Finding {
	t.Helper()
	f, ok := got[id]
	if !ok {
		t.Fatalf("no finding %s", id)
	}
	if f.Status != status || f.Freshness != fresh {
		t.Errorf("%s = %s/%s (observed %q), want %s/%s", id, f.Status, f.Freshness, f.Observed, status, fresh)
	}
	return f
}

var node1IDs = []string{"bmc/node1/present", "bmc/node1/serial", "bmc/node1/firmware/bios", "bmc/node1/firmware/bmc",
	"bmc/node1/bios/secureboot", "bmc/node1/power-restore", "bmc/node1/ntp"}

const atBMC = "2026-12-12T12:00:00Z"

func TestBMCAllOK(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", goodRF())
	got := bmcReport(t, caps, atBMC)
	for _, id := range node1IDs {
		f := want(t, got, id, StatusOK, Fresh)
		if f.Open || len(f.Evidence) == 0 || len(f.Tests) != 1 || f.Tests[0] != "hw-01" || f.Design == nil || f.Design.File != "site.yaml" {
			t.Errorf("%s: %+v", id, f)
		}
	}
	if f := got["bmc/node1/firmware/bios"]; f.Design.Path != "devices.node1.bmc.firmware.bios" || f.Evidence[0].File != "redfish-inventory/v1/node1/2026-12-12T110000Z/FirmwareInventory.json" {
		t.Errorf("design/evidence: %+v", f)
	}
}

func TestBMCWrongFirmwareAndOtherDifferences(t *testing.T) {
	r := goodRF()
	r.bios, r.serial, r.secure, r.restore = "1.7", "SIM-OTHER", "Disabled", "AlwaysOff"
	r.ntp = []string{"10.99.10.1", "10.99.10.9"} // one wrong, one missing
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", r)
	got := bmcReport(t, caps, atBMC)
	f := want(t, got, "bmc/node1/firmware/bios", StatusDiffers, Fresh)
	if f.Expected != "1.9a" || f.Observed != "1.7" || !f.Open {
		t.Errorf("%+v", f)
	}
	want(t, got, "bmc/node1/firmware/bmc", StatusOK, Fresh) // each component closes on its own
	want(t, got, "bmc/node1/serial", StatusDiffers, Fresh)
	want(t, got, "bmc/node1/bios/secureboot", StatusDiffers, Fresh)
	want(t, got, "bmc/node1/power-restore", StatusDiffers, Fresh)
	if f := want(t, got, "bmc/node1/ntp", StatusDiffers, Fresh); f.Observed != "10.99.10.1,10.99.10.9" {
		t.Errorf("ntp observed %q", f.Observed)
	}
}

func TestBMCNTPIsASet(t *testing.T) {
	r := goodRF()
	r.ntp = []string{"10.99.10.2", "10.99.10.1", "10.99.10.1"} // order and repeats do not matter
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", r)
	want(t, bmcReport(t, caps, atBMC), "bmc/node1/ntp", StatusOK, Fresh)
	r.ntp = nil // none set
	caps = fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", r)
	want(t, bmcReport(t, caps, atBMC), "bmc/node1/ntp", StatusDiffers, Fresh)
}

func TestBMCMissingThings(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", goodRF())
	// a design that wants a component and an attribute the BMC does not report
	d := designFS(strings.Replace(bmcSite, `firmware: {bios: "1.9a", bmc: "01.06.07"}`, `firmware: {bios: "1.9a", cpld: "3"}`, 1)+"", "tests: []\n", nil)
	d["site.yaml"] = &fstest.MapFile{Data: []byte(strings.Replace(string(d["site.yaml"].Data), "bios: {SecureBoot: Enabled}", "bios: {SecureBoot: Enabled, HyperThreading: Enabled}", 1))}
	rep, err := Run(d, caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Finding{}
	for _, f := range rep.Findings {
		got[f.ID] = f
	}
	want(t, got, "bmc/node1/firmware/cpld", StatusMissing, Fresh)
	want(t, got, "bmc/node1/bios/hyperthreading", StatusMissing, Fresh)
	want(t, got, "bmc/node1/firmware/bios", StatusOK, Fresh)
}

func TestBMCUnreachableMakesEveryFindingUnreachable(t *testing.T) {
	for _, outcome := range []string{"unreachable", "partial", "error"} {
		caps := fstest.MapFS{}
		putCapture(caps, "node1", "2026-12-05T110000Z", goodRF()) // an older ok must not win
		putCapture(caps, "node1", "2026-12-12T110000Z", rf{outcome: outcome, errText: "connection refused"})
		got := bmcReport(t, caps, atBMC)
		for _, id := range node1IDs {
			f := want(t, got, id, StatusUnreachable, Fresh) // the capture is new, so fresh
			if !f.Open || f.Observed != outcome {           // the outcome only, never the collector's text
				t.Errorf("%s: %+v", id, f)
			}
		}
	}
}

func TestBMCUnreadableCaptureNeverFallsBack(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-05T110000Z", goodRF())
	putCapture(caps, "node1", "2026-12-12T110000Z", goodRF())
	caps["redfish-inventory/v1/node1/2026-12-12T110000Z/capture.json"] = &fstest.MapFile{Data: []byte("{corrupt")}
	got := bmcReport(t, caps, atBMC)
	for _, id := range node1IDs {
		want(t, got, id, StatusUnreadable, Fresh)
	}
}

func TestBMCUnreadableRawFileOnlyHitsItsFindings(t *testing.T) {
	r := goodRF()
	r.bad = map[string]bool{"Bios.json": true}
	r.skip = map[string]bool{"Managers-1.json": true}
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", r)
	got := bmcReport(t, caps, atBMC)
	want(t, got, "bmc/node1/bios/secureboot", StatusUnreadable, Fresh)
	want(t, got, "bmc/node1/power-restore", StatusUnreadable, Fresh)
	want(t, got, "bmc/node1/ntp", StatusUnreadable, Fresh)
	want(t, got, "bmc/node1/serial", StatusOK, Fresh)
	want(t, got, "bmc/node1/firmware/bios", StatusOK, Fresh)
}

func TestBMCStaleKeepsComparison(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-03T110000Z", goodRF()) // 9 days old
	got := bmcReport(t, caps, atBMC)
	for _, id := range node1IDs {
		f := want(t, got, id, StatusOK, Stale)
		if !f.Open {
			t.Errorf("%s: stale ok must be open", id)
		}
	}
	// a firmware difference that is also stale still shows expected and observed
	r := goodRF()
	r.bios = "1.7"
	caps = fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-03T110000Z", r)
	if f := want(t, bmcReport(t, caps, atBMC), "bmc/node1/firmware/bios", StatusDiffers, Stale); f.Expected != "1.9a" || f.Observed != "1.7" {
		t.Errorf("%+v", f)
	}
}

func TestBMCMaxAgeFromDesignAndBoundary(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-05T120000Z", goodRF()) // exactly 7d old at atBMC
	want(t, bmcReport(t, caps, atBMC), "bmc/node1/serial", StatusOK, Stale)
	caps = fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-05T120001Z", goodRF())
	want(t, bmcReport(t, caps, atBMC), "bmc/node1/serial", StatusOK, Fresh)
}

func TestBMCNoCaptureUnobservedAndUnexpectedTarget(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "ghost", "2026-12-12T110000Z", goodRF())
	got := bmcReport(t, caps, atBMC)
	for _, id := range node1IDs {
		f := want(t, got, id, StatusUnobserved, None)
		if !f.Open {
			t.Error("unobserved is open")
		}
	}
	f := want(t, got, "bmc/ghost/present", StatusUnexpected, Fresh)
	if f.Open {
		t.Error("unexpected is not open")
	}
}

func TestBMCUnverifiedNeverOpen(t *testing.T) {
	got := bmcReport(t, fstest.MapFS{}, atBMC)
	f := want(t, got, "bmc/node2/serial", StatusUnverified, None)
	if f.Open {
		t.Error("unverified is not open")
	}
}

func TestBMCCaseInsensitiveTargetAndTimeFilter(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "NODE1", "2026-12-12T110000Z", goodRF())
	want(t, bmcReport(t, caps, atBMC), "bmc/node1/serial", StatusOK, Fresh)
	// a capture after --at is ignored
	caps = fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T130000Z", goodRF())
	want(t, bmcReport(t, caps, atBMC), "bmc/node1/serial", StatusUnobserved, None)
}

func TestBMCIDsAreValidAndDeterministic(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", goodRF())
	a, _ := Run(bmcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	b, _ := Run(bmcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	ja, _ := a.JSON()
	jb, _ := b.JSON()
	if string(ja) != string(jb) {
		t.Error("not byte-stable")
	}
	for _, f := range a.Findings {
		if !ValidID(f.ID) {
			t.Errorf("bad ID %q", f.ID)
		}
	}
	_ = time.Second
}

func TestBMCPresentComparesSourceWithDesignAddress(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", rf{serial: "SIM-N1-0001", bios: "1.9a", bmc: "01.06.07", secure: "Enabled", restore: "AlwaysOn", ntp: []string{"10.99.10.1", "10.99.10.2"}, source: "10.99.99.99"})
	f := want(t, bmcReport(t, caps, atBMC), "bmc/node1/present", StatusDiffers, Fresh)
	if f.Expected != "10.99.99.11" || f.Observed != "10.99.99.99" {
		t.Errorf("%+v", f)
	}
	r := goodRF()
	r.source = "-"
	caps = fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", r)
	want(t, bmcReport(t, caps, atBMC), "bmc/node1/present", StatusUnreadable, Fresh)
}

func TestBMCFirmwareMemberWithoutVersionIsMissing(t *testing.T) {
	r := goodRF()
	r.rawFW = `{"Members":[{"Id":"BIOS"},{"Id":"BMC","Version":"01.06.07"}]}`
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", r)
	got := bmcReport(t, caps, atBMC)
	want(t, got, "bmc/node1/firmware/bios", StatusMissing, Fresh)
	want(t, got, "bmc/node1/firmware/bmc", StatusOK, Fresh)
}

func TestBMCNumericBIOSHasNoExponent(t *testing.T) {
	site := strings.Replace(bmcSite, "bios: {SecureBoot: Enabled}", "bios: {SecureBoot: Enabled, Cores: 100000000}", 1)
	r := goodRF()
	r.rawBIOS = `{"Attributes":{"SecureBoot":"Enabled","PowerRestorePolicy":"AlwaysOn","Cores":100000000}}`
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", r)
	rep, err := Run(designFS(site, "tests: []\n", nil), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range rep.Findings {
		if f.ID == "bmc/node1/bios/cores" && (f.Status != StatusOK || f.Observed != "100000000") {
			t.Errorf("%+v", f)
		}
	}
}

func TestBMCCaseVariantFoldersNewestWins(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-11T110000Z", goodRF())
	putCapture(caps, "NODE1", "2026-12-12T110000Z", rf{outcome: "unreachable"})
	got := bmcReport(t, caps, atBMC)
	for _, id := range node1IDs {
		want(t, got, id, StatusUnreachable, Fresh)
	}
	// and the other way round: a newer good capture beats an older bad one
	caps = fstest.MapFS{}
	putCapture(caps, "NODE1", "2026-12-11T110000Z", rf{outcome: "unreachable"})
	putCapture(caps, "node1", "2026-12-12T110000Z", goodRF())
	want(t, bmcReport(t, caps, atBMC), "bmc/node1/serial", StatusOK, Fresh)
}

func TestBMCUnexpectedTargetsOneFindingPerEscapedID(t *testing.T) {
	caps := fstest.MapFS{}
	putCapture(caps, "Foo", "2026-12-12T110000Z", goodRF())
	putCapture(caps, "foo", "2026-12-12T100000Z", goodRF())
	rep, err := Run(bmcDesign(), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range rep.Findings {
		if f.ID == "bmc/foo/present" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("want one finding for bmc/foo/present, got %d", n)
	}
}

func TestBMCNTPNormalisedAndNonStringIsUnreadable(t *testing.T) {
	site := strings.Replace(bmcSite, "ntp: [10.99.10.1, 10.99.10.2]", "ntp: [NTP.Lab.Invalid]", 1)
	r := goodRF()
	r.rawNTP = `"ntp.lab.invalid "`
	caps := fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", r)
	rep, _ := Run(designFS(site, "tests: []\n", nil), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	for _, f := range rep.Findings {
		if f.ID == "bmc/node1/ntp" && f.Status != StatusOK {
			t.Errorf("case/space should not matter: %+v", f)
		}
	}
	r.rawNTP = `42`
	caps = fstest.MapFS{}
	putCapture(caps, "node1", "2026-12-12T110000Z", r)
	want(t, bmcReport(t, caps, atBMC), "bmc/node1/ntp", StatusUnreadable, Fresh)
}

// PowerRestorePolicy is a property of the Redfish ComputerSystem; it wins over a BIOS
// attribute of the same name, which is only the fallback.
func TestBMCPowerRestoreFromSystems(t *testing.T) {
	for _, c := range []struct {
		name, sys, bios, status, observed, file string
	}{
		{"systems ok, no bios attr", `{"SerialNumber":"SIM-N1-0001","PowerRestorePolicy":"AlwaysOn"}`, `{"Attributes":{"SecureBoot":"Enabled"}}`, StatusOK, "AlwaysOn", "Systems-1.json"},
		{"systems differs", `{"SerialNumber":"SIM-N1-0001","PowerRestorePolicy":"LastState"}`, `{"Attributes":{"SecureBoot":"Enabled"}}`, StatusDiffers, "LastState", "Systems-1.json"},
		{"systems wins over bios", `{"SerialNumber":"SIM-N1-0001","PowerRestorePolicy":"AlwaysOn"}`, `{"Attributes":{"SecureBoot":"Enabled","PowerRestorePolicy":"AlwaysOff"}}`, StatusOK, "AlwaysOn", "Systems-1.json"},
		{"neither", `{"SerialNumber":"SIM-N1-0001"}`, `{"Attributes":{"SecureBoot":"Enabled"}}`, StatusMissing, "absent", "Bios.json"},
		{"bios fallback", `{"SerialNumber":"SIM-N1-0001"}`, `{"Attributes":{"SecureBoot":"Enabled","PowerRestorePolicy":"AlwaysOn"}}`, StatusOK, "AlwaysOn", "Bios.json"},
	} {
		r := goodRF()
		r.rawSys, r.rawBIOS = c.sys, c.bios
		caps := fstest.MapFS{}
		putCapture(caps, "node1", "2026-12-12T110000Z", r)
		f := want(t, bmcReport(t, caps, atBMC), "bmc/node1/power-restore", c.status, Fresh)
		if f.Observed != c.observed && c.status != StatusMissing {
			t.Errorf("%s: observed %q", c.name, f.Observed)
		}
		if len(f.Evidence) != 1 || !strings.HasSuffix(f.Evidence[0].File, "/"+c.file) {
			t.Errorf("%s: evidence %+v", c.name, f.Evidence)
		}
	}
}
