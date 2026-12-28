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
	s := &Service{Status: func(context.Context) api.InstanceStatus { return api.InstanceStatus{Instance: "b"} }}
	v, iface := reflect.ValueOf(s), reflect.TypeFor[api.Service]()
	n := 0
	for i := range iface.NumMethod() {
		m := iface.Method(i)
		if m.Name == "Instance" || m.Name == "Subscribe" {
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
	if n < 15 {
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
