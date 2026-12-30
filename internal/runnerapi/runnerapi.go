// Package runnerapi is the wire contract between Cuttle and `cuttle runner`:
// the routes, the bodies of take, heartbeat,
// release and events, job.json, result.json, the answer enums, the error
// codes, the reason-to-cut table, and every time and size limit.
//
// It imports nothing from cuttle (the standard library only), so both the
// server (the builder and the front) and internal/runner may import it.
// The fixtures in testdata/ are the contract between the two ends; a test
// round-trips each one.
//
// JSON names are snake_case. Times are RFC 3339 in UTC. Money is a float
// in US dollars, except an event's cost text, which is integer
// micro-dollars (as before leases).
package runnerapi

import (
	"fmt"
	"time"
)

// Routes, all under Prefix, on the runners' own listener or on a front on
// loopback that has none, never on a unit's port, each with
// `Authorization: Bearer <runner token>`. The Pattern* values are
// net/http ServeMux patterns; the *Path functions build a client's URL path.
const (
	Prefix = "/_cuttle/runner/v1/"

	PatternTake      = "POST " + Prefix + "take"
	PatternHeartbeat = "POST " + Prefix + "leases/{lease}/heartbeat"
	PatternRelease   = "POST " + Prefix + "leases/{lease}/release"
	PatternContext   = "GET " + Prefix + "leases/{lease}/rounds/{n}/context"
	PatternEvents    = "POST " + Prefix + "leases/{lease}/rounds/{n}/events"
	PatternUpload    = "PUT " + Prefix + "leases/{lease}/rounds/{n}/upload"
)

// TakePath is the take route's path.
func TakePath() string { return Prefix + "take" }

// HeartbeatPath is the heartbeat route's path for a lease.
func HeartbeatPath(lease string) string { return Prefix + "leases/" + lease + "/heartbeat" }

// ReleasePath is the release route's path for a lease.
func ReleasePath(lease string) string { return Prefix + "leases/" + lease + "/release" }

// ContextPath is the context route's path for round n of a lease.
func ContextPath(lease string, n int) string { return roundPath(lease, n) + "/context" }

// EventsPath is the events route's path for round n of a lease.
func EventsPath(lease string, n int) string { return roundPath(lease, n) + "/events" }

// UploadPath is the upload route's path for round n of a lease.
func UploadPath(lease string, n int) string { return roundPath(lease, n) + "/upload" }

func roundPath(lease string, n int) string {
	return fmt.Sprintf("%sleases/%s/rounds/%d", Prefix, lease, n)
}

// Content types.
const (
	ContentJSON  = "application/json"
	ContentTar   = "application/x-tar" // context answers and upload bodies
	EncodingGzip = "gzip"              // the only Content-Encoding an upload may carry
)

// Identifier shapes.
const (
	// TokenPrefix starts every runner token: "cuttle_rt_" and 43 characters
	// of base64url (32 random bytes, no padding).
	TokenPrefix = "cuttle_rt_"
	// LeasePrefix starts every lease id: "l-" and 26 lowercase base32
	// characters (128 random bits, no padding).
	LeasePrefix = "l-"
)

// Times. Serve may shorten them in tests only.
const (
	HeartbeatEvery = 15 * time.Second // the runner's heartbeat interval
	LeaseTTL       = 60 * time.Second // a lease expires this long after its last heartbeat; the take counts as one
	DeadlineSlack  = 5 * time.Minute  // a round's deadline is its timeout plus this, for the context fetch and the upload
	SweepEvery     = 5 * time.Second  // the builder sweeps leases this often, and at the earliest expiry
	SeenEvery      = 15 * time.Second // the lease's seen_at is saved at most this often

	WaitDefault = 25              // take's wait_s when the body leaves it out
	WaitMax     = 50              // take's largest wait_s
	AnswerSlack = 5 * time.Second // Cuttle answers a take within wait_s plus this

	// SupersedeAfter: a take from another process of the same token
	// supersedes a lease with no heartbeat for this long; inside it, the
	// take is refused with token_in_use.
	SupersedeAfter = 30 * time.Second

	EventSkew = 5 * time.Minute // an event's at further than this from Cuttle's clock is replaced by the receive time

	// TimedOutSlack: Cuttle flags a round timed out by its own clock when
	// the upload is accepted more than timeout plus this after the round's
	// first context fetch.
	TimedOutSlack = time.Minute

	// UploadIdle: Cuttle ends the read of an upload that sends no byte for
	// this long, so the runner's next try isn't refused as a second one.
	UploadIdle = 60 * time.Second

	// TwoProgramsWithin: a take from another process of a token heard this
	// recently means two programs use the token, or its runner restarted.
	TwoProgramsWithin = 60 * time.Second

	RetryMin  = time.Second      // the runner's network-error backoff starts here
	RetryMax  = 15 * time.Second // and doubles up to this
	KillGrace = 10 * time.Second // SIGTERM, then SIGKILL after this
)

// Cut counts: the request fails at the CountedCutsMax-th counted
// cut, or the UncountedCutsMax-th uncounted one, since its last accepted
// upload.
const (
	CountedCutsMax   = 3
	UncountedCutsMax = 5
	// UndoneTakesMax: a take whose answer the runner never got is undone
	// and counts as no cut, up to this many times since the request's last
	// accepted upload. Any more are uncounted cuts, so a runner that only
	// takes can't hold the queue for ever.
	UndoneTakesMax = 3
)

// MinLeaseMicro: Cuttle doesn't lease a request with less than this left
// of its cap ($0.50, as budget.MinRoundMicro, the runner's own floor).
const MinLeaseMicro = 500_000

// Body and field limits.
const (
	BodyMax          = 16 << 10  // take, heartbeat and release bodies
	ResultMax        = 256 << 10 // result.json
	EventsBodyMax    = 256 << 10 // one events call
	EventsCallMax    = 200       // events in one call
	EventsRoundMax   = 5000      // events in one round; then one note says how many were dropped
	EventTextMax     = 4 << 10   // an event's text is cut to this, at a rune boundary
	CostMicroMax     = 1_000_000_000
	LabelMax         = 64
	ReleaseReasonMax = 200 // characters
	ErrorMax         = 500 // characters, result.json's error
	FinalMax         = 64 << 10
	NotesMax         = 100
	NoteMax          = 800 // bytes
	CostUSDMax       = 1000.0
	TurnsMax         = 100_000
	ExitCodeMin      = -255
	ExitCodeMax      = 255
	BudgetErrorMax   = 500 // characters, a runner's budget.error
)

// Upload caps, the same numbers as ingest's (the gitws defaults).
const (
	FileMax      = 8 << 20   // a file over this is not written; its path is refused
	EntriesMax   = 20_000    // more is 413 too_large
	TreeBytesMax = 256 << 20 // file bytes; more is 413 too_large
	StreamMax    = 320 << 20 // the decoded stream, and the body on the wire
	DepthMax     = 32        // a deeper path is refused like any refused path
	PathMax      = 1024      // bytes
	ComponentMax = 255       // bytes
	UnsentMax    = 1000      // more refuses the upload
	FreeSpaceMin = 2 << 30   // Cuttle answers 507 no_space below this
	RefusedShown = 50        // the card lists this many refused paths, then a count
)

// Auth is a token's login mode, set when it is issued.
type Auth string

const (
	AuthAPIKey       Auth = "api-key"
	AuthSubscription Auth = "subscription" // option 2: the owner's setup-token; personal only
)

// Valid reports whether a is a known mode.
func (a Auth) Valid() bool { return a == AuthAPIKey || a == AuthSubscription }

// Scope is a token's class, set when it is issued.
type Scope string

const (
	// ScopePersonal works its owner's requests, plus a shared request
	// its owner picked up. Either login mode.
	ScopePersonal Scope = "personal"
	// ScopePool works anyone's requests that it may take. API-key only:
	// a subscription is never a pool runner: it works only its owner's requests.
	ScopePool Scope = "pool"
)

// Valid reports whether s is a known scope.
func (s Scope) Valid() bool { return s == ScopePersonal || s == ScopePool }

// ScopeOf is a token's scope: its own, or for a token issued before
// scopes, the one its login mode had (api-key: pool; subscription:
// personal), so no such token changes what it takes. "" for a scope that
// isn't allowed with auth, pool with subscription above all.
func ScopeOf(s Scope, a Auth) Scope {
	if s == "" {
		switch a {
		case AuthAPIKey:
			return ScopePool
		case AuthSubscription:
			return ScopePersonal
		}
		return ""
	}
	if !s.Valid() || !a.Valid() || s == ScopePool && a != AuthAPIKey {
		return ""
	}
	return s
}

// LeaseVersion is the lease shape a runner reads, sent as the take's
// leases. 2 adds scope and picked_by to a subscription lease: a runner that reads job.json strictly and sends no
// leases gets neither, and no picked-up request.
const LeaseVersion = 2

// CheckFile is the file beside context.md that `cuttle check` goes by in the agent's sandbox
// (system.Given), and CheckEnv the variable that says where it is. Every round sets the
// variable; the file is there only when the brief names the command.
const (
	CheckFile = "check.json"
	CheckEnv  = "CUTTLE_CHECK"
)

// Phase is what a runner is doing, in its heartbeat.
type Phase string

const (
	PhaseFetching  Phase = "fetching"
	PhaseRunning   Phase = "running"
	PhaseUploading Phase = "uploading"
	PhaseWaiting   Phase = "waiting"
)

// Valid reports whether p is a known phase.
func (p Phase) Valid() bool {
	switch p {
	case PhaseFetching, PhaseRunning, PhaseUploading, PhaseWaiting:
		return true
	}
	return false
}

// Status is a heartbeat's answer: what the runner does next.
type Status string

const (
	StatusWorking   Status = "working"    // carry on
	StatusGating    Status = "gating"     // the upload is in and the gate runs; keep heartbeating
	StatusNextRound Status = "next-round" // the gate failed: round n+1 (kind gate) is ready on this lease; fetch its context
	StatusEnded     Status = "ended"      // the lease is over: take again
)

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	switch s {
	case StatusWorking, StatusGating, StatusNextRound, StatusEnded:
		return true
	}
	return false
}

// Round kinds, as the store names them (store.RoundKind). A runner sees
// every kind but revert, which no agent runs.
const (
	KindFirst   = "first"
	KindAnswers = "answers"
	KindGate    = "gate"
	KindComment = "comment"
	KindRebase  = "rebase"
	KindRestart = "restart"
)

// Reason is why a lease ended, in a 409 lease_lost.
type Reason string

const (
	ReasonLapsed     Reason = "lapsed"     // no heartbeat for LeaseTTL
	ReasonDeadline   Reason = "deadline"   // the round passed its deadline
	ReasonReleased   Reason = "released"   // the runner released it
	ReasonSuperseded Reason = "superseded" // a take from the token's next process
	ReasonRevoked    Reason = "revoked"    // the token was revoked
)

// Cut is what a round's record says ended it early, for a round a
// runner held. The store has one more value, "restart", for a round with
// no lease (saved before leases) that a Cuttle restart cut off; no
// lease ends with it, so it isn't in this table.
type Cut string

const (
	CutLeaseLost Cut = "lease-lost"
	CutReleased  Cut = "released"
	CutRevoked   Cut = "revoked"
)

// cuts is the reason-to-cut table.
var cuts = map[Reason]Cut{
	ReasonLapsed:     CutLeaseLost,
	ReasonDeadline:   CutLeaseLost,
	ReasonReleased:   CutReleased,
	ReasonSuperseded: CutReleased,
	ReasonRevoked:    CutRevoked,
}

// Reasons lists every Reason, in the table's order.
var Reasons = []Reason{ReasonLapsed, ReasonDeadline, ReasonReleased, ReasonSuperseded, ReasonRevoked}

// CutFor maps the reason a lease ended to the round's cut. ok is false for
// an unknown reason.
func CutFor(r Reason) (c Cut, ok bool) {
	c, ok = cuts[r]
	return c, ok
}

// Why says why a runner didn't send a file (result.json's unsent).
type Why string

const (
	WhySymlink    Why = "symlink"
	WhyHardlink   Why = "hardlink"
	WhyDevice     Why = "device"
	WhyFIFO       Why = "fifo"
	WhySocket     Why = "socket"
	WhyUnreadable Why = "unreadable"
	WhyOther      Why = "other"
	// WhyKeyShaped: the file holds a setup-token's prefix (sk-ant-oat01-);
	// a runner in subscription mode never sends such a file.
	WhyKeyShaped Why = "key-shaped"
)

// Valid reports whether w is a known reason.
func (w Why) Valid() bool {
	switch w {
	case WhySymlink, WhyHardlink, WhyDevice, WhyFIFO, WhySocket, WhyUnreadable, WhyOther, WhyKeyShaped:
		return true
	}
	return false
}

// Event kinds.
const (
	EventTool = "tool"
	EventText = "text"
	EventCost = "cost" // text: the round's running total, integer micro-dollars, 0 to CostMicroMax
	EventNote = "note"
)

// UploadAccepted is the status of a 200 upload answer.
const UploadAccepted = "accepted"
