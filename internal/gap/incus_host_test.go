package gap

import (
	"strings"
	"testing"
	"testing/fstest"
)

// Two standalone Incus hosts (devices with an incus block, no cluster). Names differ from the
// lab's on purpose: this is not the virtual site.
const hostSite = `argonaut: 1
site: {id: t}
devices:
  h1: {kind: server, incus: {project: p}}
  h2: {kind: server, incus: {project: p}}
guests:
  web: {kind: container, in: h1, match: {instance: web}, sources: [], expect: running}
  vmx: {kind: vm, in: h1, match: {instance: vmx}, sources: []}
  old: {kind: container, in: h2, match: {instance: old}, sources: [], expect: stopped}
`

func hostDesign() fstest.MapFS { return designFS(hostSite, "tests: []\n", nil) }

const (
	h1inst = `[{"name":"web","status":"Running","type":"container","location":"none"},` +
		`{"name":"vmx","status":"Running","type":"virtual-machine","location":"none"}]`
	h2inst = `[{"name":"old","status":"Stopped","type":"container","location":"none"}]`
)

func hostCap(instances string) invCap {
	return invCap{files: map[string]string{IncusInstancesFile: instances}, source: "p"}
}

func hostReport(t *testing.T, h1, h2 *invCap) map[string]Finding {
	t.Helper()
	caps := fstest.MapFS{}
	if h1 != nil {
		putInv(caps, IncusKind, "h1", stamp, *h1)
	}
	if h2 != nil {
		putInv(caps, IncusKind, "h2", stamp, *h2)
	}
	return invReportOf(t, hostDesign(), caps)
}

func TestIncusHostClean(t *testing.T) {
	a, b := hostCap(h1inst), hostCap(h2inst)
	got := hostReport(t, &a, &b)
	if o := openIDs(got, "incus"); len(o) != 0 {
		t.Errorf("open: %v", o)
	}
	for _, id := range []string{"incus/h1/present", "incus/h1/state/web", "incus/h1/type/web", "incus/h1/state/vmx",
		"incus/h1/type/vmx", "incus/h2/state/old", "incus/h2/type/old"} {
		want(t, got, id, StatusOK, Fresh)
	}
	// a guest without `expect` is held to running on a standalone host
	if f := got["incus/h1/state/vmx"]; f.Expected != "running" {
		t.Errorf("vmx: %+v", f)
	}
	// no member, spread or cluster finding exists for a host
	for id := range got {
		if strings.HasPrefix(id, "incus/h1/member/") || strings.Contains(id, "/spread/") {
			t.Errorf("unexpected %s", id)
		}
	}
}

func TestIncusHostDeviations(t *testing.T) {
	// not running, wrong kind, absent, extra
	a := hostCap(`[{"name":"web","status":"Stopped","type":"container"},` +
		`{"name":"vmx","status":"Running","type":"container"},{"name":"stray","status":"Running","type":"container"}]`)
	b := hostCap(h2inst)
	got := hostReport(t, &a, &b)
	want(t, got, "incus/h1/state/web", StatusDiffers, Fresh)
	f := want(t, got, "incus/h1/type/vmx", StatusDiffers, Fresh)
	if f.Expected != "virtual-machine" || f.Observed != "container" {
		t.Errorf("%+v", f)
	}
	want(t, got, "incus/h1/instance/stray", StatusDiffers, Fresh)
	a = hostCap(`[{"name":"vmx","status":"Running","type":"virtual-machine"}]`)
	got = hostReport(t, &a, &b)
	want(t, got, "incus/h1/state/web", StatusMissing, Fresh)
	want(t, got, "incus/h1/type/web", StatusMissing, Fresh)
}

// A guest its own host does not list, that another host's fresh capture does, is on the wrong host.
func TestIncusHostWrongHost(t *testing.T) {
	a := hostCap(`[{"name":"vmx","status":"Running","type":"virtual-machine"}]`)
	b := hostCap(`[{"name":"old","status":"Stopped","type":"container"},{"name":"web","status":"Running","type":"container"}]`)
	got := hostReport(t, &a, &b)
	f := want(t, got, "incus/h1/state/web", StatusDiffers, Fresh)
	if f.Observed != "on h2" {
		t.Errorf("%+v", f)
	}
	want(t, got, "incus/h2/instance/web", StatusDiffers, Fresh)
	// the other host's capture is stale: it proves nothing, so the guest is missing
	caps := fstest.MapFS{}
	putInv(caps, IncusKind, "h1", stamp, a)
	putInv(caps, IncusKind, "h2", "2026-12-01T110000Z", b)
	want(t, invReportOf(t, hostDesign(), caps), "incus/h1/state/web", StatusMissing, Fresh)
}

func TestIncusHostEvidenceRules(t *testing.T) {
	// no capture: unobserved, open
	got := hostReport(t, nil, nil)
	for id, f := range got {
		if f.Layer == "incus" && (f.Status != StatusUnobserved || !f.Open) {
			t.Errorf("%s = %s", id, f.Status)
		}
	}
	if _, ok := got["incus/h1/state/web"]; !ok {
		t.Fatal("no finding without a capture")
	}
	// stale: ok but open
	caps := fstest.MapFS{}
	putInv(caps, IncusKind, "h1", "2026-12-01T110000Z", hostCap(h1inst))
	f := want(t, invReportOf(t, hostDesign(), caps), "incus/h1/state/web", StatusOK, Stale)
	if !f.Open {
		t.Error("stale must be open")
	}
	// a partial capture is unreachable, never ok
	a := hostCap(h1inst)
	a.outcome = "partial"
	want(t, hostReport(t, &a, nil), "incus/h1/state/web", StatusUnreachable, Fresh)
	// an unreadable file, and a file missing from the capture
	a = hostCap("{not json")
	want(t, hostReport(t, &a, nil), "incus/h1/state/web", StatusUnreadable, Fresh)
	a = hostCap(h1inst)
	delete(a.files, IncusInstancesFile)
	want(t, hostReport(t, &a, nil), "incus/h1/state/web", StatusUnreadable, Fresh)
	// a capture of another project differs
	a = hostCap(h1inst)
	a.source = "other"
	want(t, hostReport(t, &a, nil), "incus/h1/present", StatusDiffers, Fresh)
	// a stand-in counts only on the lab site
	a = hostCap(h1inst)
	a.standIn = true
	f = want(t, hostReport(t, &a, nil), "incus/h1/state/web", StatusUnobserved, Fresh)
	if !strings.Contains(f.Observed, "stand-in") {
		t.Errorf("%+v", f)
	}
	// a capture of a host the design does not declare is told, never failed
	caps = fstest.MapFS{}
	putInv(caps, IncusKind, "h9", stamp, hostCap(h1inst))
	f = want(t, invReportOf(t, hostDesign(), caps), "incus/h9/present", StatusUnexpected, Fresh)
	if f.Open {
		t.Error("unexpected must not be open")
	}
	// an unverified host or guest is listed, not failed
	d := designFS(strings.Replace(hostSite, "h1: {kind: server,", "h1: {kind: server, unverified: assumed,", 1), "tests: []\n", nil)
	want(t, invReportOf(t, d, fstest.MapFS{}), "incus/h1/present", StatusUnverified, None)
}

// Another host's capture counts only if it is of that host's design project.
func TestIncusHostWrongHostNeedsTheOtherProject(t *testing.T) {
	a := hostCap(`[{"name":"vmx","status":"Running","type":"virtual-machine"}]`)
	b := hostCap(`[{"name":"old","status":"Stopped","type":"container"},{"name":"web","status":"Running","type":"container"}]`)
	b.source = "elsewhere"
	got := hostReport(t, &a, &b)
	want(t, got, "incus/h1/state/web", StatusMissing, Fresh)
	want(t, got, "incus/h2/present", StatusDiffers, Fresh)
}

// hostScopedReport runs hostDesign with h1 under the given scope ("" for none).
func hostScopedReport(t *testing.T, scope string, caps fstest.MapFS) *Report {
	t.Helper()
	site := hostSite
	if scope != "" {
		site = strings.Replace(site, "h1: {kind: server, incus: {project: p}}", "h1: {kind: server, incus: {project: p, scope: "+scope+"}}", 1)
	}
	rep, err := Run(designFS(site, "tests: []\n", nil), caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func findingsOf(rep *Report) map[string]Finding {
	out := map[string]Finding{}
	for _, f := range rep.Findings {
		out[f.ID] = f
	}
	return out
}

// scope: declared lists an instance the design lacks as unexpected (not open, never a request);
// the IDs and every declared finding are the same as under full.
func TestIncusHostScopeDeclared(t *testing.T) {
	a := hostCap(`[{"name":"web","status":"Running","type":"container"},{"name":"vmx","status":"Running","type":"virtual-machine"},` +
		`{"name":"stray","status":"Running","type":"container"}]`)
	b := hostCap(h2inst)
	mk := func() fstest.MapFS {
		caps := fstest.MapFS{}
		putInv(caps, IncusKind, "h1", stamp, a)
		putInv(caps, IncusKind, "h2", stamp, b)
		return caps
	}
	full, decl := findingsOf(hostScopedReport(t, "full", mk())), findingsOf(hostScopedReport(t, "declared", mk()))
	dflt := findingsOf(hostScopedReport(t, "", mk()))
	if f := want(t, full, "incus/h1/instance/stray", StatusDiffers, Fresh); !f.Open {
		t.Errorf("full: %+v", f)
	}
	if f := want(t, dflt, "incus/h1/instance/stray", StatusDiffers, Fresh); !f.Open {
		t.Errorf("absent scope must be full: %+v", f)
	}
	f := want(t, decl, "incus/h1/instance/stray", StatusUnexpected, Fresh)
	if f.Open || f.Observed != "running" {
		t.Errorf("declared: %+v", f)
	}
	if fileable2, _ := fileable(f); fileable2 {
		t.Error("an unexpected instance must never be filed as a request")
	}
	if len(full) != len(decl) {
		t.Errorf("ids differ: %d vs %d", len(full), len(decl))
	}
	for id, ff := range full {
		if id == "incus/h1/instance/stray" {
			continue
		}
		if df, ok := decl[id]; !ok || df.Status != ff.Status || df.Open != ff.Open || df.Freshness != ff.Freshness {
			t.Errorf("%s: full %+v, declared %+v", id, ff, df)
		}
	}
}

// Under declared, declared guests keep missing/differs (wrong host included) and the evidence
// rules do not move: scope never turns missing or stale evidence into a pass.
func TestIncusHostScopeDeclaredKeepsDrift(t *testing.T) {
	a := hostCap(`[{"name":"web","status":"Stopped","type":"container"},{"name":"stray","status":"Running","type":"container"}]`)
	b := hostCap(`[{"name":"old","status":"Stopped","type":"container"},{"name":"vmx","status":"Running","type":"virtual-machine"}]`)
	caps := fstest.MapFS{}
	putInv(caps, IncusKind, "h1", stamp, a)
	putInv(caps, IncusKind, "h2", stamp, b)
	got := findingsOf(hostScopedReport(t, "declared", caps))
	want(t, got, "incus/h1/state/web", StatusDiffers, Fresh)
	if f := want(t, got, "incus/h1/state/vmx", StatusDiffers, Fresh); f.Observed != "on h2" || !f.Open {
		t.Errorf("wrong host: %+v", f)
	}
	want(t, got, "incus/h1/instance/stray", StatusUnexpected, Fresh)

	for _, scope := range []string{"full", "declared"} {
		// no capture, stale capture, unreachable, unreadable: same in both scopes, all open
		for name, caps := range map[string]fstest.MapFS{
			"none": {},
			"stale": func() fstest.MapFS {
				m := fstest.MapFS{}
				putInv(m, IncusKind, "h1", "2026-12-01T110000Z", hostCap(h1inst))
				return m
			}(),
			"unreachable": func() fstest.MapFS {
				m := fstest.MapFS{}
				c := hostCap(h1inst)
				c.outcome = "partial"
				putInv(m, IncusKind, "h1", stamp, c)
				return m
			}(),
			"unreadable": func() fstest.MapFS {
				m := fstest.MapFS{}
				putInv(m, IncusKind, "h1", stamp, hostCap("{not json"))
				return m
			}(),
		} {
			f := findingsOf(hostScopedReport(t, scope, caps))["incus/h1/state/web"]
			if !f.Open {
				t.Errorf("%s/%s: not open: %+v", scope, name, f)
			}
		}
	}
	// the stale capture gives identical statuses in both scopes
	m := fstest.MapFS{}
	putInv(m, IncusKind, "h1", "2026-12-01T110000Z", hostCap(h1inst))
	fa, da := findingsOf(hostScopedReport(t, "full", m)), findingsOf(hostScopedReport(t, "declared", m))
	if len(fa) != len(da) {
		t.Fatalf("stale: %d vs %d findings", len(fa), len(da))
	}
	for id, f := range fa {
		if d := da[id]; d.Status != f.Status || d.Freshness != f.Freshness || d.Open != f.Open {
			t.Errorf("stale %s: %+v vs %+v", id, f, d)
		}
	}
}

// A stale capture that lists an instance the design lacks, under scope: declared: the extra is
// unexpected, stale, and not open; the declared guests of the same capture stay open (stale
// evidence is never a pass).
func TestIncusHostScopeDeclaredStaleUndeclared(t *testing.T) {
	a := hostCap(`[{"name":"web","status":"Running","type":"container"},{"name":"vmx","status":"Running","type":"virtual-machine"},` +
		`{"name":"stray","status":"Running","type":"container"}]`)
	caps := fstest.MapFS{}
	putInv(caps, IncusKind, "h1", "2026-12-01T110000Z", a)
	got := findingsOf(hostScopedReport(t, "declared", caps))
	f := want(t, got, "incus/h1/instance/stray", StatusUnexpected, Stale)
	if f.Open {
		t.Errorf("a stale unexpected instance must not be open: %+v", f)
	}
	for _, id := range []string{"incus/h1/state/web", "incus/h1/state/vmx"} {
		if g := want(t, got, id, StatusOK, Stale); !g.Open {
			t.Errorf("%s: a stale declared guest must be open: %+v", id, g)
		}
	}
}

// Evidence is read as captured: a value with spaces is not trimmed into a match, and a
// percentage never equals the same number of bytes.
func TestIncusGuestLimitsReadCapturedValuesAsWritten(t *testing.T) {
	site := `argonaut: 1
site: {id: t}
devices:
  h1: {kind: server, incus: {project: p}}
guests:
  sp: {kind: container, in: h1, match: {instance: sp}, sources: [], incus: {autostart: "true", memory: 2GiB}}
  pc: {kind: container, in: h1, match: {instance: pc}, sources: [], incus: {memory: 50%}}
  by: {kind: container, in: h1, match: {instance: by}, sources: [], incus: {memory: "50"}}
`
	inst := `[{"name":"sp","status":"Running","type":"container","expanded_config":{"boot.autostart":" TRUE ","limits.memory":" 2 GiB "}},` +
		`{"name":"pc","status":"Running","type":"container","expanded_config":{"limits.memory":"50"}},` +
		`{"name":"by","status":"Running","type":"container","expanded_config":{"limits.memory":"50%"}}]`
	caps := fstest.MapFS{}
	putInv(caps, IncusKind, "h1", stamp, hostCap(inst))
	got := invReportOf(t, designFS(site, "tests: []\n", nil), caps)
	want(t, got, "incus/h1/autostart/sp", StatusUnreadable, Fresh)
	want(t, got, "incus/h1/memory/sp", StatusUnreadable, Fresh)
	want(t, got, "incus/h1/memory/pc", StatusDiffers, Fresh)
	want(t, got, "incus/h1/memory/by", StatusDiffers, Fresh)
}
