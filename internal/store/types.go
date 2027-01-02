package store

import (
	"time"

	"github.com/joyautomation/reef/internal/contract"

	"github.com/joyautomation/reef/internal/rollout"
)

// Request is one request's working state, kept in <state>/requests/<id>.json
// and not committed. At the decision, the parts named are
// written to .reef/requests/<id>.md.
//
// Every string an agent wrote (questions, the final message, diagnostics
// that quote files) is plain text. Whoever shows it escapes it.
type Request struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Text  string `json:"text"`
	By    string `json:"by"`
	// Via is the name of the personal access token whose agent filed the
	// request for By; "" for one filed by hand. By stays
	// the person, so Via is the only thing that says so.
	Via string `json:"via,omitempty"`
	// AgentRounds counts the rounds in a row an agent started, by filing,
	// answering or commenting. An answer or a comment by hand sets it to 0;
	// a gate, rebase or restart round leaves it.
	AgentRounds int          `json:"agent_rounds,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
	State       State        `json:"state"`
	Where       Where        `json:"where"`
	Attachments []Attachment `json:"attachments"`
	Base        string       `json:"base"`   // main's commit when the request started (or was last rebased)
	Branch      string       `json:"branch"` // req/<id>
	Rounds      []Round      `json:"rounds"`
	Answers     []Answer     `json:"answers"`
	Comments    []Comment    `json:"comments"`
	Flags       []Flag       `json:"flags"`
	// Values are those that a person set on the change, in the order of their first time. Whether one still holds
	// for the newest commit isn't here: whoever reads them compares Was with what the files say there.
	// ValuesVersion counts the saves of them.
	Values        []SetValue `json:"values,omitempty"`
	ValuesVersion int        `json:"values_version,omitempty"`
	Decision      *Decision  `json:"decision,omitempty"`
	// Stays is what the card said at the approval of the units' saved values that win over new
	// initial values of the change: names only.
	Stays []contract.UnitStays `json:"stays,omitempty"`
	// Merge is main's HEAD after the approved round was rebased (if main
	// had moved) and merged: the commit that was applied.
	Merge string                `json:"merge,omitempty"`
	Apply *contract.ApplyResult `json:"apply,omitempty"` // the reconciler's result, from applying on
	// Again is set while the merge is to go onto the plant once more, at a person's word. The
	// new result takes the place of the old one, and clears this (SetResult).
	Again *Again `json:"again,omitempty"`
	// Results counts the ends of its applies. A click on Try again names the one that it saw.
	Results int `json:"results,omitempty"`
	// Record is the commit on main that holds .reef/requests/<id>.md:
	// the merge for an approval, a commit of its own for a rejection.
	Record string `json:"record,omitempty"`
	// RevertOf is set on a request filed by /revert, and nowhere else: whatever it says, the
	// request is a revert and no agent's.
	RevertOf RevertList `json:"revert_of,omitempty"`
	// Plan is the list of steps that a person approved, in Planned only. It is the truth of
	// which request is which step; OfPlan, on a step's request, is only the check.
	Plan   *Plan   `json:"plan,omitempty"`
	OfPlan *OfPlan `json:"of_plan,omitempty"`
	// Refs are the outside records a service filed the request for, such
	// as a reef gap. Only a service sets them, at create;
	// the merge carries one Reef-Ref trailer for each.
	Refs []Ref `json:"refs"`
	// Service is the name of the service token that filed the request,
	// "" for a person's. It alone may read the request on the service API.
	Service string `json:"service,omitempty"`
	// FromInstance is the instance that follows this builder and filed the request with its
	// token, "" for one filed here. Every rule about such requests reads this, and none reads By
	// ("admin on plc-2"): who it was there is that instance's word.
	FromInstance string `json:"from_instance,omitempty"`
	// PickedBy is the person who picked up this shared request: from then on it is theirs, and
	// only their personal runners work it, from PickupText, their own
	// words. Text and the attachments stay for the card, and never reach
	// such a round. "" when no one has.
	PickedBy   string     `json:"picked_by,omitempty"`
	PickedAt   *time.Time `json:"picked_at,omitempty"`
	PickupText string     `json:"pickup_text,omitempty"`
	// Personal is its requester's "only my runner": no pool runner takes it, no one else picks it up,
	// answers it or comments on it, until they share it. Set at create
	// only; share clears it for good.
	Personal bool `json:"personal,omitempty"`
	// NextRound is why the request's next round starts, set when it is
	// queued again (answers, comment, gate, rebase, restart). Empty for a
	// new request, and cleared when the round starts.
	NextRound RoundKind `json:"next_round,omitempty"`
	// Conflict is the rebase conflict a "rebase" next round must resolve.
	// It is kept until a round's upload is accepted, so a round cut or
	// dropped runs again with it.
	Conflict string `json:"conflict,omitempty"`
	// ConflictBase is the base the conflicting commit was built on, set
	// with Conflict: the brief's earlier diff is against it, whatever the
	// rebase round did to Base meanwhile.
	ConflictBase string `json:"conflict_base,omitempty"`
	// Interrupted counts counted cuts: rounds a runner may have run and
	// lost (its lease lapsed, passed its deadline, was released after the
	// agent started, superseded or revoked), and rounds with no lease that
	// a restart cut off. At 3 the request fails.
	Interrupted int `json:"interrupted,omitempty"`
	// UncountedCuts counts rounds taken and lost before the agent could
	// have run (the context never fetched, or released with started:
	// false). At 5 the request fails. Both counts reset when an upload is
	// accepted.
	UncountedCuts int `json:"uncounted_cuts,omitempty"`
	// UndoneTakes counts takes undone because their answer never reached the
	// runner (it took again without one call on the lease). They are no cuts
	// until there are runnerapi.UndoneTakesMax. Reset with the two above.
	UndoneTakes int `json:"undone_takes,omitempty"`
	// Lease is the runner's hold on the request's round, from the take
	// until the request leaves working and gating. Nil when no
	// runner holds it.
	Lease *Lease `json:"lease,omitempty"`
	// LastCut is the latest lease a runner lost, for the card's "lease
	// lost" text. It is cleared when an upload is accepted.
	LastCut      *LastCut `json:"last_cut,omitempty"`
	FailedReason string   `json:"failed_reason,omitempty"` // why it is failed, for State == Failed
	// Remote is the request's trip through the BYO remote's CI,
	// set only when serve runs with --remote.
	Remote *RemoteGate `json:"remote,omitempty"`
	// Rollout is set before the first push of a change that goes to several instances.
	Rollout *Rollout `json:"rollout,omitempty"`
}

// PlanNow is what Reef does with an approved plan.
type PlanNow string

const (
	PlanRuns    PlanNow = "runs"    // Reef files the next step by itself
	PlanStopped PlanNow = "stopped" // it files nothing until the approver says so; Plan.Why says how it came to that
	PlanDone    PlanNow = "done"    // every step was applied or skipped
	PlanEnded   PlanNow = "ended"   // the approver ended it: what is left is never filed
)

// Plan is an approved list of steps. Approving it approved no change.
type Plan struct {
	// Now is "" for a plan of a Reef that filed no step by itself: it waits for a click, as a stopped one.
	Now   PlanNow    `json:"now,omitempty"`
	Why   string     `json:"why,omitempty"` // of PlanStopped, in Reef's words
	By    string     `json:"by"`            // every step is filed in this person's name
	At    time.Time  `json:"at"`
	Round int        `json:"round"` // the round that proposed it
	Steps []PlanStep `json:"steps"`
}

// PlanStep is one step: Text is what the person saw and approved, and is its request's text to
// the byte. Request is saved before that request is made, so a crash between the two files
// it once. Earlier are those that ended without the step on main, the oldest first.
type PlanStep struct {
	Text    string   `json:"text"`
	Request string   `json:"request,omitempty"`
	Earlier []string `json:"earlier,omitempty"`
	Skipped bool     `json:"skipped,omitempty"` // the approver left it out
}

// OfPlan says that a request is step Step (from 1) of the Of steps of the plan on request Wish.
type OfPlan struct {
	Wish string `json:"wish"`
	Step int    `json:"step"`
	Of   int    `json:"of"`
	// Skipped are the steps before it that were left out, so its agent doesn't expect them.
	Skipped []int `json:"skipped,omitempty"`
}

// RemotePhase is where a request is on its way through the remote.
type RemotePhase string

const (
	RemoteStaged  RemotePhase = "staged"  // the merge commit is built, not yet pushed
	RemoteWaiting RemotePhase = "waiting" // the branch is pushed; CI has not finished
	RemoteFailed  RemotePhase = "failed"  // CI failed, or the remote refused: back in review
)

// RemoteGate is the second gate. Detail and URL come from
// the remote and are shown cleaned and capped.
type RemoteGate struct {
	Phase  RemotePhase `json:"phase"`
	Branch string      `json:"branch"`           // reef/<id> on the remote
	Onto   string      `json:"onto,omitempty"`   // main's commit the staged commit sits on
	Staged string      `json:"staged,omitempty"` // the commit pushed, CI'd and landed: one SHA
	URL    string      `json:"url,omitempty"`    // the check's page
	Detail string      `json:"detail,omitempty"`
	// PushedAt is when the branch went up; CheckedAt the last CI poll.
	PushedAt  *time.Time `json:"pushed_at,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
	// MainPushed is true once the remote's main holds the merge.
	MainPushed bool `json:"main_pushed,omitempty"`
	// Announced: the git server took the go-ahead for the merge, and not main. So the other
	// instances can run it, whatever comes of its push.
	Announced bool `json:"announced,omitempty"`
	// NotKnown: the push of main ended while the git server couldn't be asked what it has. It,
	// and the other instances, can have the merge.
	NotKnown bool `json:"not_known,omitempty"`
	// Trouble is why an approved or merged revert waits for the remote, as its last try
	// found it, "" when that got an answer. Detail has the words.
	Trouble Trouble `json:"trouble,omitempty"`
	// Theirs is the commit that the remote's main was at, with Trouble diverged.
	Theirs string `json:"theirs,omitempty"`
	// AtBranch is the commit that Reef's last push of Branch put there, "" when none got
	// through. The commands on the card (GitFix) need it: without it no clone has the commit.
	AtBranch string `json:"at_branch,omitempty"`
	// WithoutCI: the staged commit waits for no check of the git server's, and nothing
	// has to say so any more. Unset on one that was staged while the server had CI.
	WithoutCI bool `json:"without_ci,omitempty"`
	// NoCI is set in a view only, never saved: the git server has no checks of its own.
	NoCI bool `json:"no_ci,omitempty"`
}

// Trouble is what keeps a revert from getting through the remote. It is Reef's own
// word: the remote's text never decides it.
type Trouble string

const (
	TroubleDown     Trouble = "down"     // it gives no answer
	TroubleDiverged Trouble = "diverged" // its main holds commits that Reef doesn't have
	TroubleRefused  Trouble = "refused"  // it refuses the credential, or the push

	// It answers, and its CI doesn't let the revert's commit through.
	TroubleCIRed     Trouble = "ci-red"     // a required check failed
	TroubleCINone    Trouble = "ci-none"    // no required check has appeared
	TroubleCIRunning Trouble = "ci-running" // the checks take longer than they may
)

// Lease is a runner's hold on one round. The browser API shows
// the runner's name, the round and the times, never the id, the token id
// or the process.
type Lease struct {
	ID     string `json:"id"`     // runnerapi.LeasePrefix + 26 base32 chars
	Token  string `json:"token"`  // the runner token's id (runners.json), never the token
	Runner string `json:"runner"` // the token's name
	// Owner and Auth are the token's at the take: a subscription token's
	// lease is only ever on its owner's own request.
	Owner string `json:"owner,omitempty"`
	Auth  string `json:"auth,omitempty"`
	// Leases is the lease shape the take said its runner reads
	// (runnerapi.LeaseVersion, or 0), so a gate-fix round's job.json
	// has the shape the round before it had.
	Leases int `json:"leases,omitempty"`
	// Reef is the version of reef that the take said its runner is. It decides only
	// whether a brief names `reef check`, never what the gate does.
	Reef string `json:"reef,omitempty"`
	// Scope is the token's at the take: personal or pool.
	Scope     string    `json:"scope,omitempty"`
	Process   string    `json:"process"` // the runner process that took it
	Round     int       `json:"round"`   // the round it holds now; next-round moves it on
	TakenAt   time.Time `json:"taken_at"`
	SeenAt    time.Time `json:"seen_at"` // the last take or heartbeat, saved at most every 15 s
	ExpiresAt time.Time `json:"expires_at"`
	Deadline  time.Time `json:"deadline"` // the round's; zero once its end is saved
	// ContextFetched is when this round's context was first fetched; nil
	// before. A cut before it isn't counted.
	ContextFetched *time.Time `json:"context_fetched,omitempty"`
	// PrevBase is the request's base before the take (a rebase round
	// moves it): a take dropped uncounted puts it back.
	PrevBase string `json:"prev_base,omitempty"`
}

// LastCut is a lease a runner lost: who, which round, why, and whether it
// counted.
type LastCut struct {
	Runner  string    `json:"runner"`
	Round   int       `json:"round"`
	Cut     Cut       `json:"cut"`
	Counted bool      `json:"counted"`
	Started bool      `json:"started"` // false: taken but never started (uncounted)
	At      time.Time `json:"at"`
}

// Cut is why a round ended early: runnerapi's cuts (lease-lost, released,
// revoked), plus restart for a round with no lease that a Reef restart
// cut off (saved before leases).
type Cut string

const (
	CutLeaseLost Cut = "lease-lost"
	CutReleased  Cut = "released"
	CutRevoked   Cut = "revoked"
	CutRestart   Cut = "restart"
)

// Where is the server-verified place a request was made from.
// Instance and Unit come from the server (REEF_INSTANCE and the listener
// the request arrived on), never from the browser. Page, Element and File
// came from the browser and are cleaned: control characters stripped,
// length capped.
type Where struct {
	Instance string `json:"instance"`
	Unit     string `json:"unit"`
	Page     string `json:"page"`
	Element  string `json:"element,omitempty"`
	File     string `json:"file,omitempty"` // the screen file the element is in
	X        *int   `json:"x,omitempty"`    // point mode: where the click landed, in page pixels
	Y        *int   `json:"y,omitempty"`
	// The view, for rendering the page on the server and cropping around
	// the click: clamped (vw, vh 200..4000; sx, sy 0..100000; dpr 0.5..4),
	// query capped at 500 characters. The render URL is the unit listener's
	// own origin + Page + Query, never an origin the browser sent.
	Query string  `json:"query,omitempty"`
	VW    int     `json:"vw,omitempty"`
	VH    int     `json:"vh,omitempty"`
	SX    int     `json:"sx,omitempty"`
	SY    int     `json:"sy,omitempty"`
	DPR   float64 `json:"dpr,omitempty"`
}

// AttachmentKind says where an attachment came from.
type AttachmentKind string

const (
	Upload AttachmentKind = "upload" // added in the composer
	Crop   AttachmentKind = "crop"   // the point-mode screen crop
)

// Attachment is a file sent with a request. URL is on the cookieless path,
// served with Content-Disposition: attachment and nosniff.
type Attachment struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Mime string         `json:"mime"`
	Size int64          `json:"size"`
	Kind AttachmentKind `json:"kind"`
	URL  string         `json:"url"`
	// SHA256 is there on a file of an instance's request, so that the same one sent again is
	// known without reading it.
	SHA256 string `json:"sha256,omitempty"`
}

// RoundKind says what started a round.
type RoundKind string

const (
	RoundFirst   RoundKind = "first"   // the request itself
	RoundAnswers RoundKind = "answers" // after the person answered QUESTIONS.md
	RoundGate    RoundKind = "gate"    // after a gate failure
	RoundComment RoundKind = "comment" // after a comment from review
	RoundRebase  RoundKind = "rebase"  // a rebase at approval: by reef if clean, else the agent resolves the conflict
	RoundRevert  RoundKind = "revert"  // a revert request's only round, by reef: no agent runs
	RoundRestart RoundKind = "restart" // the round a restart cut off, run again
	RoundValues  RoundKind = "values"  // the values that a person set go into the change, by reef: no agent runs, and it costs nothing
)

// Round is one run of the agent, its ingest and its gate.
type Round struct {
	N     int       `json:"n"` // from 1
	Kind  RoundKind `json:"kind"`
	Agent string    `json:"agent"` // runner says, or "reef" for a round no agent ran (rebase, revert, values)
	Model string    `json:"model"` // runner says
	// Runner is the name of the runner token that took the round (Reef's
	// own record, from the token); "" for a round no runner ran.
	Runner    string     `json:"runner,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	CostUSD   float64    `json:"cost_usd"`
	Turns     int        `json:"turns"`
	Minutes   float64    `json:"minutes"`
	ExitCode  int        `json:"exit_code"`
	TimedOut  bool       `json:"timed_out"`
	// OverBudget: the round reached its budget. Saved with the round's end
	// so a restart before ingest still flags it.
	OverBudget bool `json:"over_budget,omitempty"`
	// Cut is why the round ended early (a counted cut keeps the round on
	// the record); "" for a round that ended.
	Cut Cut `json:"cut,omitempty"`
	// Lease is the id of the lease the round ran under, so a retried
	// upload finds its round after the lease ended. Never shown.
	Lease string `json:"lease,omitempty"`
	// TimedOutBy says who said the round timed out: "reef" (by its own
	// clock) or "runner" (runner says); "" when it didn't.
	TimedOutBy string `json:"timed_out_by,omitempty"`
	// UploadSHA256 is the hex SHA-256 of the accepted upload's body as it
	// came over the wire, and UploadToken the id of the token that sent it:
	// a retry from that token with the same body is answered accepted.
	UploadSHA256 string `json:"upload_sha256,omitempty"`
	UploadToken  string `json:"upload_token,omitempty"`
	// RunnerFailed is set when the round ended without a tree: its upload
	// was refused, or the runner reported that the agent failed.
	// The loop then sends the request to review on the last gated commit,
	// flagged runner-failed, or fails it.
	RunnerFailed string   `json:"runner_failed,omitempty"`
	Questions    []string `json:"questions"` // from QUESTIONS.md, one entry per question
	// QuestionsContained is set on a round whose questions the record quotes
	// and indents. A round without it is written as it always was.
	QuestionsContained bool `json:"questions_contained,omitempty"`
	// QuestionsBackground is what QUESTIONS.md says around its questions.
	QuestionsBackground string `json:"questions_background,omitempty"`
	// LeftOut are the files that Reef left out of the round because they hold nothing: the round only asks. They
	// are the first few, and LeftOutMore says how many more there were.
	LeftOut     []string `json:"left_out,omitempty"`
	LeftOutMore int      `json:"left_out_more,omitempty"`
	// Plan are the steps that the round proposes instead of a change, and PlanNote what the agent
	// wrote above them. PlanRefused is why a list that came wasn't taken: a failed check.
	Plan        []string      `json:"plan,omitempty"`
	PlanNote    string        `json:"plan_note,omitempty"`
	PlanRefused string        `json:"plan_refused,omitempty"`
	Final       *FinalMessage `json:"final,omitempty"`
	// Moves is what Reef can tell of whether the change since the base can move anything
	// (MovesOutput, MovesUnsure). "": it touches nothing that controls, or it is a revert.
	Moves  string     `json:"moves,omitempty"`
	Commit string     `json:"commit"` // the ingested commit on req/<id>
	Tree   string     `json:"tree"`   // its tree hash: approving merges only this tree
	Gate   []GateStep `json:"gate"`
	// Drawing is set once the round's checks passed and warned of a drawing: what became of
	// the warnings, and of the round of its own that they are worth. DrawingBack is there while
	// that round runs. It is never shown.
	Drawing     *Drawing     `json:"drawing,omitempty"`
	DrawingBack *DrawingBack `json:"drawing_back,omitempty"`
}

// Drawing says what became of the warnings about a drawing that the checks of a round gave.
type Drawing struct {
	State string `json:"state"`
	// Why is the reason of DrawingDropped.
	Why string `json:"why,omitempty"`
	// Also are the files that the round for the drawing changed and that are no drawing, for
	// DrawingTaken, or the screens that it deleted, for DrawingDeleted; More is how many aren't
	// named.
	Also []string `json:"also,omitempty"`
	More int      `json:"more,omitempty"`
	// Sent are the warnings that went back to the agent, Left those that didn't, by reason.
	Sent []DrawingWarning `json:"sent,omitempty"`
	Left []DrawingLeft    `json:"left,omitempty"`
	// Words is what the agent said at the end of a round that isn't shown (DrawingDropped):
	// its own word, about a tree that nobody sees.
	Words string `json:"words,omitempty"`
}

// DrawingLeft are the N warnings that one reason kept from the agent. Warnings lists the first.
type DrawingLeft struct {
	Why      string           `json:"why"`
	N        int              `json:"n"`
	Warnings []DrawingWarning `json:"warnings"`
}

// Drawing.State.
const (
	DrawingSent    = "sent"    // the next round is for them, and its end isn't decided
	DrawingTaken   = "taken"   // the next round was for them, and is shown
	DrawingDropped = "dropped" // the round for them isn't shown, and is off the record: this one is
	DrawingUnsent  = "unsent"  // no round was for them: Left says why
	// DrawingNoRunner is what an older Reef wrote for DrawingUnsent, without Left.
	DrawingNoRunner = "no-runner"
)

// DrawingLeft.Why.
const (
	LeftOld      = "old"       // main has it too, and there was no new one to go along with, or the request changed nothing near it
	LeftStock    = "stock"     // about a page that naut makes by itself
	LeftMany     = "many"      // over the number that goes back at once
	LeftNoRunner = "no-runner" // no runner was there to send it to
	LeftBudget   = "budget"    // too little of the request's budget was left
	LeftFlagged  = "flagged"   // the round ran out of time or budget, or its runner failed
	LeftOnce     = "once"      // there was a round for the drawing since a person last said something
)

// Drawing.Why.
const (
	DrawingFailed   = "failed"    // its checks failed
	DrawingMore     = "more"      // it left more warnings
	DrawingUnseen   = "unseen"    // less was looked at, so nobody can tell
	DrawingShort    = "short"     // it ran out of time or budget
	DrawingNoResult = "no-result" // its runner got no tree out of it
	DrawingReef     = "reef"      // Reef itself failed: its files, its tree or its checks
	DrawingDeleted  = "deleted"   // it deleted a file that draws
	DrawingCut      = "cut"       // its lease or a restart ended it
	DrawingNothing  = "nothing"   // it changed nothing
	DrawingUndone   = "undone"    // it took the whole change back
	DrawingAsked    = "asked"     // it only asked questions
)

// DrawingBack is what a round for the drawing needs, and what the request goes back to
// without it.
type DrawingBack struct {
	Flags    []Flag           `json:"flags"` // the request's, before that round
	Warnings []DrawingWarning `json:"warnings"`
}

// DrawingWarning is one warning about a drawing.
type DrawingWarning struct {
	Unit    string       `json:"unit"`
	Step    GateStepName `json:"step"`
	ID      string       `json:"id"`
	File    string       `json:"file,omitempty"`
	Message string       `json:"message"`
	// Old is set when main has it too: the request didn't bring it.
	Old bool `json:"old,omitempty"`
}

// FinalMessage is the agent's last message in the fixed shape
// It is the agent's word, shown as such; the card's flags are computed by
// Reef from the diff.
type FinalMessage struct {
	Summary      string   `json:"summary"`
	Assumptions  []string `json:"assumptions"`
	Overrides    []string `json:"overrides"`
	UnitsChanged []string `json:"units_changed"`
	// Moves are the answers to the cases that anything that moves must have one for;
	// NothingMoves is why the agent says that nothing does, NothingNoWhy that it says so
	// without a reason, and MovesOther what it wrote there in another shape. Left out when empty: a record from before has the same bytes.
	Moves        []MoveAnswer `json:"moves,omitempty"`
	NothingMoves string       `json:"nothing_moves,omitempty"`
	NothingNoWhy bool         `json:"nothing_moves_no_reason,omitempty"`
	MovesOther   []string     `json:"moves_other,omitempty"`
	// Sources are the agent's lines on where the values of the change came from, as it wrote them. nil, and left
	// out, for a round from before agents were asked. SourcesCut: there were more.
	Sources    []string `json:"sources,omitzero"`
	SourcesCut bool     `json:"sources_cut,omitempty"`
}

// Round.Moves.
const (
	MovesOutput = "output" // control changed, in a unit with an output before or after
	MovesUnsure = "unsure" // control changed, and no output is declared: nobody can tell
)

// MoveAnswer is what the agent says happens in one case, and where it has that from. An empty
// How, only in what a person is shown, is a case without an answer.
type MoveAnswer struct {
	Case   string `json:"case"`
	How    string `json:"how,omitempty"`
	Answer string `json:"answer,omitempty"`
}

// MoveAnswer.Case and How, as the brief has them and the agent writes them.
const (
	MoveSignalLost  = "signal lost"
	MovePowerBack   = "power back"
	MoveLimitByHand = "limit by hand"
	MoveMoreDemand  = "more demand"
	MoveTwoAtOnce   = "two at once"

	MoveAsked   = "asked"
	MoveSaid    = "said"
	MoveAssumed = "assumed"
)

// GateStepName names a step of the gate.
type GateStepName string

const (
	StepCheck     GateStepName = "check"      // naut check
	StepTest      GateStepName = "test"       // naut test
	StepHMIBuild  GateStepName = "hmi-build"  // naut hmi build
	StepScreens   GateStepName = "screens"    // the screens, opened in a browser
	StepReefCheck GateStepName = "reef-check" // the system rules; Unit is ""
)

// GateStep is one step's result: {unit, step, ok, diagnostics[]}.
type GateStep struct {
	Unit        string       `json:"unit"`
	Step        GateStepName `json:"step"`
	OK          bool         `json:"ok"`
	ReqIDs      []string     `json:"req_ids"` // the requirement IDs the step's tests cite
	Diagnostics []Diagnostic `json:"diagnostics"`
	// Finished is set on a failed step whose run came to its own end, gave a whole
	// answer, and has every error of it among the diagnostics.
	Finished bool `json:"finished,omitempty"`
	// Naut is set on a failed step: the Nautilus commit that the gate's naut was built
	// from, as the binary says it and as it was when the step ran. "" when it doesn't
	// say, had changes of its own, or was another file at the end of the run.
	Naut string `json:"naut,omitempty"`
}

// DiagSeverity is a diagnostic's severity.
type DiagSeverity string

const (
	SevError   DiagSeverity = "error"
	SevWarning DiagSeverity = "warning"
	SevInfo    DiagSeverity = "info"
)

// Diagnostic is one finding of a gate step.
type Diagnostic struct {
	Severity DiagSeverity `json:"severity"`
	ID       string       `json:"id,omitempty"`
	File     string       `json:"file,omitempty"`
	Line     int          `json:"line,omitempty"`
	Message  string       `json:"message"`
	ReqID    string       `json:"req_id,omitempty"`
	// Stock is set when it is about a page that naut makes by itself, which no file of the
	// unit draws.
	Stock bool `json:"stock,omitempty"`
	// Link is set on a warning about a link whose owner lacks what is read, or has it as another type.
	Link *LinkPair `json:"link,omitempty"`
}

// LinkPair is a link between two units: Reader reads tags of Owner.
type LinkPair struct {
	Reader string `json:"reader"`
	Owner  string `json:"owner"`
}

// Answer is the person's answer to one of the agent's questions.
type Answer struct {
	Round int    `json:"round"` // the round that asked
	Q     string `json:"q"`
	A     string `json:"a"`
	// By is who answered; "" on an answer from before it, which no
	// personal runner carries.
	By string `json:"by,omitempty"`
	// Via is the personal access token whose agent answered for By.
	Via string `json:"via,omitempty"`
	// Contained is the round's QuestionsContained: the round can be dropped, and the record quotes Q for good.
	Contained bool `json:"contained,omitempty"`
}

// SetValue is a value of a unit's files that a person set.
type SetValue struct {
	Unit  string    `json:"unit"`
	ID    string    `json:"id"`    // within the unit: unitvalue.Value.ID
	Value string    `json:"value"` // as it is written in the file
	By    string    `json:"by"`
	At    time.Time `json:"at"`
	Was   ValueWas  `json:"was"`
	// Over is another value of a person's that the change's newest commit had when they set this one. So what the
	// files say is theirs when it is Value or Over, and the agent's when it is neither that nor Was.Value.
	Over string `json:"over,omitempty"`
	// Back: they took their value back once a commit had it. Value is then what the files said before, and it goes off
	// the list when a commit has that.
	Back bool `json:"back,omitempty"`
}

// ValueWas is what the files said of a value when a person set it; Value, before the first one of theirs. With another type, unit, limit or tag the
// number would mean something that they never saw.
type ValueWas struct {
	Value string   `json:"value"`
	Type  string   `json:"type"`           // unitvalue.Type
	Unit  string   `json:"unit,omitempty"` // of measurement
	Min   *float64 `json:"min,omitempty"`  // of a setpoint's init, as Max
	Max   *float64 `json:"max,omitempty"`
	Tag   string   `json:"tag,omitempty"` // that an alarm watches
}

// Comment is a review comment that started another round.
type Comment struct {
	Round int       `json:"round"` // the round it was made on
	By    string    `json:"by"`
	Via   string    `json:"via,omitempty"` // the personal access token whose agent commented for By
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
}

// FlagKind names a card flag. Flags are computed by Reef from the
// diff and the run; the few a runner reports carry Source "runner".
type FlagKind string

const (
	FlagUnnamedUnit    FlagKind = "unnamed-unit"  // a unit changed that the request didn't name
	FlagUnitRemoved    FlagKind = "unit-removed"  // the change takes a unit away: one flag for each
	FlagTestsChanged   FlagKind = "tests-changed" // a test was deleted or changed
	FlagProtected      FlagKind = "protected-path"
	FlagInterlock      FlagKind = "interlock"   // an interlock or alarm file changed
	FlagSystem         FlagKind = "system-yaml" // system.yaml changed
	FlagTimedOut       FlagKind = "timed-out"
	FlagOverBudget     FlagKind = "over-budget"
	FlagGateFailed     FlagKind = "gate-failed"     // still failing after the last round
	FlagRefusedChange  FlagKind = "refused"         // ingest refused a path (symlink, .git, size)
	FlagNoChange       FlagKind = "no-change"       // the request's commit changes nothing against its base: it can't be approved
	FlagUnshown        FlagKind = "unshown"         // a diff cut at its size limit, or binary where text belongs: read the files
	FlagKeyShaped      FlagKind = "key-shaped"      // a changed file holds a string shaped like a key or token
	FlagCaseCollision  FlagKind = "case-collision"  // the change touches paths that a Mac or Windows disk takes for one
	FlagSkipped        FlagKind = "skipped"         // ingest left out a built binary (known tool output is left out silently)
	FlagRebaseMoved    FlagKind = "rebase-moved"    // the rebase onto main changed what the reviewer saw: look again
	FlagScreensUnseen  FlagKind = "screens-unseen"  // the checks after the rebase say something of the screens that the reviewer wasn't told: look again
	FlagCIFailed       FlagKind = "ci-failed"       // the remote's CI failed, or never answered
	FlagRemoteRefused  FlagKind = "remote-refused"  // the remote refused the push or the credential
	FlagRemoteDiverged FlagKind = "remote-diverged" // the remote's main holds commits Reef's doesn't
	FlagRemoteStopped  FlagKind = "remote-stopped"  // no CI there: a person ended the wait, or its main couldn't be read for too long
	FlagUnchecked      FlagKind = "no-server-check" // staged while the git server had CI, and went on without it
	FlagKeepsValues    FlagKind = "keeps-values"    // a unit keeps more over a restart from here on, and which tags. Info, no warning
	FlagLinksCut       FlagKind = "links-cut"       // a revert breaks a link between units: the approval accepts it
	FlagLinksBroken    FlagKind = "links-broken"    // a link between units was broken before this revert, and still is
	FlagLinksOff       FlagKind = "links-off"       // the change brings or changes a link, and as Reef runs no link gives a value
	FlagValuesOut      FlagKind = "values-out"      // a round for a person's values ended without a change: the card shows the commit before it
	FlagRunnerFailed   FlagKind = "runner-failed"   // the latest round ended without a tree; the card shows the last gated commit
)

// Severity is how loudly the card shows a flag.
type Severity string

const (
	Red   Severity = "red"
	Amber Severity = "amber"
	Info  Severity = "info"
)

// Flag is one card flag.
type Flag struct {
	Kind     FlagKind `json:"kind"`
	Severity Severity `json:"severity"`
	Detail   string   `json:"detail"`
	Paths    []string `json:"paths,omitempty"`
	// Source is who says so: "" for Reef, SourceRunner for a runner's
	// report (timed out, over budget), shown as "runner says".
	Source string `json:"source,omitempty"`
}

// SourceRunner marks a flag a runner reported.
const SourceRunner = "runner"

// DecisionKind is what the person decided.
type DecisionKind string

const (
	Approve DecisionKind = "approve"
	Reject  DecisionKind = "reject"
)

// Decision is the person's decision. An approval names the round, commit and
// tree the reviewer saw; the builder merges only that tree.
type Decision struct {
	Kind   DecisionKind `json:"kind"`
	By     string       `json:"by"`
	At     time.Time    `json:"at"`
	Round  int          `json:"round"`
	Commit string       `json:"commit,omitempty"`
	Tree   string       `json:"tree,omitempty"`
	Reason string       `json:"reason,omitempty"` // a rejection's reason
	// Withdrawn is set on a rejection that ended a request on its way to main: where it
	// was, and who had approved it. The text is Reef's: "while round 2 was being checked".
	Withdrawn string `json:"withdrawn,omitempty"`
	// Values are those that a person set and that the approved commit has.
	Values []SetValue `json:"values,omitempty"`
	// Overrode is set on the approval of a revert whose checks failed: what the person
	// saw and took upon themselves.
	Overrode *Overrode `json:"overrode,omitempty"`
	// ApplyNow is set on the approval of a revert that goes onto the plant before the
	// remote has it. Whatever clears the approval clears this with it.
	ApplyNow *ApplyNow `json:"apply_now,omitempty"`
	// ByHand is set on the approval of a revert that ends the way of a change to the instances: the newest commit
	// of somebody's own above that change, which goes out with the revert. "": the card showed none.
	ByHand string `json:"by_hand,omitempty"`
	// Holds are what people held at other instances when this was approved, as the card showed it. The change ends them.
	Holds []rollout.KnownHold `json:"holds,omitempty"`
}

// ApplyNow is a person's word that a revert goes onto the plant first and to the remote
// after it. It goes into the merge with the decision, so it holds no text of the remote's.
type ApplyNow struct {
	By  string    `json:"by"`
	At  time.Time `json:"at"`
	Why Trouble   `json:"why,omitempty"` // what kept the revert waiting at the click, "" when nothing was tried yet
	// Along are the other requests on main that some unit didn't run, newest first: they
	// reach the plant with this one.
	Along []string `json:"along,omitempty"`
	// Starts are the units that didn't run, when nobody knew what they ran last. They start
	// with everything on main, as it was at Main; Along is only what other units lacked then.
	Starts []string `json:"starts,omitempty"`
	Main   string   `json:"main,omitempty"`
	// AppliedAt is when the units had their result (Request.Apply). From then on only the
	// push is owed, and nothing applies again unless Again says so.
	AppliedAt *time.Time `json:"applied_at,omitempty"`
	// Again is where Request.Again was before every change had it. It is only read.
	Again *Again `json:"again,omitempty"`
}

// Again is a person's word that a merge which some unit didn't take goes there once more.
type Again struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// Overrode names one result of the gate exactly, and what failed in it.
type Overrode struct {
	Hash   string       `json:"hash"` // Round.GateHash
	Failed []FailedStep `json:"failed"`
}

// FailedStep is a step that failed, and how many errors it has.
type FailedStep struct {
	Unit   string       `json:"unit"`
	Step   GateStepName `json:"step"`
	Errors int          `json:"errors"`
}
