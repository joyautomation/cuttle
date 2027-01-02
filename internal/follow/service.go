package follow

import (
	"context"
	"io"
	"strconv"
	"sync"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/store"
)

// Service is what a following instance answers on the API: how its units are. Requests are
// checked and approved on the builder. With a Filer its pages can file them there, and see
// what became of those.
type Service struct {
	Status func(ctx context.Context) api.InstanceStatus
	// Filer passes requests on to the builder. Nil: none can be made here.
	Filer Filer

	mu   sync.Mutex
	seq  uint64
	subs map[chan api.StreamEvent]bool
}

// Filer is report.Filer.
type Filer interface {
	Create(ctx context.Context, unit string, in api.CreateInput) (api.FiledResponse, error)
	Filed(ctx context.Context) (api.FiledList, error)
}

var _ api.Service = (*Service)(nil)

func no() error {
	return &api.Error{Code: api.CodeWrongState, Message: "this instance runs what the builder has signed for it. Requests are made and approved on the builder"}
}

// Instance implements api.Service.
func (s *Service) Instance(ctx context.Context, _ api.Caller) (api.InstanceStatus, error) {
	return s.Status(ctx), nil
}

// Publish sends the instance's status to every page that is open at the front.
func (s *Service) Publish(st api.InstanceStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	s.send(api.StreamEvent{Seq: strconv.FormatUint(s.seq, 10), Name: api.EventInstance, Instance: &st})
}

// send gives e to every page that is open. s.mu is held.
func (s *Service) send(e api.StreamEvent) {
	for ch := range s.subs {
		select {
		case ch <- e:
		default: // it fell behind: cut off, it comes back and reads all
			delete(s.subs, ch)
			close(ch)
		}
	}
}

// Subscribe implements api.Service. A page that comes back is told to read all again.
func (s *Service) Subscribe(ctx context.Context, c api.Caller, last string) (<-chan api.StreamEvent, error) {
	if c.From != authz.Front && c.From != authz.Unit {
		return nil, no()
	}
	ch := make(chan api.StreamEvent, 8)
	if last != "" {
		ch <- api.StreamEvent{Name: api.EventReset}
	}
	s.mu.Lock()
	if s.subs == nil {
		s.subs = map[chan api.StreamEvent]bool{}
	}
	s.subs[ch] = true
	s.mu.Unlock()
	context.AfterFunc(ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.subs[ch] {
			delete(s.subs, ch)
			close(ch)
		}
	})
	return ch, nil
}

// Create implements api.Service: it files the request on the builder. The unit is the one
// whose page the call came from.
func (s *Service) Create(ctx context.Context, c api.Caller, in api.CreateInput) (api.CreateResponse, error) {
	if s.Filer == nil || c.From != authz.Front && c.From != authz.Unit {
		return api.CreateResponse{}, no()
	}
	r, err := s.Filer.Create(ctx, c.Unit, in)
	if err != nil {
		return api.CreateResponse{}, err
	}
	// The builder sends no events here: the open pages read their list again.
	s.mu.Lock()
	s.send(api.StreamEvent{Name: api.EventReset})
	s.mu.Unlock()
	return api.CreateResponse{ID: r.ID, Before: r.Already}, nil
}

// List implements api.Service: what this instance filed. A unit's page gets its own unit's,
// as on the builder.
func (s *Service) List(ctx context.Context, c api.Caller, _ api.ListQuery) (api.ListResponse, error) {
	if s.Filer == nil || c.From != authz.Front && c.From != authz.Unit {
		return api.ListResponse{}, no()
	}
	l, err := s.Filer.Filed(ctx)
	if err != nil {
		return api.ListResponse{}, err
	}
	out := api.ListResponse{Requests: []api.Summary{}, Builder: &api.BuilderPage{Front: l.Front}}
	for _, r := range l.Requests {
		if c.From == authz.Unit && r.Unit != c.Unit {
			continue
		}
		out.Requests = append(out.Requests, api.Summary{ID: r.ID, Title: r.Title, State: r.State, Unit: r.Unit,
			CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt, Waiting: r.Waiting})
	}
	return out, nil
}

func (*Service) Get(context.Context, api.Caller, string) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) Answer(context.Context, api.Caller, string, api.AnswerBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) Comment(context.Context, api.Caller, string, api.CommentBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) Approve(context.Context, api.Caller, string, api.ApproveBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) ApplyNow(context.Context, api.Caller, string, api.ApplyNowBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) ApplyAgain(context.Context, api.Caller, string, api.ApplyAgainBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) Rollout(context.Context, api.Caller, string, api.RolloutBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) ApprovePlan(context.Context, api.Caller, string, api.PlanBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) FileStep(context.Context, api.Caller, string, api.PlanStepBody) (api.CreateResponse, error) {
	return api.CreateResponse{}, no()
}

func (*Service) SteerPlan(context.Context, api.Caller, string, api.PlanSteerBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) Reject(context.Context, api.Caller, string, api.RejectBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) Stop(context.Context, api.Caller, string, api.StopBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) Revert(context.Context, api.Caller, string, api.RevertBody) (api.CreateResponse, error) {
	return api.CreateResponse{}, no()
}

func (*Service) Pickup(context.Context, api.Caller, string, api.PickupBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) Drop(context.Context, api.Caller, string) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) ValueList(context.Context, api.Caller, string, string) (api.ValuesResponse, error) {
	return api.ValuesResponse{}, no()
}

func (*Service) SetValues(context.Context, api.Caller, string, api.ValuesBody) (api.ValuesResponse, error) {
	return api.ValuesResponse{}, no()
}

func (*Service) ValuesRound(context.Context, api.Caller, string, api.ValuesRoundBody) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) StartTwin(context.Context, api.Caller, string) (api.TwinStarts, error) {
	return api.TwinStarts{}, no()
}

func (*Service) Share(context.Context, api.Caller, string) (api.Detail, error) {
	return api.Detail{}, no()
}

func (*Service) Events(context.Context, api.Caller, string) (api.EventsResponse, error) {
	return api.EventsResponse{}, no()
}

func (*Service) Lost(context.Context, api.Caller, string) (api.LostResponse, error) {
	return api.LostResponse{}, no()
}

func (*Service) Diagram(context.Context, api.Caller, string, string) (api.DiagramResponse, error) {
	return api.DiagramResponse{}, no()
}

func (*Service) LogicDiagram(context.Context, api.Caller, string, string) (api.LogicDiagramResponse, error) {
	return api.LogicDiagramResponse{}, &api.Error{Code: api.CodeWrongState, Message: "a following instance doesn't draw the logic yet: see it on the builder"}
}

func (*Service) Attachment(context.Context, string, string, string) (store.Attachment, io.ReadCloser, error) {
	return store.Attachment{}, nil, &api.Error{Code: api.CodeNotFound, Message: "not found"}
}
