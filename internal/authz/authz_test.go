package authz

import (
	"net/http"
	"testing"
)

const (
	front = "http://127.0.0.1:8080"
	lift  = "http://127.0.0.1:18100"
	over  = "http://127.0.0.1:18101"
	twin  = "http://127.0.0.1:18150"
)

var origins = Origins{
	Front: front,
	Units: map[string]string{lift: "lift-station", over: "overview"},
	Twins: map[string]string{twin: "r-1"},
}

var allActions = []Action{Login, Create, List, Get, Answer, Comment, Values, ValueList, PutValues, StartTwin, Approve, ApplyNow, ApplyAgain, Rollout, Reject, Plan, Stop, Revert, Pickup, Drop, Share, Events, Lost, Diagram, Logic, Stream, Instance, Hold, ReadUnit}

func req(a Action, origin string, l Listener) Req {
	return Req{Action: a, Method: methods[a], Origin: origin, Listener: l, Session: true, Origins: origins}
}

func code(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		return ""
	}
	e, ok := IsRefusal(err)
	if !ok {
		t.Fatalf("not a refusal: %v", err)
	}
	return e.Code
}

// The rule table, call by call, on the front listener (where the
// overlay's API is served, with CORS for unit pages).
func TestRuleTable(t *testing.T) {
	onFront := Listener{Kind: Front}
	allowed := map[string]map[Action]bool{
		front: {Login: true, Create: true, List: true, Get: true, Answer: true, Comment: true, Values: true, ValueList: true, PutValues: true, StartTwin: true,
			Approve: true, ApplyNow: true, ApplyAgain: true, Rollout: true, Reject: true, Plan: true, Stop: true, Revert: true, Pickup: true, Drop: true, Share: true, Events: true, Lost: true, Diagram: true, Logic: true, Stream: true, Instance: true, Hold: true},
		lift: {Create: true, List: true, Logic: true, Stream: true},
		twin: {},
	}
	for origin, ok := range allowed {
		for _, a := range allActions {
			_, err := Check(req(a, origin, onFront))
			if got := err == nil; got != ok[a] {
				t.Errorf("origin %s, %s: allowed=%v, want %v (err %v)", origin, a, got, ok[a], err)
			}
			if err != nil && code(t, err) != CodeWrongOrigin {
				t.Errorf("origin %s, %s: code %s, want %s", origin, a, code(t, err), CodeWrongOrigin)
			}
		}
	}
}

func TestTwinNeverApproves(t *testing.T) {
	for _, l := range []Listener{{Kind: Front}, {Kind: Twin}, {Kind: Unit, Unit: "lift-station"}} {
		for _, a := range allActions {
			if _, err := Check(req(a, twin, l)); err == nil {
				t.Errorf("twin origin on %v listener: %s allowed", l, a)
			}
		}
	}
}

func TestTwinListenerServesNothing(t *testing.T) {
	for _, o := range []string{front, lift, twin, ""} {
		for _, a := range allActions {
			r := req(a, o, Listener{Kind: Twin})
			if _, err := Check(r); code(t, err) != CodeWrongOrigin {
				t.Errorf("origin %q, %s on the twin listener: %v", o, a, err)
			}
		}
	}
}

func TestCreateTakesTheUnitFromTheOrigin(t *testing.T) {
	g, err := Check(req(Create, over, Listener{Kind: Front}))
	if err != nil || g.Unit != "overview" || g.From != Unit {
		t.Fatalf("got %+v, %v; want unit overview", g, err)
	}
	g, err = Check(req(Create, front, Listener{Kind: Front}))
	if err != nil || g.Unit != "" || g.From != Front {
		t.Fatalf("got %+v, %v; want the front with no unit", g, err)
	}
}

func TestUnitListenerOnlyItsOwnOrigin(t *testing.T) {
	l := Listener{Kind: Unit, Unit: "lift-station"}
	if g, err := Check(req(Create, lift, l)); err != nil || g.Unit != "lift-station" {
		t.Fatalf("own origin refused: %+v %v", g, err)
	}
	for _, o := range []string{over, front, twin} {
		if _, err := Check(req(Create, o, l)); code(t, err) != CodeWrongOrigin {
			t.Errorf("origin %s on lift-station's listener: %v", o, err)
		}
	}
	// Approve stays refused on a unit listener even from the front origin.
	if _, err := Check(req(Approve, front, l)); err == nil {
		t.Error("approve allowed on a unit listener")
	}
}

func TestMissingOrigin(t *testing.T) {
	// A same-origin GET has no Origin: a read, as its listener.
	if _, err := Check(req(Get, "", Listener{Kind: Front})); err != nil {
		t.Errorf("same-origin GET on the front refused: %v", err)
	}
	if g, err := Check(req(List, "", Listener{Kind: Unit, Unit: "lift-station"})); err != nil || g.Unit != "lift-station" {
		t.Errorf("same-origin list on a unit refused: %+v %v", g, err)
	}
	if _, err := Check(req(Get, "", Listener{Kind: Unit, Unit: "lift-station"})); err == nil {
		t.Error("detail allowed from a unit page")
	}
	// Every POST needs an Origin.
	for _, a := range []Action{Login, Create, Answer, Comment, Values, Approve, ApplyNow, ApplyAgain, Rollout, Hold, Reject, Plan, Revert, Pickup, Drop, Share} {
		if _, err := Check(req(a, "", Listener{Kind: Front})); code(t, err) != CodeWrongOrigin {
			t.Errorf("%s with no Origin: %v", a, err)
		}
	}
}

func TestFetchSiteWithNoOrigin(t *testing.T) {
	for site, ok := range map[string]bool{"": true, "same-origin": true, "none": true, "same-site": false, "cross-site": false} {
		r := req(Get, "", Listener{Kind: Front})
		r.FetchSite = site
		if _, err := Check(r); (err == nil) != ok {
			t.Errorf("Sec-Fetch-Site %q: %v", site, err)
		}
	}
}

func TestOriginWithNoUnit(t *testing.T) {
	r := req(Create, "http://127.0.0.1:18199", Listener{Kind: Front})
	r.Origins = Origins{Front: front, Units: map[string]string{"http://127.0.0.1:18199": ""}}
	if _, err := Check(r); code(t, err) != CodeWrongOrigin {
		t.Errorf("an origin mapped to no unit: %v", err)
	}
}

func TestUnknownOrigins(t *testing.T) {
	for _, o := range []string{"null", "http://evil.example", "http://127.0.0.1:8080/", "https://127.0.0.1:8080",
		"http://localhost:8080", "http://127.0.0.1:18100 "} {
		if _, err := Check(req(List, o, Listener{Kind: Front})); code(t, err) != CodeWrongOrigin {
			t.Errorf("origin %q: %v", o, err)
		}
	}
}

func TestMethodIsPartOfTheAction(t *testing.T) {
	r := req(Approve, front, Listener{Kind: Front})
	r.Method = http.MethodGet
	if _, err := Check(r); code(t, err) != CodeForbidden {
		t.Errorf("GET approve: %v", err)
	}
	r = req(List, front, Listener{Kind: Front})
	r.Method = http.MethodPost
	if _, err := Check(r); code(t, err) != CodeForbidden {
		t.Errorf("POST list: %v", err)
	}
	if _, err := Check(Req{Action: "delete", Method: "POST", Origin: front, Listener: Listener{Kind: Front}, Session: true, Origins: origins}); code(t, err) != CodeForbidden {
		t.Errorf("unknown action: %v", err)
	}
}

func TestSession(t *testing.T) {
	for _, a := range allActions {
		if a == ReadUnit {
			continue // no page may do it, with a session or without
		}
		r := req(a, front, Listener{Kind: Front})
		r.Session = false
		_, err := Check(r)
		if a == Login {
			if err != nil {
				t.Errorf("login without a session refused: %v", err)
			}
			continue
		}
		if code(t, err) != CodeUnauthenticated {
			t.Errorf("%s without a session: %v", a, err)
		}
		if e, _ := IsRefusal(err); e != nil && e.Status() != http.StatusUnauthorized {
			t.Errorf("%s: status %d", a, e.Status())
		}
	}
	// Login is only from the front.
	if _, err := Check(req(Login, lift, Listener{Kind: Front})); err == nil {
		t.Error("login allowed from a unit page")
	}
}

func TestNoFrontConfigured(t *testing.T) {
	r := req(List, "", Listener{Kind: Front})
	r.Origins = Origins{}
	if _, err := Check(r); err == nil {
		t.Error("allowed with no front origin configured")
	}
}

// A runner reaches no action, whatever origin it names.
func TestRunnerHasNoRights(t *testing.T) {
	for _, o := range []string{front, lift, twin, ""} {
		for _, a := range allActions {
			if _, err := Check(req(a, o, Listener{Kind: Runner})); code(t, err) != CodeForbidden {
				t.Errorf("origin %q, %s as a runner: %v", o, a, err)
			}
			if rights[Runner][a] {
				t.Errorf("the rule table gives a runner %s", a)
			}
		}
	}
}

// allActions names every action methods serves, so the tables above miss
// none.
func TestAllActionsIsEveryAction(t *testing.T) {
	in := map[Action]bool{}
	for _, a := range allActions {
		in[a] = true
	}
	for a := range methods {
		if !in[a] {
			t.Errorf("allActions misses %s", a)
		}
	}
	if len(in) != len(methods) {
		t.Errorf("allActions has %d actions, methods %d", len(in), len(methods))
	}
}

func svcReq(a Action) Req {
	return Req{Action: a, Method: methods[a], Listener: Listener{Kind: Service}, Bearer: Service}
}

// A service may create, and read its own requests and the instance:
// nothing else, decisions above all (a person always approves). Driven
// from methods, so an action added later is refused by default.
func TestServiceRights(t *testing.T) {
	allowed := map[Action]bool{Create: true, Get: true, Events: true, Instance: true}
	for a := range methods {
		g, err := Check(svcReq(a))
		if got := err == nil; got != allowed[a] {
			t.Errorf("%s as a service: allowed=%v, want %v (%v)", a, got, allowed[a], err)
		}
		if err == nil && g.From != Service {
			t.Errorf("%s: grant from %q", a, g.From)
		}
		if err != nil && code(t, err) != CodeForbidden {
			t.Errorf("%s: code %s", a, code(t, err))
		}
	}
	for _, a := range []Action{Approve, ApplyNow, ApplyAgain, Rollout, Hold, Reject, Plan, Comment, Values, ValueList, PutValues, StartTwin, Answer, Revert, Pickup, Drop, Share, List, Stream, Login} {
		if rights[Service][a] {
			t.Errorf("the rule table gives a service %s", a)
		}
	}
	if _, err := Check(Req{Action: "approve-all", Method: http.MethodPost, Listener: Listener{Kind: Service}, Bearer: Service}); err == nil {
		t.Error("an unknown action allowed")
	}
}

// The service listener wants the token, the right method, and no browser.
// A cookie is no right there, and the origins don't matter.
func TestServiceNeedsBearerAndNoBrowser(t *testing.T) {
	for a := range methods {
		r := svcReq(a)
		r.Bearer, r.Session = "", true
		if _, err := Check(r); err == nil {
			t.Errorf("%s: allowed with a session and no service token", a)
		}
		for _, o := range []string{front, lift, twin, "null", "https://evil.example"} {
			r := svcReq(a)
			r.Origin, r.Origins = o, origins
			if _, err := Check(r); code(t, err) != CodeWrongOrigin {
				t.Errorf("%s with Origin %s: %v", a, o, err)
			}
		}
		for _, fs := range []string{"same-origin", "same-site", "cross-site", "none"} {
			r := svcReq(a)
			r.FetchSite = fs
			if _, err := Check(r); code(t, err) != CodeWrongOrigin {
				t.Errorf("%s with Sec-Fetch-Site %s: %v", a, fs, err)
			}
		}
		r = svcReq(a)
		if a == Create {
			r.Method = http.MethodGet
		} else {
			r.Method = http.MethodPost
		}
		if _, err := Check(r); err == nil {
			t.Errorf("%s on %s allowed", a, r.Method)
		}
	}
}

// A service token is no right on any other listener, whatever the origin
// and even with a session.
func TestServiceTokenElsewhere(t *testing.T) {
	for _, k := range []Kind{Front, Unit, Twin, Runner} {
		for _, o := range []string{front, lift, ""} {
			for a := range methods {
				r := req(a, o, Listener{Kind: k, Unit: "lift-station"})
				r.Bearer = Service
				if _, err := Check(r); err == nil {
					t.Errorf("listener %s, origin %q, %s: a service token allowed", k, o, a)
				}
			}
		}
	}
}

func agentReq(a Action) Req {
	return Req{Action: a, Method: http.MethodPost, Listener: Listener{Kind: Agent}, Bearer: Agent}
}

// An agent reads the instance, the requests and the units, files, answers and
// comments, and nothing else: each right comes with its MCP tool. No
// decision, above all. Driven from methods, so an action added later is
// refused by default.
func TestAgentRights(t *testing.T) {
	allowed := map[Action]bool{Instance: true, List: true, Get: true, ReadUnit: true, Create: true, Answer: true, Comment: true}
	for a := range methods {
		g, err := Check(agentReq(a))
		if got := err == nil; got != allowed[a] {
			t.Errorf("%s as an agent: allowed=%v, want %v (%v)", a, got, allowed[a], err)
		}
		if err == nil && (g.From != Agent || g.Unit != "") {
			t.Errorf("%s: grant %+v", a, g)
		}
		if err != nil && code(t, err) != CodeForbidden {
			t.Errorf("%s: code %s", a, code(t, err))
		}
	}
	for _, a := range []Action{Approve, ApplyNow, ApplyAgain, Rollout, Hold, Reject, Plan, Stop, Revert, Pickup, Drop, Share, Login, Events, Lost, Stream} {
		if rights[Agent][a] {
			t.Errorf("the rule table gives an agent %s", a)
		}
	}
	if _, err := Check(agentReq("approve-all")); code(t, err) != CodeForbidden {
		t.Errorf("an unknown action: %v", err)
	}
}

// The agent listener wants the personal token, a POST whatever the action,
// and no browser. A session is no right there.
func TestAgentNeedsItsTokenAndNoBrowser(t *testing.T) {
	for _, b := range []Kind{"", Service, Runner, Front, Unit, Twin} {
		r := agentReq(Instance)
		r.Bearer, r.Session, r.Origins = b, true, origins
		if _, err := Check(r); code(t, err) != CodeUnauthenticated {
			t.Errorf("bearer %q with a session: %v", b, err)
		}
	}
	for _, o := range []string{front, lift, twin, "null", "https://evil.example"} {
		r := agentReq(Instance)
		r.Origin, r.Origins = o, origins
		if _, err := Check(r); code(t, err) != CodeWrongOrigin {
			t.Errorf("Origin %s: %v", o, err)
		}
	}
	for _, fs := range []string{"same-origin", "same-site", "cross-site", "none"} {
		r := agentReq(Instance)
		r.FetchSite = fs
		if _, err := Check(r); code(t, err) != CodeWrongOrigin {
			t.Errorf("Sec-Fetch-Site %s: %v", fs, err)
		}
	}
	// Instance is a GET everywhere else, and a POST only here.
	for _, m := range []string{http.MethodGet, http.MethodDelete, http.MethodPut, ""} {
		r := agentReq(Instance)
		r.Method = m
		if _, err := Check(r); code(t, err) != CodeForbidden {
			t.Errorf("method %q: %v", m, err)
		}
	}
	r := req(Instance, front, Listener{Kind: Front})
	r.Method = http.MethodPost
	if _, err := Check(r); code(t, err) != CodeForbidden {
		t.Errorf("POST instance on the front: %v", err)
	}
}

// Every (token kind, listener, action): a token is a right on its own
// listener only, whatever the origin, the method and the session.
func TestEveryTokenOnEveryListener(t *testing.T) {
	kinds := []Kind{Front, Unit, Twin, Runner, Service, Agent, Follower}
	ok := 0
	for _, bearer := range []Kind{Runner, Service, Agent, Follower, Front, Unit, Twin} {
		for _, l := range kinds {
			for a := range methods {
				for _, o := range []string{"", front, lift} {
					for _, m := range []string{http.MethodGet, http.MethodPost} {
						r := Req{Action: a, Method: m, Origin: o, Listener: Listener{Kind: l, Unit: "lift-station"},
							Session: true, Bearer: bearer, Origins: origins}
						g, err := Check(r)
						if err != nil {
							continue
						}
						ok++
						if bearer != l || l != Service && l != Agent && l != Follower || g.From != l || !rights[l][a] || o != "" {
							t.Errorf("a %s token on the %s listener, %s %s, origin %q: allowed as %+v", bearer, l, m, a, o, g)
						}
					}
				}
			}
		}
	}
	// The controls: the actions of a service, an agent and an instance.
	if want := len(rights[Service]) + len(rights[Agent]) + len(rights[Follower]); ok != want {
		t.Errorf("%d calls allowed, want %d", ok, want)
	}
}

// An instance that follows files requests and lists its own, with its token and no browser.
func TestFollowerRights(t *testing.T) {
	for a := range methods {
		r := Req{Action: a, Method: methods[a], Listener: Listener{Kind: Follower}, Bearer: Follower}
		g, err := Check(r)
		if want := a == Create || a == List; want != (err == nil) || want && g != (Grant{From: Follower}) || !want && code(t, err) != CodeForbidden {
			t.Errorf("%s: %+v %v", a, g, err)
		}
		for name, change := range map[string]func(*Req){
			"no token": func(r *Req) { r.Bearer, r.Session = "", true }, "a runner's": func(r *Req) { r.Bearer = Runner },
			"an Origin": func(r *Req) { r.Origin, r.Origins = front, origins }, "a page's fetch": func(r *Req) { r.FetchSite = "same-origin" },
			"another method": func(r *Req) { r.Method = http.MethodPut },
		} {
			x := r
			change(&x)
			if _, err := Check(x); err == nil {
				t.Errorf("%s with %s: allowed", a, name)
			}
		}
	}
}
