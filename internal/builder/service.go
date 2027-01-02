package builder

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/runnerapi"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/store"
)

// List page sizes.
const (
	DefaultListLimit = 50
	MaxListLimit     = 200
)

// Service is api.Service over the store and the builder: what the HTTP
// layer calls after authz.Check. Every person action is one
// store.Transition from the one state it acts on (store.From), so it can't
// land on a request that moved a moment before. Make it with NewService.
type Service struct {
	Store        *store.File
	Builder      *Builder
	Attachments  string // the builder's: <dir>/<request id>/<attachment id>
	InstanceName string // REEF_INSTANCE, for Where.Instance
	// Diagrams answers GET /requests/{id}/diagram. Nil: every side falls
	// back to the text diff with a reason.
	Diagrams Diagrams
	// Logic and Running answer GET /logic/diagram: Running says which commit
	// each unit runs now (read once per call); Logic draws a task of it. Nil
	// either: the answer is a fallback with a reason.
	Logic   LogicModels
	Running func() map[string]string
	// NautMoved, when there is one, says that naut isn't the one Reef started with
	// (api.InstanceStatus.NautMoved): then the card offers no approval of failed checks.
	// It waits for nothing, so it may be a few seconds old.
	NautMoved func() string
	// NautNow, when there is one, is the same, looked up again: what an approval of failed
	// checks asks. false: it couldn't be looked up in time, and the approval is refused.
	NautNow func(context.Context) (string, bool)
	// Status answers GET /instance (the runtime). Nil answers an
	// empty instance.
	Status func(ctx context.Context) (api.InstanceStatus, error)
	// Changes, when there is one, reads what the other instances report now, and gives what they
	// say of one change (report.Book). Only a person at the front is told it.
	Changes func(ctx context.Context) func(merge string, away []contract.Elsewhere) (said []api.ReportedChange, on []string)
	// UnitsOf, when there is one, are the units that the newest go-ahead gives an instance that
	// follows (report.Book). Nil: no instance files anything here.
	UnitsOf func(ctx context.Context, instance string) (map[string]bool, error)
	// LostValues are the values behind u.Lost and u.Stays (the runtime). Nil: there are none.
	LostValues func(ctx context.Context, u contract.UnitApply) api.LostUnit

	Now  func() time.Time
	Logf func(format string, a ...any)

	hub      *hub
	createMu sync.Mutex            // one Create at a time: id, attachment dir, record
	filers   map[filer]*filerIndex // for mayFile; under createMu
	promised map[string]bool       // the ids of plans' steps, filed or not (newID); under createMu
	troubles sync.Map              // by the id of a plan whose next step couldn't be filed: when that was (runPlan)
}

var (
	_ api.Service = (*Service)(nil)
	_ api.Intake  = (*Service)(nil)
	_ EventSink   = (*Service)(nil)

	_ api.FollowerIntake = (*Service)(nil)
)

// NewService makes the Service and wires it in: it becomes st.OnChange
// (request.state events), b.Sink (request.event events) and b.TwinChanged,
// replacing what was there. instance is REEF_INSTANCE. status may be nil.
func NewService(st *store.File, b *Builder, instance string, status func(context.Context) (api.InstanceStatus, error)) (*Service, error) {
	if st == nil || b == nil || b.WS == nil {
		return nil, errors.New("service: needs the store, the builder and its workspace")
	}
	if b.Attachments == "" || !filepath.IsAbs(b.Attachments) {
		return nil, errors.New("service: the builder's Attachments must be an absolute directory")
	}
	if err := os.MkdirAll(b.Attachments, 0o700); err != nil {
		return nil, err
	}
	s := &Service{Store: st, Builder: b, Attachments: b.Attachments, InstanceName: instance, Status: status,
		Now: time.Now, Logf: log.Printf, hub: newHub()}
	st.OnChange = s.hub.changed
	b.Sink = s
	b.TwinChanged = s.twinChanged
	b.plans = s.runPlans
	// Uploads a crash left staged belong to no request.
	stale, _ := filepath.Glob(filepath.Join(s.Attachments, ".stage-*"))
	for _, p := range stale {
		os.RemoveAll(p)
	}
	return s, nil
}

// Event implements EventSink: an agent event, keys redacted and text
// capped, kept for GET /requests/{id}/events and sent on the stream.
func (s *Service) Event(id string, round int, e Event) {
	at := e.At
	if at.IsZero() {
		at = s.Now()
	}
	text := e.Text
	if e.Kind == runnerapi.EventCost {
		text = costText(text)
	}
	s.hub.agent(id, round, api.AgentEvent{ID: id, At: at.UTC(), Kind: cleanText(e.Kind, 32, false),
		Text: redact(cleanText(text, maxEventText, true))})
}

// twinChanged sends a request.state event with the state and round that the request
// has: an open card reads it again, and finds what its twin now says.
func (s *Service) twinChanged(id string) {
	r, err := s.Store.Get(id)
	if err != nil {
		s.Logf("builder: %s: twin: %v", id, err)
		return
	}
	s.hub.publish(api.StreamEvent{Name: api.EventState, Unit: r.Where.Unit,
		State: &api.StateEvent{ID: id, State: r.Shown(), Round: latestN(r)}})
}

// costText shows a cost event's micro-dollars as dollars: "14000" is
// "$0.0140".
func costText(micro string) string {
	n, err := strconv.ParseInt(strings.TrimSpace(micro), 10, 64)
	if err != nil {
		return micro
	}
	return fmt.Sprintf("$%.4f", float64(n)/1e6)
}

// WithRunners adds the runners, and what the start did, to st: the one place they are
// set, for GET /instance, the Service's Instance and the stream's instance
// event.
func (s *Service) WithRunners(st api.InstanceStatus) api.InstanceStatus {
	st.Runners = []api.RunnerStatus{}
	if s.Builder != nil {
		st.Runners = s.Builder.Runners()
		s.Builder.startNews(&st)
		s.Builder.aheadNews(&st)
	}
	return st
}

// PublishInstance sends an "instance" event: the runtime calls it when the
// units' status changes.
func (s *Service) PublishInstance(st api.InstanceStatus) {
	st = s.WithRunners(st)
	if st.Units == nil {
		st.Units = []api.UnitStatus{}
	}
	s.hub.publish(api.StreamEvent{Name: api.EventInstance, Instance: &st})
}

// only refuses a call from any origin kind but these. authz.Check has the
// same rule table; the Service checks again, so a handler that
// forgot to doesn't open a method to a unit or twin page.
// The caller must also have its kind's own shape (wellFormed).
func only(c api.Caller, kinds ...authz.Kind) error {
	if slices.Contains(kinds, c.From) && wellFormed(c) {
		return nil
	}
	return &api.Error{Code: api.CodeForbidden, Message: "not allowed from this page"}
}

// wellFormed checks that a caller holds what its kind always has, and
// nothing of another's: a unit caller names its unit; a service caller its
// token, and no user; an instance its own name alone; an agent both a user and its personal token's name,
// which becomes commit text (withVia).
// Only an agent has a token name, so what an agent did can't pass as its
// person's own hand by a caller half filled in.
func wellFormed(c api.Caller) bool {
	if (c.Token != "") != (c.From == authz.Agent) || (c.Instance != "") != (c.From == authz.Follower) {
		return false
	}
	switch c.From {
	case authz.Unit:
		return c.Unit != ""
	case authz.Service:
		return c.Service != "" && c.User == ""
	case authz.Agent:
		return c.User != "" && runnertoken.ValidName(c.Token) && c.Unit == "" && c.Service == ""
	case authz.Follower:
		return runnertoken.ValidName(c.Instance) && c.User == "" && c.Unit == "" && c.Service == ""
	}
	return true
}

// person refuses a decision with no one to put on the record.
func person(c api.Caller) error {
	if strings.TrimSpace(c.User) == "" {
		return &api.Error{Code: api.CodeUnauthenticated, Message: "no signed-in user"}
	}
	return nil
}

// get reads a request by an id from a URL: a malformed id is not_found.
func (s *Service) get(id string) (store.Request, error) {
	if !store.ValidID(id) {
		return store.Request{}, store.ErrNotFound
	}
	return s.Store.Get(id)
}

// Create implements api.Service.
// A service's request (api.Intake) comes here too: it carries at least one
// ref and no page, and is filed by "service:<name>", a form no person's
// name takes. Refs come from a service only.
// An agent's has no page and no attachments either: it
// names a running unit, or none, and is filed by its person, with Via.
// An instance's (api.FollowerIntake) has its page, and is filed by "admin on <instance>".
func (s *Service) Create(ctx context.Context, c api.Caller, in api.CreateInput) (api.CreateResponse, error) {
	if err := only(c, authz.Front, authz.Unit, authz.Service, authz.Agent, authz.Follower); err != nil {
		return api.CreateResponse{}, err
	}
	by, unit, on := c.User, c.Unit, s.InstanceName
	if in.Personal {
		// Only a person has a runner of their own.
		if c.From == authz.Service || c.From == authz.Follower {
			return api.CreateResponse{}, verr("only a person's request can be personal")
		}
		if err := person(c); err != nil {
			return api.CreateResponse{}, err
		}
	}
	if c.From == authz.Service {
		if len(in.Refs) == 0 {
			return api.CreateResponse{}, verr("a service's request needs at least one ref")
		}
		// A service has no page: it names no place on a unit.
		in.Where, by = api.WhereInput{}, ServiceBy(c.Service)
	} else if len(in.Refs) > 0 {
		return api.CreateResponse{}, verr("refs come from a service only")
	}
	if err := store.ValidRefs(in.Refs); err != nil {
		return api.CreateResponse{}, verr(err.Error())
	}
	if c.From == authz.Agent {
		if len(in.Attachments) > 0 {
			return api.CreateResponse{}, verr("an agent's request has no attachments")
		}
		if in.Unit != "" && !s.running(in.Unit) {
			return api.CreateResponse{}, verr("no such unit is running")
		}
		in.Where, unit = api.WhereInput{}, in.Unit
	} else if c.From == authz.Follower {
		if err := s.itsUnit(ctx, c.Instance, in.Unit); err != nil {
			return api.CreateResponse{}, err
		}
		by, unit, on = InstanceBy(c.Instance), in.Unit, c.Instance
	} else if in.Unit != "" {
		return api.CreateResponse{}, verr("the unit comes from the page, not from the request")
	}
	text, err := said(c, in.Text, maxRequestText)
	if err != nil {
		return api.CreateResponse{}, err
	}
	if text == "" {
		return api.CreateResponse{}, verr("the request has no text")
	}
	where, err := cleanWhere(in.Where)
	if err != nil {
		return api.CreateResponse{}, err
	}
	where.Instance, where.Unit = on, unit
	r := store.Request{Title: title(text), Text: text, By: by, Via: c.Token, State: store.Queued, Where: where,
		Refs: append([]store.Ref(nil), in.Refs...), Service: c.Service, FromInstance: c.Instance, Personal: in.Personal}
	if err := startsRound(c, &r); err != nil {
		return api.CreateResponse{}, err
	}
	if c.From == authz.Follower {
		if err := s.mayStage(r, len(in.Attachments)); err != nil {
			return api.CreateResponse{}, err
		}
	}
	st, err := stage(s.Attachments, in.Attachments)
	if err != nil {
		return api.CreateResponse{}, err
	}
	if c.From == authz.Follower {
		for i := range st.atts {
			st.atts[i].SHA256 = st.sums[i]
		}
	}
	var check func() error
	var filed func(string)
	var first *store.Request // what c filed a moment ago with the same words
	if f := filerOf(r); f != (filer{}) {
		check = func() error {
			if f.agentOf != "" || f.instance != "" {
				var err error
				if first, err = s.filedAlready(f, r, st); err != nil {
					return err
				}
				if first != nil {
					return errFiledAlready
				}
			}
			return s.mayFile(f, r.Refs)
		}
		filed = func(id string) { s.filed(f, id) }
	}
	id, err := s.create(r, st, check, filed)
	if errors.Is(err, errFiledAlready) {
		return api.CreateResponse{ID: first.ID, Already: first.Shown()}, nil
	}
	if err != nil {
		return api.CreateResponse{}, err
	}
	s.Builder.Wake()
	return api.CreateResponse{ID: id}, nil
}

// errFiledAlready ends a create that would file the same request again.
var errFiledAlready = errors.New("service: filed already")

// MaxServiceOpen is how many open (not terminal) requests one service may
// have at once: each costs an agent round before any
// person looks at it.
const MaxServiceOpen = 20

// MaxServicePerDay is how many requests one service may file in one UTC
// day, open or done. A request that ends (failed, rejected) frees its ref
// and its place at once, so without this a looping caller could refile each
// one and use up the day's 9999 request ids, which people need too. It
// counts failed and rejected requests as well as applied ones.
const MaxServicePerDay = 200

// The same two for the requests one person's agents filed, whichever of
// their tokens did: a new token doesn't start the count
// again. What the person files by hand isn't counted.
const (
	MaxAgentOpen   = 10
	MaxAgentPerDay = 20
)

// filer is who a counted request is filed by: a service, or a person
// through an agent, or an instance, whichever of its tokens did. The zero filer is a person's own hand, not counted.
type filer struct{ service, agentOf, instance string }

func filerOf(r store.Request) filer {
	switch {
	case r.Service != "":
		return filer{service: r.Service}
	case r.FromInstance != "":
		return filer{instance: r.FromInstance}
	case r.Via != "":
		return filer{agentOf: r.By}
	}
	return filer{}
}

// limits are how many requests f may have open and file in a day, and the
// start of the sentence that says so.
func (f filer) limits() (open, day int, who string) {
	if f.service != "" {
		return MaxServiceOpen, MaxServicePerDay, "this service has"
	}
	if f.instance != "" {
		return MaxInstanceOpen, MaxInstancePerDay, "this instance has"
	}
	return MaxAgentOpen, MaxAgentPerDay, "this person's agents have"
}

// filerIndex is what mayFile knows about one filer's requests, so a create
// reads at most its limit of open records and never lists them all. It is
// built from the store once, the first time the filer files, and kept up to
// date by create. Guarded by createMu.
type filerIndex struct {
	open []string // ids that were not terminal when last looked at
	day  string   // the UTC day n counts
	n    int      // requests filed on day
}

// index returns f's index, building it from the store the first time. The
// caller holds createMu.
func (s *Service) index(f filer) (*filerIndex, error) {
	if x, ok := s.filers[f]; ok {
		return x, nil
	}
	all, err := s.Store.List()
	if err != nil {
		return nil, err
	}
	x := &filerIndex{day: s.Now().UTC().Format("2006-01-02")}
	for _, r := range all {
		if filerOf(r) != f {
			continue
		}
		if !r.State.Terminal() {
			x.open = append(x.open, r.ID)
		}
		if r.CreatedAt.UTC().Format("2006-01-02") == x.day {
			x.n++
		}
	}
	if s.filers == nil {
		s.filers = map[filer]*filerIndex{}
	}
	s.filers[f] = x
	return x, nil
}

// mayFile refuses f's new request, with wrong_state, when f already has an
// open request with one of refs, or as many open requests or requests filed
// today as it may (limits). It runs under the create lock, so two calls at
// once file one.
func (s *Service) mayFile(f filer, refs []store.Ref) error {
	maxOpen, maxDay, who := f.limits()
	x, err := s.index(f)
	if err != nil {
		return err
	}
	if day := s.Now().UTC().Format("2006-01-02"); day != x.day {
		x.day, x.n = day, 0
	}
	var still []string
	for _, id := range x.open {
		r, err := s.Store.Get(id)
		if err != nil {
			return err
		}
		if r.State.Terminal() {
			continue
		}
		still = append(still, id)
		for _, a := range r.Refs {
			for _, b := range refs {
				if a == b {
					return &api.Error{Code: api.CodeWrongState, Message: fmt.Sprintf("request %s is open already with ref %s:%s", r.ID, a.Kind, a.ID)}
				}
			}
		}
	}
	x.open = still
	tooOpen, tooMany := api.CodeWrongState, api.CodeWrongState
	if f.instance != "" {
		tooOpen, tooMany = api.CodeTooManyOpen, api.CodeTooManyToday
	}
	if len(x.open) >= maxOpen {
		return &api.Error{Code: tooOpen, Message: fmt.Sprintf("%s %d open requests, the most allowed", who, len(x.open))}
	}
	if x.n >= maxDay {
		return &api.Error{Code: tooMany, Message: fmt.Sprintf("%s filed %d requests today, the most allowed in a day", who, x.n)}
	}
	return nil
}

// filed records f's new request in its index. The caller holds createMu.
func (s *Service) filed(f filer, id string) {
	if x, ok := s.filers[f]; ok {
		x.open = append(x.open, id)
		x.n++
	}
}

// create gives r an id, moves its staged attachments to <Attachments>/<id>
// and saves it, in that order: the builder may pick a request up as soon
// as it is saved, and its files must be there by then. check, if set,
// runs first under the same lock.
func (s *Service) create(r store.Request, st *staged, check func() error, filed func(id string)) (string, error) {
	s.createMu.Lock()
	defer s.createMu.Unlock()
	if st != nil {
		defer os.RemoveAll(st.dir) // gone already if renamed
	}
	if check != nil {
		if err := check(); err != nil {
			return "", err
		}
	}
	for try := 0; try < 5; try++ {
		id, err := s.newID()
		if err != nil {
			return "", err
		}
		dst := filepath.Join(s.Attachments, id)
		r.ID, r.Attachments = id, []store.Attachment{}
		if st != nil && len(st.atts) > 0 {
			// No request has this id yet (NewID saw no record), so a
			// directory here is left from a crash.
			if err := os.RemoveAll(dst); err != nil {
				return "", err
			}
			if err := os.Rename(st.dir, dst); err != nil {
				return "", err
			}
			for i, a := range st.atts {
				a.URL = fileURL(id, a.ID, st.tokens[i])
				r.Attachments = append(r.Attachments, a)
			}
		}
		err = s.Store.Create(r)
		if err == nil {
			if filed != nil {
				filed(id)
			}
			return id, nil
		}
		if st != nil && len(st.atts) > 0 {
			if rerr := os.Rename(dst, st.dir); rerr != nil {
				return "", errors.Join(err, rerr)
			}
		}
		if !errors.Is(err, store.ErrExists) {
			return "", err
		}
	}
	return "", errors.New("service: no free request id")
}

// List implements api.Service: newest first, a page at a time. The cursor
// is the last id of the previous page.
func (s *Service) List(ctx context.Context, c api.Caller, q api.ListQuery) (api.ListResponse, error) {
	if err := only(c, authz.Front, authz.Unit, authz.Agent); err != nil {
		return api.ListResponse{}, err
	}
	limit := q.Limit
	switch {
	case limit == 0:
		limit = DefaultListLimit
	case limit < 0:
		return api.ListResponse{}, verr("limit must be positive")
	case limit > MaxListLimit:
		limit = MaxListLimit
	}
	if q.Cursor != "" && !store.ValidID(q.Cursor) {
		return api.ListResponse{}, verr("bad cursor")
	}
	all, err := s.Store.List()
	if err != nil {
		return api.ListResponse{}, err
	}
	if c.From != authz.Front && c.From != authz.Agent {
		// A unit page lists only its own unit's requests. An agent lists what its person's front page does.
		mine := all[:0]
		for _, r := range all {
			if r.Where.Unit == c.Unit {
				mine = append(mine, r)
			}
		}
		all = mine
	}
	start := 0
	if q.Cursor != "" {
		start = len(all)
		for i, r := range all {
			if r.ID == q.Cursor {
				start = i + 1
				break
			}
		}
	}
	out := api.ListResponse{Requests: []api.Summary{}}
	var view *waitView                                                           // read once, for the first queued request
	var said func(string, []contract.Elsewhere) ([]api.ReportedChange, []string) // the same
	for i := start; i < len(all) && len(out.Requests) < limit; i++ {
		x := summary(all[i])
		x.Title = listTitle(all[i])
		x.RemoteWait = s.Builder.remoteWait(all[i])
		x.RemoteNoCI = x.RemoteWait != "" && !s.Builder.Remote.HasCI()
		if c.From == authz.Agent {
			x.Title = AgentTitle(all[i])
		}
		if s.Changes != nil && c.From == authz.Front && person(c) == nil && onOthers(all[i]) {
			if said == nil {
				said = s.Changes(ctx)
			}
			if !takenOut(all, all[i].ID) {
				_, x.ReportedOn = said(all[i].Merge, all[i].Apply.Elsewhere)
			}
		}
		if all[i].State == store.Queued && needsAgent(all[i]) {
			if view == nil {
				v, err := s.Builder.waitView(ctx)
				if err != nil {
					s.Logf("service: why requests wait is unread: %v", err)
				}
				view = &v
			}
			if w := s.Builder.waiting(*view, all[i], c.User); w != nil {
				x.Waiting = w.Why
			}
		}
		out.Requests = append(out.Requests, x)
	}
	if end := start + len(out.Requests); end < len(all) && len(out.Requests) > 0 {
		out.NextCursor = out.Requests[len(out.Requests)-1].ID
	}
	return out, nil
}

// onOthers: r is merged, and another instance has a unit of it.
func onOthers(r store.Request) bool {
	return r.Merge != "" && r.Apply != nil && len(r.Apply.Elsewhere) > 0
}

// takenOut: main has a revert of the change id. A version after the change needn't have it then.
// It stays so when that revert is reverted itself: a unit may run a version from between the two.
func takenOut(all []store.Request, id string) bool {
	return slices.ContainsFunc(all, func(r store.Request) bool { return r.Merge != "" && r.RevertOf.Names(id) })
}

func summary(r store.Request) api.Summary {
	var away []contract.Elsewhere
	if r.Apply != nil {
		away = r.Apply.Elsewhere
	}
	return api.Summary{Elsewhere: away, ID: r.ID, Title: r.Title, State: r.Shown(), Round: latestN(r), CostUSD: spent(r), By: r.By, Via: r.Via, FromInstance: r.FromInstance,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Unit: r.Where.Unit, FlagsCount: warningFlags(r.Flags), PickedBy: r.PickedBy, Plan: hasPlan(r), PlanNow: planNow(r), Rollout: rolloutBrief(r.Rollout)}
}

func rolloutBrief(o *store.Rollout) *api.RolloutBrief {
	if !o.Open() {
		return nil
	}
	v := &api.RolloutBrief{Stopped: o.Stopped()}
	if v.Has, v.Of = o.Count(); v.Stopped {
		v.StoppedAt = o.Stop.Box
	}
	return v
}

// mayRead is the right to read a request's card: Get's check, and
// pickup's too. It lets an agent through: a method
// that isn't for agents says so first with only, as Pickup and Diagram do.
// Today every front caller has it, and so does a person's agent: it reads
// what its person may. Per-request read rights come with W4.
//
// TODO(W4): a picked-up request is held to the picker's rights, so when
// per-user rights land, every check on one (read, gate, approval) keys on
// PickedBy when it is set, not on By.
func mayRead(c api.Caller, _ store.Request) error { return only(c, authz.Front, authz.Agent) }

// Get implements api.Service.
func (s *Service) Get(ctx context.Context, c api.Caller, id string) (api.Detail, error) {
	if err := only(c, authz.Front, authz.Agent); err != nil {
		return api.Detail{}, err
	}
	r, err := s.get(id)
	if err != nil {
		return api.Detail{}, err
	}
	if err := mayRead(c, r); err != nil {
		return api.Detail{}, err
	}
	return s.detail(ctx, c, r)
}

// detail builds the card: the latest round's commit, tree and timeout, the
// cost of every round, the diff since the base by kind, and the twin.
func (s *Service) detail(ctx context.Context, c api.Caller, r store.Request) (api.Detail, error) {
	d := s.bare(c, r)
	d.Can = s.can(c, r)
	if r.OfPlan != nil {
		if wish, err := s.Store.Get(r.OfPlan.Wish); err != nil {
			s.Logf("service: %s: where its plan came from is unread: %v", r.ID, err)
		} else {
			d.PlanFrom = wish.FromInstance
		}
	}
	if err := s.planView(ctx, &d, c, r); err != nil {
		s.Logf("service: %s: how far its plan is, is unread: %v", r.ID, err)
	}
	if only(c, authz.Agent) == nil {
		d.StartsFresh = s.Builder.StartsFresh(ctx, r)
	}
	if only(c, authz.Front) == nil && person(c) == nil {
		d.Saved = s.Builder.SavedChecks(ctx, r)
		d.AlsoPuts = s.Builder.AlsoPuts(ctx, r)
		d.Undo = s.Builder.Undo(ctx, r)
		o, err := s.overrideView(ctx, r)
		if err != nil {
			s.Logf("service: %s: whether its failed checks can be overridden is unread: %v", r.ID, err)
		}
		d.Override = o
		if d.ApplyNow, err = s.Builder.ApplyOffer(ctx, r); err != nil {
			s.Logf("service: %s: whether it can go onto the plant now is unread: %v", r.ID, err)
		} else if d.ApplyNow != nil && d.ApplyNow.Blocked == "" {
			d.Can = append(d.Can, api.CanApplyNow)
		}
		if d.ApplyAgain, err = s.Builder.AgainOffer(ctx, r); err != nil {
			s.Logf("service: %s: whether it can be tried again is unread: %v", r.ID, err)
		} else if d.ApplyAgain != nil {
			d.Can = append(d.Can, api.CanApplyAgain)
		}
		if d.RolloutOffer, err = s.Builder.RolloutOffer(ctx, r); err != nil {
			s.Logf("service: %s: what can be done about its way to the instances is unread: %v", r.ID, err)
		}
		if d.RolloutPlan, err = s.Builder.RolloutPlan(ctx, r); err != nil {
			s.Logf("service: %s: how it would go to the instances is unread: %v", r.ID, err)
		}
		// During another try nothing is said: the card shows the one before, as it says.
		if d.Again == nil {
			if d.ApplyRuns, err = s.Builder.ApplyRuns(ctx, r); err != nil {
				s.Logf("service: %s: what its units run is unread: %v", r.ID, err)
			}
		}
		if s.Changes != nil && onOthers(r) {
			var on []string
			d.Reported, on = s.Changes(ctx)(r.Merge, r.Apply.Elsewhere)
			if all, err := s.Store.List(); err != nil {
				s.Logf("service: %s: whether it was reverted is unread: %v", r.ID, err)
			} else if !takenOut(all, r.ID) {
				d.ReportedOn = on
			}
		}
		if d.GitFix, err = s.Builder.gitFix(ctx, r); err != nil {
			s.Logf("service: %s: how to let it through at the git server is unread: %v", r.ID, err)
		}
	}
	if d.Waiting = s.Builder.heldUp(r); d.Waiting == nil {
		d.Waiting = s.Builder.resting(r)
	}
	if r.State == store.Queued {
		if v, err := s.Builder.waitView(ctx); err != nil {
			s.Logf("service: %s: why it waits is unread: %v", r.ID, err)
		} else {
			d.Waiting = s.Builder.waiting(v, r, c.User)
		}
	}
	if d.Waiting == nil && (r.State == store.Queued || r.State == store.Gating || r.State == store.Approved) {
		if all, err := s.Store.List(); err != nil {
			s.Logf("service: %s: why it waits is unread: %v", r.ID, err)
		} else {
			d.Waiting = waitingTurn(all, r, s.Builder.turnView(all, r.ID))
		}
	}
	// The change is the tip since the base. While a rebase round waits,
	// the base has moved and no commit is on it yet: no diff to show.
	if commit := tip(r); r.NextRound != store.RoundRebase && commit != "" && commit != r.Base {
		if r.Base == "" {
			return api.Detail{}, errors.New("service: " + r.ID + " has a commit and no base")
		}
		files, err := s.Builder.WS.Diff(ctx, r.Base, commit)
		if err != nil {
			// No card without its diff: a reviewer must never see an
			// empty diff for a change that has one.
			return api.Detail{}, err
		}
		var hidden []string
		for _, f := range files {
			// The card never shows a key-shaped string; a flag names the file.
			shown, err := s.hideKeys(ctx, r, commit, f)
			if err != nil {
				return api.Detail{}, err
			}
			if hidesChange(f.Unified, shown) {
				hidden = append(hidden, f.Path)
			}
			f.Unified = shown
			addDiff(&d.Diff, f)
		}
		// Made here, from the lines this card hides, so that it fits them
		// whatever moved since the request's own flags were computed.
		if f := hiddenFlag(d.Flags, hidden); f != nil {
			d.Flags = append(slices.Clone(d.Flags), *f)
		}
		l, err := s.Builder.standsOn(ctx, r.Base, commit, files)
		if err != nil {
			s.Logf("service: %s: the list of what it stands on: %v", r.ID, err) // the list says what it lacks
		}
		d.StandsMore = l.more
		d.StandsOn, d.SourcesOther, d.SourcesCut = s.sources(r, l)
		if _, err := valuesOn(r); len(r.Values) > 0 && c.From == authz.Front && person(c) == nil && (err == nil || r.State == store.Approved) {
			in, err := s.Builder.valuesIn(ctx, r)
			if err != nil {
				s.Logf("service: %s: how its values stand to the change: %v", r.ID, err)
			} else {
				d.ValuesState = in.state()
				d.StandsOn = in.setSources(d.StandsOn, l.names)
			}
		}
	}
	return d, nil
}

// maxKeyFile is the largest file hideKeys reads: twice what a round may
// commit (gitws.DefaultMaxFile).
const maxKeyFile = 16 << 20

// hideKeys is f's diff without its key-shaped strings. A diff shows parts of a
// file, so the file's versions are read to find the PEM blocks in. A failed
// read is an error, as a failed diff is. A version that is no file, or is over
// maxKeyFile, will never be read: if the diff holds only parts of it, every
// line is hidden, and the card shows that.
func (s *Service) hideKeys(ctx context.Context, r store.Request, commit string, f api.FileDiff) (string, error) {
	if f.Unified == "" {
		return "", nil
	}
	var text [2]string
	for i, c := range []string{r.Base, commit} {
		if i == 0 && f.Change == api.Added || i == 1 && f.Change == api.Deleted {
			continue
		}
		b, err := s.Builder.WS.File(ctx, c, f.Path, maxKeyFile)
		switch {
		case errors.Is(err, ErrNotFile) && f.Change == api.Modified:
			s.Logf("service: %s: a changed file can't be read to hide keys, so its whole diff is hidden: %v", r.ID, err)
			return hideChange(f.Unified), nil
		case errors.Is(err, ErrNotFile): // the diff holds all of it
		case err != nil:
			return "", err
		}
		text[i] = string(b)
	}
	return redactChange(ctx, f.Unified, text[0], text[1])
}

// lessSaved is u for everybody but a person at the front. What was undone, lost, kept or put back says
// which values there are, which alarms are shelved and what is substituted now. Left is that the unit may
// run with the values of a deleted one, and that a put-back could not be finished: they name nothing.
func lessSaved(u contract.UnitApply) contract.UnitApply {
	var left []contract.UndoneLine
	if u.Lost != nil {
		for _, l := range u.Lost.Lines {
			if l.Kind == contract.LostUntold || l.Kind == contract.LostNotBack {
				left = append(left, contract.UndoneLine{Kind: l.Kind})
			}
		}
	}
	u.Undone, u.Lost, u.Stays, u.PutBack, u.SetInit = nil, nil, nil, nil, nil
	if left != nil {
		u.Lost = &contract.Lost{Lines: left}
	}
	return u
}

// bare is the card without its diff, as c may see it.
func (s *Service) bare(c api.Caller, r store.Request) api.Detail {
	r.Normalize()
	if c.From != authz.Front {
		r.Stays, r.Values, r.ValuesVersion = nil, nil, 0
		if r.Decision != nil && len(r.Decision.Values) > 0 {
			d := *r.Decision
			d.Values = nil
			r.Decision = &d
		}
		if r.Apply != nil {
			a := *r.Apply
			a.Units = slices.Clone(a.Units)
			for i, u := range a.Units {
				a.Units[i] = lessSaved(u)
			}
			r.Apply = &a
		}
	}
	// The lease is shown by its view only, and a round's lease id and
	// upload token id never leave the server.
	lease := api.ViewOf(r.Lease)
	r.Lease = nil
	if a := r.AgainBy(); a != nil && r.Again == nil { // an older Reef's place for it
		d, n := *r.Decision, *r.Decision.ApplyNow
		n.Again, d.ApplyNow = nil, &n
		r.Again, r.Decision = a, &d
	}
	for i := range r.Rounds {
		r.Rounds[i].Lease, r.Rounds[i].UploadToken, r.Rounds[i].DrawingBack = "", "", nil
	}
	if r.Apply != nil && r.Apply.Units == nil { // a plant with no unit: a list for the card all the same
		a := *r.Apply
		a.Units = []contract.UnitApply{}
		r.Apply = &a
	}
	shown := r
	shown.State = r.Shown()
	// A record that ended while the server had CI keeps CI's words: they happened.
	if b := s.Builder; r.Remote != nil && b.Remote != nil && !b.Remote.HasCI() {
		g := *r.Remote
		pending := r.State == store.Approved && onItsWay(&g) || r.State == store.Applying && !g.MainPushed
		if g.WithoutCI || pending {
			if !g.WithoutCI && onItsWay(&g) {
				dropCIWords(&g)
			}
			g.NoCI, g.URL, shown.Remote = true, "", &g
		}
	}
	reverts, _ := r.RevertOf.IDs() // the text is in the answer as well
	d := api.Detail{Request: shown, Reverts: reverts, Lease: lease, CostUSD: spent(r), Twins: s.Builder.TwinLinks(r.ID), Diff: emptyDiff()}
	if l := r.Latest(); l != nil {
		d.Round, d.Commit, d.Tree, d.TimedOut = l.N, l.Commit, l.Tree, l.TimedOut
		d.Moves = movesOf(r)
	}
	return d
}

func emptyDiff() api.Diff {
	return api.Diff{Screens: []api.FileDiff{}, Logic: []api.FileDiff{}, Tests: []api.FileDiff{},
		Config: []api.FileDiff{}, System: []api.FileDiff{}}
}

// DiffKind names the group of api.Diff a path belongs in: units/<u>/hmi
// is screens, units/<u>/programs logic, units/<u>/tests and every suite of
// naut test tests, whatever they hold. Any other file of a unit, as in its root, goes by
// what it is: a program, a drawing for a screen, or else config. Everything outside units/
// is the system.
func DiffKind(p string) string {
	if UnitOf(p) == "" {
		return "system"
	}
	if IsSuite(p) {
		return "tests"
	}
	if parts := strings.SplitN(path.Clean(p), "/", 4); len(parts) == 4 {
		switch parts[2] {
		case "hmi":
			return "screens"
		case "programs":
			return "logic"
		case "tests":
			return "tests"
		}
	}
	low := strings.ToLower(p)
	switch path.Ext(low) {
	case ".st", ".ld", ".fbd", ".sfc":
		return "logic"
	}
	if strings.HasSuffix(low, ".mimic.json") {
		return "screens"
	}
	return "config"
}

func addDiff(d *api.Diff, f api.FileDiff) {
	f.Diagram = DiagramFile(f.Path)
	switch DiffKind(f.Path) {
	case "screens":
		d.Screens = append(d.Screens, f)
	case "logic":
		d.Logic = append(d.Logic, f)
	case "tests":
		d.Tests = append(d.Tests, f)
	case "config":
		d.Config = append(d.Config, f)
	default:
		d.System = append(d.System, f)
	}
}

// act runs one person action as a transition, then wakes the builder and
// answers the updated detail. The action is done once the transition is:
// if the diff can't be read then, the answer is the card without it, never
// an error that reads as the action failing. No state an
// action leads to can be approved, and the card reloads with Get. may are
// the kinds of caller the action is open to: each action says its own.
func (s *Service) act(ctx context.Context, c api.Caller, may []authz.Kind, id string, to store.State, fn func(*store.Request) error) (api.Detail, error) {
	if err := only(c, may...); err != nil {
		return api.Detail{}, err
	}
	if !store.ValidID(id) {
		return api.Detail{}, store.ErrNotFound
	}
	r, err := s.Store.Transition(id, to, fn)
	if err != nil {
		return api.Detail{}, err
	}
	return s.acted(ctx, c, r, to)
}

// acted is the answer to a call that brought r to the state to.
func (s *Service) acted(ctx context.Context, c api.Caller, r store.Request, to store.State) (api.Detail, error) {
	s.Builder.Wake()
	d, err := s.detail(ctx, c, r)
	if err != nil {
		s.Logf("service: %s: %s done, its diff unread: %v", r.ID, to, err)
		return s.bare(c, r), nil
	}
	return d, nil
}

// Answer implements api.Service: answers to the latest round's questions
// queue the request again. Only the questions the agent asked can be
// answered; the question text is the round's, not the browser's. An agent
// answers all of them or none: the card asks that of a person, and a question
// left out would go unanswered into the next round.
func (s *Service) Answer(ctx context.Context, c api.Caller, id string, b api.AnswerBody) (api.Detail, error) {
	if err := only(c, says...); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	return s.act(ctx, c, says, id, store.Queued, store.From(store.Questions, func(r *store.Request) error {
		if err := ownerOnly(c, r, "answers its questions", "answer its questions"); err != nil {
			return err
		}
		l := r.Latest()
		if l == nil || len(l.Questions) == 0 {
			return &store.WrongStateError{State: r.Shown(), Why: "the latest round asked nothing"}
		}
		// A round kept by a Reef from before can ask the same words more
		// than once, apart from space at the ends: each asking takes its own
		// answer, in order, and only all of them say which is which.
		asked := map[string][]string{}
		for _, q := range l.Questions {
			asked[strings.TrimSpace(q)] = append(asked[strings.TrimSpace(q)], q)
		}
		if err := s.Builder.spentCap(*r, "answer"); err != nil {
			return err
		}
		var got []store.Answer
		given, filled := map[string]int{}, map[string]int{}
		for _, qa := range b.Answers {
			k := strings.TrimSpace(qa.Q)
			same, ok := asked[k]
			if !ok {
				return verr("an answer is to a question the agent didn't ask")
			}
			a, err := said(c, qa.A, maxAnswerText)
			if err != nil {
				return err
			}
			n := given[k]
			given[k]++
			if a == "" || len(same) == 1 && filled[k] > 0 {
				continue
			}
			filled[k]++
			got = append(got, store.Answer{Round: l.N, Q: same[min(n, len(same)-1)], A: a, By: c.User, Via: c.Token, Contained: l.QuestionsContained})
		}
		for k, same := range asked {
			if len(same) > 1 && given[k] > 0 && (given[k] != len(same) || filled[k] != len(same)) {
				return verr(fmt.Sprintf("%d questions of the round are in the same words: answer every one of them, in their order", len(same)))
			}
		}
		if len(got) == 0 {
			return verr("no answers")
		}
		if c.From == authz.Agent && len(got) < len(l.Questions) {
			return verr("answer every question of the round, in one call")
		}
		if err := startsRound(c, r); err != nil {
			return err
		}
		r.Answers = append(r.Answers, got...)
		r.NextRound = store.RoundAnswers
		return nil
	}))
}

// Comment implements api.Service: a comment on the card starts the next
// round on the same branch. It acts only on a request in review, so it
// can't re-queue one approved a moment before.
func (s *Service) Comment(ctx context.Context, c api.Caller, id string, b api.CommentBody) (api.Detail, error) {
	if err := only(c, says...); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	text, err := said(c, b.Text, maxCommentText)
	if err != nil {
		return api.Detail{}, err
	}
	if text == "" {
		return api.Detail{}, verr("the comment is empty")
	}
	return s.act(ctx, c, says, id, store.Queued, store.From(store.Review, func(r *store.Request) error {
		if r.RevertOf != "" {
			// A revert runs no agent, so there is no one to comment to:
			// reject it, or approve it.
			return &store.WrongStateError{State: r.Shown(), Why: "a revert takes no comments"}
		}
		if err := ownerOnly(c, r, "comments on it", "comment on it"); err != nil {
			return err
		}
		if err := s.Builder.spentCap(*r, "comment"); err != nil {
			return err
		}
		if err := startsRound(c, r); err != nil {
			return err
		}
		on := latestN(*r)
		if b.Round > 0 && b.Round < on {
			on = b.Round // written on an older card
		}
		r.Comments = append(r.Comments, store.Comment{Round: on, By: c.User, Via: c.Token, At: s.Now().UTC(), Text: text})
		r.NextRound = store.RoundComment
		return nil
	}))
}

// Approve implements api.Service: one compare-and-set (store.Approval).
func (s *Service) Approve(ctx context.Context, c api.Caller, id string, b api.ApproveBody) (api.Detail, error) {
	if err := only(c, onCard...); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	if b.Override != "" {
		// Before the store's write, since it asks git. What it looks at is fixed by the
		// round that the approval names, and that is compared inside the write.
		r, err := s.get(id)
		if err != nil {
			return api.Detail{}, err
		}
		if o, _ := r.Override(); o != nil || len(r.CutLinks()) > 0 { // otherwise CheckApprove has the reason
			plain, err := s.Builder.plainUndo(ctx, r)
			if err != nil {
				return api.Detail{}, err
			}
			if !plain {
				return api.Detail{}, &store.WrongStateError{State: r.Shown(), Why: notPlain(r)}
			}
			switch moved, looked := s.nautNow(ctx); {
			case !looked:
				return api.Detail{}, &store.WrongStateError{State: r.Shown(), Why: whyNautUnseen}
			case moved:
				return api.Detail{}, &store.WrongStateError{State: r.Shown(), Why: whyNautMoved}
			}
		}
	}
	if err := s.keepsBuilder(ctx, id, b.Commit); err != nil {
		return api.Detail{}, err
	}
	// Worked out from the files before the store's write, which takes it only for the same values. The commit is the one
	// that the approval names, and the write compares that.
	looked, has := -1, []store.SetValue(nil)
	if r, err := s.get(id); err != nil {
		return api.Detail{}, err
	} else if r.CheckApprove(b.Round, b.Commit, b.Tree, b.Override) == nil {
		if has, err = s.Builder.approvesValues(ctx, r); err != nil {
			return api.Detail{}, err
		}
		looked = r.ValuesVersion
	}
	at := s.Now().UTC()
	settle, err := s.Builder.choosePutBack(ctx, id, at, b)
	if err != nil {
		return api.Detail{}, err
	}
	approved := false
	defer func() { settle(approved) }()
	var stays []contract.UnitStays
	if r, err := s.get(id); err == nil {
		if r.CheckApprove(b.Round, b.Commit, b.Tree, b.Override) == nil && s.Builder.setAsideSince(r) {
			return api.Detail{}, &store.WrongStateError{State: r.Shown(), Why: whySetAside}
		}
		stays = s.Builder.staysOf(ctx, r)
	}
	if r, err := s.get(id); err != nil {
		return api.Detail{}, err
	} else if r.CheckApprove(b.Round, b.Commit, b.Tree, b.Override) == nil { // else the approval says what is wrong
		if err := s.Builder.sawByHand(ctx, r, b.ByHand); err != nil {
			return api.Detail{}, err
		}
	}
	holds := s.Builder.knownHolds(b.Holds)
	approve := store.Approval(c.User, at, b.Round, b.Commit, b.Tree, b.Override)
	var overrode *store.Overrode
	var cut []string
	resume := func() {}
	if err := only(c, decides...); err != nil {
		return api.Detail{}, err
	}
	// From the stop to the write. Of two approvals at once the one that fails would else take away the stop of the
	// other, and "Try again" on the change could clear it in between.
	s.Builder.clickMu.Lock()
	unlock := sync.OnceFunc(s.Builder.clickMu.Unlock)
	defer unlock()
	if r, err := s.get(id); err != nil {
		return api.Detail{}, err
	} else if notForPicker(c, &r) == nil && r.CheckApprove(b.Round, b.Commit, b.Tree, b.Override) == nil {
		if resume, err = s.Builder.stopFor(r, c.User); err != nil {
			return api.Detail{}, err
		}
	}
	defer func() {
		if !approved {
			resume()
		}
	}()
	r, err := s.Store.Transition(id, store.Approved, func(r *store.Request) error {
		if err := notForPicker(c, r); err != nil {
			return err
		}
		if err := approve(r); err != nil {
			return err
		}
		if looked != r.ValuesVersion && len(r.Values) > 0 {
			return &api.Error{Code: api.CodeStaleValues, Message: "a value of this change was set meanwhile, so it wasn't approved: look at it again"}
		}
		if len(r.Values) > 0 {
			r.Decision.Values = has
		}
		overrode, r.Stays, cut, r.Decision.ByHand = r.Decision.Overrode, stays, r.CutLinks(), b.ByHand
		r.Decision.Holds = holds
		return nil
	})
	if err != nil {
		return api.Detail{}, err
	}
	approved = true
	unlock()
	if len(cut) > 0 {
		s.Logf("service: %s: %s approved it although it breaks links: %s", id, oneLine(c.User), oneLine(strings.Join(cut, "; ")))
	}
	if overrode != nil {
		s.Logf("service: %s: %s approved it although checks failed: %s", id, oneLine(c.User), overrodeText(overrode))
	}
	return s.acted(ctx, c, r, store.Approved)
}

// keepsBuilder refuses a commit whose system.yaml this Reef could not start on again: one
// that takes its instance out, or gives the builder role to another. It refuses one that
// moves a unit between instances too. A file that can't be
// read is the checks' to say.
func (s *Service) keepsBuilder(ctx context.Context, id, commit string) error {
	if s.Builder.System == nil || commit == "" {
		return nil
	}
	sys, err := s.Builder.System(commit)
	if err != nil {
		return nil
	}
	r, gerr := s.get(id)
	if gerr != nil {
		return gerr
	}
	if why, err := s.Builder.keepsRole(ctx, r.Base, sys); err != nil {
		return err
	} else if why != "" {
		return &store.WrongStateError{State: r.Shown(), Why: why}
	}
	if l := r.Latest(); l == nil || l.Commit != commit {
		return nil // a stale round, which the approval itself says
	}
	if why, err := s.Builder.cantMerge(ctx, r, r.Base, commit); err != nil {
		return err
	} else if why != "" {
		return &store.WrongStateError{State: r.Shown(), Why: why}
	}
	return nil
}

// ApplyNow implements api.Service: a person puts an approved revert on the plant before the
// git server has it. It is a decision like Approve: the front's session and a person,
// nothing else.
func (s *Service) ApplyNow(ctx context.Context, c api.Caller, id string, b api.ApplyNowBody) (api.Detail, error) {
	return s.toPlant(ctx, c, id, func() (store.Request, error) { return s.Builder.ApplyNow(ctx, id, c.User, ApplySeen(b)) })
}

// ApplyAgain implements api.Service: a person puts a merge that some unit didn't take
// on the plant once more.
func (s *Service) ApplyAgain(ctx context.Context, c api.Caller, id string, b api.ApplyAgainBody) (api.Detail, error) {
	return s.toPlant(ctx, c, id, func() (store.Request, error) { return s.Builder.ApplyAgain(ctx, id, c.User, b.Result) })
}

// Rollout implements api.Service: a person stops a change on its way from one instance to the next, or
// has it go on.
func (s *Service) Rollout(ctx context.Context, c api.Caller, id string, b api.RolloutBody) (api.Detail, error) {
	return s.toPlant(ctx, c, id, func() (store.Request, error) { return s.Builder.Rollout(ctx, id, c.User, b) })
}

// toPlant asks both walls, then sends.
func (s *Service) toPlant(ctx context.Context, c api.Caller, id string, send func() (store.Request, error)) (api.Detail, error) {
	if err := only(c, onCard...); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	if !store.ValidID(id) {
		return api.Detail{}, store.ErrNotFound
	}
	// The second wall, as act is for Approve and Reject.
	if err := only(c, decides...); err != nil {
		return api.Detail{}, err
	}
	r, err := send()
	if err != nil {
		return api.Detail{}, err
	}
	d, err := s.detail(ctx, c, r)
	if err != nil {
		s.Logf("service: %s: on its way to the plant, its diff unread: %v", id, err)
		return s.bare(c, r), nil
	}
	return d, nil
}

// Reject implements api.Service: from queued, questions or review. The
// decision goes on the record in the same step, so the builder commits
// the rejection's record file.
func (s *Service) Reject(ctx context.Context, c api.Caller, id string, b api.RejectBody) (api.Detail, error) {
	if err := only(c, onCard...); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	reason := cleanText(b.Reason, maxReasonText, true)
	// The requester may reject a request someone else picked up: a reject
	// ends it and carries no words to any round, and it is how they get it
	// back once a round has run and drop is closed.
	return s.act(ctx, c, decides, id, store.Rejected, store.FromAny([]store.State{store.Queued, store.Questions, store.Review}, func(r *store.Request) error {
		r.Decision = &store.Decision{Kind: store.Reject, By: c.User, At: s.Now().UTC(), Round: latestN(*r), Reason: reason}
		return nil
	}))
}

// Stop implements api.Service: a person ends a wait on the remote, or withdraws a
// request that is checked or approved. It is a decision like Reject: the front's
// session and a person, nothing else.
func (s *Service) Stop(ctx context.Context, c api.Caller, id string, b api.StopBody) (api.Detail, error) {
	if err := only(c, onCard...); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	if !store.ValidID(id) {
		return api.Detail{}, store.ErrNotFound
	}
	switch b.Phase {
	case api.StopCI, api.StopPush, api.StopChecks, api.StopMerge:
	default:
		return api.Detail{}, verr("phase is \"ci\", \"push\", \"checks\" or \"merge\": what the card showed")
	}
	// The second wall, as act is for Approve and Reject.
	if err := only(c, decides...); err != nil {
		return api.Detail{}, err
	}
	b.Reason = cleanText(b.Reason, maxReasonText, true)
	// Anyone may stop a picked-up request's wait or withdraw it, its requester too:
	// the wait holds main, which everyone shares, and a withdrawal is a reject.
	r, err := s.Builder.Stop(ctx, id, c.User, b)
	if err != nil {
		return api.Detail{}, err
	}
	d, err := s.detail(ctx, c, r)
	if err != nil {
		s.Logf("service: %s: stop done, its diff unread: %v", id, err)
		return s.bare(c, r), nil
	}
	return d, nil
}

// Revert implements api.Service: files a request that undoes an applied
// one, or several that go out together. Each request to revert must
// have been merged, and must not have an open revert already.
func (s *Service) Revert(ctx context.Context, c api.Caller, id string, b api.RevertBody) (api.CreateResponse, error) {
	if err := only(c, authz.Front); err != nil {
		return api.CreateResponse{}, err
	}
	if err := person(c); err != nil {
		return api.CreateResponse{}, err
	}
	target, err := s.get(id)
	if err != nil {
		return api.CreateResponse{}, err
	}
	if !canRevert(target) {
		return api.CreateResponse{}, &store.WrongStateError{State: target.Shown(), Why: "only an applied request can be reverted"}
	}
	// The card said so if it knew. Without an answer the revert is filed, and tried in its turn.
	u := s.Builder.Undo(ctx, target)
	if u != nil && (u.Out || u.Overlap && len(b.Together) == 0) {
		why := "it can't be taken out alone: a later change overlaps with it"
		if u.Gone != nil {
			why = "request " + u.Gone.ID + " has taken it out already"
		} else if u.Out {
			why = "main no longer has this change"
		}
		return api.CreateResponse{}, &store.WrongStateError{State: target.Shown(), Why: why}
	}
	ids := []string{id}
	if len(b.Together) > 0 {
		// Filed is only what the person saw: neither more nor less, whatever is in the way by now.
		ids = nil
		if u != nil {
			for _, x := range u.Together {
				ids = append(ids, x.ID)
			}
		}
		why := ""
		switch {
		case u == nil, u.Unsure && len(u.Together) == 0, !u.Clean && !u.Overlap:
			why = "Reef can't say right now what goes out together, so nothing was filed. Try again"
		case !slices.Equal(ids, b.Together):
			why = "what goes out together isn't what the card showed, so nothing was filed. Look at it again"
		}
		if why != "" {
			return api.CreateResponse{}, &store.WrongStateError{State: target.Shown(), Why: why}
		}
	}
	// These words are Reef's, so they don't repeat a key, or the start of one
	// where the title was cut.
	was := listTitle(target)
	t := cleanText("Revert: "+was, maxTitle, false)
	text := "Revert request " + id + ": " + was
	if len(ids) > 1 {
		t = cleanText(fmt.Sprintf("Revert %d changes: %s", len(ids), was), maxTitle, false)
		text = "Revert these requests together, newest first:"
		for _, x := range u.Together {
			text += "\n- " + x.ID + ": " + x.Title
		}
	}
	r := store.Request{Title: t, Text: text, By: c.User, State: store.Queued,
		Where: store.Where{Instance: s.InstanceName, Unit: target.Where.Unit, Page: target.Where.Page}, RevertOf: store.Reverts(ids...)}
	// One open revert per request: checked under the create lock, so a
	// double click files one.
	s.Builder.clickMu.Lock() // not beside a click that puts the target on the plant once more
	nid, err := s.create(r, nil, func() error {
		all, err := s.Store.List()
		if err != nil {
			return err
		}
		by := byID(all)
		if x := by[id]; x == nil || x.State != target.State {
			return &store.WrongStateError{State: target.Shown(), Why: "the request has moved on"}
		}
		if x := openRevert(all, id); x != "" {
			return &store.WrongStateError{State: target.Shown(), Why: "request " + x + " is reverting it already"}
		}
		for _, id := range ids {
			if x := by[id]; x == nil || !canRevert(*x) {
				return &store.WrongStateError{State: target.Shown(), Why: "request " + id + ", which goes out with it, has moved on"}
			}
			if x := openRevert(all, id); x != "" {
				return &store.WrongStateError{State: target.Shown(), Why: "request " + x + " is reverting " + id + " already, which goes out with it"}
			}
		}
		return nil
	}, nil)
	s.Builder.clickMu.Unlock()
	if err != nil {
		return api.CreateResponse{}, err
	}
	s.Builder.Wake()
	return api.CreateResponse{ID: nid}, nil
}

// Instance implements api.Service.
func (s *Service) Instance(ctx context.Context, c api.Caller) (api.InstanceStatus, error) {
	if err := only(c, authz.Front, authz.Agent); err != nil {
		return api.InstanceStatus{}, err
	}
	st := api.InstanceStatus{Instance: s.InstanceName}
	if s.Status != nil {
		var err error
		if st, err = s.Status(ctx); err != nil {
			return api.InstanceStatus{}, err
		}
	}
	if st.Units == nil {
		st.Units = []api.UnitStatus{}
	}
	if c.From != authz.Front {
		st.Units = slices.Clone(st.Units)
		for i, u := range st.Units {
			if u.LastApply != nil {
				a := lessSaved(*u.LastApply)
				st.Units[i].LastApply = &a
			}
		}
	}
	return s.WithRunners(st), nil
}

// Events implements api.Service: the latest round's agent events so far.
func (s *Service) Events(ctx context.Context, c api.Caller, id string) (api.EventsResponse, error) {
	if err := only(c, authz.Front); err != nil {
		return api.EventsResponse{}, err
	}
	r, err := s.get(id)
	if err != nil {
		return api.EventsResponse{}, err
	}
	n := latestN(r)
	return api.EventsResponse{Round: n, Events: s.hub.events(id, n)}, nil
}

// Lost implements api.Service. The result has the names only, since it goes to main and to the
// git server; the values never leave this machine another way.
func (s *Service) Lost(ctx context.Context, c api.Caller, id string) (api.LostResponse, error) {
	if err := only(c, authz.Front); err != nil {
		return api.LostResponse{}, err
	}
	r, err := s.get(id)
	if err != nil {
		return api.LostResponse{}, err
	}
	if err := mayRead(c, r); err != nil {
		return api.LostResponse{}, err
	}
	out := api.LostResponse{Units: map[string]api.LostUnit{}}
	if r.State == store.Review {
		out.Units = s.Builder.savedValues(ctx, r)
		out.Reverted = s.Builder.revertedLost(ctx, r)
		return out, nil
	}
	out.Chosen, out.ChosenInit = s.Builder.chosen(r)
	if r.Apply == nil || s.LostValues == nil {
		return out, nil
	}
	for _, u := range r.Apply.Units {
		if u.Lost != nil || u.Stays != nil {
			out.Units[u.Unit] = s.LostValues(ctx, u)
		}
	}
	return out, nil
}

// Diagram implements api.Service: the models of one file of the request's
// diff. It takes the same rights as the card, and answers only a path the
// diff holds and marks as a diagram, so a caller can't name any file of the
// repo. A request with no diff, or a missing file, is not_found.
func (s *Service) Diagram(ctx context.Context, c api.Caller, id, p string) (api.DiagramResponse, error) {
	if err := only(c, authz.Front); err != nil {
		return api.DiagramResponse{}, err
	}
	r, err := s.get(id)
	if err != nil {
		return api.DiagramResponse{}, err
	}
	if err := mayRead(c, r); err != nil {
		return api.DiagramResponse{}, err
	}
	commit := tip(r)
	notFound := &api.Error{Code: api.CodeNotFound, Message: "no such file in this request's change"}
	if r.NextRound == store.RoundRebase || commit == "" || commit == r.Base || r.Base == "" || !DiagramFile(p) {
		return api.DiagramResponse{}, notFound
	}
	files, err := s.Builder.WS.Diff(ctx, r.Base, commit)
	if err != nil {
		return api.DiagramResponse{}, err
	}
	found := false
	for _, f := range files {
		if f.Path == p {
			found = true
		}
	}
	if !found {
		return api.DiagramResponse{}, notFound
	}
	if s.Diagrams == nil {
		why := "diagrams are not set up on this server"
		return api.DiagramResponse{Path: p, Round: latestN(r), Commit: commit, Base: api.DiagramSide{Fallback: why}, Head: api.DiagramSide{Fallback: why}}, nil
	}
	resp := s.Diagrams.Diagram(ctx, r.Base, commit, p)
	resp.Round, resp.Commit = latestN(r), commit
	return resp, nil
}

// LogicDiagram implements api.Service. The commit is the one the unit runs,
// read once and used for the task lookup, the file, the model and the answer,
// so an apply halfway can't mix two commits. A unit that does not run, or a
// task it does not have, is not_found.
func (s *Service) LogicDiagram(ctx context.Context, c api.Caller, unit, task string) (api.LogicDiagramResponse, error) {
	if err := only(c, authz.Front, authz.Unit); err != nil {
		return api.LogicDiagramResponse{}, err
	}
	if c.From == authz.Unit && unit != c.Unit {
		return api.LogicDiagramResponse{}, &api.Error{Code: api.CodeForbidden, Message: "not allowed from this page"}
	}
	notFound := &api.Error{Code: api.CodeNotFound, Message: "no such unit or task"}
	if s.Running == nil {
		return api.LogicDiagramResponse{}, notFound
	}
	commit := s.Running()[unit]
	if commit == "" {
		return api.LogicDiagramResponse{}, notFound
	}
	if task == "" {
		task = "main"
	}
	if s.Logic == nil {
		why := "diagrams are not set up on this server"
		return api.LogicDiagramResponse{Unit: unit, Task: task, Commit: commit, Diagram: api.DiagramSide{Fallback: why}}, nil
	}
	resp, err := s.Logic.Logic(ctx, commit, unit, task)
	if err != nil {
		return api.LogicDiagramResponse{}, err
	}
	resp.Unit, resp.Task, resp.Commit = unit, task, commit
	return resp, nil
}

// Subscribe implements api.Service.
func (s *Service) Subscribe(ctx context.Context, c api.Caller, lastEventID string) (<-chan api.StreamEvent, error) {
	if err := only(c, authz.Front, authz.Unit); err != nil {
		return nil, err
	}
	return s.hub.subscribe(ctx, c, lastEventID), nil
}
