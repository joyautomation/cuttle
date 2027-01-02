package gap

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

// A site that is not the virtual one: names differ from the lab's on purpose.
const invSite = `argonaut: 1
site: {id: t}
devices:
  n1: {kind: server}
  n2: {kind: server}
  cp1: {kind: server}
  w1: {kind: server}
clusters:
  hv:
    kind: incus-cluster
    members: [n1, n2]
    incus: {project: p}
    guest-placement: {metric: m, host-label: node, guest-label: vm}
  kc:
    kind: kubernetes
    nodes: {control: [cp1], worker: [w1]}
    api: {vip: 10.99.40.10}
    kube: {version: "v1.31"}
guests:
  gA: {kind: vm, in: hv, match: {vm: ia}, sources: [], expect: running}
  gB: {kind: vm, in: hv, match: {vm: ib}, sources: [], expect: running}
  gC: {kind: vm, in: hv, match: {vm: ic}, sources: [], expect: stopped}
expectations:
  - {members: [gA, gB], spread: hosts}
`

func invDesign() fstest.MapFS {
	return designFS(invSite, "tests:\n - {id: t1, mode: auto, covers: [hv]}\n", nil)
}

type invCap struct {
	files    map[string]string
	source   string
	outcome  string
	standIn  bool
	collects string
}

func putInv(m fstest.MapFS, kind, target, stamp string, c invCap) {
	if c.outcome == "" {
		c.outcome = "ok"
	}
	dir := kind + "/" + target + "/" + stamp + "/"
	taken := fmt.Sprintf("%s-%s-%sT%s:%s:%sZ", stamp[0:4], stamp[5:7], stamp[8:10], stamp[11:13], stamp[13:15], stamp[15:17])
	var names []string
	for n, b := range c.files {
		m[dir+n] = &fstest.MapFile{Data: []byte(b)}
		names = append(names, fmt.Sprintf("%q", n))
	}
	extra := ""
	if c.standIn {
		extra = `,"stand_in":true`
	}
	m[dir+"capture.json"] = &fstest.MapFile{Data: []byte(fmt.Sprintf(
		`{"kind":%q,"version":"1","collector":"t","target":%q,"source":%q,"taken_at":%q,"outcome":%q,"error":"","files":[%s]%s}`,
		kind, target, c.source, taken, c.outcome, strings.Join(names, ","), extra))}
}

func invReportOf(t *testing.T, design fstest.MapFS, caps fstest.MapFS) map[string]Finding {
	t.Helper()
	rep, err := Run(design, caps, fstest.MapFS{}, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Finding{}
	for _, f := range rep.Findings {
		out[f.ID] = f
	}
	return out
}

const (
	cluster2 = `[{"server_name":"n1","status":"Online"},{"server_name":"n2","status":"Online"}]`
	inst3    = `[{"name":"ia","status":"Running","type":"virtual-machine","location":"n1"},` +
		`{"name":"ib","status":"Running","type":"virtual-machine","location":"n2"},` +
		`{"name":"ic","status":"Stopped","type":"virtual-machine","location":"n1"}]`
)

func incusCap(cluster, instances string) invCap {
	return invCap{files: map[string]string{IncusClusterFile: cluster, IncusInstancesFile: instances, IncusProfilesFile: "[]"}, source: "p"}
}

func incusReport(t *testing.T, c invCap) map[string]Finding {
	caps := fstest.MapFS{}
	putInv(caps, IncusKind, "hv", stamp, c)
	return invReportOf(t, invDesign(), caps)
}

func openIDs(got map[string]Finding, layer string) []string {
	var out []string
	for id, f := range got {
		if f.Layer == layer && f.Open {
			out = append(out, id+"="+f.Status)
		}
	}
	return out
}

func TestIncusClean(t *testing.T) {
	got := incusReport(t, incusCap(cluster2, inst3))
	if o := openIDs(got, "incus"); len(o) != 0 {
		t.Errorf("open: %v", o)
	}
	for _, id := range []string{"incus/hv/present", "incus/hv/member/n1", "incus/hv/state/ga", "incus/hv/state/gc",
		"incus/hv/type/gb", "incus/hv/spread/ga_2bgb"} {
		want(t, got, id, StatusOK, Fresh)
	}
	if f := got["incus/hv/state/gc"]; f.Expected != "stopped" || f.Observed != "stopped" {
		t.Errorf("gc: %+v", f)
	}
}

func TestIncusState(t *testing.T) {
	stopped := strings.Replace(inst3, `"name":"ia","status":"Running"`, `"name":"ia","status":"Stopped"`, 1)
	f := want(t, incusReport(t, incusCap(cluster2, stopped)), "incus/hv/state/ga", StatusDiffers, Fresh)
	if f.Expected != "running" || f.Observed != "stopped" {
		t.Errorf("%+v", f)
	}
	// A stopped guest that should be stopped but runs, an unknown status, and no status at all.
	run := strings.Replace(inst3, `"name":"ic","status":"Stopped"`, `"name":"ic","status":"Running"`, 1)
	want(t, incusReport(t, incusCap(cluster2, run)), "incus/hv/state/gc", StatusDiffers, Fresh)
	frozen := strings.Replace(inst3, `"name":"ia","status":"Running"`, `"name":"ia","status":"Frozen"`, 1)
	want(t, incusReport(t, incusCap(cluster2, frozen)), "incus/hv/state/ga", StatusDiffers, Fresh)
	nost := strings.Replace(inst3, `"name":"ia","status":"Running",`, `"name":"ia",`, 1)
	want(t, incusReport(t, incusCap(cluster2, nost)), "incus/hv/state/ga", StatusUnreadable, Fresh)
}

func TestIncusMissingAndExtra(t *testing.T) {
	two := `[{"name":"ia","status":"Running","type":"virtual-machine","location":"n1"},{"name":"ic","status":"Stopped","type":"virtual-machine","location":"n1"}]`
	got := incusReport(t, incusCap(cluster2, two))
	want(t, got, "incus/hv/state/gb", StatusMissing, Fresh)
	want(t, got, "incus/hv/type/gb", StatusMissing, Fresh)
	want(t, got, "incus/hv/spread/ga_2bgb", StatusUnobserved, Fresh) // a missing guest is never placed
	more := strings.TrimSuffix(inst3, "]") + `,{"name":"stray","status":"Running","type":"container","location":"n1"}]`
	got = incusReport(t, incusCap(cluster2, more))
	f := want(t, got, "incus/hv/instance/stray", StatusDiffers, Fresh)
	if f.Expected != "" || f.Observed != "running" {
		t.Errorf("%+v", f)
	}
	ct := strings.Replace(inst3, `"name":"ib","status":"Running","type":"virtual-machine"`, `"name":"ib","status":"Running","type":"container"`, 1)
	f = want(t, incusReport(t, incusCap(cluster2, ct)), "incus/hv/type/gb", StatusDiffers, Fresh)
	if f.Observed != "container" {
		t.Errorf("%+v", f)
	}
}

func TestIncusMembers(t *testing.T) {
	off := `[{"server_name":"n1","status":"Online"},{"server_name":"n2","status":"Offline"},{"server_name":"n3","status":"Online"}]`
	got := incusReport(t, incusCap(off, inst3))
	f := want(t, got, "incus/hv/member/n2", StatusDiffers, Fresh)
	if f.Observed != "offline" {
		t.Errorf("%+v", f)
	}
	want(t, got, "incus/hv/member/n3", StatusDiffers, Fresh) // a member the design lacks
	one := `[{"server_name":"n1","status":"Online"}]`
	want(t, incusReport(t, incusCap(one, inst3)), "incus/hv/member/n2", StatusMissing, Fresh)
	// A host that is not clustered has no member list: the collector's capture is partial.
	c := incusCap("", inst3)
	delete(c.files, IncusClusterFile)
	c.outcome = "partial"
	got = incusReport(t, c)
	for _, id := range []string{"incus/hv/present", "incus/hv/member/n1", "incus/hv/state/ga", "incus/hv/spread/ga_2bgb"} {
		want(t, got, id, StatusUnreachable, Fresh)
	}
	// A member that reports no status cannot be judged.
	nos := `[{"server_name":"n1"},{"server_name":"n2","status":"Online"}]`
	want(t, incusReport(t, incusCap(nos, inst3)), "incus/hv/member/n1", StatusUnreadable, Fresh)
	// A name twice is ambiguous.
	dup := `[{"server_name":"n1","status":"Online"},{"server_name":"n1","status":"Online"},{"server_name":"n2","status":"Online"}]`
	want(t, incusReport(t, incusCap(dup, inst3)), "incus/hv/member/n1", StatusUnreadable, Fresh)
	want(t, incusReport(t, incusCap(cluster2, inst3+"")), "incus/hv/member/n2", StatusOK, Fresh)
}

func TestIncusSpread(t *testing.T) {
	same := strings.Replace(inst3, `"location":"n2"`, `"location":"n1"`, 1)
	f := want(t, incusReport(t, incusCap(cluster2, same)), "incus/hv/spread/ga_2bgb", StatusDiffers, Fresh)
	if f.Observed != "gA@n1, gB@n1" {
		t.Errorf("observed %q", f.Observed)
	}
	// Never ok without a location: empty, "none", or the field absent.
	for _, loc := range []string{`"location":""`, `"location":"none"`, ``} {
		repl := loc
		if repl != "" {
			repl += ","
		}
		un := strings.Replace(inst3, `"location":"n2"`, loc, 1)
		if loc == "" {
			un = strings.Replace(inst3, `,"location":"n2"`, "", 1)
		}
		got := incusReport(t, incusCap(cluster2, un))
		want(t, got, "incus/hv/spread/ga_2bgb", StatusUnobserved, Fresh)
		_ = repl
	}
	// A stopped guest still sits somewhere: spreading counts it.
	stopSame := strings.Replace(strings.Replace(inst3, `"name":"ib","status":"Running"`, `"name":"ib","status":"Stopped"`, 1), `"location":"n2"`, `"location":"n1"`, 1)
	want(t, incusReport(t, incusCap(cluster2, stopSame)), "incus/hv/spread/ga_2bgb", StatusDiffers, Fresh)
}

func TestIncusSource(t *testing.T) {
	c := incusCap(cluster2, inst3)
	c.source = "default"
	f := want(t, incusReport(t, c), "incus/hv/present", StatusDiffers, Fresh)
	if f.Expected != "p" || f.Observed != "default" {
		t.Errorf("%+v", f)
	}
	c.source = ""
	want(t, incusReport(t, c), "incus/hv/present", StatusUnreadable, Fresh)
}

func TestIncusEvidenceRules(t *testing.T) {
	// No capture: every finding is unobserved, never ok.
	got := invReportOf(t, invDesign(), fstest.MapFS{})
	for id, f := range got {
		if f.Layer == "incus" && (f.Status != StatusUnobserved || !f.Open) {
			t.Errorf("%s = %s", id, f.Status)
		}
	}
	if len(openIDs(got, "incus")) == 0 {
		t.Fatal("no incus findings without a capture")
	}
	// Stale: ok but open.
	caps := fstest.MapFS{}
	putInv(caps, IncusKind, "hv", "2026-12-01T110000Z", incusCap(cluster2, inst3))
	f := want(t, invReportOf(t, invDesign(), caps), "incus/hv/state/ga", StatusOK, Stale)
	if !f.Open {
		t.Error("stale must be open")
	}
	// A newer bad capture is not rescued by an older good one.
	caps = fstest.MapFS{}
	putInv(caps, IncusKind, "hv", "2026-12-12T100000Z", incusCap(cluster2, inst3))
	caps[IncusKind+"/hv/2026-12-12T110000Z/capture.json"] = &fstest.MapFile{Data: []byte("{not json")}
	want(t, invReportOf(t, invDesign(), caps), "incus/hv/state/ga", StatusUnreadable, Fresh)
	// A corrupt raw file is unreadable for what reads it only.
	c := incusCap(cluster2, "{not json")
	got = incusReport(t, c)
	want(t, got, "incus/hv/state/ga", StatusUnreadable, Fresh)
	want(t, got, "incus/hv/member/n1", StatusOK, Fresh)
	c = incusCap(cluster2, `{"name":"ia"}`) // an object where the list is
	want(t, incusReport(t, c), "incus/hv/state/ga", StatusUnreadable, Fresh)
	// A listed file that is not in the capture.
	c = incusCap(cluster2, inst3)
	delete(c.files, IncusInstancesFile)
	want(t, incusReport(t, c), "incus/hv/state/ga", StatusUnreadable, Fresh)
	// A capture of a cluster the design does not declare is told, never failed.
	caps = fstest.MapFS{}
	putInv(caps, IncusKind, "other", stamp, incusCap(cluster2, inst3))
	f = want(t, invReportOf(t, invDesign(), caps), "incus/other/present", StatusUnexpected, Fresh)
	if f.Open {
		t.Error("unexpected must not be open")
	}
	// Unverified clusters are listed, not failed.
	d := designFS(strings.Replace(invSite, "  hv:\n", "  hv:\n    unverified: assumed\n", 1), "tests: []\n", nil)
	got = invReportOf(t, d, fstest.MapFS{})
	want(t, got, "incus/hv/present", StatusUnverified, None)
}

// An undeclared name that escapes like a declared one must not take its ID.
func TestIncusExtraDoesNotTakeADeclaredID(t *testing.T) {
	cl := `[{"server_name":"n1","status":"Online"},{"server_name":"N1","status":"Online"},{"server_name":"n2","status":"Online"}]`
	got := incusReport(t, incusCap(cl, inst3))
	want(t, got, "incus/hv/member/n1", StatusOK, Fresh)
	want(t, got, "incus/hv/member/n1_7e", StatusDiffers, Fresh)
}

// A stand-in's answer counts on the virtual lab site only.
func TestInventoryStandInOffTheLabSite(t *testing.T) {
	c := incusCap(cluster2, inst3)
	c.standIn = true
	f := want(t, incusReport(t, c), "incus/hv/state/ga", StatusUnobserved, Fresh)
	if !strings.Contains(f.Observed, "stand-in") || !f.Open {
		t.Errorf("%+v", f)
	}
}

// ---- kube ----

func node(name, ready string) string {
	cond := ""
	if ready != "" {
		cond = fmt.Sprintf(`{"type":"Ready","status":%q}`, ready)
	}
	return fmt.Sprintf(`{"metadata":{"name":%q},"status":{"conditions":[%s]}}`, name, cond)
}

func nodesDoc(items ...string) string {
	return `{"kind":"List","items":[` + strings.Join(items, ",") + `]}`
}

func kubeCap(nodes, version string) invCap {
	return invCap{files: map[string]string{KubeNodesFile: nodes, KubeVersionFile: version, KubeNamespacesFile: `{"items":[]}`,
		KubeDeploymentsFile: `{"items":[]}`}, source: "10.99.40.10:6443"}
}

const ver131 = `{"major":"1","minor":"31","gitVersion":"v1.31.4"}`

func kubeReport(t *testing.T, c invCap) map[string]Finding {
	caps := fstest.MapFS{}
	putInv(caps, KubeKind, "kc", stamp, c)
	return invReportOf(t, invDesign(), caps)
}

func TestKubeClean(t *testing.T) {
	got := kubeReport(t, kubeCap(nodesDoc(node("cp1", "True"), node("w1", "True")), ver131))
	if o := openIDs(got, "kube"); len(o) != 0 {
		t.Errorf("open: %v", o)
	}
	for _, id := range []string{"kube/kc/present", "kube/kc/version", "kube/kc/node/cp1", "kube/kc/node/w1"} {
		want(t, got, id, StatusOK, Fresh)
	}
}

func TestKubeNodes(t *testing.T) {
	for ready, obs := range map[string]string{"False": "NotReady", "Unknown": "Unknown", "": "no Ready condition"} {
		got := kubeReport(t, kubeCap(nodesDoc(node("cp1", "True"), node("w1", ready)), ver131))
		f := want(t, got, "kube/kc/node/w1", StatusDiffers, Fresh)
		if f.Observed != obs || f.Expected != "Ready" {
			t.Errorf("ready %q: %+v", ready, f)
		}
		want(t, got, "kube/kc/node/cp1", StatusOK, Fresh)
	}
	// Absent node, extra node, an odd status, two Ready conditions, a nameless node.
	got := kubeReport(t, kubeCap(nodesDoc(node("cp1", "True"), node("w9", "True")), ver131))
	want(t, got, "kube/kc/node/w1", StatusMissing, Fresh)
	want(t, got, "kube/kc/node/w9", StatusDiffers, Fresh)
	want(t, kubeReport(t, kubeCap(nodesDoc(node("cp1", "True"), node("w1", "Maybe")), ver131)), "kube/kc/node/w1", StatusUnreadable, Fresh)
	twice := `{"metadata":{"name":"w1"},"status":{"conditions":[{"type":"Ready","status":"True"},{"type":"Ready","status":"True"}]}}`
	want(t, kubeReport(t, kubeCap(nodesDoc(node("cp1", "True"), twice), ver131)), "kube/kc/node/w1", StatusUnreadable, Fresh)
	want(t, kubeReport(t, kubeCap(nodesDoc(node("cp1", "True"), `{"status":{}}`), ver131)), "kube/kc/node/cp1", StatusUnreadable, Fresh)
	want(t, kubeReport(t, kubeCap(`[]`, ver131)), "kube/kc/node/cp1", StatusUnreadable, Fresh) // a list, not the object kubectl prints
}

func TestKubeVersionAndSource(t *testing.T) {
	ok := nodesDoc(node("cp1", "True"), node("w1", "True"))
	for v, st := range map[string]string{"v1.31.0": StatusOK, "v1.31.4+k3s1": StatusOK, "v1.30.9": StatusDiffers, "v1.310.1": StatusDiffers, "v1.3": StatusDiffers} {
		got := kubeReport(t, kubeCap(ok, fmt.Sprintf(`{"gitVersion":%q}`, v)))
		want(t, got, "kube/kc/version", st, Fresh)
	}
	want(t, kubeReport(t, kubeCap(ok, `{}`)), "kube/kc/version", StatusMissing, Fresh)
	want(t, kubeReport(t, kubeCap(ok, `[1]`)), "kube/kc/version", StatusUnreadable, Fresh)
	c := kubeCap(ok, ver131)
	c.source = "10.99.40.11:6443"
	f := want(t, kubeReport(t, c), "kube/kc/present", StatusDiffers, Fresh)
	if f.Expected != "10.99.40.10:6443" || f.Observed != "10.99.40.11:6443" {
		t.Errorf("%+v", f)
	}
	c.source = "10.99.40.10:6444"
	want(t, kubeReport(t, c), "kube/kc/present", StatusDiffers, Fresh)
	c.source = ""
	want(t, kubeReport(t, c), "kube/kc/present", StatusUnreadable, Fresh)
}

func TestKubeEvidenceRules(t *testing.T) {
	got := invReportOf(t, invDesign(), fstest.MapFS{})
	n := 0
	for id, f := range got {
		if f.Layer == "kube" {
			n++
			if f.Status != StatusUnobserved || !f.Open {
				t.Errorf("%s = %s", id, f.Status)
			}
		}
	}
	if n == 0 {
		t.Fatal("no kube findings")
	}
	c := kubeCap(nodesDoc(node("cp1", "True"), node("w1", "True")), ver131)
	c.outcome = "error"
	want(t, kubeReport(t, c), "kube/kc/node/cp1", StatusUnreachable, Fresh)
	caps := fstest.MapFS{}
	putInv(caps, KubeKind, "kc", "2026-12-01T110000Z", kubeCap(nodesDoc(node("cp1", "True"), node("w1", "True")), ver131))
	f := want(t, invReportOf(t, invDesign(), caps), "kube/kc/node/cp1", StatusOK, Stale)
	if !f.Open {
		t.Error("stale must be open")
	}
	// A clean node list with a corrupt version file: the nodes still judge, the version does not.
	got = kubeReport(t, kubeCap(nodesDoc(node("cp1", "True"), node("w1", "True")), "{x"))
	want(t, got, "kube/kc/node/cp1", StatusOK, Fresh)
	want(t, got, "kube/kc/version", StatusUnreadable, Fresh)
}

// A member listed twice is one member; a guest marked unverified is listed, not failed.
func TestIncusDuplicateMemberAndUnverifiedGuest(t *testing.T) {
	site := strings.Replace(invSite, "members: [n1, n2]", "members: [n1, n2, n1]", 1)
	site = strings.Replace(site, "  gA: {kind: vm,", "  gA: {unverified: assumed, kind: vm,", 1)
	caps := fstest.MapFS{}
	stopped := strings.Replace(inst3, `"name":"ia","status":"Running"`, `"name":"ia","status":"Stopped"`, 1)
	putInv(caps, IncusKind, "hv", stamp, incusCap(cluster2, stopped))
	got := invReportOf(t, designFS(site, "tests: []\n", nil), caps)
	want(t, got, "incus/hv/member/n1", StatusOK, Fresh)
	f := want(t, got, "incus/hv/state/ga", StatusUnverified, Fresh)
	if f.Open {
		t.Error("unverified must not be open")
	}
	want(t, got, "incus/hv/state/gb", StatusOK, Fresh)
}
