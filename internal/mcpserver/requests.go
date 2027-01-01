package mcpserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// Pages of list_requests.
const (
	defaultRequests = 20
	maxListed       = 50
)

type listArgs struct {
	Limit  int    `json:"limit,omitempty" jsonschema:"how many requests, 1 to 50; 20 if left out"`
	Cursor string `json:"cursor,omitempty" jsonschema:"next_cursor of the page before"`
}

type listView struct {
	Requests   []requestRow `json:"requests"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

type requestRow struct {
	ID        string      `json:"id"`
	Title     *words      `json:"title,omitempty"`
	State     store.State `json:"state"`
	Round     int         `json:"round"`
	Unit      string      `json:"unit,omitempty"`
	By        string      `json:"by"`
	Via       string      `json:"via_agent,omitempty"`
	FiledOn   string      `json:"filed_on,omitempty"` // store.Request.FromInstance
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
	Flags     int         `json:"flags"`
	Waiting   string      `json:"waiting,omitempty"`
	// NotConfirmed are units of the change that another instance runs.
	NotConfirmed []contract.Elsewhere `json:"not_confirmed,omitempty"`
}

type requestArgs struct {
	ID string `json:"id" jsonschema:"the request's id"`
}

// requestView is get_request's answer: the card in words. Left out of
// api.Detail, on purpose: attachments and their URLs (a URL is itself the
// right to read the file), twins, the lease, refs, costs, and who the
// runner says it is. What is new in a Detail is left out until it is added
// here.
type requestView struct {
	ID          string      `json:"id"`
	State       store.State `json:"state"`
	Round       int         `json:"round"`
	Unit        string      `json:"unit,omitempty"`
	Page        string      `json:"page,omitempty"`
	By          string      `json:"by"`
	Via         string      `json:"via_agent,omitempty"`
	FiledOn     string      `json:"filed_on,omitempty"`
	PlanFiledOn string      `json:"plan_filed_on,omitempty"` // api.Detail.PlanFrom
	PickedBy    string      `json:"picked_by,omitempty"`
	Personal    bool        `json:"personal,omitempty"`
	CreatedAt   time.Time   `json:"created_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
	Commit      string      `json:"commit,omitempty"`
	Merge       string      `json:"merge_commit,omitempty"`
	RevertOf    string      `json:"revert_of,omitempty"` // can have several ids, with a space between
	Reverts     []string    `json:"reverts,omitempty"`   // the same, newest first
	Attachments int         `json:"attachments"`
	Waiting     *words      `json:"waiting,omitempty"`
	RemotePhase string      `json:"remote_phase,omitempty"`
	Applied     *bool       `json:"applied,omitempty"`
	// StartsFresh are units, SavedValues what that means.
	StartsFresh []string `json:"starts_from_initial_values,omitempty"`
	SavedValues string   `json:"saved_values,omitempty"`
	// OldUnsure are units that were started with what was saved before, which can be an earlier unit's.
	OldUnsure []string `json:"may_run_with_values_of_a_deleted_unit,omitempty"`
	// NotBack are units whose values from before a version that failed could not be put back, or were left
	// because the failed version had run.
	NotBack []string `json:"old_values_could_not_be_put_back,omitempty"`
	// NotConfirmed are units of the change that another instance runs.
	NotConfirmed []contract.Elsewhere `json:"not_confirmed,omitempty"`
	// NoneRuns are units of the change that no instance ran when it was merged.
	NoneRuns []string `json:"no_instance_runs,omitempty"`

	Title        *words       `json:"title,omitempty"`
	Text         *words       `json:"text,omitempty"`
	PickupText   *words       `json:"pickup_text,omitempty"`
	FailedReason *words       `json:"failed_reason,omitempty"`
	Questions    []question   `json:"questions"`
	AskedIn      int          `json:"questions_asked_in_round,omitempty"`
	Background   *words       `json:"questions_background,omitempty"`
	LeftOut      []words      `json:"empty_files_left_out,omitempty"`
	LeftOutMore  int          `json:"more_empty_files_left_out,omitempty"`
	Plan         *planView    `json:"plan,omitempty"`
	Summary      *words       `json:"summary,omitempty"`
	Assumptions  []words      `json:"assumptions"`
	Overrides    []words      `json:"overrides"`
	WhatMoves    *movesView   `json:"what_moves,omitempty"`
	Flags        []flagView   `json:"flags"`
	Gate         []gateView   `json:"gate"`
	Files        []fileView   `json:"files"`
	Decision     *decision    `json:"decision,omitempty"`
	Remote       *words       `json:"remote,omitempty"`
	Answers      []answerView `json:"answers"`
	Comments     []comment    `json:"comments"`
	Truncated    bool         `json:"truncated,omitempty"`
}

type flagView struct {
	Kind     store.FlagKind `json:"kind"`
	Severity store.Severity `json:"severity"`
	Detail   *words         `json:"detail,omitempty"`
	Paths    []string       `json:"paths,omitempty"`
}

type gateView struct {
	Unit        string             `json:"unit,omitempty"`
	Step        store.GateStepName `json:"step"`
	OK          bool               `json:"ok"`
	Diagnostics []diagnostic       `json:"diagnostics,omitempty"`
}

type diagnostic struct {
	Severity store.DiagSeverity `json:"severity"`
	File     string             `json:"file,omitempty"`
	Line     int                `json:"line,omitempty"`
	Message  *words             `json:"message,omitempty"`
}

type fileView struct {
	Path   string     `json:"path"`
	Kind   string     `json:"kind"` // screens, logic, tests, config or system
	Change api.Change `json:"change"`
	Binary bool       `json:"binary,omitempty"`
}

type decision struct {
	Kind   store.DecisionKind `json:"kind"`
	By     string             `json:"by"`
	At     time.Time          `json:"at"`
	Round  int                `json:"round"`
	Reason *words             `json:"reason,omitempty"`
	// Withdrawn says where a request was when a person withdrew it.
	Withdrawn *words `json:"withdrawn,omitempty"`
}

// asked is the round whose questions the card shows, nil for none: the latest one while the
// request waits for their answers, and else the one that asked beside the change, whatever ran
// after it. Questions that were answered stand with their answers.
func asked(d api.Detail) *store.Round {
	l := d.Latest()
	if l == nil || d.State == store.Questions {
		return l
	}
	if !slices.ContainsFunc(d.Rounds, func(x store.Round) bool { return x.Commit != "" }) {
		return nil // there is no change that they could stand beside
	}
	return builder.AskedBeside(d.Request, l.N)
}

// question is one of the round's that asked, by the number answer_questions
// takes: its place in the round, whether or not the ones before it show.
type question struct {
	Number int    `json:"number"`
	Text   *words `json:"text,omitempty"`
}

type answerView struct {
	Round    int    `json:"round"`
	Via      string `json:"via_agent,omitempty"`
	Question *words `json:"question,omitempty"`
	Answer   *words `json:"answer,omitempty"`
}

type comment struct {
	Round int       `json:"round"`
	Via   string    `json:"via_agent,omitempty"`
	At    time.Time `json:"at"`
	Text  *words    `json:"text,omitempty"`
}

// roomFor is what the questions take when none is cut.
func roomFor(texts []string) int {
	n, aside := 0, &room{}
	for i, s := range texts {
		n += jsonLen(question{Number: i + 1, Text: aside.quote(byAgent, s, maxQuestion)}) + 41
	}
	return n
}

// askedIn is every question by its number, which answering needs: where they
// don't all fit, their texts are cut, each to its share of the room left.
func askedIn(m *room, texts []string) []question {
	out := make([]question, len(texts))
	for i := range texts {
		out[i] = question{Number: i + 1}
		m.left -= jsonLen(out[i]) + 1
	}
	need := 0
	for i, s := range texts {
		if out[i].Text = m.quote(byAgent, s, maxQuestion); out[i].Text != nil {
			need += jsonLen(out[i].Text) + 40
		}
	}
	short := need > m.left
	for i := range out {
		if !short {
			out[i].Text = m.fit(out[i].Text)
			continue
		}
		share := &room{left: m.left / (len(out) - i)}
		had := share.left
		out[i].Text = share.fit(out[i].Text)
		m.left -= had - share.left
		m.cut = m.cut || share.cut
	}
	return out
}

// Who wrote a text no person did.
const (
	byAgent  = "the round's agent"
	byCuttle = "cuttle"
	byRunner = "the runner"
	byRemote = "the remote's CI"
	byServer = "the git server" // one without CI
)

// Caps on one flag's paths and one check's findings.
const (
	maxPaths       = 20
	maxDiagnostics = 10
	// maxScreens shows a line about screens whole: it names pages, and how many
	// more there are stands at its end.
	maxScreens = 2100
)

// maxQuestion shows a question whole: the builder keeps at most 16 KiB of one
// (2000 bytes when there are several), and an answer should be to all of it.
const maxQuestion = 16<<10 + 200

// planView is the list of steps that a request became, or proposes. No tool approves one, changes
// one or files a step.
type planView struct {
	ApprovedBy string     `json:"approved_by,omitempty"`
	Now        string     `json:"now,omitempty"`
	Note       string     `json:"note"`
	Steps      []stepView `json:"steps"`
}

type stepView struct {
	Number  int         `json:"number"`
	Request string      `json:"request,omitempty"`
	State   store.State `json:"state,omitempty"`
	Skipped bool        `json:"skipped,omitempty"`
	// Reworded: a person changed the agent's words.
	Reworded bool   `json:"reworded,omitempty"`
	Text     *words `json:"text,omitempty"`
}

// planIs says what Cuttle does with an approved plan.
var planIs = map[store.PlanNow]string{
	"":                "It waits for its approver to file the first step.",
	store.PlanRuns:    "Cuttle files the next step by itself when the one before it is applied, or merged where no instance runs its units.",
	store.PlanStopped: "It is stopped: nothing is filed until its approver says how it goes on.",
	store.PlanDone:    "Every step was applied, merged or left out.",
	store.PlanEnded:   "Its approver ended it: nothing that is left is filed.",
}

func viewPlan(rm *room, d api.Detail) *planView {
	if d.PlanView == nil {
		return nil
	}
	v := &planView{Note: "The runner's agent proposes these steps instead of a change. A person edits and approves the list on the card."}
	var rows []stepView
	if p := d.Plan; p != nil {
		v.ApprovedBy, v.Note = name(p.By), "A person approved this list. Each step is a request of its own, and only a person changes the plan, on the card."
		v.Now = planIs[p.Now]
		if len(d.PlanView.Reworded) > 0 {
			v.Note += " A person changed the words of the steps that say reworded: the agent's summary and assumptions are from before that, and Cuttle doesn't know which of them still hold."
		}
		for i, s := range p.Steps {
			x := stepView{Number: i + 1, Skipped: s.Skipped, Reworded: slices.Contains(d.PlanView.Reworded, i+1), Text: rm.quote(p.By, s.Text, 2000)}
			if i < len(d.PlanView.States) && d.PlanView.States[i] != "" {
				x.Request, x.State = name(s.Request), d.PlanView.States[i]
			}
			rows = append(rows, x)
		}
	} else if l := d.Latest(); l != nil {
		for i, s := range l.Plan {
			rows = append(rows, stepView{Number: i + 1, Text: rm.quote(byAgent, s, 2000)})
		}
	}
	rm.left -= jsonLen(v) + 40
	v.Steps = keep(rm, rows)
	return v
}

// startsFresh is what the card says of such a unit, without its values.
const startsFresh = "If this is approved, these units start from their initial values: what they run with now is saved nowhere, or what is saved is from a deleted unit of the same name. " +
	"A revert can put back old values, but only those that a person ticks. The values are on the review card on Cuttle's front page, for a person alone."

// filedOn tells an agent what filed_on means.
const filedOn = "filed_on names another instance, at whose page the request was filed. That instance's token shows that it came from there. Who wrote it, and what it says, is only that instance's word."

// planFiledOn tells an agent what a person is told on the cards of a plan and of its steps.
const planFiledOn = "On a request with filed_on that proposes a plan, the steps are filed as the requests of whoever approves the plan, and that person's own runner may work them. plan_filed_on is on such a step: the plan came from a request that was filed at that instance, of which only the instance is proven."

func (a requestArgs) subject() string { return a.ID }
func (a diffArgs) subject() string    { return a.ID }

func (s *Server) addRequests(m *mcp.Server) {
	add(s, m, &mcp.Tool{
		Name: "list_requests",
		Description: "The requests to change this system, newest first, every unit's. " +
			"When next_cursor is there, more follow: call again with it as cursor. waiting says why a queued request has no runner. The state merged says that main has the change and that no instance ran a unit of it at that time, so nothing on the plant changed then. A later change that gives such a unit to an instance puts it on the plant. via_agent names the token of the person's agent that filed it. " + filedOn,
		Annotations: readOnly("List requests"),
	}, authz.List, func(ctx context.Context, c api.Caller, in listArgs) (listView, error) {
		limit := in.Limit
		if limit == 0 {
			limit = defaultRequests
		}
		if limit < 1 || limit > maxListed {
			return listView{}, &api.Error{Code: api.CodeValidation, Message: fmt.Sprintf("limit must be 1 to %d", maxListed)}
		}
		l, err := s.cuttle.List(ctx, c, api.ListQuery{Cursor: in.Cursor, Limit: limit})
		if err != nil {
			return listView{}, err
		}
		v := listView{NextCursor: l.NextCursor}
		rm := roomIn(v)
		var rows []requestRow
		for _, r := range l.Requests {
			rows = append(rows, requestRow{ID: r.ID, Title: rm.quote("", r.Title, 200), State: r.State, Round: r.Round, Unit: name(r.Unit),
				By: name(r.By), Via: name(r.Via), FiledOn: name(r.FromInstance), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Flags: r.FlagsCount, Waiting: r.Waiting,
				NotConfirmed: notConfirmed(r.Elsewhere)})
		}
		v.Requests = keep(rm, rows)
		if n := len(v.Requests); n < len(rows) && n > 0 {
			v.NextCursor = v.Requests[n-1].ID
		}
		return v, nil
	})
	add(s, m, &mcp.Tool{
		Name: "get_request",
		Description: "One request as its review card shows it: what was asked, the agent's questions and summary, the plan of a request that became a list of steps, Cuttle's flags, the check results, the changed files, the decision and the comments. " +
			"Read a file's change with get_diff. via_agent names the token of a person's agent that filed, answered or commented for them. " + filedOn + " " + planFiledOn + " Cuttle's flags are its own findings; the summary is what the agent that made the change says of it. " +
			"The questions wait for an answer only in the state questions. In any other they stand beside the change: the agent asked them in the round questions_asked_in_round, and they are not waiting for an answer. A comment answers them, not answer_questions, and one may have done so already: see comments. " +
			"truncated means something was cut or left out: the whole card is on Cuttle's front page.",
		Annotations: readOnly("Read a request"),
	}, authz.Get, func(ctx context.Context, c api.Caller, in requestArgs) (requestView, error) {
		d, err := s.cuttle.Get(ctx, c, in.ID)
		if err != nil {
			return requestView{}, err
		}
		return viewRequest(d), nil
	})
	add(s, m, &mcp.Tool{
		Name: "get_diff",
		Description: "The change to one file of a request, as a unified diff since the request's base: give a path from get_request's files. " +
			"A long diff comes in parts: when truncated is true, call again with from_line one more than to_line. " +
			"round and commit say which change it is: if they differ between parts, start again. A string shaped like a key or token is hidden.",
		Annotations: readOnly("Read a file's change"),
	}, authz.Get, func(ctx context.Context, c api.Caller, in diffArgs) (diffView, error) {
		d, err := s.cuttle.Get(ctx, c, in.ID)
		if err != nil {
			return diffView{}, err
		}
		for _, f := range files(d.Diff) {
			if f.Path != in.Path {
				continue
			}
			v := diffView{ID: d.ID, Round: d.Round, Commit: d.Commit, Path: name(f.Path), Change: f.Change, Binary: f.Binary}
			// The whole diff is redacted here, before lines cuts it.
			p, err := roomIn(v).lines(builder.Words(f.Unified, true), in.FromLine)
			if err != nil {
				return diffView{}, err
			}
			v.page = p
			return v, nil
		}
		return diffView{}, &api.Error{Code: api.CodeNotFound, Message: "no such file in this request's change"}
	})
}

type diffArgs struct {
	ID       string `json:"id" jsonschema:"the request's id"`
	Path     string `json:"path" jsonschema:"the file, as get_request's files name it"`
	FromLine int    `json:"from_line,omitempty" jsonschema:"the diff's line to start at; 1 if left out"`
}

type diffView struct {
	ID     string     `json:"id"`
	Round  int        `json:"round"`
	Commit string     `json:"commit"`
	Path   string     `json:"path"`
	Change api.Change `json:"change"`
	Binary bool       `json:"binary,omitempty"`
	page
}

func files(d api.Diff) []api.FileDiff {
	return slices.Concat(d.Logic, d.Screens, d.Tests, d.Config, d.System)
}

// notConfirmed are the units that another instance runs, fit to show an agent.
func notConfirmed(e []contract.Elsewhere) []contract.Elsewhere {
	var out []contract.Elsewhere
	for _, x := range e {
		out = append(out, contract.Elsewhere{Unit: name(x.Unit), On: name(x.On), Removed: x.Removed})
	}
	return out
}

// movesView is what the agent says about what moves (api.Moves). NotSaid are the cases
// without an answer, and Other is what stands there and answers none.
type movesView struct {
	Said    []words  `json:"said"`
	NotSaid []string `json:"not_said"`
	Other   []words  `json:"answers_no_case,omitempty"`
	Nothing *words   `json:"nothing_moves,omitempty"`
	Note    string   `json:"note"`
}

// viewRequest fills the card's view, the most telling part first: what
// doesn't fit is the oldest comments and answers.
func viewRequest(d api.Detail) requestView {
	v := requestView{ID: d.ID, State: d.State, Round: d.Round, Unit: name(d.Where.Unit), Page: name(d.Where.Page), By: name(d.By), Via: name(d.Via), FiledOn: name(d.FromInstance), PlanFiledOn: name(d.PlanFrom),
		PickedBy: name(d.PickedBy), Personal: d.Personal, CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt, Commit: d.Commit, Merge: d.Merge,
		RevertOf: string(d.RevertOf), Reverts: d.Reverts, Attachments: len(d.Attachments),
		Questions: []question{}, Assumptions: []words{}, Overrides: []words{}, Flags: []flagView{}, Gate: []gateView{}, Files: []fileView{},
		Answers: []answerView{}, Comments: []comment{}}
	for _, u := range d.StartsFresh {
		v.StartsFresh = append(v.StartsFresh, name(u))
	}
	if len(v.StartsFresh) > 0 {
		v.SavedValues = startsFresh
	}
	if d.Apply != nil {
		v.NotConfirmed = notConfirmed(d.Apply.Elsewhere)
		v.NoneRuns = names(d.Apply.Unassigned)
		if d.State != store.Unconfirmed && d.State != store.RollingOut && (!d.Apply.NoneHere || !d.Apply.OK) {
			ok := d.Apply.OK && len(d.Apply.Elsewhere) == 0 && !d.Rollout.Open()
			v.Applied = &ok
		}
		for _, u := range d.Apply.Units {
			has := func(kind string) bool {
				return u.Lost != nil && slices.ContainsFunc(u.Lost.Lines, func(l contract.UndoneLine) bool { return l.Kind == kind })
			}
			if has(contract.LostUntold) {
				v.OldUnsure = append(v.OldUnsure, name(u.Unit))
			}
			if u.NotBack || has(contract.LostNotBack) { // the line alone: a result of an older Cuttle
				v.NotBack = append(v.NotBack, name(u.Unit))
			}
		}
	}
	if d.Remote != nil {
		v.RemotePhase = string(d.Remote.Phase)
	}
	l, q := d.Latest(), asked(d)
	if q != nil && len(q.Questions) > 0 {
		v.AskedIn = q.N
	}
	rm := roomIn(v)
	// The questions have their room kept, up to half: a long request text mustn't take it.
	held := 0
	if q != nil {
		held = min(roomFor(q.Questions), rm.left/2)
		rm.left -= held
	}
	v.Title = rm.fit(rm.quote(d.By, builder.AgentTitle(d.Request), 200))
	v.Text = rm.fit(rm.quote(d.By, d.Text, 6000))
	v.PickupText = rm.fit(rm.quote(d.PickedBy, d.PickupText, 3000))
	if d.Waiting != nil {
		// Cuttle's sentence, but it can quote the labels file on main.
		v.Waiting = rm.fit(rm.quote(byCuttle, d.Waiting.Text, 300))
	}
	v.FailedReason = rm.fit(rm.quote(byCuttle, d.FailedReason, 1000))
	if x := d.Decision; x != nil {
		w := rm.quote(x.By, x.Reason, 1000)
		if k := keep(rm, []decision{{Kind: x.Kind, By: name(x.By), At: x.At, Round: x.Round, Reason: w, Withdrawn: rm.quote(byCuttle, x.Withdrawn, 300)}}); len(k) > 0 {
			v.Decision = &k[0]
		}
	}
	quotes := func(by string, in []string, max int) []words {
		var out []words
		for _, s := range in {
			if w := rm.quote(by, s, max); w != nil {
				out = append(out, *w)
			}
		}
		return keep(rm, out)
	}
	rm.left += held
	if q != nil {
		v.Questions = askedIn(rm, q.Questions)
		v.Background = rm.fit(rm.quote(byAgent, q.QuestionsBackground, 3000))
		v.LeftOut, v.LeftOutMore = quotes(byAgent, q.LeftOut, 300), q.LeftOutMore
	}
	v.Plan = viewPlan(rm, d)
	var flags []flagView
	for _, f := range d.Flags {
		by := byCuttle
		if f.Source == store.SourceRunner {
			by = byRunner
		}
		flags = append(flags, flagView{Kind: f.Kind, Severity: f.Severity, Detail: rm.quote(by, f.Detail, 500), Paths: names(first(rm, f.Paths, maxPaths))})
	}
	v.Flags = keep(rm, flags)
	if l != nil {
		if f := l.Final; f != nil {
			v.Summary = rm.fit(rm.quote(byAgent, f.Summary, 3000))
			v.Assumptions = quotes(byAgent, f.Assumptions, 500)
			v.Overrides = quotes(byAgent, f.Overrides, 500)
		}
		if m := d.Moves; m != nil {
			x := &movesView{NotSaid: []string{}, Note: "Cuttle checks only that each case has an answer, not whether an answer is right."}
			said := []string{}
			for _, a := range m.Lines {
				if a.How == "" {
					x.NotSaid = append(x.NotSaid, a.Case)
					continue
				}
				said = append(said, a.Case+" | "+a.How+" | "+a.Answer)
			}
			x.Said = quotes(byAgent, said, 500)
			if len(m.Other) > 0 {
				x.Other = quotes(byAgent, m.Other, 500)
			}
			if m.Nothing != "" {
				x.Nothing = rm.fit(rm.quote(byAgent, m.Nothing, 500))
			}
			if m.Unknown {
				x.Note = "Cuttle can't tell whether something moves here."
				if m.Nothing == "" && !m.NoReason {
					x.Note = "The agent didn't say whether something moves, and Cuttle can't tell."
					if len(m.Other) > 0 {
						x.Note = "Nothing that the agent wrote there is a line that Cuttle can read, and Cuttle can't tell whether something moves."
					}
				}
			}
			if m.NoReason {
				x.Note = "The agent says that nothing moves, and gave no reason. " + x.Note
			}
			v.WhatMoves = x
		}
		var gate []gateView
		for _, g := range l.Gate {
			x := gateView{Unit: name(g.Unit), Step: g.Step, OK: g.OK}
			ds := g.Diagnostics
			if g.Step == store.StepScreens && len(ds) > maxDiagnostics {
				// What was NOT checked stands last, and must not be what is cut.
				finding := func(d store.Diagnostic) bool { return d.ID != builder.ScreensNotChecked }
				notice := func(d store.Diagnostic) bool { return !finding(d) }
				ds = append(slices.DeleteFunc(slices.Clone(ds), finding), slices.DeleteFunc(slices.Clone(ds), notice)...)
			}
			for _, e := range first(rm, ds, maxDiagnostics) {
				by, most := "naut", 500
				if g.Step == store.StepScreens {
					most = maxScreens
					if strings.HasPrefix(e.ID, "cuttle/") {
						by = byCuttle
					}
				}
				x.Diagnostics = append(x.Diagnostics, diagnostic{Severity: e.Severity, File: name(e.File), Line: e.Line, Message: rm.quote(by, e.Message, most)})
			}
			gate = append(gate, x)
		}
		v.Gate = keep(rm, gate)
	}
	var fs []fileView
	for _, f := range files(d.Diff) {
		fs = append(fs, fileView{Path: name(f.Path), Kind: builder.DiffKind(f.Path), Change: f.Change, Binary: f.Binary})
	}
	v.Files = keep(rm, fs)
	if d.Remote != nil {
		by := byRemote
		if d.Remote.NoCI {
			by = byServer
		}
		v.Remote = rm.fit(rm.quote(by, d.Remote.Detail, 500))
	}
	var answers []answerView
	for _, a := range slices.Backward(d.Answers) {
		answers = append(answers, answerView{Round: a.Round, Via: name(a.Via), Question: rm.quote(byAgent, a.Q, 500), Answer: rm.quote(a.By, a.A, 1000)})
	}
	v.Answers = keep(rm, answers)
	var comments []comment
	for _, c := range slices.Backward(d.Comments) {
		comments = append(comments, comment{Round: c.Round, Via: name(c.Via), At: c.At, Text: rm.quote(c.By, c.Text, 2000)})
	}
	v.Comments = keep(rm, comments)
	v.Truncated = rm.cut
	return v
}

// first is at most n of in.
func first[T any](m *room, in []T, n int) []T {
	if len(in) > n {
		m.cut = true
		return in[:n]
	}
	return in
}
