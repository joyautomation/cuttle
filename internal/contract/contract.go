// Package contract holds the calls between the builder and the
// runtime: applying a merged commit and running a twin.
// It imports nothing else from reef.
package contract

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
)

// ApplyRequest asks the runtime to converge this instance to Commit, after
// the builder merged a request to main.
type ApplyRequest struct {
	RequestID string
	Commit    string // main's new HEAD
	Prev      string // main's HEAD before the merge
	// Changed lists, for each unit, the paths changed between Prev and
	// Commit (relative to the unit's directory). system.yaml changes are
	// under the unit "". The runtime classifies these itself.
	Changed map[string][]string
	// Back is for a unit that doesn't run, as at a start: the commit that it goes back to if it
	// can't run Commit. Without one it stays down.
	Back map[string]string
	// Stay is the commit that a unit starts on instead of Commit, which it didn't take before.
	// Commit isn't tried on it, and its outcome isn't OK. One that runs its Stay isn't touched.
	Stay map[string]string
	// Why says of a unit in Stay why Commit isn't tried on it, where it isn't that the unit didn't take it before.
	Why map[string]string
	// To, when it isn't nil, names exactly the units that the apply may touch, each with the version that it is
	// brought to in the place of Commit. Every other unit stays as it is, whatever Commit says of it, and isn't
	// in the result. What a unit gets is compared with what it runs, so Prev, Changed and Stay don't count.
	To map[string]string
	// Leave says of a unit that runs, and that Commit doesn't have here, why it isn't stopped.
	Leave map[string]string
}

// NotTried is what the outcome of a unit says that is in Stay.
func (r ApplyRequest) NotTried(unit string) string {
	if w := r.Why[unit]; w != "" {
		return "not tried: " + w
	}
	return "not tried again: the unit didn't take it before"
}

// For is the commit that the unit is brought to.
func (r ApplyRequest) For(unit string) string {
	if r.To != nil {
		return r.To[unit]
	}
	return r.Commit
}

// Action is what the runtime did to a unit.
type Action string

const (
	ActionNone     Action = "none"
	ActionActivate Action = "activate" // a warm swap of program sources
	ActionRestart  Action = "restart"
	ActionStart    Action = "start" // newly assigned
	ActionStop     Action = "stop"  // no longer assigned
)

// UnitApply is the outcome for one unit.
type UnitApply struct {
	Unit       string    `json:"unit"`
	Action     Action    `json:"action"`
	OK         bool      `json:"ok"`
	Error      string    `json:"error"`
	Commit     string    `json:"commit"`      // the commit the unit runs now; if it failed and isn't RolledBack, what it ran last: it can be down
	RolledBack bool      `json:"rolled_back"` // the unit went back to its previous commit
	At         time.Time `json:"at"`
	// Untouched, with RolledBack: the unit was never stopped, so it still runs Commit.
	Untouched bool `json:"untouched,omitempty"`
	// NotTried: the unit was down or Reef started, and it wasn't started on the commit of the apply. It
	// didn't take that before (ApplyRequest.Stay), or no copy of its saved values could be made.
	NotTried bool `json:"not_tried,omitempty"`
	// NoCopy: the unit was started and no copy of its saved values could be made before.
	NoCopy bool `json:"no_copy,omitempty"`
	// Undone is what the roll-back changed of what the unit had saved.
	Undone *Undone `json:"undone,omitempty"`
	// NotBack: what the unit had saved before a version that failed is not back in its place, whether the unit
	// runs, went back or is down. Undone, Lost or Error say more, but not to everybody.
	NotBack bool `json:"not_back,omitempty"`
	// Lost is what the version that runs now didn't take over of what the unit had saved.
	Lost *Lost `json:"lost,omitempty"`
	// Stays is what the unit goes on with although the change gave it a new initial value: nothing
	// is lost, and the new one has no effect. Its lines are of the kinds Stays*. Absent also
	// when that isn't known.
	Stays *Lost `json:"stays,omitempty"`
	// PutBack is what became of the old values that a person had chosen to be put back when they
	// approved a revert. Every one of them is in it, by name.
	PutBack []UndoneLine `json:"put_back,omitempty"`
	// SetInit is the same of the new initial values that a person had chosen for the unit to start
	// with, in the place of its saved values.
	SetInit []UndoneLine `json:"set_init,omitempty"`
}

// Range is what a version's manifest lets an outside write set a tag to. A nil side is open.
type Range struct {
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
	// None: no number is in it, as a limit is infinite on the wrong side.
	None bool `json:"none,omitempty"`
}

func (r Range) String() string {
	f := func(x *float64) string { return strconv.FormatFloat(*x, 'f', -1, 64) }
	switch {
	case r.None:
		return "no number is in it"
	case r.Min == nil && r.Max == nil:
		return "any"
	case r.Min == nil:
		return "at most " + f(r.Max)
	case r.Max == nil:
		return "at least " + f(r.Min)
	}
	return f(r.Min) + " to " + f(r.Max)
}

// PutFit says whether a version takes an old value.
type PutFit struct {
	Takes bool
	Range *Range // it would, but the value is outside this one
}

// Kinds of UndoneLine in UnitApply.PutBack and SetInit.
const (
	PutDone    = "put-back"     // only in PutBack
	PutInit    = "put-init"     // only in SetInit: the unit started with it
	PutChanged = "put-changed"  // left: the unit had another value by then than the one that the person saw
	PutNoCopy  = "put-no-copy"  // left: no copy of what the unit had could be made before
	PutFailed  = "put-failed"   // left: the saved file couldn't be written, or there was none
	PutNoStart = "put-no-start" // left: the revert didn't start the unit
	PutUndone  = "put-undone"   // the revert failed, and these values are again as before it; after a late roll-back the rest is as the revert left it
	PutRefused = "put-refused"  // put in, and the version didn't take it over
	PutRange   = "put-range"    // left: it is outside the range that the version gives the tag
	PutUnread  = "put-unread"   // left: the ranges of the version's tags couldn't be read, so nobody can say whether it is in its own
	PutMoved   = "put-moved"    // left, only in SetInit: the unit's files aren't those that were approved
	PutLeft    = "put-left"     // the revert failed, and the unit goes on with what it left, these values among it
)

// Lost is what a version that started didn't take over of the unit's saved values. Like Undone
// it names things and never gives a value.
type Lost struct {
	// N and At are the copy from before the start. The machine that made it keeps the values.
	N     int          `json:"n"`
	At    time.Time    `json:"at"`
	Lines []UndoneLine `json:"lines"`
}

// LostList names the list of what one start didn't take over of a unit's saved values.
type LostList struct {
	N  int       // as in Lost
	At time.Time // as in Lost, zero when nothing was lost
	To string    // the commit that started
	// From is the commit that was started before it and had saved the values, "" when that isn't
	// known. The unit can have gone on to another one since without a start.
	From string
	// Unread: the list is there and can't be read. The rest is from the copy beside it, and To is
	// "" when that isn't kept any more.
	Unread bool
}

// Kinds of a line in Lost, in the order in which they are listed.
const (
	LostType        = "lost-type"         // the value doesn't fit the new type
	LostGone        = "lost-gone"         // the version doesn't have the name, or doesn't save it
	LostSubstitute  = "lost-substitute"   // ended: the input shows its live value again
	LostSome        = "lost-some"         // more, and nobody can say which
	LostNotCompared = "lost-not-compared" // whether names are gone isn't known
	LostNoStore     = "lost-no-store"     // the version saves nothing where Reef keeps it, the one before did: the old values stay kept, and the card of a revert says whether it starts with them
	// The same, but whether the version before saved can't be read: nothing is said of a revert.
	LostNoStoreUnsure = "lost-no-store-unsure"
	LostAll           = "lost-all" // the saved file couldn't be read: nothing was taken over
	// The version started from its initial values: what the unit had was set aside when one without a
	// place to save ran, and no result had said so.
	LostAside = "lost-aside"
	// LostRemade: the values are those of a unit of the same name that was deleted.
	LostRemade = "lost-remade"
	// LostUntold: whether the saved values are such ones couldn't be told, or they couldn't be set aside. The
	// version started with them.
	LostUntold = "lost-untold"
	// LostBefore: the lines are, or have in them, what the result of the version before said, which only
	// that Reef knew: it ended since.
	LostBefore = "lost-before"
	// LostNotBack: Reef was killed while it put back what was saved before a version that failed, and could
	// not finish that at this start: the copy is damaged or can't be read, or the values can't be written.
	LostNotBack = "lost-not-back"
)

// Kinds of a line in UnitApply.Stays and SavedCheck.Stays, in the order in which they are listed.
// A saved value wins over the initial value of the project.
const (
	StaysInit  = "stays-init" // the saved value is still the old initial value
	StaysValue = "stays"      // the saved value stays, and no more is known of it
	// The same of a TIME, a text, an enumeration or a struct, and of a value that has changed since
	// the start: only the name is given.
	StaysOther = "stays-other"
	// The saved value wins, and it isn't known whether this change brought the initial value. Only
	// before an approval. The unit may not run on the saved value yet, if it saves nothing now.
	StaysUnsure = "stays-unsure"
)

// SavedCheck is what approving a change would do to what one unit has saved: names only, as in
// Lost. It is for a person at the review card: only Stays is ever kept in the request, and no
// agent, service or runner gets the rest.
type SavedCheck struct {
	Unit string    `json:"unit"` // "" when it isn't known which units it is about
	At   time.Time `json:"at,omitzero"`
	// Why it isn't checked, "" when it is. Without Lines then, every value fits.
	Why   string       `json:"why,omitempty"`
	Lines []UndoneLine `json:"lines,omitempty"` // of the kinds of Lost
	// Written is when the saved file of a unit that isn't running was written last.
	Written time.Time `json:"written,omitzero"`
	// Runs: the unit that was deleted still runs here. Only with SavedRemade.
	Runs bool `json:"runs,omitempty"`
	// Fresh: what the unit runs with now is saved nowhere, as its version has no place for that, and the
	// change gives it one. So it starts from its initial values, but for old ones that a person ticks.
	Fresh bool `json:"fresh,omitempty"`
	// Stays are the saved values that the unit goes on with although the change gives them a
	// new initial value. An approval keeps these names in the request.
	Stays []UndoneLine `json:"stays,omitempty"`
}

// UnitStays is what the card said of one unit at the approval, as SavedCheck.Stays.
type UnitStays struct {
	Unit  string       `json:"unit"`
	At    time.Time    `json:"at"` // of the check
	Lines []UndoneLine `json:"lines"`
}

// Why there is no answer in a SavedCheck.
const (
	SavedChecking  = "checking"   // not yet
	SavedMoved     = "moved"      // the unit runs something else than this change was made on, or than main has
	SavedAlong     = "along"      // the change isn't about the unit, but main has one that it doesn't run, and that is applied with it
	SavedDown      = "down"       // the unit isn't running, and has a saved file
	SavedRemade    = "remade"     // the unit was deleted and is made again as another one: it starts from its initial values
	SavedUnread    = "unread"     // what the unit has saved can't be read
	SavedEnded     = "ended"      // naut ended with this change before it saved
	SavedNoSave    = "no-save"    // naut saved nothing in time
	SavedNotLoaded = "not-loaded" // naut didn't start from the unit's saved file
	SavedTrouble   = "trouble"    // Reef's own
	SavedOverCap   = "over-cap"   // the running unit's saved values are too large to copy, so it isn't restarted
)

// Undone is where a unit's saved state differs between the copy from before a version that
// failed and what that version left. It names things and never gives a value, and it names no
// person: it goes wherever an apply result goes.
type Undone struct {
	// Back: the unit runs on the copy again. Else it runs on what the failed version left,
	// and nothing was put back.
	Back  bool         `json:"back"`
	At    time.Time    `json:"at"` // of the copy
	Lines []UndoneLine `json:"lines"`
}

// UndoneLine is one kind of difference. More counts those that Names leaves out.
type UndoneLine struct {
	Kind  string   `json:"kind"`
	Names []string `json:"names,omitempty"`
	More  int      `json:"more,omitempty"`
}

// Kinds of UndoneLine, in the order in which they are listed: first what people did.
const (
	UndoneSubstituteEnded   = "substitute-ended"   // active in the copy, ended since
	UndoneSubstituteStarted = "substitute-started" // the other way round
	UndoneUnshelved         = "unshelved"          // an alarm, shelved in the copy only
	UndoneShelved           = "shelved"
	UndoneInService         = "in-service" // an alarm, out of service in the copy only
	UndoneOutOfService      = "out-of-service"
	UndoneAcked             = "acked"         // an alarm, acknowledged since
	UndonePhoneRemoved      = "phone-removed" // counted only: its row names a person
	UndonePhoneAdded        = "phone-added"
	UndoneTyped             = "typed"        // a setpoint that a person wrote since
	UndoneIOBack            = "io-back"      // the I/O configuration set on the running unit, in the copy
	UndoneIO                = "io"           // the same, set since
	UndoneProgramBack       = "program-back" // a task's program edited on the running unit, in the copy
	UndoneProgram           = "program"      // the same, edited since
	UndoneEither            = "either"       // changed by a person or by the program: nothing says which
	UndoneRest              = "rest"
	UndoneOther             = "other"   // something else, alone: no other line says that anything differs
	UndoneUnknown           = "unknown" // the two can't be compared
	// First of its lines, and Back is false: the version that the unit went back to started from its
	// initial values. The other lines are what the unit had saved, at At.
	UndoneInitial = "from-initial"
	// The unit runs with the values that another version saved, which ran since: Names is that version's
	// commit alone, none when it isn't known. UndoneOwn then has the names of what the version that runs now
	// had saved itself and that is something else in them.
	UndoneOthers = "others-values"
	UndoneOwn    = "own-differs"
)

// ApplyResult is the outcome of an apply. OK is true only if every unit is
// healthy on Commit. If not, the request is apply-failed and main keeps the
// commit.
type ApplyResult struct {
	Commit string      `json:"commit"`
	OK     bool        `json:"ok"`
	Units  []UnitApply `json:"units"`
	// Error is why no unit was tried at all. Units is then what an earlier result said, if
	// there is one.
	Error string `json:"error,omitempty"`
	// AtStart: Reef ended in the middle of the apply, and this is what its next start did
	// with the same commit. Nothing was tried after that.
	AtStart bool `json:"at_start,omitempty"`
	// Elsewhere are the units that the change reaches and another instance runs. Nothing
	// here says what they run, so OK is of this instance's units only.
	Elsewhere []Elsewhere `json:"elsewhere,omitempty"`
	// NoneHere: with Elsewhere or Unassigned, the change reaches no unit of this instance. The
	// actions of Units alone don't say it: a unit that has the change already gets ActionNone.
	// Without Elsewhere the apply also did nothing to a unit here, as it does to one that was behind.
	NoneHere bool `json:"none_here,omitempty"`
	// Unassigned are the units that the change touches and no instance runs.
	Unassigned []string `json:"unassigned,omitempty"`
}

// Elsewhere is a unit that another instance runs.
type Elsewhere struct {
	Unit string `json:"unit"`
	On   string `json:"on"`
	// Removed: the change takes the unit off that instance.
	Removed bool `json:"removed,omitempty"`
}

// AwayText names the units that another instance runs: nothing here says what they run.
// The card says it in the same words (awayText).
func AwayText(e []Elsewhere) string {
	parts := make([]string, len(e))
	for i, x := range e {
		if x.Removed {
			parts[i] = x.Unit + " (removed from " + x.On + ")"
		} else {
			parts[i] = x.Unit + " on " + x.On
		}
	}
	return strings.Join(parts, ", ") + " not confirmed"
}

// ErrCutOff is what an Applier returns when Reef ended before the apply was through. What the
// units came to then says nothing of the commit, so nobody keeps it as a result: the next start
// goes on with it.
var ErrCutOff = errors.New("Reef ended before the apply was through")

// Applier is implemented by the reconciler. Apply returns after the
// health checks. Apply must be idempotent: after a restart the builder
// calls it again with the same ApplyRequest, and converging to Commit a
// second time must be harmless (units already on it get ActionNone). The error is for a failure to try at all; a unit that
// failed its health check is reported in ApplyResult.
type Applier interface {
	Apply(ctx context.Context, req ApplyRequest) (ApplyResult, error)
}

// TwinSpec asks for a request's twin. ExportDir is a read-only export of the
// ingested commit (never the agent's tree); Units are the units the
// request touches.
type TwinSpec struct {
	RequestID string
	Commit    string
	ExportDir string
	Units     []string
	// Values are what a person set, by unit: they go into the twin's own copy of the unit's files before it starts.
	Values map[string][]TwinValue
	// Run names this start, for a Set that is meant for it and no later one.
	Run uint64
	// Ended, when not nil, is called once for each unit whose naut ends by itself
	// after the unit has started, with what the card says of it. Never for a twin
	// that Reef ends. It can be called before Start has returned.
	Ended func(unit string, note TwinNote)
	// Gone, when not nil, is called at most twice when the twin ends though nobody stopped it: why has the reason for the
	// card, and no Text when each unit ended by itself, of which Ended has told by then. Start can have begun another one
	// by then, or not have returned yet.
	Gone func(why TwinNote)
}

// KeptValues is a run that ended with its saved values not copied: File holds what it
// had saved.
type KeptValues struct {
	File string    `json:"file"` // in the state directory
	Size int64     `json:"size"` // in bytes
	At   time.Time `json:"at"`   // when the run was found to have ended so
	// Started: the unit has started again right after that run, and Copy and Unread say on what.
	Started bool `json:"started,omitempty"`
	// Copy is when the copy that this start loaded was written: absent with none.
	Copy *time.Time `json:"copy,omitempty"`
	// Unread: that copy couldn't be looked at, so what the start loaded isn't known.
	Unread bool `json:"unread,omitempty"`
	// Replaceable: the same happening again may put a newer file in this one's place.
	// Every other file stays until a person removes it.
	Replaceable bool `json:"replaceable,omitempty"`
}

// LinkFault says that what a running unit reads of another one doesn't come, or comes from another
// version than the one that it was made with.
type LinkFault struct {
	From string `json:"from"` // the owner
	Why  string `json:"why"`  // one of the Link values below
	// Needs is the naut that links need, with LinkOldNaut.
	Needs string `json:"needs,omitempty"`
	// Tags are the owner's tags that aren't there or have another type, the first MaxLinkTags of them, and
	// More is how many there are besides. With LinkCut and LinkUnfit.
	Tags []string `json:"tags,omitempty"`
	More int      `json:"more,omitempty"`
}

// MaxLinkTags is how many tags a LinkFault names.
const MaxLinkTags = 10

// The values of LinkFault.Why.
const (
	LinkNoBroker     = "no_broker"     // reef serve has no --link-broker
	LinkOldNaut      = "old_naut"      // naut is too old for links
	LinkBrokerDown   = "broker_down"   // nothing listens there, or no broker that lets us in
	LinkBrokerSilent = "broker_silent" // it takes connections and doesn't answer
	LinkNotRunning   = "not_running"   // the owner doesn't run here
	LinkNotHeard     = "not_heard"     // the broker answers and the owner runs, and nothing comes
	LinkVersions     = "versions"      // values may come: the two run different versions
	LinkCut          = "cut"           // Reef cut it: the owner lacks a tag that is read, or has it as another type
	LinkCutFits      = "cut_fits"      // as LinkCut, and the owner that runs now fits: the reader's next start links it
	LinkUncompared   = "uncompared"    // Reef cut it: the owner's tags couldn't be looked at when the reader started
	LinkUnfit        = "unfit"         // it isn't cut, and the owner that runs now doesn't fit: the values are wrong
	LinkUnread       = "unread"        // what the unit reads can't be told (From is ""), so nothing is linked
)

// NotCopied says that a running unit's saved values are not copied.
type NotCopied struct {
	Why string `json:"why"` // one of the NotCopied values below
	// Copy is when the copy that a later start loads was written: absent with none, and
	// the unit would start on its initial values.
	Copy *time.Time `json:"copy,omitempty"`
	// Unread: the copy can't be looked at, so what a later start loads isn't known.
	Unread bool `json:"unread,omitempty"`
}

// The values of NotCopied.Why.
const (
	NotCopiedTooBig = "too_big"
	NotCopiedFailed = "failed"
	// NotCopiedDamaged: the run's file isn't whole, and the copy made before is.
	NotCopiedDamaged = "damaged"
)

// Why an instance can't say that it has let go of a unit which it was told to (serve.NautHost.Claim). More can come: a reader
// takes one that it doesn't know as another no.
const (
	NoClaimRuns     = "runs"      // it runs here, or a start of it is under way
	NoClaimNoCopy   = "no-copy"   // its last saved values can't be copied
	NoClaimHeld     = "held"      // something has the lock of its runs, here or from another state folder
	NoClaimStranger = "stranger"  // a controller of it runs that this Reef didn't start
	NoClaimCantLook = "cant-look" // one may run that this Reef can't see
	NoClaimNoLock   = "no-lock"   // the lock that the runs of every state folder share can't be had here
	NoClaimNoMemory = "no-memory" // this state folder didn't have the unit when it was told
)

// TwinLink is where the card links to one twin unit.
type TwinLink struct {
	Unit string `json:"unit"`
	URL  string `json:"url"` // empty when the twin did not start
	// Notes say what this twin does differently from the unit on the plant, or
	// why there is none.
	Notes []TwinNote `json:"notes,omitempty"`
	// Ran is what naut said of the unit's setpoints once it had started.
	Ran TwinRan `json:"-"`
}

// TwinValue is one value for a unit of a twin.
type TwinValue struct {
	ID    string // unitvalue.Value's
	Value string // as it is written in the unit's files
	// Tag is the setpoint whose init this is, and Type its type (unitvalue.Type). "": it isn't one, so a running twin
	// can't take it.
	Tag, Type string
}

// TwinSet asks for other values in a unit of the twin that runs now.
type TwinSet struct {
	RequestID, Commit, Unit string
	Run                     uint64      // TwinSpec.Run of the twin that it is for
	Values                  []TwinValue // each with a Tag
}

// TwinRan is what a unit's twin runs with.
type TwinRan struct {
	// Values are what naut says that its setpoints have: "<tag>/init", "/min" and "/max". One that isn't here
	// wasn't said, so nobody knows. Untrusted text, each short.
	Values map[string]string
	// Left says why the twin was started without one of TwinSpec.Values, by its ID.
	Left map[string]string
}

// ErrNoTwin is Twins.Set's error when that start of the twin is there no more, or never had the unit.
var ErrNoTwin = errors.New("no twin of this change runs the unit")

// ErrUnitEnded is Twins.Set's error for a unit whose naut ended by itself, in a twin that is there still.
var ErrUnitEnded = errors.New("the unit's twin has ended")

// TwinNote is one thing the card says of a twin. Text is Reef's own words.
// Naut is what naut said, which quotes the change: untrusted text, shown apart
// and never inside a sentence of Reef's.
type TwinNote struct {
	Text string `json:"text"`
	Naut string `json:"naut,omitempty"`
}

// TwinRefused is Twins.Start's error for a unit whose twin must not run. Why
// and Naut are for the card, as TwinNote's Text and Naut.
type TwinRefused struct {
	Unit, Why, Naut string
	// Wait says what such a twin can wait for: one of the Wait values below, "" when it is no matter of time.
	Wait string
}

// The values of TwinRefused.Wait.
const (
	WaitPlace  = "place"  // as many requests have a twin as can have one
	WaitMemory = "memory" // the machine has too little left
)

func (e *TwinRefused) Error() string {
	if e.Naut == "" {
		return e.Unit + ": " + e.Why
	}
	return e.Unit + ": " + e.Why + " (naut says: " + e.Naut + ")"
}

// Twins is implemented by the twin runner. It runs each unit in
// the twin sandbox (sandbox.Twin). Start replaces any twin the request
// already has. The 30-minute idle stop is the implementation's.
type Twins interface {
	// Place says why Start would have no place for spec now, as a *TwinRefused with its Wait. nil: it has one.
	Place(spec TwinSpec) error
	Start(ctx context.Context, spec TwinSpec) ([]TwinLink, error)
	// Set gives the request's running twin other values: all of them or, with an error, none as far as is known.
	// It never reaches anything but that twin. Another error than ErrNoTwin is for a twin that runs and doesn't
	// take them so: a new start brings them. It is safe while Start and Stop run.
	Set(ctx context.Context, set TwinSet) (TwinRan, error)
	Stop(requestID string) error
}
