// Package api holds the /_reef/api types and the Service the
// HTTP layer calls. The overlay mirrors it in TypeScript from the
// fixtures in testdata/. The HTTP layer (package front) owns
// routing, multipart, cookies, CORS and SSE framing. Every route calls
// authz.Check first and passes its Grant on as the Caller.
//
// JSON names are snake_case. Every string an agent wrote is plain text.
package api

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/rollout"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/store"
)

// Caller is who made a call, as authz.Check and the session decided.
type Caller struct {
	User string
	From authz.Kind
	Unit string // authz.Grant.Unit: the unit whose page made the call
	// Service is the service token's name, for From authz.Service; User
	// is then "", so no decision can name it.
	Service string
	// Token is the personal access token's name, for From authz.Agent;
	// User is then its owner, whose agent made the call. "" for every other
	// caller.
	Token string
	// Instance is the instance that the token is for, for From authz.Follower; User is then "".
	Instance string
}

// WhereInput is the "where" part of POST /requests, as the browser sends
// it. The server rebuilds store.Where from it: Instance from
// REEF_INSTANCE, Unit from Caller.Unit (both ignored here), and the text
// fields cleaned (control characters stripped, length capped).
type WhereInput struct {
	Instance string `json:"instance,omitempty"` // ignored
	Unit     string `json:"unit,omitempty"`     // ignored
	Page     string `json:"page"`
	Element  string `json:"element,omitempty"`
	File     string `json:"file,omitempty"`
	X        *int   `json:"x,omitempty"` // point mode: the click, in page coordinates
	Y        *int   `json:"y,omitempty"`
	// The view the person was looking at, so the server can render the page
	// itself and crop around the click. The server clamps them.
	Query string  `json:"query,omitempty"` // location.search, with its "?"
	VW    int     `json:"vw,omitempty"`    // viewport width and height, CSS pixels
	VH    int     `json:"vh,omitempty"`
	SX    int     `json:"sx,omitempty"` // scroll offset: the click in the viewport is (x-sx, y-sy)
	SY    int     `json:"sy,omitempty"`
	DPR   float64 `json:"dpr,omitempty"` // devicePixelRatio
}

// Upload is one file from POST /requests: a part named "attachments"
// (repeated, Kind upload) or "crop" (at most one, Kind crop). Limits:
// png, jpeg, pdf, svg, txt, csv; 20 MB each; at most 10.
type Upload struct {
	Name string
	Mime string
	Kind store.AttachmentKind
	Body io.Reader
}

// CreateInput is a parsed POST /requests (multipart: text, where, attachments, crop, personal).
type CreateInput struct {
	Text        string
	Where       WhereInput
	Attachments []Upload
	// Refs come from a service only (the service API's "refs" part); a
	// person's create with refs is refused.
	Refs []store.Ref
	// Personal is the "personal" part, a person's "only my runner". A service's create with it is refused.
	Personal bool
	// Unit is the unit an agent names: it has no page whose listener would
	// say. It must be running. From an instance it is the unit whose page it was there, "" for
	// its front, and must be that instance's. A create from anyone else with it is refused.
	Unit string
}

// RevertBody is POST /requests/{id}/revert, which can also have no body at all.
type RevertBody struct {
	// Together takes out several changes in one revert: the ids of Undo.Together, as the card
	// showed them. wrong_state, and nothing is filed, if it isn't that list any more.
	Together []string `json:"together,omitempty"`
}

// CreateResponse is the 201 body of POST /requests and POST /requests/{id}/revert.
type CreateResponse struct {
	ID string `json:"id"`
	// Already is set when nothing was filed: an agent or an instance filed the same a
	// moment ago, and this is the state that request, ID, is in now.
	Already store.State `json:"-"`
	// Before: Already, for a page of an instance that passes requests on.
	Before bool `json:"before,omitempty"`
}

// ListQuery is GET /requests?cursor=&limit=.
type ListQuery struct {
	Cursor string
	Limit  int
}

// Summary is one row of the requests panel.
type Summary struct {
	ID      string      `json:"id"`
	Title   string      `json:"title"`
	State   store.State `json:"state"`
	Round   int         `json:"round"`
	CostUSD float64     `json:"cost_usd"`
	By      string      `json:"by"`
	Via     string      `json:"via,omitempty"` // store.Request.Via
	// FromInstance is store.Request.FromInstance.
	FromInstance string    `json:"from_instance,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
	Unit         string    `json:"unit"`
	FlagsCount   int       `json:"flags_count"`
	// Waiting is Detail's waiting.why; "" when the request isn't waiting
	// for a runner.
	Waiting string `json:"waiting,omitempty"`
	// PickedBy is who picked it up (store.Request.PickedBy).
	PickedBy string `json:"picked_by,omitempty"`
	// RemoteWait is the wait on the remote that holds main: StopCI or
	// StopPush; "" for none.
	RemoteWait string `json:"remote_wait,omitempty"`
	// RemoteNoCI: the git server that is waited for has no CI.
	RemoteNoCI bool `json:"remote_no_ci,omitempty"`
	// Elsewhere are the units of the change that another instance runs.
	Elsewhere []contract.Elsewhere `json:"elsewhere,omitempty"`
	// ReportedOn are the instances of Elsewhere, when each says now that it runs all of the
	// change and is well, and no merged revert names the change. For a person at the front.
	ReportedOn []string `json:"reported_on,omitempty"`
	// Plan: it waits for a person to approve a list of steps, not for answers.
	Plan bool `json:"plan,omitempty"`
	// PlanNow is Plan.Now of a request that became a plan.
	PlanNow store.PlanNow `json:"plan_now,omitempty"`
	// Rollout is there while the change is on its way from one instance to the next, or stopped there.
	Rollout *RolloutBrief `json:"rollout,omitempty"`
}

// RolloutBrief is how far a change got, for a row of the list: on Has of Of instances.
type RolloutBrief struct {
	Has       int    `json:"has"`
	Of        int    `json:"of"`
	Stopped   bool   `json:"stopped,omitempty"`
	StoppedAt string `json:"stopped_at,omitempty"` // the instance, "" for a stop at none
}

// ListResponse is GET /requests. NextCursor is empty on the last page.
type ListResponse struct {
	Requests   []Summary `json:"requests"`
	NextCursor string    `json:"next_cursor,omitempty"`
	// Builder is there on an instance that passes requests on: Requests are then those that it
	// filed, with nothing but what FiledRequest has.
	Builder *BuilderPage `json:"builder,omitempty"`
}

// BuilderPage is where the requests that an instance filed are read and decided.
type BuilderPage struct {
	// Front is FiledList.Front.
	Front string `json:"front,omitempty"`
}

// Detail is GET /requests/{id}, and the answer to every POST on a request.
// Commit, Tree and TimedOut are the latest round's: the values the card
// renders and sends back on approve.
type Detail struct {
	store.Request
	// Reverts are the requests that a revert takes out, newest first. revert_of, beside it, is the
	// text that the request keeps, which can have several ids: read this one. nil when it is no
	// revert, and when that text can't be read.
	Reverts []string `json:"reverts,omitempty"`
	// Lease shadows the request's own: the runner's name, the round and
	// the times, never the ids.
	Lease    *LeaseView `json:"lease,omitempty"`
	Round    int        `json:"round"` // the latest round's N, 0 before the first
	Commit   string     `json:"commit,omitempty"`
	Tree     string     `json:"tree,omitempty"`
	TimedOut bool       `json:"timed_out"`
	CostUSD  float64    `json:"cost_usd"` // all rounds
	Diff     Diff       `json:"diff"`
	// Moves is set when the latest round's change touches what controls a unit. After a clean
	// rebase the answers are the agent's from before it.
	Moves *Moves              `json:"moves,omitempty"`
	Twins []contract.TwinLink `json:"twins"`
	// Saved is what approving it would do to the units' saved values, in review, for a person.
	// That includes units that it doesn't change: one that lacks a change that main has gets that
	// with it, and one that is down is started. A unit that it gives another version, or starts,
	// has no line only if it has nothing saved. Empty for an agent.
	Saved []contract.SavedCheck `json:"saved,omitempty"`
	// StartsFresh is for an agent alone: the units that start from their initial values if it is
	// approved, as Fresh in Saved. Which values they had saved is for a person.
	StartsFresh []string `json:"starts_fresh,omitempty"`
	// Waiting is why a queued request has no runner to take it. Absent
	// when it isn't queued, and when one that may take it is connected:
	// then it is only in the queue.
	Waiting *Waiting `json:"waiting,omitempty"`
	// Can is what the person reading may do with it now, of the Can*
	// below: a page can't tell who reads it. It is only for what to offer;
	// the call itself checks again. Empty for an agent.
	Can []string `json:"can,omitempty"`
	// Override is set on a revert in review whose checks failed, for a person: what
	// approving it anyway takes upon them, or why nobody can. Empty for an agent.
	Override *Override `json:"override,omitempty"`
	// ApplyNow is set on an approved revert whose push isn't through, for a person: what
	// they send back to put it on the plant before the git server has it, or why they
	// can't yet. Empty for an agent.
	ApplyNow *ApplyOffer `json:"apply_now,omitempty"`
	// ApplyAgain is set when some unit didn't take the merge and it can go onto the plant once
	// more, for a person. Empty for an agent.
	ApplyAgain *AgainOffer `json:"apply_again,omitempty"`
	// RolloutOffer is set while the merge is on its way from one instance to the next, or stopped there: what a
	// person can do about it. Empty for an agent.
	RolloutOffer *RolloutOffer `json:"rollout_offer,omitempty"`
	// RolloutPlan is set in review, for a person, when other instances follow this one: how the change would go to
	// them. Absent when that isn't known. Empty for an agent.
	RolloutPlan *RolloutPlan `json:"rollout_plan,omitempty"`
	// ApplyRuns is what each unit runs now, for a person, when some unit didn't take the
	// merge, whether or not it can be tried again. Sorted. Absent when that isn't known.
	ApplyRuns []AgainUnit `json:"apply_runs,omitempty"`
	// Reported is what the instances of apply.elsewhere say of the change, for a person at the
	// front, and ReportedOn as in Summary. Their word, on which no state rests.
	Reported   []ReportedChange `json:"reported,omitempty"`
	ReportedOn []string         `json:"reported_on,omitempty"`
	// AlsoPuts is set in review, for a person: the units that didn't take a change or revert that
	// main has, and that approving this one brings to all of main, so that the change goes onto
	// them again. It is read from what the units run now, and only what is known is in it.
	// Empty for an agent.
	AlsoPuts []AlsoPut `json:"also_puts,omitempty"`
	// ValuesState is there for a person when they set values on the change, until it is merged or ends. Absent also when
	// the files couldn't be read.
	ValuesState *ValuesState `json:"values_state,omitempty"`
	// PlanView is set while the request waits for the approval of a list of steps, and once it
	// is planned. Next, Again and Why are for a person alone.
	PlanView *PlanView `json:"plan_view,omitempty"`
	// PlanFrom is on a plan's step: the instance that filed the plan's request (its
	// FromInstance). The step is the approver's own all the same.
	PlanFrom string `json:"plan_from,omitempty"`
	// Undo is what reverting takes out and leaves, for a person: on a change that can be
	// reverted, and on a revert in review or one that failed for an overlap. Empty for an agent.
	Undo *Undo `json:"undo,omitempty"`
	// StandsOn is what the change sets, by unit, read by Reef from the units' manifests. A unit
	// is in it when a value is new, changed or gone, or when something couldn't be read. Units
	// that the change adds come last. StandsMore is how many units more it touches, which weren't read.
	StandsOn   []StandsOn `json:"stands_on,omitempty"`
	StandsMore int        `json:"stands_more,omitempty"`
	// SourcesOther are lines of the agent on where values came from that fit no value of the list, in quotes.
	// SourcesCut: its message was longer than Reef keeps, so a value without a source can have had one.
	SourcesOther []string `json:"sources_other,omitempty"`
	SourcesCut   bool     `json:"sources_cut,omitempty"`
	// GitFix is what somebody who may change main at the git server types in their clone of
	// it, one line, when that lets a revert through. Empty for an agent.
	GitFix string `json:"git_fix,omitempty"`
}

// StandsOn is what one unit's part of a change stands on.
type StandsOn struct {
	Unit string `json:"unit"`
	New  bool   `json:"new,omitempty"` // there was no such unit before
	// Values are those changed or gone before the new ones, and in both the setpoints first, then
	// the alarms, then the other tags. More is how many are left out.
	Values []StandsValue `json:"values,omitempty"`
	More   int           `json:"more,omitempty"`
	// Unread is what the list lacks, in sentences with names out of the change.
	Unread []string `json:"unread,omitempty"`
}

// StandsValue is one tag, alarm or alarm rule.
type StandsValue struct {
	// Kind is a tag's role (setpoint, state, output, input), or tag, alarm, rule or
	// defaults: what an alarm gets that doesn't say for itself.
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	Desc string `json:"desc,omitempty"`
	Unit string `json:"unit,omitempty"` // of measurement
	File string `json:"file"`           // in the unit's folder
	Is   Change `json:"is"`             // added, modified or deleted
	// Sets are its keys as the manifest calls them, and for a modified one those that changed.
	Sets []StandsSet `json:"sets"`
	More int         `json:"more,omitempty"` // how many keys are left out
	// Sources are where the agent says that it came from. A value that is gone needs none. None at all for a revert and
	// for a change from before agents were asked.
	Sources []StandsSource `json:"sources,omitempty"`
}

// StandsSource is where a value came from. It says nothing of whether the value is right, and changes nothing.
type StandsSource struct {
	// Keys are those that it is for, none for all of them, or for all that no other one names.
	Keys []string `json:"keys,omitempty"`
	// From is FromSet when a person set the value, FromPerson when a person wrote Words, by Reef's own look, FromAssumed else, and "" when the
	// agent gave no source.
	From string `json:"from,omitempty"`
	// By and At say who set it, for FromSet, and Was what the files said before.
	By  string     `json:"by,omitempty"`
	At  *time.Time `json:"at,omitempty"`
	Was string     `json:"was,omitempty"`
	// Words are the person's own for FromPerson, with Before and After as they stand around them, and else the agent's:
	// what it quotes, or why it assumes. All of these, and Asked, are escaped as inside quotes, which they don't have.
	Words  string `json:"words,omitempty"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	// Asked is the agent's question, when Words are one word and the whole answer to it.
	Asked string `json:"asked,omitempty"`
	// Place is where the words stand, for FromPerson, and Plan the request with the plan when they stand there.
	Place string `json:"place,omitempty"`
	Plan  string `json:"plan,omitempty"`
	// Why says of FromAssumed what else there is to say: one of the Assumed*, or "".
	Why string `json:"why,omitempty"`
}

// StandsSource.From, Place and Why.
const (
	FromPerson  = "person"
	FromSet     = "set" // a person set the value itself: By, At and Was
	FromAssumed = "assumed"

	InRequest = "request"
	InAnswer  = "answer"
	InComment = "comment"

	AssumedNotFound = "not-found" // the agent says that a person wrote Words, and Reef didn't find them
	AssumedShort    = "short"     // Words are one word that a person wrote somewhere, and no whole answer or comment
	AssumedProposal = "proposal"  // a person took what the agent proposed, by an answer
	AssumedNoWhy    = "no-why"
)

// StandsSet is one key's value now and before, as YAML in one line, "" for none. A text of more than one
// word has quotes, here and in Name and Desc.
type StandsSet struct {
	Key string `json:"key"`
	Now string `json:"now,omitempty"`
	Was string `json:"was,omitempty"`
}

// ApplyOffer is what an ApplyNowBody sends back unchanged. With Blocked, a sentence
// without its full stop, there is nothing to send.
type ApplyOffer struct {
	Round  int           `json:"round"`
	Commit string        `json:"commit"`
	Tree   string        `json:"tree"`
	At     time.Time     `json:"at"`            // the approval's
	Why    store.Trouble `json:"why,omitempty"` // what the last try at the git server ran into
	// Along are the other requests that reach the plant with it, newest first. The change
	// that it undoes is one of them while no unit runs that.
	Along []string `json:"along"`
	// Starts are the units that don't run, and nobody knows what they ran last. They start
	// with everything on main, so Along is all of it, and Named is what of it another unit lacks.
	Starts  []string `json:"starts,omitempty"`
	Named   []string `json:"named,omitempty"`
	Blocked string   `json:"blocked,omitempty"`
	// Dropped is why Reef didn't follow the last ApplyNowBody on this approval after all.
	Dropped string `json:"dropped,omitempty"`
}

// AgainOffer is what a person sees before they have a merge put on the plant once more. Result
// goes back in ApplyAgainBody.
type AgainOffer struct {
	Result int         `json:"result"`
	Units  []AgainUnit `json:"units"` // what each unit runs now, sorted; empty when that isn't known
	// Ticked: its first apply was to put old values back, or to set new initial ones. This one doesn't.
	Ticked bool `json:"ticked,omitempty"`
}

// AgainUnit is a unit, the commit that it runs ("" when it is down), and whether that has the merge.
type AgainUnit struct {
	Unit   string `json:"unit"`
	Commit string `json:"commit,omitempty"`
	Has    bool   `json:"has,omitempty"`
}

// AlsoPut is a unit that approving a request also puts changes on that it didn't take.
// Requests are newest first.
type AlsoPut struct {
	Unit     string        `json:"unit"`
	Requests []AlsoRequest `json:"requests"`
}

// AlsoRequest is a request on main that the unit lacks and failed to take. Revert: it is a revert.
type AlsoRequest struct {
	ID     string `json:"id"`
	Revert bool   `json:"revert,omitempty"`
}

// Undo is about main as it is at the look. What couldn't be found out in time is left out:
// none of Clean, Overlap and Out is then set.
type Undo struct {
	Of UndoRef `json:"of"` // the change that is taken out, the oldest of them
	// With are the others that a revert of several takes out, newest first.
	With []UndoRef `json:"with,omitempty"`
	// Out: main no longer has the change, and nothing else is said but Gone, the revert that
	// took it out, if a request did, and GoneState, that one's state. Only "applied" and "merged" say that
	// the plant doesn't run the change any more.
	Out       bool     `json:"out,omitempty"`
	Gone      *UndoRef `json:"gone,omitempty"`
	GoneState string   `json:"gone_state,omitempty"`
	// Later are the changes that came after it and stay, those of the same units first, and
	// newest first in each; LaterMore is how many more there are.
	Later     []UndoRef `json:"later"`
	LaterMore int       `json:"later_more,omitempty"`
	// Mixed: main has more than the change since, so what the revert gives has not run before.
	Mixed bool `json:"mixed,omitempty"`
	// Clean: it can be taken out alone. Overlap: it can't. Neither: nobody knows. Way are the
	// later changes to the files where it overlaps, all of them and newest first: not each has
	// to be in the way. None when no request made them.
	Clean   bool      `json:"clean,omitempty"`
	Overlap bool      `json:"overlap,omitempty"`
	Way     []UndoRef `json:"way,omitempty"`
	// Same are the later changes to a file that the change is about, when nothing overlaps:
	// they may need what it brought.
	Same     []UndoRef `json:"same,omitempty"`
	SameMore int       `json:"same_more,omitempty"`
	// SameUnknown: there are later changes, and whether Same has any couldn't be found out.
	SameUnknown bool `json:"same_unknown,omitempty"`
	// Together is on a change that overlaps, or has a Same: all that one revert can take out
	// instead, newest first and this change last. With an overlap it is exactly what has to go,
	// otherwise every later change to a file of it goes too. Their ids are what RevertBody has.
	// None when there is no such revert, or that isn't known.
	Together []UndoRef `json:"together,omitempty"`
	// Back are the older changes that come back with that, or with this revert of several: a
	// revert among those that go out had taken them out.
	Back []UndoRef `json:"back,omitempty"`
	// First: more changes than one revert takes would have to go out together. It is the newest of
	// them, and can go alone.
	First *UndoRef `json:"first,omitempty"`
	// Unsure: not everything could be found out in time. It is for the builder.
	Unsure bool `json:"-"`
}

// UndoRef is a request by its title, which is "" when the request isn't kept any more.
type UndoRef struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Override: Hash goes back in ApproveBody.Override. With Blocked, a sentence without its
// full stop, the other two are empty.
type Override struct {
	Hash    string             `json:"hash,omitempty"`
	Failed  []store.FailedStep `json:"failed,omitempty"`
	Blocked string             `json:"blocked,omitempty"`
	// CutLinks are the links between units that this revert leaves broken. The checks passed when
	// Failed is empty, and the approval carries Hash all the same.
	CutLinks []string `json:"cut_links,omitempty"`
}

// Detail.Can.
const (
	CanPickup     = "pickup"      // POST /requests/{id}/pickup
	CanDrop       = "drop"        // POST /requests/{id}/drop
	CanStopCI     = "stop-ci"     // POST /requests/{id}/stop, phase StopCI
	CanStopPush   = "stop-push"   // the same, phase StopPush
	CanStopChecks = "stop-checks" // the same, phase StopChecks
	CanStopMerge  = "stop-merge"  // the same, phase StopMerge
	CanApplyNow   = "apply-now"   // POST /requests/{id}/apply-now, with Detail.ApplyNow
	CanApplyAgain = "apply-again" // POST /requests/{id}/apply-again, with Detail.ApplyAgain
)

// Waiting.Why.
const (
	WaitLabelsFile = "labels_file" // runner-labels.yaml on main is broken: no round is leased
	WaitLabels     = "labels"      // no runner that may take it has the labels it needs, or the ones connected lack them
	WaitYourRunner = "your_runner" // only its owner's personal runners may take it, and none is connected
	WaitBlocked    = "blocked"     // every connected runner that could take it is blocked
	WaitRunner     = "runner"      // no runner that could take it is connected
	WaitChecks     = "checks"      // an approval, a revert or a request in its checks: the checks of a request are running, which are one at a time
	WaitRevert     = "revert"      // an approval, a revert or a request in its checks: a revert goes first
	WaitLocal      = "local"       // a revert on its way to the plant: a step failed on Reef's own machine
	WaitHeld       = "held"        // a revert that a person sent onto the plant: another request is merged, and its push isn't through
	WaitRound      = "round"       // an approval or a revert: a runner is at work on another request
	WaitRollout    = "rollout"     // an approval or a revert: Request is on its way from one instance to the next, or stopped there
)

// Waiting is what a queued request, an approved one or one in its checks waits for. Text is Reef's, one line,
// for the person reading: "waiting for your runner" is "waiting for bob's
// runner" to anyone but bob.
type Waiting struct {
	Why  string `json:"why"`
	Text string `json:"text"`
	// Needs are the labels its next round needs, and Missing those of
	// them on no runner that may take it, or, when one that has them all
	// is off, on none that is connected.
	Needs   []string `json:"needs,omitempty"`
	Missing []string `json:"missing,omitempty"`
	// Owner is whose runner it waits for: who picked it up, or who filed
	// it as personal.
	Owner string `json:"owner,omitempty"`
	// Request is the one that Text names, for a link. Only with WaitRollout.
	Request string `json:"request,omitempty"`
}

// Change is how a file changed.
type Change string

const (
	Added    Change = "added"
	Modified Change = "modified"
	Deleted  Change = "deleted"
)

// FileDiff is one changed file, base..commit of the latest round.
type FileDiff struct {
	Path    string `json:"path"` // from the system repo's root
	Change  Change `json:"change"`
	Unified string `json:"unified"`          // unified diff text; "" for a binary file
	Binary  bool   `json:"binary,omitempty"` // optional: present and true only for a binary file
	// Diagram is true for an .ld, .fbd or .sfc file: its models are one
	// GET /requests/{id}/diagram?path= away, read when the card shows the file.
	Diagram bool `json:"diagram,omitempty"`
}

// NotDrawnUnit is a unit of a diagram file that has no body of the file's
// language (naut diagram model, notDrawn): the diagram is not the whole file.
type NotDrawnUnit struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // PROGRAM, FUNCTION_BLOCK or FUNCTION
	Line int    `json:"line"`
}

// DiagramSide is one commit's side of a diagram diff. Model is naut's own
// model JSON for the file (schema 1), unchanged and never interpreted here:
// a viewer builds its page from the parsed data only. A file missing at that
// commit is Missing, with the blank model naut gives for empty input. Fallback
// is the plain reason there is no model, and the card then shows the text
// diff; it is never an error and never blocks the request.
type DiagramSide struct {
	Model    json.RawMessage `json:"model,omitempty"`
	Missing  bool            `json:"missing,omitempty"`
	NotDrawn []NotDrawnUnit  `json:"notDrawn,omitempty"`
	Fallback string          `json:"fallback,omitempty"`
}

// DiagramResponse is GET /requests/{id}/diagram?path=<file>: the models of
// one changed .ld, .fbd or .sfc file at the request's base and at its tip.
// The path is one that FileDiff.Diagram marks.
type DiagramResponse struct {
	Path string `json:"path"`
	// Round and Commit say which round's tip the head model was made from: the
	// same as the card's round and commit, so a client can drop a response
	// that is not for the change it shows now.
	Round  int         `json:"round"`
	Commit string      `json:"commit"`
	Lang   string      `json:"lang,omitempty"` // ld, fbd or sfc; absent when no side has a model
	Base   DiagramSide `json:"base"`
	Head   DiagramSide `json:"head"`
}

// LogicDiagramResponse is GET /logic/diagram?unit=&task=: the drawable model
// of the program a unit's task runs, for "Show logic". Commit is the commit
// the unit runs now (read once for the whole answer). Path is the program
// file of that task at that commit, found from the commit's own
// nautilus.yaml. SourceSHA256 and SourceBytes are the hash and length of the
// text the controller runs for the task (naut compose: libraries, then the
// file), the text GET /api/program shows as "source": a viewer draws the
// diagram only when the hash of the source it got is this one. Diagram holds
// the model or the plain reason there is none; it is never an error.
type LogicDiagramResponse struct {
	Unit         string      `json:"unit"`
	Task         string      `json:"task"`
	Commit       string      `json:"commit"`
	Path         string      `json:"path,omitempty"`
	Lang         string      `json:"lang,omitempty"` // ld, fbd or sfc
	SourceSHA256 string      `json:"source_sha256,omitempty"`
	SourceBytes  int         `json:"source_bytes,omitempty"`
	Diagram      DiagramSide `json:"diagram"`
}

// Diff is the change grouped by kind.
type Diff struct {
	Screens []FileDiff `json:"screens"`
	Logic   []FileDiff `json:"logic"`
	Tests   []FileDiff `json:"tests"`
	Config  []FileDiff `json:"config"`
	System  []FileDiff `json:"system"`
}

// QA is one answer in POST /requests/{id}/answer.
type QA struct {
	Q string `json:"q"`
	A string `json:"a"`
}

// AnswerBody is POST /requests/{id}/answer.
type AnswerBody struct {
	Answers []QA `json:"answers"`
}

// PickupBody is POST /requests/{id}/pickup: the request as the picker
// states it, in their own words. It is what their runner works from.
type PickupBody struct {
	Text string `json:"text"`
}

// CommentBody is POST /requests/{id}/comment.
type CommentBody struct {
	Text string `json:"text"`
	// Round is the round that the card showed: a number in the text is one of
	// its questions. 0 is the latest.
	Round int `json:"round,omitempty"`
}

// ValuesBody is POST /requests/{id}/values. Commit and Version are those of the list that the person saw: a set
// on another one is refused, as the same name can mean something else there. All of Set is taken or none.
// They are only kept in the request until Reef writes them into the change (ValuesRoundBody), and it can't be approved before that.
type ValuesBody struct {
	Unit    string `json:"unit"`
	Commit  string `json:"commit"`
	Version int    `json:"version"`
	// Set has the values by ID, as text: "62.5", "true", "5s". null takes the person's value away, so that the
	// one in the file counts again. When the change has theirs already, what it said before goes in like a value.
	Set map[string]*string `json:"set"`
}

// ValuesResponse is GET /requests/{id}/value-list?unit=, and the answer to a set: the values of one unit that a
// person can set at Commit, and those that they did. Names, texts and values are the change's own.
type ValuesResponse struct {
	// Units are those of the change that can have values. Without unit= the list is the first one's.
	Units   []string `json:"units"`
	Unit    string   `json:"unit"`
	Commit  string   `json:"commit"`
	Version int      `json:"version"`
	// Values has all of a tag's or an alarm's, or none. More is how many tags and alarms are left out.
	Values []SettableValue `json:"values"`
	More   int             `json:"more,omitempty"`
	// Twin says whether the request's twin runs this unit at Commit: one of the Twin values below. After TwinNone
	// POST /requests/{id}/start-twin starts one.
	Twin string `json:"twin"`
	// Aside are values that a person set and that don't fit the change any more. They count for nothing. One
	// fits again when the change says again what it said then.
	Aside []AsideValue `json:"aside"`
	// Not says why some of the unit's values can't be set, NotMore how many more there are.
	Not     []ValueNot `json:"not"`
	NotMore int        `json:"not_more,omitempty"`
}

// SettableValue is one value of a unit's files.
type SettableValue struct {
	ID   string `json:"id"`
	Kind string `json:"kind"` // setpoint, alarm, or defaults
	Name string `json:"name,omitempty"`
	Key  string `json:"key"`  // init, min, max, on-delay or off-delay
	Type string `json:"type"` // number, integer, switch or time
	Desc string `json:"desc,omitempty"`
	File string `json:"file"`           // in the unit's folder
	Unit string `json:"unit,omitempty"` // of measurement
	Now  string `json:"now"`            // in the file
	// Min and Max are for a setpoint's init, and the person's where they set them.
	Min *float64 `json:"min,omitempty"`
	Max *float64 `json:"max,omitempty"`
	// Set is the person's value, which wins over Now for the agent.
	Set *PersonValue `json:"set,omitempty"`
	// Proposed: the agent wrote Now after the person set theirs, and it is another one.
	Proposed bool `json:"proposed,omitempty"`
	// Twin says what the running twin has, as naut said after its start and after each set: for a value that a person
	// set, and for a setpoint where the twin has another one. nil: nothing to say.
	Twin *TwinValue `json:"twin,omitempty"`
}

// The values of ValuesResponse.Twin.
const (
	TwinNone     = "none"
	TwinStarting = "starting" // or starts anew in a moment, for values that one that runs can't take
	TwinWaits    = "waits"    // in line for a place or for memory, and starts by itself: the card says for what
	TwinRuns     = "runs"
)

// TwinValue is what the twin has in place of a value.
type TwinValue struct {
	State string `json:"state"`          // one of the TwinValue values below
	Runs  string `json:"runs,omitempty"` // with TwinValueOther: what it runs with. The change's own word
	Why   string `json:"why,omitempty"`  // with TwinValueLeft
}

// The values of TwinValue.State.
const (
	TwinValueRuns      = "runs"      // the twin says that it has it
	TwinValueOther     = "other"     // the twin says another value: a retained one wins, or the program writes it
	TwinValueDue       = "due"       // the next start of the twin, which comes by itself, brings it
	TwinValueLeft      = "left"      // it couldn't be written into the twin's files, so the twin runs without it
	TwinValueUnchecked = "unchecked" // the twin was given it, if it could be, and nobody knows that it has it
)

// TwinStarts is the answer to POST /requests/{id}/start-twin: false when the twin runs already. True also for one that
// waits in line.
type TwinStarts struct {
	Starts bool `json:"starts"`
}

// PersonValue is a value that a person set. Was is what the file had before their first one.
type PersonValue struct {
	Value string    `json:"value"`
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	Was   string    `json:"was"`
	// Open: the change doesn't have it yet, and can't be approved like that. Back: they took back one that the change has,
	// and Value is what goes in its place.
	Open bool `json:"open,omitempty"`
	Back bool `json:"back,omitempty"`
}

// ValuesRoundBody is POST /requests/{id}/values-round: the commit and the version of the list that the person saw.
type ValuesRoundBody struct {
	Commit  string `json:"commit"`
	Version int    `json:"version"`
}

// ValuesState is how the values that a person set stand to the change. The values themselves are value-list's.
type ValuesState struct {
	// Open is how many the change doesn't have yet: it can't be approved before they are in it, or taken back.
	Open int `json:"open"`
	// Aside are those that don't fit the change any more. They don't keep it from an approval, which leaves them out.
	Aside []AsideName `json:"aside,omitempty"`
}

// AsideName names one of them.
type AsideName struct {
	Unit string `json:"unit"`
	ID   string `json:"id"`
	Why  string `json:"why"`
}

// AsideValue is one that doesn't count, and why.
type AsideValue struct {
	ID string `json:"id"`
	PersonValue
	Why string `json:"why"`
}

// ValueNot is a value that can't be set, or with no Name all of a file.
type ValueNot struct {
	File string `json:"file"`
	Name string `json:"name,omitempty"`
	Why  string `json:"why"`
}

// RoundRef names a round and the commit and tree the card rendered.
type RoundRef struct {
	Round  int    `json:"round"`
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
}

// ApproveBody is POST /requests/{id}/approve: the round, commit and tree
// the reviewer saw. If they aren't the current round's, the answer is 409
// stale_round with the current ones.
type ApproveBody struct {
	Round  int    `json:"round"`
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
	// Override approves a revert although its checks failed: Detail.Override.Hash, which
	// names the result that the person saw. Another result is stale_round too.
	Override string `json:"override,omitempty"`
	// PutBack has the units start with these values: old ones on a revert, the Ticks of
	// LostResponse.Reverted, and new initial ones, those of LostResponse.Units. wrong_state, and
	// nothing is approved, if one doesn't hold any more.
	PutBack []string `json:"put_back,omitempty"`
	// ByHand is the first of Detail.RolloutPlan.ByHand, "" for none. With another one on main by now the
	// answer is wrong_state, and nothing is approved.
	ByHand string `json:"by_hand,omitempty"`
	// Holds are those of Detail.RolloutPlan that the change ends. It stops at an instance that is held by any other.
	Holds []rollout.KnownHold `json:"holds,omitempty"`
}

// ApplyNowBody is POST /requests/{id}/apply-now: the ApplyOffer that the card showed. If
// anything in it isn't so any more, the answer is wrong_state and nothing changes.
type ApplyNowBody struct {
	Round  int           `json:"round"`
	Commit string        `json:"commit"`
	Tree   string        `json:"tree"`
	At     time.Time     `json:"at"`
	Why    store.Trouble `json:"why"`
	Along  []string      `json:"along"`
	Starts []string      `json:"starts,omitempty"`
	Named  []string      `json:"named,omitempty"`
}

// ApplyAgainBody is POST /requests/{id}/apply-again. Result is AgainOffer's, which
// names the result that the card showed: with a newer one, or none, the answer is wrong_state.
type ApplyAgainBody struct {
	Result *int `json:"result"`
	// AppliedAt is from a page that was loaded before Result was there. It names nothing now.
	AppliedAt time.Time `json:"applied_at,omitzero"`
}

// What a person can do about a change on its way from one instance to the next, in RolloutOffer.Can and
// RolloutBody.Do.
const (
	RolloutStop    = "stop"    // nobody else gets it; one whose go-ahead is on its way just now still may
	RolloutWithout = "without" // it goes on without waiting for the instance that it stopped at
	RolloutAgain   = "again"   // it goes on from where it stopped
)

// RolloutOffer is what the card offers for a change that is on its way, or stopped there.
type RolloutOffer struct {
	// RevertLost: it was stopped by the approval of a revert (rollout.stop.revert), which has none any more.
	RevertLost bool     `json:"revert_lost,omitempty"`
	Seen       string   `json:"seen"` // goes back in RolloutBody
	Can        []string `json:"can,omitempty"`
	// NotAgain is why a stopped one can't be tried again.
	NotAgain string `json:"not_again,omitempty"`
	// NewTry: trying it again begins at the first instance, and each has its whole window once more.
	NewTry bool `json:"new_try,omitempty"`
	// Holds are those that trying it again ends. They go back in RolloutBody.
	Holds []PlanHoldAt `json:"holds,omitempty"`
}

// PlanHold is a person's "Go back" at an instance, and what a change does to it.
type PlanHold struct {
	rollout.Hold
	Title string `json:"title,omitempty"` // of the change that was left, when it is known
	Does  string `json:"does"`
}

// PlanHoldAt is a PlanHold with its instance.
type PlanHoldAt struct {
	Name string `json:"name"`
	PlanHold
}

// The values of PlanHold.Does.
const (
	HoldStays      = "stays"  // the change gives the instance no other files than the version that was left: it never runs there
	HoldEndsItself = "itself" // the change is what the units there run
	HoldEnds       = "ends"   // the change ends it and gives them other files
)

// RolloutPlan is how a change in review would go from one instance to the next. At the approval it is worked out again.
type RolloutPlan struct {
	Boxes []RolloutPlanBox `json:"boxes"` // in the order in which they get it, the builder first
	// WindowS is how long, in seconds, an instance has to be well with it before the next one gets it, and BackS the
	// same for the Back ones.
	WindowS int `json:"window_s"`
	BackS   int `json:"back_s"`
	// Ends is the request on its way to the instances that this one, a revert, takes out.
	Ends string `json:"ends,omitempty"`
	// BringsBack: what this revert takes out is a revert, or holds one. So a version comes back that somebody took out,
	// and it goes to nobody quickly.
	BringsBack bool `json:"brings_back,omitempty"`
	// ByHand are the commits on main after Ends that aren't Reef's, newest first. No instance has them, and they go
	// out with the revert. ByHandMore is how many more there are, ByHandUnits the units whose files they
	// change, and ByHandShared: also files that every unit reads.
	ByHand       []HandCommit `json:"by_hand,omitempty"`
	ByHandMore   int          `json:"by_hand_more,omitempty"`
	ByHandUnits  []string     `json:"by_hand_units,omitempty"`
	ByHandShared bool         `json:"by_hand_shared,omitempty"`
}

// RolloutPlanBox is one instance of a RolloutPlan.
type RolloutPlanBox struct {
	Name string `json:"name"`
	Own  bool   `json:"own,omitempty"`  // the builder itself
	Back bool   `json:"back,omitempty"` // it has what the revert takes out, so it comes before those that don't
	// Runs are its units that the change starts or alters, and Stops those that it takes away. With neither nobody
	// waits for it, and it gets the change with the last one.
	Runs  []string `json:"runs,omitempty"`
	Stops []string `json:"stops,omitempty"`
	// Trouble is why the change would stop at it as things are: no-token, twice, silent or hold-unread (rollout.Why).
	Trouble string `json:"trouble,omitempty"`
	// Held is there while a person holds its units on what they ran before a version.
	Held *PlanHold `json:"held,omitempty"`
}

// HandCommit is a commit on main that somebody made with git.
type HandCommit struct {
	Commit  string `json:"commit"`
	Author  string `json:"author,omitempty"`
	Subject string `json:"subject,omitempty"`
}

// RolloutBody is POST /requests/{id}/rollout. Seen is the offer's: if the change has moved on
// since, the answer is wrong_state.
type RolloutBody struct {
	Do   string `json:"do"`
	Seen string `json:"seen"`
	// Holds are those of RolloutOffer, with "again".
	Holds []rollout.KnownHold `json:"holds,omitempty"`
}

// RejectBody is POST /requests/{id}/reject.
type RejectBody struct {
	Reason string `json:"reason"`
}

// PlanBody is POST /requests/{id}/plan: the whole list as the card showed it, after the person's
// edits. What is sent is what is stored, and later filed. A step that Reef would have to
// change is refused, not changed. It approves no change, and files the first step.
type PlanBody struct {
	Round int      `json:"round"` // the round that proposed the list; stale_round if it isn't the latest
	Steps []string `json:"steps"`
}

// PlanStepBody is POST /requests/{id}/plan-step: the step to file, from 1, and the request that the
// card showed for it, "" for none. A step that is filed and still open answers with
// its request and Already, so a click that comes twice files once. From then on the plan runs:
// Reef files the steps after it by itself. For an open step, that is all it does.
type PlanStepBody struct {
	Step int    `json:"step"`
	Last string `json:"last"`
}

// What PlanSteerBody.Do can be.
const (
	PlanStop   = "stop"   // Reef files no further step; one that is filed goes on
	PlanSkip   = "skip"   // leaves Step out
	PlanReword = "reword" // Text is what Step is from now on
	PlanEnd    = "end"    // nothing that is left is ever filed
)

// PlanSteerBody is POST /requests/{id}/plan-steer. All but stop need a plan that isn't running,
// and the person who approved it. Last is the request that the card showed for Step.
type PlanSteerBody struct {
	Do   string `json:"do"`
	Step int    `json:"step,omitempty"`
	Last string `json:"last,omitempty"`
	Text string `json:"text,omitempty"`
}

// PlanView is how far a plan is, or what one that waits for its approval can cost.
type PlanView struct {
	// BudgetUSD is what one step's request may cost with all its rounds. The runner counts it.
	BudgetUSD float64 `json:"budget_usd"`
	// States are the states of the steps' requests, "" for one that isn't filed.
	States []store.State `json:"states,omitempty"`
	// Filed is when each was filed, "" where States has none.
	Filed []string `json:"filed,omitempty"`
	// Waiting is why the queued step WaitingStep, from 1, has no runner to take it, as in Summary.
	Waiting     string `json:"waiting,omitempty"`
	WaitingStep int    `json:"waiting_step,omitempty"`
	// Resume is the open step of a stopped plan, from 1: filing that one lets the plan run again.
	Resume int `json:"resume,omitempty"`
	// Edit are the steps that the reader can skip or reword now, from 1.
	Edit []int `json:"edit,omitempty"`
	// End: the reader can end the plan now.
	End bool `json:"end,omitempty"`
	// Unsure are the steps, from 1, whose saved request may be another's: States has none for them.
	Unsure []int `json:"unsure,omitempty"`
	// Reworded are the steps, from 1, whose text isn't one that the agent proposed: whoever approved the
	// plan changed it, before or after. What the agent says of the plan, as its assumptions, is older.
	Reworded []int `json:"reworded,omitempty"`
	// Next is the step that can be filed now, from 1; 0 for none. Again: it was filed, and
	// ended without the step on main.
	Next  int  `json:"next,omitempty"`
	Again bool `json:"again,omitempty"`
	// Why says in Reef's words what the plan waits for, or that all of it is done.
	Why string `json:"why,omitempty"`
}

// StopBody is POST /requests/{id}/stop. Phase names what the person
// saw and meant: StopCI (approved, waiting for CI) or StopPush (merged, its
// push of main pending) end a wait on the remote. StopChecks (in its checks) and
// StopMerge (approved, not merged and not out for CI) withdraw the request: it ends
// as rejected. A request that has moved on is wrong_state and nothing changes.
type StopBody struct {
	Phase string `json:"phase"`
	// Round, for a withdrawal, is the round the card showed: the one in its
	// checks, or the one that was approved (decision.round).
	Round int `json:"round,omitempty"`
	// Reason, for a withdrawal, is why. It may be empty.
	Reason string `json:"reason,omitempty"`
}

const (
	StopCI     = "ci"
	StopPush   = "push"
	StopChecks = "checks"
	StopMerge  = "merge"
)

// UnitStatus is one unit in GET /instance.
type UnitStatus struct {
	Unit   string `json:"unit"`
	Commit string `json:"commit"` // "" for a unit that isn't running
	// Tree is the git tree id of units/<unit> at Commit: it moves only
	// when the unit's own files do, while Commit moves with every merge.
	// "" when Commit is.
	Tree      string              `json:"tree"`
	Healthy   bool                `json:"healthy"`
	Port      int                 `json:"port"`
	URL       string              `json:"url"`
	LastApply *contract.UnitApply `json:"last_apply,omitempty"`
	// NotCopied is there while the unit's saved values aren't copied, so a later start loads
	// an older copy.
	NotCopied *contract.NotCopied `json:"not_copied,omitempty"`
	// Links are the units that this one reads whose values don't come, or come from another
	// version than its own.
	Links []contract.LinkFault `json:"links,omitempty"`
	// Reads are the units that this one reads over a link that isn't cut.
	Reads []string `json:"reads,omitempty"`
	// Kept are the files of ended runs that hold values which were not copied, the
	// oldest first, until a person removes them (see contract.KeptValues.Replaceable).
	Kept []contract.KeptValues `json:"kept,omitempty"`
}

// InstanceStatus is GET /instance, and the payload of the "instance" event.
type InstanceStatus struct {
	Instance string       `json:"instance"`
	Units    []UnitStatus `json:"units"`
	// Stub is true while the builder is a development stand-in.
	Stub bool `json:"stub,omitempty"`
	// Runners are the runners Reef has heard from since it started, for "waiting for a runner". Everything in one but name, auth
	// and blocked is runner says.
	Runners []RunnerStatus `json:"runners"`
	// UnpushedRevert is there from a start with a remote that isn't known to have a revert
	// which the plant runs, until a push carries it.
	UnpushedRevert *UnpushedRevert `json:"unpushed_revert,omitempty"`
	// StartFailed are the units that couldn't run, or weren't tried on, the commit Reef started on, until the next apply.
	StartFailed []StartFailed `json:"start_failed,omitempty"`
	// Ahead are the reverts that a person put on the plant before the git server has them,
	// or that are on their way there, until their push is through: one on main first.
	Ahead []AheadRevert `json:"ahead,omitempty"`
	// NautMoved is there once the naut differs from the one Reef started with:
	// NautRepointed or NautChanged. Until a restart, failed checks can't be approved.
	NautMoved string `json:"naut_moved,omitempty"`
	// Follows is there on an instance that runs what another one, the builder, has signed.
	// Requests are approved on the builder then, and not here.
	Follows *Follows `json:"follows,omitempty"`
	// Promoted is there on an instance that followed another one and was made the builder by a person, while its service
	// still starts it as one that follows.
	Promoted *Promoted `json:"promoted,omitempty"`
	// TakenOver says that another instance was made the builder, on one that was started as the builder and no longer is.
	TakenOver string `json:"taken_over,omitempty"`
	// Instances are the ones that follow this builder, by name, as they report themselves.
	// They are on GET /instance and its event only, which no unit's page can read.
	Instances []ReportedInstance `json:"instances,omitempty"`
}

// Promoted is who made this instance the builder, and how it builds.
type Promoted struct {
	By   string    `json:"by"` // the name that the person gave: nobody has checked it
	At   time.Time `json:"at"`
	NoCI bool      `json:"no_ci,omitempty"` // the person said that the git server has no CI to wait for
}

// The values of ReportedInstance.Heard.
const (
	HeardNow   = "now"   // within the last minute
	HeardOnce  = "once"  // not since At, or since Reef started when there is no At
	HeardNever = "never" // no report was ever taken
)

// ReportedInstance is what another instance says it runs, beside what the builder signed for
// it. It is that instance's word and proves nothing: no state and no decision rests on it.
type ReportedInstance struct {
	Name  string `json:"name"`
	Heard string `json:"heard"`
	// At is when the last report was taken, by the builder's clock.
	At *time.Time `json:"at,omitempty"`
	// Newer: its last report was in a form that this Reef can't read. The rest is from
	// the one before.
	Newer bool `json:"newer,omitempty"`
	// Twice: two programs reported as this instance in the last minutes.
	Twice bool `json:"twice,omitempty"`
	// Back: it obeys an older go-ahead than it did before, or did so in the last minutes.
	Back bool `json:"back,omitempty"`
	// Held: a person there went back from a version, and it doesn't follow what is approved until somebody lets go.
	Held *ReportedHold `json:"held,omitempty"`
	// HoldUnread: it can't read whether it is held, so it runs nothing new.
	HoldUnread bool `json:"hold_unread,omitempty"`
	// ClockOff is how many minutes its clock is ahead of the builder's, when that is much.
	ClockOff int `json:"clock_off,omitempty"`
	// Unread: what was signed for it can't be read now, so nothing is compared with it.
	Unread bool `json:"unread,omitempty"`
	// Out: the newest go-ahead doesn't name it any more.
	Out    bool   `json:"out,omitempty"`
	Number uint64 `json:"number,omitempty"` // of the go-ahead that it obeys; 0: none
	Newest uint64 `json:"newest"`           // of the go-ahead that the git server took last
	State  string `json:"state,omitempty"`  // report.OK and the like
	Reef   string `json:"reef,omitempty"`
	Naut   string `json:"naut,omitempty"`
	// Units are those that it should run and those that it says it does.
	Units []ReportedUnit `json:"units"`
}

// ReportedHold is who went back on an instance, when by its clock, and from which version.
type ReportedHold struct {
	By   string    `json:"by"`
	At   time.Time `json:"at"`
	Left string    `json:"left"`
}

// The values of ReportedUnit.State, against the version that was signed last for the instance.
const (
	ReportedRuns      = "runs"      // it runs that version and is healthy
	ReportedUnhealthy = "unhealthy" // it runs that version and isn't healthy
	ReportedOther     = "other"     // it runs another version, Commit
	ReportedRefused   = "refused"   // it didn't take that version, and runs Commit
	ReportedDown      = "down"      // it doesn't run
	ReportedExtra     = "extra"     // it runs, and that version has it nowhere, or on On
	// With Unread: it runs Commit, and is healthy or not.
	ReportedAlone          = "alone"
	ReportedAloneUnhealthy = "alone-unhealthy"
)

// ReportedUnit is one unit of ReportedInstance.
type ReportedUnit struct {
	Unit   string `json:"unit"`
	State  string `json:"state"`
	Commit string `json:"commit,omitempty"`
	On     string `json:"on,omitempty"`
	// Unknown: the builder doesn't have Commit.
	Unknown bool `json:"unknown,omitempty"`
}

// ReportedChange is what the instance On says of a change to its unit Unit.
type ReportedChange struct {
	Unit    string `json:"unit"`
	On      string `json:"on"`
	Removed bool   `json:"removed,omitempty"` // the change takes the unit off On
	State   string `json:"state,omitempty"`   // "" with HeardNever or Newer
	Commit  string `json:"commit,omitempty"`  // what the unit runs
	Heard   string `json:"heard"`             // HeardNow and the like
	// At is when the report came, by the builder's clock.
	At *time.Time `json:"at,omitempty"`
	// Held is report.Refused and the like: why the instance may run nothing newer.
	Held string `json:"held,omitempty"`
	// Twice: two programs report as On, so this may be of another machine.
	Twice bool `json:"twice,omitempty"`
	// Newer: On's last report was in a form that this Reef can't read. There is no State then.
	Newer bool `json:"newer,omitempty"`
}

// The values of ReportedChange.State.
const (
	ChangeRuns      = "runs"      // it runs the change or a version after it, and is healthy
	ChangeUnhealthy = "unhealthy" // it runs that and isn't healthy
	ChangeRefused   = "refused"   // it didn't take a version that has the change, and runs Commit
	ChangeWithout   = "without"   // it runs a version without the change, or nothing yet
	ChangeUnknown   = "unknown"   // it runs a version that the builder can't compare
	ChangeDown      = "down"      // it doesn't run
	ChangeStill     = "still"     // it was to be taken off and runs
	ChangeGone      = "gone"      // the instance has no such unit any more, and doesn't run it
)

// Follows is what a following instance obeys, and whether it hears of anything newer.
type Follows struct {
	Builder string `json:"builder,omitempty"` // who signed what is obeyed
	Number  uint64 `json:"number,omitempty"`  // of the go-ahead obeyed; 0: none yet
	Made    string `json:"made,omitempty"`    // when it was made
	Commit  string `json:"commit,omitempty"`  // the version that it names for this instance
	// NotNamed: the go-ahead doesn't name this instance any more, so its units are stopped.
	NotNamed bool `json:"not_named,omitempty"`
	// HeardAt is when the git server last answered with a go-ahead, since Reef started.
	HeardAt *time.Time `json:"heard_at,omitempty"`
	// WithoutServer: the units were started on the saved version, and the server hasn't been
	// heard since.
	WithoutServer bool   `json:"without_server,omitempty"`
	Waiting       string `json:"waiting,omitempty"` // why no unit is started, and what to do
	Refused       string `json:"refused,omitempty"` // why the server's newest go-ahead is not obeyed
	Trouble       string `json:"trouble,omitempty"` // why it can't be had now
	// CantBuild is why nobody builds now: this instance signed the newest go-ahead, so it is the builder, and it can't
	// work as one. Its units run.
	CantBuild string `json:"cant_build,omitempty"`
	// NextTry is before when nothing new is fetched, after a go-ahead that was refused or couldn't be had.
	NextTry *time.Time `json:"next_try,omitempty"`
	// Reports is there when this instance tells the builder what it runs.
	Reports *Reports `json:"reports,omitempty"`
	// Requests: this instance passes the requests of its pages on to the builder.
	Requests bool `json:"requests,omitempty"`
	// GoBack is there while a person can leave the newest change here.
	GoBack *GoBackOffer `json:"go_back,omitempty"`
	// Held is there while a person holds units here on what they ran before a change: they don't follow what is
	// approved until somebody lets go, or a go-ahead has other files for this instance.
	Held *HeldHere `json:"held,omitempty"`
	// HoldUnread is why nobody can say whether units are held here. New versions wait then, until a person lets go.
	HoldUnread string `json:"hold_unread,omitempty"`
}

// GoBackOffer is what "Go back" would do on a following instance.
type GoBackOffer struct {
	Leaves string       `json:"leaves"` // the version that is left: a click names it
	Units  []GoBackUnit `json:"units"`  // those that it changed here. No other one is touched
	// Changes are the titles of what is left, the newest first, the first MaxChanges of them. Empty: not known.
	Changes []string `json:"changes,omitempty"`
	// More: Changes isn't all that is left.
	More bool `json:"more,omitempty"`
}

// MaxChanges is how many titles a GoBackOffer has.
const MaxChanges = 5

// HoldBody is POST /instance/go-back and /instance/let-go.
type HoldBody struct {
	// Commit is GoBackOffer.Leaves, or HeldHere.Left, as the page showed it: "" to let go of a hold that can't be read.
	Commit string `json:"commit"`
}

// GoBackUnit is a unit and the version that it goes back to, or is held on.
type GoBackUnit struct {
	Unit string `json:"unit"`
	To   string `json:"to"`
}

// HeldHere is a person's "Go back" on a following instance.
type HeldHere struct {
	By    string       `json:"by"`
	At    time.Time    `json:"at"`
	Left  string       `json:"left"` // the version that was left: a click on "let go" names it
	Units []GoBackUnit `json:"units"`
	Down  []string     `json:"down,omitempty"` // units that it changed too and that didn't run it, so they weren't touched
}

// Reports is how a following instance's reports to the builder go.
type Reports struct {
	TakenAt *time.Time `json:"taken_at,omitempty"` // the last one that the builder took, since Reef started
	Trouble string     `json:"trouble,omitempty"`  // why the last try failed
}

// The values of InstanceStatus.NautMoved.
const (
	// NautRepointed: --naut leads elsewhere; units and checks still use the old file.
	NautRepointed = "repointed"
	// NautChanged: the file that the checks at Reef's start looked at is gone, changed or can't
	// be run: a unit may run one that they didn't look at, or not start.
	NautChanged = "changed"
)

// AheadRevert is a revert that goes onto the plant first and to the git server after it.
type AheadRevert struct {
	Request string    `json:"request"`
	By      string    `json:"by"` // whose word it was
	At      time.Time `json:"at"`
	// AppliedAt is when the units had their result, and OK whether all of them run it.
	// Both are absent until then.
	AppliedAt *time.Time `json:"applied_at,omitempty"`
	OK        bool       `json:"ok,omitempty"`
	// Again is there while a person has it put on the plant once more.
	Again *store.Again `json:"again,omitempty"`
	// Elsewhere are units of the revert that another instance runs.
	Elsewhere []contract.Elsewhere `json:"elsewhere,omitempty"`
}

// Why the remote isn't known to have a revert that the plant runs.
const (
	UnpushedBehind   = "behind"   // its main is behind
	UnpushedEmpty    = "empty"    // it has no main
	UnpushedDiverged = "diverged" // its main was changed by hand
	UnpushedRefused  = "refused"  // it refused the token, or the like
	UnpushedDown     = "down"     // no answer
)

// UnpushedRevert is a revert that the plant runs and that the remote isn't known to have.
type UnpushedRevert struct {
	Request string `json:"request"`
	Commit  string `json:"commit"` // its merge
	Why     string `json:"why"`
	// Along are the other requests that the next push of main takes along, newest first.
	Along []string `json:"along"`
	// WentBack are the requests after it that ended on the plant and that it doesn't run since a start.
	WentBack []string `json:"went_back"`
	// Elsewhere are units of the revert that another instance runs: not confirmed.
	Elsewhere []contract.Elsewhere `json:"elsewhere,omitempty"`
}

// StartFailed is a unit that doesn't run the commit Reef started on.
type StartFailed struct {
	Unit    string `json:"unit"`
	Commit  string `json:"commit"`  // what it runs instead, "" when it is down
	Request string `json:"request"` // the newest one in the commit that it couldn't run, "" when there is none
	// StillHas is the newest request whose change it runs although a later revert undid it.
	StillHas string `json:"still_has,omitempty"`
	// NotTried: the start didn't try it on the unit. As a rule it didn't take Request before.
	NotTried bool `json:"not_tried,omitempty"`
}

// RunnerStatus is one runner in GET /instance.
type RunnerStatus struct {
	Name    string `json:"name"` // the token's
	Auth    string `json:"auth"` // the token's: api-key or subscription
	Agent   string `json:"agent"`
	Model   string `json:"model"`
	Version string `json:"version"`
	// Kernel is its guest's, when it runs in one made for it. The runner says
	// so itself; Reef can't check it.
	Kernel string    `json:"kernel,omitempty"`
	SeenAt time.Time `json:"seen_at"` // its last take or heartbeat
	// Polling: it called take in the last 60 s.
	Polling bool `json:"polling"`
	// Blocked is Reef's reason for not leasing to it: a version
	// mismatch, or its day's budget used up.
	Blocked string `json:"blocked,omitempty"`
	// TwoPrograms: in the last 10 minutes another process took with this
	// token while the one before it was still heard. Its runner restarted,
	// or two programs hold the token.
	TwoPrograms bool              `json:"two_programs,omitempty"`
	Lease       *RunnerLease      `json:"lease,omitempty"`
	Budget      *runnerapi.Budget `json:"budget,omitempty"` // API-key mode: its day
}

// RunnerLease is the request and round a runner holds now.
type RunnerLease struct {
	Request string `json:"request"`
	Round   int    `json:"round"`
}

// Intake is what the service API (/_reef/service/v1/)
// calls, after authz.Check with the service listener. It holds no
// decision: a service may file a request and read its own requests and the
// instance, never approve, reject, comment, answer or revert. A request
// another caller filed is not_found, as a missing id is.
type Intake interface {
	// Create files a request for c.Service, with at least one ref.
	Create(ctx context.Context, c Caller, in CreateInput) (CreateResponse, error)
	// Request is GET /requests/{id}: the narrow view.
	Request(ctx context.Context, c Caller, id string) (RequestStatus, error)
	// Lifecycle is GET /requests/{id}/events: lifecycle events only.
	Lifecycle(ctx context.Context, c Caller, id string) (LifecycleResponse, error)
	// InstanceV1 is GET /instance: reef.instance/v1, with only c's own
	// requests.
	InstanceV1(ctx context.Context, c Caller) (InstanceV1, error)
}

// FollowerIntake is what the instance API calls for requests, after authz.Check with the
// follower listener. It holds no decision, and nothing that reads a card.
type FollowerIntake interface {
	// MayFile says whether a Create of c's could be taken now, before its files are read.
	MayFile(ctx context.Context, c Caller) error
	// Create files a request for c.Instance.
	Create(ctx context.Context, c Caller, in CreateInput) (CreateResponse, error)
	// Filed are the newest requests that c.Instance filed.
	Filed(ctx context.Context, c Caller) ([]FiledRequest, error)
}

// FiledRequest is what an instance is told of a request that it filed: no text but the title,
// no name, no cost.
type FiledRequest struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	State     store.State `json:"state"`
	Unit      string      `json:"unit,omitempty"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
	// Waiting is Waiting.Why, for a queued one that no runner takes. Only a pool runner takes
	// a request of an instance, or that of a person on the builder who picked it up.
	Waiting string `json:"waiting,omitempty"`
}

// FiledList is GET /_reef/instance/v1/requests.
type FiledList struct {
	Requests []FiledRequest `json:"requests"`
	// Front is the origin of the builder's own page, which has the cards; "" when only the
	// builder's machine can open it.
	Front string `json:"front,omitempty"`
}

// FiledResponse is the answer to POST /_reef/instance/v1/requests.
type FiledResponse struct {
	ID string `json:"id"`
	// Already: nothing was filed. ID is the same request, filed a moment ago.
	Already bool `json:"already,omitempty"`
	// Front is FiledList.Front.
	Front string `json:"front,omitempty"`
}

// RequestStatus is a service's view of its request: no text, diff, agent
// output, attachment URL or person's words. apply-failed isn't always its last state: a person
// can have the change put on the plant once more, and it is applying again then. With several instances
// it is applying until the last one has the change, and apply-failed while it stands still on the way.
type RequestStatus struct {
	ID          string      `json:"id"`
	State       store.State `json:"state"`
	Refs        []store.Ref `json:"refs"`
	MergeCommit string      `json:"merge_commit,omitempty"`
	Apply       *ApplyView  `json:"apply,omitempty"`
}

// ApplyView is the reconciler's result without its error text.
type ApplyView struct {
	Commit string          `json:"commit"`
	OK     bool            `json:"ok"`
	Units  []UnitApplyView `json:"units"`
	// Elsewhere are units of the change that another instance runs: not confirmed, so OK
	// is false.
	Elsewhere []contract.Elsewhere `json:"elsewhere,omitempty"`
	// Unassigned are units of the change that no instance runs. They don't make OK false: State
	// "applied" says that Reef has finished with the change, not that a unit of it changed.
	Unassigned []string `json:"unassigned,omitempty"`
}

// UnitApplyView is one unit of ApplyView.
type UnitApplyView struct {
	Unit       string          `json:"unit"`
	Action     contract.Action `json:"action"`
	OK         bool            `json:"ok"`
	Commit     string          `json:"commit"`
	RolledBack bool            `json:"rolled_back"`
	// Untouched, with RolledBack: the change was never tried on the unit, which wasn't stopped.
	Untouched bool `json:"untouched,omitempty"`
}

// Lifecycle event kinds.
const (
	LifeCreated  = "created"  // at: created_at
	LifeRound    = "round"    // a round started: round, round_kind
	LifeGate     = "gate"     // one gate step's result: round, unit, step, ok
	LifeApproved = "approved" // at, round, by: the approver
	LifeRejected = "rejected" // at, round (the reason is a person's text: left out)
	LifeMerged   = "merged"   // commit: main's commit that holds the change
	LifeApplied  = "applied"  // commit, ok, elsewhere, unassigned
	// LifeUnconfirmed stands for LifeApplied where no unit of this instance was tried, and
	// units that another instance runs can have the change: commit, elsewhere, unassigned.
	LifeUnconfirmed = "unconfirmed"
)

// LifecycleEvent is one step of a request's life, as a service sees it:
// Reef's own facts, never agent text or a person's words (beyond the
// approver's name).
type LifecycleEvent struct {
	Kind      string             `json:"kind"`
	At        *time.Time         `json:"at,omitempty"`
	Round     int                `json:"round,omitempty"`
	RoundKind store.RoundKind    `json:"round_kind,omitempty"`
	Unit      string             `json:"unit,omitempty"`
	Step      store.GateStepName `json:"step,omitempty"`
	OK        *bool              `json:"ok,omitempty"`
	By        string             `json:"by,omitempty"`
	Commit    string             `json:"commit,omitempty"`
	// Elsewhere: of LifeApplied and LifeUnconfirmed, the units that another instance runs.
	Elsewhere []contract.Elsewhere `json:"elsewhere,omitempty"`
	// Unassigned: of the same two, the units that no instance runs.
	Unassigned []string `json:"unassigned,omitempty"`
}

// LifecycleResponse is a service's GET /requests/{id}/events.
type LifecycleResponse struct {
	ID     string           `json:"id"`
	State  store.State      `json:"state"`
	Events []LifecycleEvent `json:"events"`
}

// SchemaInstanceV1 names the instance document reef reads.
const SchemaInstanceV1 = "reef.instance/v1"

// InstanceV1 is reef.instance/v1: `reef status --json`, and the
// service API's GET /instance.
type InstanceV1 struct {
	Schema   string      `json:"schema"`
	Instance string      `json:"instance"`
	Units    []UnitV1    `json:"units"`
	Requests []RequestV1 `json:"requests"`
}

// Values of UnitV1.ApplyResult and UnitV1.Health. "ok" is the only pass;
// a reader treats every other value as not ok.
const (
	OK              = "ok"
	ApplyFailed     = "failed"      // the last apply failed, and the unit didn't roll back or was never stopped
	ApplyRolledBack = "rolled-back" // the last apply failed and the unit went back
	ApplyNone       = "none"        // no apply since serve started
	HealthDown      = "unhealthy"   // running, its health check fails
	HealthStopped   = "stopped"     // not running
)

// UnitV1 is one unit of reef.instance/v1.
type UnitV1 struct {
	Unit        string     `json:"unit"`
	Commit      string     `json:"commit"`
	Tree        string     `json:"tree"`
	AppliedAt   *time.Time `json:"applied_at"`
	ApplyResult string     `json:"apply_result"`
	Health      string     `json:"health"`
}

// RequestV1 is one request of reef.instance/v1.
type RequestV1 struct {
	ID          string      `json:"id"`
	State       store.State `json:"state"`
	Refs        []store.Ref `json:"refs"`
	MergeCommit string      `json:"merge_commit"`
}

// LeaseView is what the card shows of a request's lease: the runner's
// name, the round and the times, never the lease id, the token id or the
// process.
type LeaseView struct {
	Runner         string     `json:"runner"`
	Round          int        `json:"round"`
	TakenAt        time.Time  `json:"taken_at"`
	ExpiresAt      time.Time  `json:"expires_at"`
	Deadline       *time.Time `json:"deadline,omitempty"` // none once the round's upload is in
	ContextFetched *time.Time `json:"context_fetched,omitempty"`
}

// ViewOf is the card's view of a lease; nil for none.
func ViewOf(l *store.Lease) *LeaseView {
	if l == nil {
		return nil
	}
	v := &LeaseView{Runner: l.Runner, Round: l.Round, TakenAt: l.TakenAt, ExpiresAt: l.ExpiresAt, ContextFetched: l.ContextFetched}
	if !l.Deadline.IsZero() {
		d := l.Deadline
		v.Deadline = &d
	}
	return v
}

// SSE event names on GET /stream.
const (
	EventState    = "request.state"
	EventAgent    = "request.event"
	EventInstance = "instance"
	// EventReset says the stream can't resume from the client's
	// Last-Event-ID (another process's, or events since dropped): the
	// client reloads what it shows. Its payload is {}.
	EventReset = "reset"
)

// StateEvent is the payload of request.state.
type StateEvent struct {
	ID    string      `json:"id"`
	State store.State `json:"state"`
	Round int         `json:"round"`
}

// AgentEvent is the payload of request.event, and one entry of
// GET /requests/{id}/events: one adapter.Event of a request's current
// round, keys redacted.
type AgentEvent struct {
	ID   string    `json:"id"`
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
}

// EventsResponse is GET /requests/{id}/events: the latest round's agent
// events so far (the server keeps the last 1000), so a card opened or
// reloaded mid-round isn't empty. New ones then come on /stream.
type EventsResponse struct {
	Round  int          `json:"round"`
	Events []AgentEvent `json:"events"`
}

// StreamEvent is one SSE event. Seq is its "id:" line; a client
// reconnecting with Last-Event-ID gets the events after it. Exactly one of
// the payloads is set, matching Name. The HTTP layer adds a heartbeat
// comment every 15 s.
type StreamEvent struct {
	Seq      string
	Name     string
	Unit     string // request.state: the request's unit, for Visible; never sent
	State    *StateEvent
	Agent    *AgentEvent
	Instance *InstanceStatus
}

// Data is the event's JSON payload.
func (e StreamEvent) Data() any {
	switch e.Name {
	case EventState:
		return e.State
	case EventAgent:
		return e.Agent
	case EventInstance:
		return e.Instance
	case EventReset:
		return struct{}{}
	}
	return nil
}

// Visible reports whether a stream event may go to the caller. A unit page
// gets request.state of its own unit's requests only, as List lists them:
// no agent text (request.event), no instance status, no other unit's
// requests. A reset carries nothing, so a unit page that names its unit
// gets it too, and reloads. The front gets everything. Subscribe filters
// with it.
func Visible(c Caller, e StreamEvent) bool {
	switch c.From {
	case authz.Front:
		return true
	case authz.Unit:
		if c.Unit == "" {
			return false
		}
		return e.Name == EventReset || e.Name == EventState && e.Unit == c.Unit
	}
	return false
}

// Service is what the HTTP layer calls, after authz.Check. Its methods
// return *Error for the failures the client should see.
type Service interface {
	Create(ctx context.Context, c Caller, in CreateInput) (CreateResponse, error)
	List(ctx context.Context, c Caller, q ListQuery) (ListResponse, error)
	Get(ctx context.Context, c Caller, id string) (Detail, error)
	Answer(ctx context.Context, c Caller, id string, b AnswerBody) (Detail, error)
	Comment(ctx context.Context, c Caller, id string, b CommentBody) (Detail, error)
	// ValueList is GET /requests/{id}/value-list, for people at the front only, as SetValues: a person sets values
	// of the change, which count over the agent's. No round starts. wrong_state once it is approved, and before it
	// has a commit; stale_round and stale_values when the list that they saw isn't the one of now.
	// An approval is refused while one of them isn't in the commit that it is of.
	ValueList(ctx context.Context, c Caller, id, unit string) (ValuesResponse, error)
	SetValues(ctx context.Context, c Caller, id string, b ValuesBody) (ValuesResponse, error)
	// ValuesRound is POST /requests/{id}/values-round, for a person at the front only: Reef writes the values that they
	// set into the change, and its checks run again. From review only; no agent works, and it costs nothing.
	// wrong_state when the change has them all; stale_round and stale_values as in SetValues.
	ValuesRound(ctx context.Context, c Caller, id string, b ValuesRoundBody) (Detail, error)
	// StartTwin is POST /requests/{id}/start-twin, for a person at the front only: the twin of the newest commit
	// starts when none runs, as after an end of reef serve, in a moment. The card says what became of it.
	StartTwin(ctx context.Context, c Caller, id string) (TwinStarts, error)
	// Approve is one compare-and-set, store.Transition(id, Approved,
	// store.Approval(...)): wrong_state if the request isn't in review or
	// its latest round has no commit, tree or gate result; then
	// stale_round (with the current round) if b isn't the latest round.
	// wrong_state wins over stale_round. A double click or a comment
	// landing mid-approve gets one of the two; it can't approve unseen.
	Approve(ctx context.Context, c Caller, id string, b ApproveBody) (Detail, error)
	// ApplyNow puts an approved revert on the plant before the git server has it, if all
	// that the card showed still holds; wrong_state otherwise. Same rights as a decision.
	ApplyNow(ctx context.Context, c Caller, id string, b ApplyNowBody) (Detail, error)
	// ApplyAgain puts a merge that some unit didn't take on the plant once more: one that has
	// ended, or a revert that is there before the git server has
	// it, and that some unit didn't take; wrong_state for any other. Same rights as a decision.
	ApplyAgain(ctx context.Context, c Caller, id string, b ApplyAgainBody) (Detail, error)
	// Rollout stops a change on its way from one instance to the next, or has a stopped one go
	// on; wrong_state for any other. Same rights as a decision.
	Rollout(ctx context.Context, c Caller, id string, b RolloutBody) (Detail, error)
	Reject(ctx context.Context, c Caller, id string, b RejectBody) (Detail, error)
	// ApprovePlan approves the list of steps that the latest round proposed, as the person left
	// it. FileStep files the next step of an approved one, in the name of who approved it.
	// Same rights as a decision.
	ApprovePlan(ctx context.Context, c Caller, id string, b PlanBody) (Detail, error)
	FileStep(ctx context.Context, c Caller, id string, b PlanStepBody) (CreateResponse, error)
	// SteerPlan stops an approved plan, or changes one that is stopped.
	SteerPlan(ctx context.Context, c Caller, id string, b PlanSteerBody) (Detail, error)
	// Stop is a person ending a wait on the remote (CI/CD mode): an
	// approved request waiting for CI goes back to review, and a merged one
	// whose push of main keeps failing ends as apply-failed. wrong_state
	// for any other request. Same rights as a decision: the front, a
	// person.
	Stop(ctx context.Context, c Caller, id string, b StopBody) (Detail, error)
	Revert(ctx context.Context, c Caller, id string, b RevertBody) (CreateResponse, error)
	// Pickup takes on someone else's queued request as the caller's own
	//; Drop gives it back.
	Pickup(ctx context.Context, c Caller, id string, b PickupBody) (Detail, error)
	Drop(ctx context.Context, c Caller, id string) (Detail, error)
	// Share opens the caller's own personal request to every runner that
	// may take it, for good.
	Share(ctx context.Context, c Caller, id string) (Detail, error)
	Instance(ctx context.Context, c Caller) (InstanceStatus, error)
	// Events is GET /requests/{id}/events.
	Events(ctx context.Context, c Caller, id string) (EventsResponse, error)
	// Lost is GET /requests/{id}/lost: the values behind the names in its result's Lost, or,
	// in review, in its Saved, and on a revert what the change it reverts lost. For people at the
	// front only.
	Lost(ctx context.Context, c Caller, id string) (LostResponse, error)
	// Diagram is GET /requests/{id}/diagram?path=: the models of one file
	// that is in the request's diff, base and tip. not_found for any other
	// path.
	Diagram(ctx context.Context, c Caller, id, path string) (DiagramResponse, error)
	// LogicDiagram is GET /logic/diagram?unit=&task=: the model of the program
	// a running unit's task runs. From a unit's page the unit is that page's own
	// (a unit named by the caller must be the same); from the front it is the
	// unit given. A unit or task that does not exist, or does not run, is
	// not_found.
	LogicDiagram(ctx context.Context, c Caller, unit, task string) (LogicDiagramResponse, error)
	// Subscribe streams events until ctx ends, only those Visible to c.
	// lastEventID is the Last-Event-ID header, "" for none.
	Subscribe(ctx context.Context, c Caller, lastEventID string) (<-chan StreamEvent, error)
	// Attachment serves a file on the cookieless path, which carries no
	// session, so the path's token is the only right to read it. The token
	// is at least 128 random bits, made when the file is stored, and
	// compared in constant time; a wrong one is not_found. The caller adds
	// Content-Disposition: attachment and X-Content-Type-Options: nosniff.
	Attachment(ctx context.Context, requestID, attachmentID, token string) (store.Attachment, io.ReadCloser, error)
}

// LostResponse is GET /requests/{id}/lost, by unit.
type LostResponse struct {
	Units map[string]LostUnit `json:"units"`
	// Reverted is only for a revert in review: what the change that it reverts made a unit lose,
	// and the unit hasn't got back. The revert doesn't bring it back either.
	Reverted map[string]RevertedUnit `json:"reverted,omitempty"`
	// Chosen is only for a revert on its way to the plant: by unit, the names of the old values
	// that its approval has put back.
	Chosen map[string][]string `json:"chosen,omitempty"`
	// ChosenInit is the same, for any request, of the new initial values that the units start with.
	ChosenInit map[string][]string `json:"chosen_init,omitempty"`
}

// RevertedUnit is what one unit lost by the change that a revert is about. With a Why the values
// are left out.
type RevertedUnit struct {
	At     time.Time       `json:"at,omitzero"` // when the old values were saved
	Values []RevertedValue `json:"values"`
	More   int             `json:"more,omitempty"` // values that Values leaves out
	Some   bool            `json:"some,omitempty"` // it lost more, or may have, and nobody can say what
	// Why: as in LostUnit; "unread" when what the unit has saved now can't be read; "gone" when it
	// lost some and the list isn't kept any more; "trouble" when Reef couldn't look.
	Why string `json:"why,omitempty"`
	// PutWhy is why values that could have a Tick have none: "checking" while Reef has yet to
	// see whether the revert takes them, "unchecked" when it couldn't.
	PutWhy string `json:"put_why,omitempty"`
	// Fresh: the unit has nothing saved now, and the revert starts it from its initial values, but for
	// the old values that are ticked: as contract.SavedCheck.Fresh.
	Fresh bool `json:"fresh,omitempty"`
}

// RevertedUnit's own Whys, and PutWhy.
const (
	RevertedGone    = "gone"
	RevertedTrouble = "trouble"
	PutChecking     = "checking"
	PutUnchecked    = "unchecked"
)

// RevertedValue is one of them, Was and Now as JSON. Without a NowWhy, Now is "" when nothing is
// saved under the name.
type RevertedValue struct {
	Kind string `json:"kind"`
	What string `json:"what"` // "tag", "variable" or "member"; "" in a list of an older Reef
	Name string `json:"name"`
	Was  string `json:"was,omitempty"`
	Now  string `json:"now,omitempty"`
	// NowWhy is why Now isn't given: "old-list", or "no-word" as in LostUnit.
	NowWhy string `json:"now_why,omitempty"`
	Cut    bool   `json:"cut,omitempty"` // Was or Now is only the beginning
	// Tick, sent in ApproveBody.PutBack, has the revert start with Was. It stands for Was and Now
	// as they are here. "" when Was can't be put back.
	Tick  string `json:"tick,omitempty"`
	Unfit bool   `json:"unfit,omitempty"` // the revert doesn't take Was
	// Range is the one that the revert gives the tag, when Was is outside it. Held is the Tick that it
	// would have, for the builder: sent anyway, it is refused with that reason.
	Range *contract.Range `json:"range,omitempty"`
	Held  string          `json:"-"`
	// Before is the change that lost it, by its title, when the list has more than one old value of
	// the name. Only one of them can be put back.
	Before string `json:"before,omitempty"`
	// Fit stands for Was alone, and is for the builder.
	Fit string `json:"-"`
}

// LostUnit is what one unit's new version didn't take over. The values are the plant's own.
type LostUnit struct {
	Values []LostValue `json:"values"`
	// Why there are none here: "sign-in" when the unit asks for a sign-in of its own before it
	// shows values, "no-word" when it can't be asked. "" also for values not kept any more.
	Why string `json:"why,omitempty"`
}

// LostValue is one of them: Was is JSON as the unit had saved it, and Started what the new
// version started with instead, "" when that isn't known. A long one is cut.
type LostValue struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Was     string `json:"was,omitempty"`
	Started string `json:"started,omitempty"`
	What    string `json:"what,omitempty"` // "tag", "variable" or "member", when that is known
	// Tick, sent in ApproveBody.PutBack, has the unit start with Started, a new initial value, and not
	// with Was, the saved one. It stands for both as they are here. "" when that can't be had.
	Tick string `json:"tick,omitempty"`
}

// UnitsV1 is the units of reef.instance/v1, from GET /instance's.
// apply_result and health pass only as "ok".
func UnitsV1(units []UnitStatus) []UnitV1 {
	out := make([]UnitV1, 0, len(units))
	for _, u := range units {
		v := UnitV1{Unit: u.Unit, Commit: u.Commit, Tree: u.Tree, ApplyResult: ApplyNone}
		switch {
		case u.Commit == "":
			v.Health, v.Tree = HealthStopped, ""
		case u.Healthy:
			v.Health = OK
		default:
			v.Health = HealthDown
		}
		if a := u.LastApply; a != nil {
			at := a.At.UTC()
			v.AppliedAt = &at
			switch {
			case a.OK:
				v.ApplyResult = OK
			case a.RolledBack && !a.Untouched:
				v.ApplyResult = ApplyRolledBack
			default:
				v.ApplyResult = ApplyFailed
			}
		}
		out = append(out, v)
	}
	return out
}

// Moves is what the agent says about what moves, against the fixed list of cases. Reef says
// only whether a case is answered, never whether an answer is right.
type Moves struct {
	// Lines are all the cases, in order; one without How has no answer. Empty when Unknown.
	Lines []store.MoveAnswer `json:"lines"`
	// Unknown: Reef can't tell whether something moves here, and the agent answered no case.
	Unknown bool `json:"unknown,omitempty"`
	// Nothing is why the agent says that nothing moves; "" when it doesn't say that.
	Nothing string `json:"nothing,omitempty"`
	// NoReason: the agent says that nothing moves, and not why.
	NoReason bool `json:"no_reason,omitempty"`
	// Other is what the agent wrote there that answers no case.
	Other []string `json:"other,omitempty"`
}
