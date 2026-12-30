package follow

import (
	"context"
	"io"
	"strconv"
	"sync"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/store"
)

// Service is what a following instance answers on the API: how its units are, and nothing of
// requests. Those are made, checked and approved on the builder.
type Service struct {
	Status func(ctx context.Context) api.InstanceStatus

	mu   sync.Mutex
	seq  uint64
	subs map[chan api.StreamEvent]bool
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
	e := api.StreamEvent{Seq: strconv.FormatUint(s.seq, 10), Name: api.EventInstance, Instance: &st}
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

func (*Service) Create(context.Context, api.Caller, api.CreateInput) (api.CreateResponse, error) {
	return api.CreateResponse{}, no()
}

func (*Service) List(context.Context, api.Caller, api.ListQuery) (api.ListResponse, error) {
	return api.ListResponse{}, no()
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
