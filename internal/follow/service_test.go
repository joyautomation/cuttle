package follow

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
)

// Whatever api.Service has, now or later, is refused here, but for the four that a page needs.
func TestAFollowerTakesNoRequests(t *testing.T) {
	for _, f := range []Filer{nil, &fakeFiler{}} { // one that passes requests on does nothing more
		takesNone(t, f)
	}
}

func takesNone(t *testing.T, f Filer) {
	t.Helper()
	s := &Service{Filer: f, Status: func(context.Context) api.InstanceStatus { return api.InstanceStatus{Instance: "b"} }}
	v, iface := reflect.ValueOf(s), reflect.TypeFor[api.Service]()
	n := 0
	for i := range iface.NumMethod() {
		m := iface.Method(i)
		if m.Name == "Instance" || m.Name == "Subscribe" || f != nil && (m.Name == "Create" || m.Name == "List") {
			continue
		}
		args := []reflect.Value{reflect.ValueOf(t.Context())}
		for j := 1; j < m.Type.NumIn(); j++ {
			args = append(args, reflect.Zero(m.Type.In(j)))
		}
		out := v.MethodByName(m.Name).Call(args)
		err, _ := out[len(out)-1].Interface().(error)
		var e *api.Error
		if !errors.As(err, &e) || e.Code != api.CodeWrongState && !(m.Name == "Attachment" && e.Code == api.CodeNotFound) {
			t.Errorf("%s: %v", m.Name, err)
		}
		n++
	}
	if n < 13 {
		t.Errorf("only %d were asked", n)
	}
	if st, err := s.Instance(t.Context(), api.Caller{}); err != nil || st.Instance != "b" {
		t.Errorf("instance: %+v %v", st, err)
	}
}

func TestAFollowersStream(t *testing.T) {
	s := &Service{}
	c := api.Caller{From: authz.Front}
	if _, err := s.Subscribe(t.Context(), api.Caller{}, ""); err == nil {
		t.Error("a caller from nowhere got the stream")
	}
	ctx, cancel := context.WithCancel(t.Context())
	quick, err := s.Subscribe(ctx, c, "")
	if err != nil {
		t.Fatal(err)
	}
	back, err := s.Subscribe(t.Context(), c, "7")
	if err != nil {
		t.Fatal(err)
	}
	if e := <-back; e.Name != api.EventReset {
		t.Errorf("a page that comes back: %+v", e)
	}
	s.Publish(api.InstanceStatus{Instance: "b"})
	for _, ch := range []<-chan api.StreamEvent{quick, back} {
		if e := <-ch; e.Name != api.EventInstance || e.Instance.Instance != "b" || e.Seq == "" {
			t.Errorf("%+v", e)
		}
	}
	// back reads no more: it is cut off, and the other one isn't held up.
	for range 20 {
		s.Publish(api.InstanceStatus{Instance: "b"})
		<-quick
	}
	n := 0
	for range back {
		n++
	}
	if n == 0 || n > 8 {
		t.Errorf("the slow page got %d", n)
	}
	cancel()
	select {
	case _, ok := <-quick:
		if ok {
			t.Error("an event after the page left")
		}
	case <-time.After(5 * time.Second):
		t.Error("the stream of a page that left stays open")
	}
	s.Publish(api.InstanceStatus{})
}

type fakeFiler struct {
	unit string
	in   api.CreateInput
	err  error
	list api.FiledList
	n    int
}

func (f *fakeFiler) Create(_ context.Context, unit string, in api.CreateInput) (api.FiledResponse, error) {
	f.unit, f.in, f.n = unit, in, f.n+1
	return api.FiledResponse{ID: "r-1", Already: true}, f.err
}
func (f *fakeFiler) Filed(context.Context) (api.FiledList, error) { f.n++; return f.list, f.err }

// With a Filer a page's request goes to the builder with the unit whose page it was, and a
// unit's page lists that unit's.
func TestAFollowerPassesRequestsOn(t *testing.T) {
	f := &fakeFiler{list: api.FiledList{Front: "https://c.example", Requests: []api.FiledRequest{
		{ID: "r-3", Title: "of the front", State: "queued", Waiting: "runner"}, {ID: "r-2", Title: "of well", State: "review", Unit: "well"}, {ID: "r-1", State: "review", Unit: "lift"}}}}
	s := &Service{Filer: f}
	front, well := api.Caller{From: authz.Front, User: "admin"}, api.Caller{From: authz.Unit, Unit: "well", User: "admin"}
	open, err := s.Subscribe(t.Context(), well, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Create(t.Context(), well, api.CreateInput{Text: "x", Unit: "lift"})
	if err != nil || r.ID != "r-1" || !r.Before || f.unit != "well" || f.in.Text != "x" {
		t.Errorf("create: %+v %v, for %q %+v", r, err, f.unit, f.in)
	}
	select {
	case e := <-open:
		if e.Name != api.EventReset || !api.Visible(well, e) {
			t.Errorf("an open page: %+v", e)
		}
	default:
		t.Error("an open page isn't told to read its list")
	}
	ids := func(c api.Caller) (out []string) {
		l, err := s.List(t.Context(), c, api.ListQuery{})
		if err != nil || l.Builder == nil || l.Builder.Front != "https://c.example" {
			t.Fatalf("list: %+v %v", l, err)
		}
		for _, r := range l.Requests {
			out = append(out, r.ID+" "+r.Title+" "+string(r.State)+" "+r.Waiting)
		}
		return out
	}
	if got := ids(front); !reflect.DeepEqual(got, []string{"r-3 of the front queued runner", "r-2 of well review ", "r-1  review "}) {
		t.Errorf("the front: %q", got)
	}
	if got := ids(well); !reflect.DeepEqual(got, []string{"r-2 of well review "}) {
		t.Errorf("well's page: %q", got)
	}
	f.err = errors.New("x")
	if _, err := s.Create(t.Context(), front, api.CreateInput{}); err == nil || len(open) != 0 {
		t.Errorf("refused: %v, and %d events", err, len(open))
	}
	n := f.n
	for _, c := range []api.Caller{{}, {From: authz.Service}, {From: authz.Agent}, {From: authz.Follower}, {From: authz.Twin}} {
		if _, err := s.Create(t.Context(), c, api.CreateInput{}); err == nil {
			t.Errorf("%q creates", c.From)
		}
		if _, err := s.List(t.Context(), c, api.ListQuery{}); err == nil {
			t.Errorf("%q lists", c.From)
		}
	}
	if f.n != n {
		t.Error("the builder was asked for one that may not")
	}
}
