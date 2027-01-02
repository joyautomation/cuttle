package gap

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
)

// InstanceFile is the one file of a reef.instance/v1 capture: what `reef status --json`
// printed (schema reef.instance/v1), byte for byte. The target is the instance name.
const InstanceFile = "instance.json"

// instanceDoc is what the PLC layer reads of it. All parsing of that schema is here, so
// a change of the schema touches this file only.
type instanceDoc struct {
	Schema   string `json:"schema"`
	Instance string `json:"instance"`
	Units    []struct {
		Unit        string `json:"unit"`
		Commit      string `json:"commit"`
		Tree        string `json:"tree"`
		AppliedAt   string `json:"applied_at"` // null for a unit that was never applied
		ApplyResult string `json:"apply_result"`
		Health      string `json:"health"`
	} `json:"units"`
	Requests []struct {
		ID          string `json:"id"`
		State       string `json:"state"`
		MergeCommit string `json:"merge_commit"`
		Refs        []struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"refs"`
	} `json:"requests"`
}

// instanceSchema is the one schema read. A file that names another, or none, is not read.
const instanceSchema = "reef.instance/v1"

// instanceNames are the names that a capture of an instance has had: its own, the one from before Reef had its
// name, and each as it could be misspelt.
var instanceNames = map[string]bool{"reef.instance": true, "reef-instance": true, "cuttle.instance": true, "cuttle-instance": true}

// isUnreadInstanceKind: a capture kind of an instance that this version does not read. That is the old name in any
// version, and the present one in any version or spelling but InstanceKind itself. One of a declared instance
// keeps its units open, whatever the captures that can be read say, older or newer.
func isUnreadInstanceKind(kind string) bool {
	name, _, _ := strings.Cut(strings.ToLower(kind), "/")
	return kind != InstanceKind && instanceNames[name]
}

// unreadInstance is the newest capture of such a kind for the instance.
func unreadInstance(in *Input, instance string) (best Capture, have bool) {
	for _, c := range in.Captures.All() {
		if isUnreadInstanceKind(c.FolderKind) && strings.EqualFold(c.FolderTarget, instance) && (!have || newerCapture(c, best)) {
			best, have = c, true
		}
	}
	return best, have
}

// cuttleOK is the value of apply_result and health that counts as good. Anything else is not.
const cuttleOK = "ok"

func parseInstance(raw []byte) (*instanceDoc, error) {
	var ci instanceDoc
	if err := json.Unmarshal(raw, &ci); err != nil {
		return nil, fmt.Errorf("%s is not valid JSON", InstanceFile)
	}
	if ci.Schema != instanceSchema {
		return nil, fmt.Errorf("%s is not schema %s, so this version can't read it", InstanceFile, instanceSchema)
	}
	if ci.Instance == "" {
		return nil, fmt.Errorf("%s names no instance", InstanceFile)
	}
	return &ci, nil
}

func shortTree(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// plcApplied is the unit's applied check: the instance lists the unit, apply_result and health
// are ok, and the tree it applied is the tree of the design's unit folder. Trees, not commits:
// another unit's change moves the system commit while this unit stays the same.
func plcApplied(in *Input, id string, d manifest.Device) []Finding {
	cc := d.PLC.Cuttle
	cp, have := lookupCapture(in, InstanceKind, cc.Instance)
	fr := plcFreshness(in, cp)
	ref := &DesignRef{File: "site.yaml", Path: "devices." + id + ".plc.cuttle"}
	tests := testsCovering(in.Design, id)
	exp := "unit " + cc.Unit + " applied, healthy, at the design's tree"
	add := func(status, e, obs string, ev []Evidence) []Finding {
		if d.Unverified != "" {
			status = StatusUnverified
		}
		return []Finding{mk("plc", cc.Unit, "applied", "", status, fr, e, obs, ref, ev, tests, CloserAgent)}
	}
	if other, ok := unreadInstance(in, cc.Instance); ok {
		fr = plcFreshness(in, other)
		return add(StatusUnreadable, exp, "there is a "+other.FolderKind+" capture of instance "+cc.Instance+", which this version can't read",
			[]Evidence{{File: other.Envelope(), TakenAt: ts(other.TakenAt)}})
	}
	status0, obs0, fr0, ev0, readable := captureGate(in, cp, have, fr)
	fr = fr0
	if !readable {
		return add(status0, exp, obs0, ev0)
	}
	ev := []Evidence{{File: cp.Dir + "/" + InstanceFile, TakenAt: ts(cp.TakenAt)}}
	raw, err := in.Captures.ReadFile(cp, InstanceFile)
	if err != nil {
		return add(StatusUnreadable, exp, err.Error(), ev)
	}
	ci, err := parseInstance(raw)
	if err != nil {
		return add(StatusUnreadable, exp, err.Error(), ev)
	}
	if ci.Instance != cc.Instance {
		return add(StatusDiffers, "instance "+cc.Instance, "instance "+ci.Instance, ev)
	}
	idx, n := -1, 0
	for i, u := range ci.Units {
		if u.Unit == cc.Unit {
			idx = i
			n++
		}
	}
	if idx < 0 {
		return add(StatusMissing, exp, "unit not listed", ev)
	}
	if n > 1 {
		// Ambiguous evidence is never a pass: which row is true is not ours to guess.
		return add(StatusDiffers, exp, fmt.Sprintf("unit listed %d times", n), ev)
	}
	u := ci.Units[idx]
	var bad []string
	if u.ApplyResult != cuttleOK {
		bad = append(bad, fmt.Sprintf("apply_result %q", u.ApplyResult))
	}
	if u.Health != cuttleOK {
		bad = append(bad, fmt.Sprintf("health %q", u.Health))
	}
	if len(bad) > 0 {
		return add(StatusDiffers, exp, strings.Join(bad, ", "), ev)
	}
	ut := in.UnitTrees[cc.Unit]
	switch {
	case ut.ID == "":
		why := ut.Problem
		if why == "" {
			why = "not computed"
		}
		return add(StatusUnobserved, exp, "no tree id for the design's unit: "+why, ev)
	case u.Tree == "":
		return add(StatusDiffers, "tree "+shortTree(ut.ID), "no tree (the unit is not running)", ev)
	case u.Tree != ut.ID:
		return add(StatusDiffers, "tree "+shortTree(ut.ID), "tree "+shortTree(u.Tree), ev)
	}
	return add(StatusOK, exp, "applied, healthy, tree matches", ev)
}

func isLabSite(in *Input) bool { return manifest.IsLabSite(in.Design.Site) }

// IsLabSite is the guard for stand-in captures: the design is the virtual lab site's.
func IsLabSite(d *Design) bool { return manifest.IsLabSite(d.Site) }
