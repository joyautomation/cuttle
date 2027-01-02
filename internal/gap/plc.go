package gap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/joyautomation/reef/internal/manifest"
)

// Capture kinds of the PLC layer: what `naut check --json` and `naut logix diff --json` print
// for a cuttle unit's nautilus project (the contract is nautilus' machine-output guide). Each capture
// holds naut's stdout byte for byte and its exit code beside it; the target is the unit's name. The reef.instance capture (cuttle.go) has the instance as target.
const (
	NautCheckKind = "naut-check/v1"
	InstanceKind  = "reef.instance/v1"
	LogixDiffKind = "logix-diff/v1"

	NautCheckFile = "check.json"
	LogixDiffFile = "diff.json"
	ExitCodeFile  = "exit-code.txt"
)

type plcCheck struct{}

func (plcCheck) Layer() string       { return "plc" }
func (plcCheck) CaptureKind() string { return NautCheckKind + ", " + LogixDiffKind }

func (plcCheck) Run(in *Input) []Finding {
	m := in.Design.Site
	var out []Finding
	declared := map[string]bool{} // kind + target
	// What the site's own sections declare is no stranger either (unproven.go lists it).
	for id := range m.Instances {
		declared[InstanceKind+"\x00"+EscapeSegment(id)] = true
	}
	for id := range m.Units {
		declared[NautCheckKind+"\x00"+EscapeSegment(id)] = true
		declared[LogixDiffKind+"\x00"+EscapeSegment(id)] = true
	}
	for _, id := range sortedDeviceIDs(m) {
		d := m.Devices[id]
		if d.PLC == nil || d.PLC.Cuttle == nil {
			continue
		}
		// Captures are keyed by the unit (naut) and the instance (cuttle); so are the findings (entity = the unit), which cannot then collide with an unexpected capture of the same name. Tests link through the device.
		declared[NautCheckKind+"\x00"+EscapeSegment(d.PLC.Cuttle.Unit)] = true
		out = append(out, plcDevice(in, id, d, plcCheckKind)...)
		if d.PLC.Logix {
			declared[LogixDiffKind+"\x00"+EscapeSegment(d.PLC.Cuttle.Unit)] = true
			out = append(out, plcDevice(in, id, d, plcLogixKind)...)
		}
		declared[InstanceKind+"\x00"+EscapeSegment(d.PLC.Cuttle.Instance)] = true
		out = append(out, plcApplied(in, id, d)...)
		annotateRequests(in, d, out)
	}
	for _, cp := range unexpectedTargets(in, func(k string) bool {
		return k == NautCheckKind || k == LogixDiffKind || isInstanceKind(k)
	}, func(k, t string) bool {
		if isInstanceKind(k) {
			k = InstanceKind
		}
		return declared[k+"\x00"+EscapeSegment(t)]
	}) {
		check := "check"
		switch cp.FolderKind {
		case LogixDiffKind:
			check = "logix"
		case InstanceKind:
			check = "instance"
		default:
			if isInstanceKind(cp.FolderKind) {
				// The name alone stands for v1; any other version is in the ID.
				if check = strings.TrimSuffix(cp.FolderKind, "/v1"); check == cp.FolderKind && !strings.Contains(check, "/") {
					check += "/" // a kind with no version
				}
			}
		}
		out = append(out, mk("plc", cp.FolderTarget, check, "", StatusUnexpected, plcFreshness(in, cp),
			"", "capture of a target the design does not declare", nil,
			[]Evidence{{File: cp.Envelope(), TakenAt: ts(cp.TakenAt)}}, nil, CloserPerson))
	}
	return out
}

// isInstanceKind: a capture of an instance, in any version and under any of its names.
func isInstanceKind(kind string) bool {
	return kind == InstanceKind || isUnreadInstanceKind(kind)
}

func plcFreshness(in *Input, cp Capture) string {
	if cp.TakenAt.IsZero() {
		return None
	}
	max := in.MaxAge.nautCheck()
	switch {
	case isInstanceKind(cp.FolderKind):
		max = in.MaxAge.instance()
	case cp.FolderKind == LogixDiffKind, otherVersion(cp.FolderKind, LogixDiffKind):
		max = in.MaxAge.logixDiff()
	}
	return freshness(in.At, cp.TakenAt, max)
}

type plcKind struct {
	kind, check, file string
	parse             func(raw []byte, exit int) (plcResult, error)
	exits             string // the exit codes the contract has, for the error text
}

var (
	plcCheckKind = plcKind{NautCheckKind, "check", NautCheckFile, parseNautCheck, "0 or 1"}
	plcLogixKind = plcKind{LogixDiffKind, "logix", LogixDiffFile, parseLogixDiff, "0, 1 or 3"}
)

// plcResult is what the check reads of a capture: the project-level answer and the items that
// are not a pass, sorted by key. Only contract fields are read, never message, details or cause.
type plcResult struct {
	status   string // of the project-level finding: ok, differs or unobserved
	observed string
	items    []plcItem
}

type plcItem struct {
	key      string // unescaped, from contract fields only
	status   string
	observed string
}

func plcDevice(in *Input, id string, d manifest.Device, k plcKind) []Finding {
	p := d.PLC
	tests := testsCovering(in.Design, id)
	cp, have := lookupCapture(in, k.kind, p.Cuttle.Unit)
	fr := plcFreshness(in, cp)
	path := "devices." + id + ".plc.cuttle"
	if k.kind == LogixDiffKind {
		path = "devices." + id + ".plc.logix"
	}
	ref := &DesignRef{File: "site.yaml", Path: path}
	var out []Finding
	add := func(key, status, exp, obs string, ev []Evidence) {
		if d.Unverified != "" {
			status = StatusUnverified
		}
		out = append(out, mk("plc", p.Cuttle.Unit, k.check, key, status, fr, exp, obs, ref, ev, tests, CloserAgent))
	}
	exp := "no error"
	if k.kind == LogixDiffKind {
		exp = "round trip clean"
	}
	status0, obs0, fr0, ev0, readable := captureGate(in, cp, have, fr)
	fr = fr0
	if !readable {
		add("", status0, exp, obs0, ev0)
		return out
	}
	files := func(names ...string) []Evidence {
		var ev []Evidence
		for _, n := range names {
			ev = append(ev, Evidence{File: cp.Dir + "/" + n, TakenAt: ts(cp.TakenAt)})
		}
		return ev
	}
	ev := files(k.file, ExitCodeFile)
	switch {
	case cp.Source == "":
		add("", StatusUnreadable, exp, "capture.json has no source", ev)
		return out
	case p.Addr != "" && !sameAddr(cp.Source, p.Addr):
		add("", StatusDiffers, p.Addr, cp.Source, ev)
		return out
	}
	rawOut, err := in.Captures.ReadFile(cp, k.file)
	if err != nil {
		add("", StatusUnreadable, exp, err.Error(), files(k.file))
		return out
	}
	rawExit, err := in.Captures.ReadFile(cp, ExitCodeFile)
	if err != nil {
		add("", StatusUnreadable, exp, err.Error(), files(ExitCodeFile))
		return out
	}
	exit, err := strconv.Atoi(strings.TrimSpace(string(rawExit)))
	if err != nil {
		add("", StatusUnreadable, exp, "exit code is not a number", files(ExitCodeFile))
		return out
	}
	res, err := k.parse(rawOut, exit)
	if err != nil {
		add("", StatusUnreadable, exp, err.Error(), ev)
		return out
	}
	add("", res.status, exp, res.observed, ev)
	// Items from names naut printed can collide once escaped; merge them, worst status first.
	merged := map[string]plcItem{}
	var keys []string
	for _, it := range res.items {
		e := EscapeSegment(it.key)
		prev, ok := merged[e]
		if !ok {
			merged[e] = it
			keys = append(keys, e)
			continue
		}
		if prev.status != StatusDiffers && it.status == StatusDiffers {
			prev.status = StatusDiffers
		}
		prev.observed = joinItemObserved(prev.observed, it.observed)
		merged[e] = prev
	}
	sort.Strings(keys)
	for _, e := range keys {
		it := merged[e]
		add(it.key, it.status, exp, it.observed, ev)
	}
	return out
}

func joinItemObserved(a, b string) string {
	set := map[string]bool{}
	for _, s := range strings.Split(a+"; "+b, "; ") {
		set[s] = true
	}
	xs := make([]string, 0, len(set))
	for s := range set {
		xs = append(xs, s)
	}
	sort.Strings(xs)
	return strings.Join(xs, "; ")
}

// decodeOne decodes exactly one JSON object and nothing after it.
func decodeOne(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("not the JSON object naut prints")
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("more than one JSON value")
	}
	return nil
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

type nautCheckDoc struct {
	Schema      *int `json:"schema"`
	Diagnostics *[]struct {
		File     string `json:"file"`
		Line     int    `json:"line"`
		Severity string `json:"severity"`
		ID       string `json:"id"`
	} `json:"diagnostics"`
}

// parseNautCheck reads `naut check --json`: schema 1, diagnostics with a severity of error,
// warning or info. Exit 0 means no error diagnostic and exit 1 at least one; anything else
// (another code, another schema, an unknown severity) is unreadable, never a pass. Warnings
// and infos never open a finding; they are counted in the project-level observed text.
func parseNautCheck(raw []byte, exit int) (plcResult, error) {
	var doc nautCheckDoc
	if err := decodeOne(raw, &doc); err != nil {
		return plcResult{}, err
	}
	if doc.Schema == nil || *doc.Schema != 1 {
		return plcResult{}, fmt.Errorf("schema is not 1")
	}
	if doc.Diagnostics == nil {
		return plcResult{}, fmt.Errorf("no diagnostics list")
	}
	if exit != 0 && exit != 1 {
		return plcResult{}, fmt.Errorf("exit code %d (the contract has 0 or 1)", exit)
	}
	type loc struct {
		file string
		line int
		id   string
	}
	counts := map[loc]int{}
	var errs, warns, infos int
	for _, dg := range *doc.Diagnostics {
		switch dg.Severity {
		case "error":
			errs++
			counts[loc{dg.File, dg.Line, dg.ID}]++
		case "warning":
			warns++
		case "info":
			infos++
		default:
			return plcResult{}, fmt.Errorf("unknown severity %q", dg.Severity)
		}
	}
	if (exit == 0) != (errs == 0) {
		return plcResult{}, fmt.Errorf("exit code %d disagrees with %s", exit, plural(errs, "error diagnostic", "error diagnostics"))
	}
	res := plcResult{status: StatusOK}
	res.observed = fmt.Sprintf("%s, %s", plural(errs, "error", "errors"), plural(warns, "warning", "warnings"))
	if errs > 0 {
		res.status = StatusDiffers
	}
	locs := make([]loc, 0, len(counts))
	for l := range counts {
		locs = append(locs, l)
	}
	sort.Slice(locs, func(i, j int) bool {
		a, b := locs[i], locs[j]
		if a.file != b.file {
			return a.file < b.file
		}
		if a.line != b.line {
			return a.line < b.line
		}
		return a.id < b.id
	})
	for _, l := range locs {
		id := l.id
		if id == "" {
			id = "no rule id"
		}
		obs := fmt.Sprintf("error %s at %s:%d", id, l.file, l.line)
		if n := counts[l]; n > 1 {
			obs = fmt.Sprintf("%s (%d times)", obs, n)
		}
		res.items = append(res.items, plcItem{key: fmt.Sprintf("%s:%d:%s", l.file, l.line, l.id), status: StatusDiffers, observed: obs})
	}
	return res, nil
}

type logixDoc struct {
	Schema   *int  `json:"schema"`
	OK       *bool `json:"ok"`
	Complete *bool `json:"complete"`
	Items    *[]struct {
		Kind    string `json:"kind"`
		Name    string `json:"name"`
		Verdict string `json:"verdict"`
	} `json:"items"`
}

// parseLogixDiff reads `naut logix diff --json`. Exit 0 is the only clean round trip: ok and
// complete, and every item SAME or EQUIVALENT-TEXT. Exit 1 is something CHANGED. Exit 3 is
// REFUSED or NOT-CARRIED (or a project that could not be rendered): the comparison is
// incomplete, so it is open and unobserved, never a pass. ok must be true exactly when the exit
// code is 0, and the items must agree with the exit code; any disagreement is unreadable.
func parseLogixDiff(raw []byte, exit int) (plcResult, error) {
	var doc logixDoc
	if err := decodeOne(raw, &doc); err != nil {
		return plcResult{}, err
	}
	if doc.Schema == nil || *doc.Schema != 1 {
		return plcResult{}, fmt.Errorf("schema is not 1")
	}
	if doc.OK == nil || doc.Complete == nil || doc.Items == nil {
		return plcResult{}, fmt.Errorf("ok, complete or items is missing")
	}
	if exit != 0 && exit != 1 && exit != 3 {
		return plcResult{}, fmt.Errorf("exit code %d (the contract has 0, 1 or 3)", exit)
	}
	if *doc.OK != (exit == 0) {
		return plcResult{}, fmt.Errorf("ok=%t disagrees with exit code %d", *doc.OK, exit)
	}
	var changed, refused, notCarried int
	var items []plcItem
	for _, it := range *doc.Items {
		key := it.Kind + ":" + it.Name
		switch it.Verdict {
		case "SAME", "EQUIVALENT-TEXT":
		case "CHANGED":
			changed++
			items = append(items, plcItem{key, StatusDiffers, "CHANGED"})
		case "REFUSED":
			refused++
			items = append(items, plcItem{key, StatusUnobserved, "REFUSED"})
		case "NOT-CARRIED":
			notCarried++
			items = append(items, plcItem{key, StatusUnobserved, "NOT-CARRIED"})
		default:
			return plcResult{}, fmt.Errorf("unknown verdict %q", it.Verdict)
		}
	}
	incomplete := refused+notCarried > 0
	switch {
	case exit == 0 && (!*doc.Complete || changed+refused+notCarried > 0):
		return plcResult{}, fmt.Errorf("exit code 0 disagrees with the items or with complete")
	case exit == 1 && (changed == 0 || !*doc.Complete || incomplete):
		return plcResult{}, fmt.Errorf("exit code 1 disagrees with the items or with complete")
	case exit == 3 && *doc.Complete:
		return plcResult{}, fmt.Errorf("exit code 3 but complete is true")
	case incomplete && *doc.Complete:
		return plcResult{}, fmt.Errorf("an item is refused or not carried but complete is true")
	}
	sort.Slice(items, func(i, j int) bool { return items[i].key < items[j].key })
	res := plcResult{items: items}
	desc := fmt.Sprintf("%d changed, %d refused, %d not carried", changed, refused, notCarried)
	switch exit {
	case 0:
		res.status, res.observed = StatusOK, "round trip clean"
	case 1:
		res.status, res.observed = StatusDiffers, desc
	default:
		res.status, res.observed = StatusUnobserved, "incomplete: "+desc
	}
	return res, nil
}
