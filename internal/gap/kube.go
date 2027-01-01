package gap

import (
	"fmt"
	"net/netip"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
)

// KubeKind is the capture kind the kube layer reads: `kubectl get nodes|namespaces|deployments
// -A -o json` and `kubectl get --raw /version`, byte for byte (only `get` ever runs). The target
// is the cluster's design ID; the source is the API server's host:port from the kubeconfig.
// namespaces.json and deployments.json are kept for later checks; none reads them yet.
const (
	KubeKind            = "kube-inventory/v1"
	KubeNodesFile       = "nodes.json"
	KubeVersionFile     = "version.json"
	KubeNamespacesFile  = "namespaces.json"
	KubeDeploymentsFile = "deployments.json"
	// KubeDefaultPort is the API port when the design's api names none.
	KubeDefaultPort = 6443
)

type kubeCheck struct{}

func (kubeCheck) Layer() string       { return "kube" }
func (kubeCheck) CaptureKind() string { return KubeKind }

func (kubeCheck) Run(in *Input) []Finding {
	m := in.Design.Site
	var out []Finding
	declared := map[string]bool{}
	for _, id := range sortedKeys(m.Clusters) {
		cl := m.Clusters[id]
		if cl.Kind != "kubernetes" || cl.Kube == nil {
			continue
		}
		declared[EscapeSegment(id)] = true
		out = append(out, kubeCluster(in, id, cl)...)
	}
	for _, cp := range unexpectedTargets(in, func(k string) bool { return k == KubeKind },
		func(_, t string) bool { return declared[EscapeSegment(t)] }) {
		out = append(out, mk("kube", cp.FolderTarget, "present", "", StatusUnexpected, kubeFreshness(in, cp),
			"", "capture of a target the design does not declare", nil,
			[]Evidence{{File: cp.Dir + "/capture.json", TakenAt: ts(cp.TakenAt)}}, nil, CloserPerson))
	}
	return out
}

func kubeFreshness(in *Input, cp Capture) string {
	if cp.TakenAt.IsZero() {
		return None
	}
	return freshness(in.At, cp.TakenAt, in.MaxAge.kube())
}

// KubeAPIAddr is the host:port the design says the cluster's API is at.
func KubeAPIAddr(cl manifest.Cluster) string {
	port := KubeDefaultPort
	if cl.API.Port != 0 {
		port = cl.API.Port
	}
	return netip.AddrPortFrom(netip.MustParseAddr(cl.API.VIP), uint16(port)).String()
}

func kubeCluster(in *Input, id string, cl manifest.Cluster) []Finding {
	base := "clusters." + id
	cp, have := lookupCapture(in, KubeKind, id)
	wantAddr := KubeAPIAddr(cl)
	var xs []invExpect
	xs = append(xs, invExpect{check: "present", expected: wantAddr, path: base + ".api", closer: CloserPerson,
		files: []string{KubeNodesFile},
		judge: func(d *invDocs) (string, string, error) {
			if _, err := d.entries(KubeNodesFile, "name", true); err != nil {
				return "", "", err
			}
			if d.cp.Source == "" {
				return "", "", fmt.Errorf("capture.json has no source")
			}
			if sameHostPort(d.cp.Source, wantAddr) {
				return StatusOK, wantAddr, nil
			}
			return StatusDiffers, d.cp.Source, nil
		}})
	if v := cl.Kube.Version; v != "" {
		xs = append(xs, invExpect{check: "version", expected: v, path: base + ".kube.version", closer: CloserTool,
			files: []string{KubeVersionFile},
			judge: func(d *invDocs) (string, string, error) {
				doc, err := d.doc(KubeVersionFile, false)
				if err != nil {
					return "", "", err
				}
				got, _ := doc.(map[string]any)["gitVersion"].(string)
				if got == "" {
					return StatusMissing, "absent", nil
				}
				if got == v || strings.HasPrefix(got, v+".") || strings.HasPrefix(got, v+"+") {
					return StatusOK, got, nil
				}
				return StatusDiffers, got, nil
			}})
	}
	var names []string
	for _, role := range sortedKeys(cl.Nodes) {
		names = append(names, cl.Nodes[role]...)
	}
	want := map[string]bool{}
	for _, n := range names {
		n := n
		if want[n] {
			continue
		}
		want[n] = true
		xs = append(xs, invExpect{check: "node", key: n, expected: "Ready", path: base + ".nodes", closer: CloserAgent,
			files: []string{KubeNodesFile},
			judge: func(d *invDocs) (string, string, error) {
				ns, err := d.entries(KubeNodesFile, "name", true)
				if err != nil {
					return "", "", err
				}
				node, ok := ns[n]
				if !ok {
					return StatusMissing, "absent", nil
				}
				r, err := nodeReady(node)
				if err != nil {
					return "", "", fmt.Errorf("%s: node %q: %v", KubeNodesFile, n, err)
				}
				if r != "Ready" {
					return StatusDiffers, r, nil
				}
				return StatusOK, r, nil
			}})
	}
	declared := make([]string, 0, len(want))
	for n := range want {
		declared = append(declared, n)
	}
	xs = append(xs, dynamicExtras(in, cp, have, KubeNodesFile, "node", base+".nodes", declared, StatusDiffers,
		func(d *invDocs) ([]string, map[string]string, error) {
			ns, err := d.entries(KubeNodesFile, "name", true)
			if err != nil {
				return nil, nil, err
			}
			var extra []string
			obs := map[string]string{}
			for n, node := range ns {
				r, rerr := nodeReady(node)
				if rerr != nil {
					r = "unreadable"
				}
				obs[n] = r
				if !want[n] {
					extra = append(extra, n)
				}
			}
			return extra, obs, nil
		})...)
	return runInventory(in, "kube", id, cl.Unverified != "", cp, have, kubeFreshness(in, cp), xs)
}

// nodeReady reads the Ready condition: Ready (True), NotReady (False), Unknown, or "no Ready
// condition" when the node reports none. Anything but Ready is a gap. A node that reports
// Ready twice, or with a status outside True, False and Unknown, cannot be judged.
func nodeReady(node map[string]any) (string, error) {
	st, _ := node["status"].(map[string]any)
	conds, _ := st["conditions"].([]any)
	found := ""
	for _, c := range conds {
		cm, _ := c.(map[string]any)
		if t, _ := cm["type"].(string); t != "Ready" {
			continue
		}
		if found != "" {
			return "", fmt.Errorf("two Ready conditions")
		}
		switch s, _ := cm["status"].(string); s {
		case "True":
			found = "Ready"
		case "False":
			found = "NotReady"
		case "Unknown":
			found = "Unknown"
		default:
			return "", fmt.Errorf("Ready status %q", s)
		}
	}
	if found == "" {
		return "no Ready condition", nil
	}
	return found, nil
}

// sameHostPort compares two host:port strings, the host as an IP when both parse.
func sameHostPort(a, b string) bool {
	pa, e1 := netip.ParseAddrPort(a)
	pb, e2 := netip.ParseAddrPort(b)
	if e1 == nil && e2 == nil {
		return pa == pb
	}
	return a != "" && a == b
}
