package builder

import (
	"context"
	"reflect"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/store"
)

// agent is admin's own agent, with the personal access token "laptop".
var agent = api.Caller{User: "admin", From: authz.Agent, Token: "laptop"}

// callAll calls every api.Service method that takes a Caller, as c, with
// zero values for the rest, and returns each one's error code. It walks the
// interface, so a method added later is in it.
func callAll(t *testing.T, ctx context.Context, s api.Service, id string, c api.Caller) map[string]string {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	out := map[string]string{}
	v, it := reflect.ValueOf(s), reflect.TypeFor[api.Service]()
	for i := range it.NumMethod() {
		m := it.Method(i)
		if m.Name == "Attachment" {
			continue // takes no caller: the path's own token is the right
		}
		args := []reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(c)}
		if m.Type.NumIn() < 2 || m.Type.In(1) != reflect.TypeFor[api.Caller]() {
			t.Fatalf("%s takes no Caller second: say here who may call it", m.Name)
		}
		for j := 2; j < m.Type.NumIn(); j++ {
			a := reflect.New(m.Type.In(j)).Elem()
			if j == 2 && a.Kind() == reflect.String {
				a.SetString(id)
			}
			args = append(args, a)
		}
		res := v.MethodByName(m.Name).Call(args)
		err, _ := res[len(res)-1].Interface().(error)
		out[m.Name] = code(err)
	}
	return out
}

// agentMay are the api.Service methods an agent may call: one for each tool
// that uses it.
var agentMay = map[string]bool{"Instance": true, "List": true, "Get": true, "Create": true, "Answer": true, "Comment": true}

// An agent reads the instance and the requests, files, answers and comments,
// and is refused everything else, by the Service itself and not only by
// authz: no decision. The front, with the same arguments, is never refused as
// forbidden.
func TestAgentCallsOnlyItsMethods(t *testing.T) {
	e, s := svcSetup(t, editLift)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "Trip on high level"})
	if err != nil {
		t.Fatal(err)
	}
	got := callAll(t, e.ctx, s, res.ID, agent)
	for name, c := range got {
		if (c != api.CodeForbidden) != agentMay[name] {
			t.Errorf("%s as an agent: code %q, may: %v", name, c, agentMay[name])
		}
	}
	for _, name := range []string{"Approve", "Reject", "Stop", "Revert", "Pickup", "Drop", "Share", "Diagram", "Instance", "List", "Get"} {
		if _, ok := got[name]; !ok {
			t.Errorf("%s was not called", name)
		}
	}
	for name, c := range callAll(t, e.ctx, s, res.ID, front) {
		if c == api.CodeForbidden {
			t.Errorf("%s as the front is forbidden", name)
		}
	}
	// The agent's Create filed nothing. The front's had no text, so it filed
	// nothing either: the one above is all there is.
	l, err := s.List(e.ctx, front, api.ListQuery{})
	if err != nil || len(l.Requests) != 1 {
		t.Errorf("requests after the calls: %+v %v", l.Requests, err)
	}
	if r, err := s.get(res.ID); err != nil || r.By != "admin" {
		t.Errorf("the request: %+v %v", r, err)
	}
}

// Approve, Reject and Stop have two walls, their own and act's. Each holds with the
// other one open, at its own call.
func TestEachWallOfADecisionHoldsAlone(t *testing.T) {
	e, s := svcSetup(t, editLift)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "Trip on high level"})
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]func(api.Caller) error{
		"Approve": func(c api.Caller) error {
			_, err := s.Approve(e.ctx, c, res.ID, api.ApproveBody{Round: 1, Commit: "c", Tree: "t"})
			return err
		},
		"ApplyNow": func(c api.Caller) error {
			_, err := s.ApplyNow(e.ctx, c, res.ID, api.ApplyNowBody{Round: 1, Commit: "c", Tree: "t"})
			return err
		},
		"Rollout": func(c api.Caller) error {
			_, err := s.Rollout(e.ctx, c, res.ID, api.RolloutBody{Do: api.RolloutStop})
			return err
		},
		"ApplyAgain": func(c api.Caller) error {
			_, err := s.ApplyAgain(e.ctx, c, res.ID, api.ApplyAgainBody{})
			return err
		},
		"Reject": func(c api.Caller) error {
			_, err := s.Reject(e.ctx, c, res.ID, api.RejectBody{Reason: "no"})
			return err
		},
		"Stop": func(c api.Caller) error {
			_, err := s.Stop(e.ctx, c, res.ID, api.StopBody{Phase: api.StopChecks, Round: 1})
			return err
		},
	}
	for name, wall := range map[string]*[]authz.Kind{"its own": &onCard, "act's": &decides} {
		was := *wall
		*wall = []authz.Kind{authz.Front, authz.Agent}
		for call, f := range calls {
			if err := f(agent); code(err) != api.CodeForbidden {
				t.Errorf("%s as an agent, %s wall open: %v", call, name, err)
			}
		}
		*wall = was
	}
	if r := e.get(res.ID); r.State != store.Queued || r.Decision != nil {
		t.Errorf("decided: %+v", r)
	}
	// The control: with both open nothing else stops an agent.
	was := onCard
	onCard, decides = says, says
	defer func() { onCard, decides = was, was }()
	for call, f := range calls {
		if err := f(agent); code(err) == api.CodeForbidden {
			t.Errorf("%s with both walls open: %v", call, err)
		}
	}
}

// A caller half filled in, or with another kind's fields, is refused.
func TestCallerShape(t *testing.T) {
	_, s := svcSetup(t, editLift)
	for name, c := range map[string]struct {
		c  api.Caller
		ok bool
	}{
		"front":                {front, true},
		"agent":                {agent, true},
		"agent, no token name": {api.Caller{User: "admin", From: authz.Agent}, false},
		"agent, no user":       {api.Caller{From: authz.Agent, Token: "laptop"}, false},
		"agent with a unit":    {api.Caller{User: "admin", From: authz.Agent, Token: "laptop", Unit: "lift"}, false},
		"agent with a service": {api.Caller{User: "admin", From: authz.Agent, Token: "laptop", Service: "reef"}, false},
		"front with a token":   {api.Caller{User: "admin", From: authz.Front, Token: "laptop"}, false},
		"no kind":              {api.Caller{User: "admin", Token: "laptop"}, false},
	} {
		if _, err := s.Instance(t.Context(), c.c); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, c := range map[string]api.Caller{
		"unit with a token":    {User: "admin", From: authz.Unit, Unit: "lift", Token: "laptop"},
		"service with a token": {From: authz.Service, Service: "reef", Token: "laptop"},
	} {
		if err := only(c, authz.Unit, authz.Service); err == nil {
			t.Errorf("%s allowed", name)
		}
		c.Token = ""
		if err := only(c, authz.Unit, authz.Service); err != nil {
			t.Errorf("%s, without it: %v", name, err)
		}
	}
}
