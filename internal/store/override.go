package store

// A revert whose checks ran and failed is still a revert that a person may want: the
// state it goes back to ran before, and a check can be newer or stricter than it. A
// failed build is another thing, and so is a check that didn't finish. This file says
// which is which. An ID that it doesn't know counts as a failed build.

// CanOverride says whether a person could take this failed step's findings upon
// themselves: its run finished, and every error in it is of a rule that ran and failed.
// Only a revert can be approved that way. A step doesn't know what it is a step of: the
// caller has to look at the request's RevertOf.
func (s GateStep) CanOverride() bool {
	if s.OK || !s.Finished {
		return false
	}
	errs := 0
	for _, d := range s.Diagnostics {
		if d.Severity == SevWarning || d.Severity == SevInfo {
			continue
		}
		if !overridable[s.Step][d.ID] {
			return false
		}
		errs++
	}
	return errs > 0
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

// The IDs of naut check, all of them, as of Nautilus ed51cd7f6 (its
// cmd/naut/testdata/check-ids.golden, which never renames or reuses one). A new naut
// can bring new ones: each goes into one of these two lists.

// nautRules are the errors that naut check gives with every file compiled and the
// project loaded, and goes on after, and with which naut run starts and every scan runs
// to its end. That is so for the call that the gate makes, naut check --json . (checkArgs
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
	"FBD001", "FBD002", "FBD003", "IO001", "IO002", "IO003", "IO004", "IO005", "IO006", "IO007", "IO008",
	"IO009", "IO010", "IO012", "IO020", "LD001", "LD002", "LD003", "LD004", "LD005", "LD006", "REQ001",
	"REQ005", "REQ006", "REQ008", "SFC001", "SFC002", "agents/stale", "alarms/ack-link", "alarms/error",
	"alarms/invalid", "alarms/warning", "auth/warning", "cameras/warning", "checkout/warning",
	"comms/untyped-input", "devices/command-tags-migrate", "devices/no-alarms-section",
	"devices/port-out-write", "devices/tags-mode-event", "devices/twin-write", "devices/virtual-load",
	"devices/virtual-plant", "diagram/empty-chart", "docs/intro-not-rendered", "driver/binding-case", "driver/peer-tls",
	"driver/send-budget", "driver/shared-host", "driver/warning", "fbd/transpile", "hmi/build-failed",
	"hmi/empty-package-json", "hmi/error", "hmi/no-webgl", "hmi/not-rendered", "hmi/outside-project",
	"hmi/render-blocked", "hmi/render-error", "hmi/render-failed", "hmi/render-warning", "hmi/stale-build",
	"hmi/warning", "instances/no-alarms-section", "io-list/problem", "ld/transpile", "ld/verbatim-rung",
	"logix/alias-shared", "logix/alias-shared-input", "logix/array-init", "logix/array-shape",
	"logix/block-position", "logix/check-disable-unknown", "logix/check-failed", "logix/coil-edge",
	"logix/coil-position", "logix/constant-write", "logix/controller-scoped-undeclared", "logix/conversion",
	"logix/data-op", "logix/definitions", "logix/definitions-refused", "logix/downloads",
	"logix/downloads-no-agent", "logix/downloads-no-serial", "logix/fb", "logix/fb-no-output", "logix/fb-pin",
	"logix/fbd", "logix/fn", "logix/function-block", "logix/global-instance", "logix/hardware", "logix/init",
	"logix/io-module", "logix/language-unsupported", "logix/local-module", "logix/member", "logix/message",
	"logix/name", "logix/ons-storage", "logix/operand", "logix/pair-state", "logix/pragma", "logix/preset",
	"logix/program-tag", "logix/programs", "logix/rail", "logix/reset", "logix/reset-after",
	"logix/reset-unused", "logix/restart", "logix/rung-order", "logix/st", "logix/st-source",
	"logix/string-unmeasured", "logix/system-tag", "logix/tag-data-unkept", "logix/tag-not-written",
	"logix/time", "logix/type", "logix/var-section", "logix/verbatim-operands", "logix/verbatim-rung",
	"logix/writes", "manifest/first-task-name", "manifest/load", "manifest/missing-file", "mimics/warning",
	"opcua/anonymous-writes", "opcua/writable", "plant/warning", "project/global-instance-gap",
	"project/library-dir-program", "redundancy/lease", "scenes/invalid", "scenes/warning", "sfc/check",
	"sfc/parse", "sfc/transpile", "siemens/check-disable-unknown", "siemens/input", "siemens/output-warning",
	"siemens/write", "sim/outside-project", "sim/replaced", "sim/screen-not-judged", "sim/undecided-driver",
	"sim/undecided-key", "sparkplug/writable", "sparkplug/write-grant-missing", "st/compile",
	"st/external-write", "st/generated-mark", "st/instance-shadows-function", "st/library-error",
	"st/library-write", "st/shadows-tag", "st/warning", "streams/warning", "substitutes/ack-unread",
	"tag-meta/unknown-tag", "tags/alias-undelivered", "tags/declared-unbound", "tags/invalid",
	"tags/output-untyped", "tags/output-untyped-maybe", "tags/read-undeclared", "tags/written-undeclared",
	"target/devices-unsupported", "target/station-problem", "target/wired-unsupported", "tests/skip-expired",
	"wiring/expr-shadows-tag", "wiring/implicit-memory", "wiring/retained-memory-unkept", "wiring/warning",
}
