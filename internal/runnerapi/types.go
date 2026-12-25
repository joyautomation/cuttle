package runnerapi

import "time"

// Budget is a runner's day in API-key mode, the shape the old
// instance budget had. Runner says: Cuttle shows it and never leases to a
// runner that says Exhausted. Subscription mode sends none.
type Budget struct {
	Day          string  `json:"day"` // UTC, 2006-01-02
	CapUSD       float64 `json:"cap_usd"`
	SpentUSD     float64 `json:"spent_usd"`
	RemainingUSD float64 `json:"remaining_usd"`
	ResetsAt     string  `json:"resets_at"` // RFC 3339, 00:00 UTC
	Exhausted    bool    `json:"exhausted"`
	Error        string  `json:"error,omitempty"`
}

// Runner is what a runner says about itself, in every take. Every string
// but Auth follows ValidLabel or ValidVersion.
type Runner struct {
	Version      string `json:"version"` // the cuttle binary's
	Agent        string `json:"agent"`
	AgentVersion string `json:"agent_version"`
	Auth         Auth   `json:"auth"` // must be the token's
	Model        string `json:"model"`
	NautVersion  string `json:"naut_version"` // must be Cuttle's, or 409 version_mismatch
	// Kernel is the release of the guest's kernel, sent only by a runner in
	// a declared guest: an old kernel is the usual way out of a sandbox. A
	// Cuttle from before this field refuses a take that has it.
	Kernel string  `json:"kernel,omitempty"`
	Budget *Budget `json:"budget,omitempty"`
}

// TakeBody is POST take's body.
type TakeBody struct {
	// WaitS is the long poll's wait in seconds, 0 to WaitMax; nil means
	// WaitDefault.
	WaitS *int `json:"wait_s,omitempty"`
	// Process is 32 lowercase hex characters (128 random bits), new each
	// time the runner starts.
	Process string `json:"process"`
	Runner  Runner `json:"runner"`
	// Leases is the lease shape the runner reads: LeaseVersion, or 0
	// (omitted) for a runner from before it, which gets the old shape.
	Leases int `json:"leases,omitempty"`
}

// Wait is the poll's wait, with the default applied.
func (b TakeBody) Wait() time.Duration {
	if b.WaitS == nil {
		return WaitDefault * time.Second
	}
	return time.Duration(*b.WaitS) * time.Second
}

// Limits are the upload caps, sent with each lease so the packer
// knows them. Cuttle enforces its own copy.
type Limits struct {
	FileBytes      int64 `json:"file_bytes"`
	Entries        int   `json:"entries"`
	TreeBytes      int64 `json:"tree_bytes"`
	StreamBytes    int64 `json:"stream_bytes"`
	Depth          int   `json:"depth"`
	PathBytes      int   `json:"path_bytes"`
	ComponentBytes int   `json:"component_bytes"`
	ResultBytes    int   `json:"result_bytes"`
	Unsent         int   `json:"unsent"`
}

// DefaultLimits are the upload caps.
func DefaultLimits() Limits {
	return Limits{
		FileBytes: FileMax, Entries: EntriesMax, TreeBytes: TreeBytesMax, StreamBytes: StreamMax,
		Depth: DepthMax, PathBytes: PathMax, ComponentBytes: ComponentMax, ResultBytes: ResultMax,
		Unsent: UnsentMax,
	}
}

// Lease is take's 200 answer.
type Lease struct {
	Lease         string    `json:"lease"`   // LeasePrefix + 26 base32 chars
	Request       string    `json:"request"` // r-20261212-0001
	Round         int       `json:"round"`
	Kind          string    `json:"kind"` // Kind*
	TimeoutS      int       `json:"timeout_s"`
	ExpiresAt     time.Time `json:"expires_at"`
	Deadline      time.Time `json:"deadline"`
	HeartbeatS    int       `json:"heartbeat_s"`
	BudgetLeftUSD float64   `json:"budget_left_usd"` // the request's cap less its reported spend
	NautVersion   string    `json:"naut_version"`
	Limits        Limits    `json:"limits"`
	// By is who made the request, and Owner the runner token's owner,
	// sent only on a subscription token's lease, where By == Owner, or
	// PickedBy == Owner for a request the owner picked up; the runner checks it again before any agent starts
	// (a consistency check: all come from Cuttle). An API-key lease has
	// neither, so a runner from before them still reads its job.json.
	By    string `json:"by,omitempty"`
	Owner string `json:"owner,omitempty"`
	// Scope and PickedBy are sent on a subscription lease only, and only
	// to a take whose leases is LeaseVersion.
	// Scope is the token's, always personal there. PickedBy is the
	// person who picked the request up: the token's owner when By isn't.
	Scope    Scope  `json:"scope,omitempty"`
	PickedBy string `json:"picked_by,omitempty"`
}

// Job is job.json, the first entry of a round's context tar: the take's
// answer for that round again, plus the SHA-256 of brief.md (hex). For a
// next-round round, Round, Kind and Deadline are the new round's.
type Job struct {
	Lease
	BriefSHA256 string `json:"brief_sha256"`
}

// HeartbeatBody is POST heartbeat's body.
type HeartbeatBody struct {
	Round  int     `json:"round"`
	Phase  Phase   `json:"phase"`
	Budget *Budget `json:"budget,omitempty"`
}

// HeartbeatAnswer is heartbeat's 200 answer.
type HeartbeatAnswer struct {
	ExpiresAt time.Time `json:"expires_at"`
	Deadline  time.Time `json:"deadline"`
	Round     int       `json:"round"` // after next-round, the new round
	Status    Status    `json:"status"`
}

// ReleaseBody is POST release's body. Started is runner says: false means
// the agent never started, so the cut isn't counted.
type ReleaseBody struct {
	Round   int    `json:"round"`
	Started bool   `json:"started"`
	Reason  string `json:"reason"` // at most ReleaseReasonMax characters
}

// Event is one of the agent's events; POST events takes a JSON array of
// them.
type Event struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"` // Event*
	Text string    `json:"text"`
}

// Unsent is a file the runner didn't put in the archive.
type Unsent struct {
	Path string `json:"path"` // relative to the tree, /-separated
	Why  Why    `json:"why"`
}

// Result is result.json, the upload's first entry. Everything in it is
// runner says.
type Result struct {
	Agent        string   `json:"agent"`
	AgentVersion string   `json:"agent_version"`
	Model        string   `json:"model"`
	Auth         Auth     `json:"auth"` // must be the token's
	ExitCode     int      `json:"exit_code"`
	Turns        int      `json:"turns"`
	CostUSD      float64  `json:"cost_usd"` // clamped to CostUSDMax by Cuttle
	TimedOut     bool     `json:"timed_out"`
	OverBudget   bool     `json:"over_budget"`
	Error        string   `json:"error"` // set when the agent couldn't run to an end
	Final        string   `json:"final"`
	Files        int      `json:"files"` // regular files under tree/
	Bytes        int64    `json:"bytes"` // their total size
	Unsent       []Unsent `json:"unsent"`
	Notes        []string `json:"notes"`
}

// Cost is CostUSD clamped to CostUSDMax, as Cuttle records it.
func (r Result) Cost() float64 {
	if r.CostUSD > CostUSDMax {
		return CostUSDMax
	}
	return r.CostUSD
}

// UploadAnswer is upload's 200 answer: Status is UploadAccepted.
type UploadAnswer struct {
	Status string `json:"status"`
}
