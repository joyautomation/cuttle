package store

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
)

// A revert whose checks ran and failed is still a revert that a person may want: a check can
// be newer or stricter than what the plant ran before the change that it takes out. With
// later changes in it, the mix has not run before, and the card says so. A failed build is
// another thing, and so is a check that didn't finish. This file says which is which. An ID that it doesn't know counts as a failed build.

// NautPin is the Nautilus commit that the two lists below were judged for (the pin,
// overlay/diagram/NAUTILUS_PIN). Another naut can give the same ID from another place,
// or stop after it, so its findings are nobody's to take.
const NautPin = "8f104cc144cb9f2133b2232af9846a66db30df14"

// CanOverride says whether a person could take this failed step's findings upon
// themselves: only rules failed, and the naut of that run was the one the lists are for.
// Only a revert can be approved that way. A step doesn't know what it is a step of:
// Request.Override does.
func (s GateStep) CanOverride() bool { return s.OnlyRules() && s.Naut == NautPin }

// OnlyRules says that this failed step's run finished, and that every error in it is of
// a rule that ran and failed.
func (s GateStep) OnlyRules() bool {
	return !s.OK && s.Finished && s.errors() > 0 && s.blocking() == nil
}

// isError: a severity that nobody knows is one.
func (d Diagnostic) isError() bool { return d.Severity != SevWarning && d.Severity != SevInfo }

func (s GateStep) errors() (n int) {
	for _, d := range s.Diagnostics {
		if d.isError() {
			n++
		}
	}
	return n
}

// blocking is the step's first error that isn't a rule's.
func (s GateStep) blocking() *Diagnostic {
	for i, d := range s.Diagnostics {
		if d.isError() && !overridable[s.Step][d.ID] {
			return &s.Diagnostics[i]
		}
	}
	return nil
}

// What names the step for a person, with its unit.
func (f FailedStep) What() string {
	what := string(f.Step)
	switch f.Step {
	case StepCheck:
		what = "naut check"
	case StepTest:
		what = "the tests"
	case StepHMIBuild:
		what = "the build of the screens"
	case StepScreens:
		what = "the look at the screens"
	case StepCuttleCheck:
		what = "the check of the system"
	}
	if f.Unit != "" {
		what += " of " + f.Unit
	}
	return what
}

// GateHash names the round's commit and all that the gate said of it. An approval of
// failed checks carries it, so it is of exactly the result that the person was shown.
func (r Round) GateHash() string {
	b, err := json.Marshal(struct {
		N            int
		Commit, Tree string
		Gate         []GateStep
	}{r.N, r.Commit, r.Tree, r.Gate})
	if err != nil {
		return "" // strings, numbers and booleans: it can't fail
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Override is what a person takes upon themselves if they approve r, a revert, although
// checks of its latest round failed. why says why nobody can. Both are empty when there
// is nothing to override: r is no revert, has no result, or its checks passed.
func (r *Request) Override() (o *Overrode, why string) {
	l := r.Latest()
	if r.RevertOf == "" || l == nil {
		return nil, ""
	}
	o = &Overrode{Hash: l.GateHash()}
	for _, s := range l.Gate {
		if s.OK {
			continue
		}
		f := FailedStep{Unit: s.Unit, Step: s.Step, Errors: s.errors()}
		o.Failed = append(o.Failed, f)
		if why == "" && !s.CanOverride() {
			why = f.What() + " " + s.whyNot()
		}
	}
	if len(o.Failed) == 0 {
		return nil, ""
	}
	if why != "" {
		return nil, why
	}
	return o, ""
}

// The IDs of warnings about a link between two units that doesn't work (system.IDLinksCut and
// IDLinksBroken). A revert that brings the first is accepted with the approval. The second was
// there before, and asks nobody anything.
const (
	LinksCut    = "cuttle/links-cut"
	LinksBroken = "cuttle/links-broken"
)

// CutLinks are the links that r, a revert, breaks, as its latest checks say it. An approval
// of r carries the hash of those checks, as one of failed checks does.
func (r *Request) CutLinks() []string {
	l := r.Latest()
	if r.RevertOf == "" || l == nil {
		return nil
	}
	return linksWith(l.Gate, LinksCut)
}

// OldCuts are the links that were broken before r, a revert, and still are.
func (r *Request) OldCuts() []string {
	l := r.Latest()
	if r.RevertOf == "" || l == nil {
		return nil
	}
	return linksWith(l.Gate, LinksBroken)
}

func linksWith(gate []GateStep, id string) (out []string) {
	for _, s := range gate {
		for _, d := range s.Diagnostics {
			if d.ID == id {
				out = append(out, d.Message)
			}
		}
	}
	return out
}

// LinkPairs are the links that don't fit any more once r is applied, by its latest checks: those that it
// breaks, and with old also those that were broken before. What the card says of them and what the merge tells
// every instance (Cuttle-Cuts-Link) both come from here. In order, each once.
func (r *Request) LinkPairs(old bool) (out []LinkPair) {
	l := r.Latest()
	if l == nil {
		return nil
	}
	for _, s := range l.Gate {
		for _, d := range s.Diagnostics {
			if d.Link != nil && (d.ID == LinksCut && r.RevertOf != "" || old && d.ID == LinksBroken) && !slices.Contains(out, *d.Link) {
				out = append(out, *d.Link)
			}
		}
	}
	slices.SortFunc(out, func(a, b LinkPair) int {
		return cmp.Or(cmp.Compare(a.Reader, b.Reader), cmp.Compare(a.Owner, b.Owner))
	})
	return out
}

// NewCuts are the links that r breaks and that seen, the checks that a person approved,
// didn't name.
func (r *Request) NewCuts(seen []GateStep) []string {
	had := linksWith(seen, LinksCut)
	return slices.DeleteFunc(r.CutLinks(), func(s string) bool { return slices.Contains(had, s) })
}

// whyNot says, behind the step's name, why it can't be overridden, and what to do.
func (s GateStep) whyNot() string {
	bad, in := s.blocking(), ""
	if bad != nil && bad.File != "" {
		in = " in " + bad.File
	}
	switch {
	case s.Step == StepHMIBuild || s.Step == StepScreens:
		return "failed. File a change that fixes it instead"
	case bad != nil && bad.ID != "":
		return "failed with an error that nobody can take upon themselves (" + bad.ID + in + "). File a change that fixes it instead"
	case !s.OnlyRules():
		return "gave no whole result. Reject this revert and file it again"
	}
	return "ran with a naut that isn't known to be the right one. Build naut from Nautilus " + NautPin[:12] + " in a clean clone, restart Cuttle with it, then reject this revert and file it again"
}

// GateHolds says whether r's latest round may go onto main as far as its checks go:
// they passed, or r's approval names exactly this failed result.
func (r *Request) GateHolds() bool {
	l := r.Latest()
	if l == nil || len(l.Gate) == 0 {
		return false
	}
	if gatePassed(l.Gate) {
		return true
	}
	o, _ := r.Override()
	return o != nil && r.Decision != nil && r.Decision.Overrode != nil && r.Decision.Overrode.Hash == o.Hash
}

func gatePassed(gate []GateStep) bool {
	return !slices.ContainsFunc(gate, func(s GateStep) bool { return !s.OK })
}

// overridable are the findings of rules, by step. The other steps have none.
var overridable = map[GateStepName]map[string]bool{
	StepCheck: set(nautRules),
	StepTest:  {"cuttle/test-failed": true},
	StepCuttleCheck: {
		"cuttle/remote-unresolved":  true,
		"cuttle/remote-ambiguous":   true,
		"cuttle/remote-unsupported": true,
	},
}

func set(ids []string) map[string]bool {
	m := make(map[string]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

// The IDs of naut check, all of them, as of NautPin (its
// cmd/naut/testdata/check-ids.golden, which never renames or reuses one). A new naut
// can bring new ones: each goes into one of these two lists.

// nautRules are the errors that naut check gives with every file compiled and the
// project loaded, and goes on after, and with which naut run starts and every scan runs
// to its end. Whether the check got to the end, naut says itself (complete), and the
// gate asks for that too; whether naut run starts, it doesn't say. That is so for the call that the gate makes, naut check --json . (checkArgs
// in internal/gate). Other flags give other severities: with -m, a mimic's undeclared tag
// is an error and not a warning. Look at this list again before that call changes.
var nautRules = []string{
	"IO021", "REQ002", "REQ003", "REQ004", "REQ007", "alarms/contact", "cameras/error", "channels/undeclared",
	"checkout/error", "mimics/error", "plant/error", "scenes/error", "substitutes/error",
}

// nautBuild is every other ID. Any error that naut gives while it compiles the files is
// here, a rule's too (st/external-write): naut then never looks at the manifest, the
// tags, the alarms and the screens. So are those after which it stops, or which keep
// naut run from starting or from finishing a scan; a tag that silently never gets its
// value or never reaches its device (driver/binding-case); those about a deploy target;
// and those that are only ever a warning.
var nautBuild = []string{
	"FBD001", "FBD002", "FBD003", "IO001", "IO002", "IO003", "IO004", "IO005", "IO006", "IO007", "IO008", "IO009",
	"IO010", "IO012", "IO020", "LD001", "LD002", "LD003", "LD004", "LD005", "LD006", "REQ001", "REQ005", "REQ006",
	"REQ008", "SFC001", "SFC002", "agents/stale", "alarms/ack-link", "alarms/error", "alarms/invalid",
	"alarms/warning", "auth/warning", "cameras/warning", "checkout/warning", "comms/untyped-input",
	"devices/command-tags-migrate", "devices/no-alarms-section", "devices/port-out-write",
	"devices/tags-mode-event", "devices/twin-write", "devices/virtual-load", "devices/virtual-plant",
	"diagram/empty-chart", "docs/intro-not-rendered", "driver/binding-case", "driver/peer-tls",
	"driver/send-budget", "driver/shared-host", "driver/warning", "fbd/transpile", "hmi/build-failed",
	"hmi/empty-package-json", "hmi/error", "hmi/no-webgl", "hmi/not-rendered", "hmi/outside-project",
	"hmi/render-blocked", "hmi/render-error", "hmi/render-failed", "hmi/render-warning", "hmi/stale-build",
	"hmi/warning", "instances/no-alarms-section", "io-list/problem", "ld/transpile", "ld/verbatim-rung",
	"lint/allow-no-reason", "logix/alias-shared", "logix/alias-shared-input", "logix/array-init",
	"logix/array-shape", "logix/block-position", "logix/check-disable-unknown", "logix/check-failed",
	"logix/coil-edge", "logix/coil-position", "logix/constant-write", "logix/controller-scoped-undeclared",
	"logix/conversion", "logix/data-op", "logix/definitions", "logix/definitions-refused", "logix/downloads",
	"logix/downloads-no-agent", "logix/downloads-no-serial", "logix/fb", "logix/fb-no-output", "logix/fb-pin",
	"logix/fbd", "logix/fn", "logix/function-block", "logix/global-instance", "logix/hardware", "logix/init",
	"logix/io-module", "logix/language-unsupported", "logix/local-module", "logix/member", "logix/message",
	"logix/name", "logix/ons-storage", "logix/operand", "logix/pair-state", "logix/pragma", "logix/preset",
	"logix/program-tag", "logix/programs", "logix/rail", "logix/reset", "logix/reset-after", "logix/reset-unused",
	"logix/restart", "logix/rung-order", "logix/st", "logix/st-source", "logix/string-unmeasured",
	"logix/system-tag", "logix/tag-data-unkept", "logix/tag-not-written", "logix/time", "logix/type",
	"logix/var-section", "logix/verbatim-operands", "logix/verbatim-rung", "logix/writes",
	"manifest/first-task-name", "manifest/load", "manifest/missing-file", "mimics/port-outside", "mimics/unpiped",
	"mimics/warning", "opcua/anonymous-writes", "opcua/writable", "plant/asset-base", "plant/no-alarms",
	"plant/warning", "project/global-instance-gap", "project/library-dir-program", "redundancy/lease",
	"render/allow-unused", "render/below-fold", "render/contrast", "render/crossed-pipe",
	"render/drawing-scrolls", "render/outside-drawing", "render/overlap", "render/pipe-through-text",
	"render/sideways", "render/small-drawing", "render/small-text", "render/unrouted-pipe",
	"retain/global-instance-unkept", "retain/no-store", "retain/unkept", "scenes/invalid", "scenes/warning",
	"sfc/check", "sfc/parse", "sfc/transpile", "siemens/check-disable-unknown", "siemens/input",
	"siemens/output-warning", "siemens/write", "sim/outside-project", "sim/replaced", "sim/screen-not-judged",
	"sim/undecided-driver", "sim/undecided-key", "sparkplug/writable", "sparkplug/write-grant-missing",
	"st/compile", "st/external-write", "st/generated-mark", "st/instance-shadows-function", "st/library-error",
	"st/library-write", "st/shadows-tag", "st/warning", "streams/warning", "style/contrast", "style/dead-option",
	"style/error", "style/look-alike", "style/warning", "substitutes/ack-unread", "tag-meta/unknown-tag",
	"tags/alias-undelivered", "tags/declared-unbound", "tags/invalid", "tags/output-untyped",
	"tags/output-untyped-maybe", "tags/read-undeclared", "tags/time-bare-number", "tags/written-undeclared",
	"target/devices-unsupported", "target/station-problem", "target/wired-unsupported", "tests/skip-expired",
	"wiring/expr-shadows-tag", "wiring/implicit-memory", "wiring/retained-memory-unkept", "wiring/warning",
}
