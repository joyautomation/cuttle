package gap

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The incus and kube layers share this runner: a list of expectations about one cluster, each
// judged from the raw JSON files of its newest capture (docs/GAP-REPORT.md section 3b).

// invExpect is one thing the design says about a cluster.
type invExpect struct {
	check, key, expected, path, closer string
	files                              []string // the raw files the judgement reads, for evidence
	unverified                         bool     // the design entry this is held to (a guest) is marked unverified
	// judge returns the status (ok, differs, missing or unobserved) and the observed text. An error means
	// the capture cannot be read for this expectation: the finding is unreadable.
	judge func(d *invDocs) (status, observed string, err error)
}

// invDocs reads and caches the raw files of one capture; a file that cannot be parsed is an
// error for the findings that need it, and only those.
type invDocs struct {
	in   *Input
	cp   Capture
	docs map[string]any
	errs map[string]error
}

func newInvDocs(in *Input, cp Capture) *invDocs {
	return &invDocs{in: in, cp: cp, docs: map[string]any{}, errs: map[string]error{}}
}

// doc parses a raw file as JSON. The top level must be a JSON array (array) or object.
func (d *invDocs) doc(name string, array bool) (any, error) {
	if e, bad := d.errs[name]; bad {
		return nil, e
	}
	if v, ok := d.docs[name]; ok {
		return v, nil
	}
	raw, err := d.in.Captures.ReadFile(d.cp, name)
	var v any
	if err == nil {
		if jerr := json.Unmarshal(raw, &v); jerr != nil {
			err = fmt.Errorf("%s: not JSON", name)
		} else if _, isArr := v.([]any); isArr != array || v == nil {
			err = fmt.Errorf("%s: not a JSON %s", name, map[bool]string{true: "array", false: "object"}[array])
		}
	}
	if err != nil {
		d.errs[name] = err
		return nil, err
	}
	d.docs[name] = v
	return v, nil
}

// entries reads a list of named things from a file: items (a JSON array of objects, or an
// object whose "items" is one) with the string at nameKey as the name. A missing or empty
// name, or a name used twice, makes the file unreadable: the comparison would be a guess.
func (d *invDocs) entries(name, nameKey string, list bool) (map[string]map[string]any, error) {
	v, err := d.doc(name, !list)
	if err != nil {
		return nil, err
	}
	var items []any
	if list {
		items, _ = v.(map[string]any)["items"].([]any)
		if _, ok := v.(map[string]any)["items"].([]any); !ok {
			return nil, fmt.Errorf("%s: no items list", name)
		}
	} else {
		items = v.([]any)
	}
	out := map[string]map[string]any{}
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: an entry is not an object", name)
		}
		var n string
		if list { // Kubernetes: metadata.name
			md, _ := m["metadata"].(map[string]any)
			n, _ = md["name"].(string)
		} else {
			n, _ = m[nameKey].(string)
		}
		if n == "" {
			return nil, fmt.Errorf("%s: an entry has no %s", name, nameKey)
		}
		if _, dup := out[n]; dup {
			return nil, fmt.Errorf("%s: %q appears twice", name, n)
		}
		out[n] = m
	}
	return out, nil
}

func sortedMapKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// runInventory judges every expectation of one cluster against its newest capture.
func runInventory(in *Input, layer, id string, unverified bool, cp Capture, have bool, fr string, xs []invExpect) []Finding {
	tests := testsCovering(in.Design, id)
	d := newInvDocs(in, cp)
	var out []Finding
	for _, x := range xs {
		status, observed, f := StatusOK, "", None
		var ev []Evidence
		gs, gobs, gfr, gev, readable := captureGate(cp, have, fr)
		if !readable {
			status, observed, f, ev = gs, gobs, gfr, gev
		} else if cp.StandIn && !isLabSite(in) {
			// A stand-in's answer is the design's own state: it counts only on the virtual site.
			status, observed, f = StatusUnobserved, "capture is from a stand-in, which counts only on the virtual lab site", gfr
			ev = []Evidence{{File: cp.Dir + "/capture.json", TakenAt: ts(cp.TakenAt)}}
		} else {
			f = gfr
			for _, n := range x.files {
				ev = append(ev, Evidence{File: cp.Dir + "/" + n, TakenAt: ts(cp.TakenAt)})
			}
			st, obs, err := x.judge(d)
			if err != nil {
				status, observed = StatusUnreadable, err.Error()
			} else {
				status, observed = st, obs
			}
		}
		if unverified || x.unverified {
			status = StatusUnverified
		}
		out = append(out, mk(layer, id, x.check, x.key, status, f, x.expected, observed,
			&DesignRef{File: "site.yaml", Path: x.path}, ev, tests, x.closer))
	}
	return out
}

// extraFinding is a thing the capture shows in a declared cluster that the design does not
// declare: differs, never unexpected (GAP-REPORT section 5). Expected is empty.
func extraXs(check string, names []string, files []string, path string, observed func(string) string) []invExpect {
	var xs []invExpect
	for _, n := range names {
		n := n
		xs = append(xs, invExpect{check: check, key: n, expected: "", path: path, closer: CloserPerson, files: files,
			judge: func(*invDocs) (string, string, error) { return StatusDiffers, observed(n), nil }})
	}
	return xs
}

func lower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
