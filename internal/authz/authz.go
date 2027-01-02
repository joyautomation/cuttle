// Package authz decides whether a /_reef/api call is allowed, from the
// caller's Origin, the listener it arrived on and its session.
//
// Agent-written page code runs in the reviewer's browser on unit and twin
// pages, and the session cookie is not port-scoped, so the server decides by
// origin and the UI is not trusted. The HTTP layer calls Check
// first on every /_reef/api route, and takes the unit of a new request
// from Grant.Unit, never from the browser.
//
// The service API (/_reef/service/v1/) calls Check
// too, with the Service listener and a bearer the HTTP layer looked up. So
// does every tool of the MCP server (/_reef/mcp), with
// the Agent listener.
//
// This package imports nothing else from reef.
package authz

import (
	"errors"
	"fmt"
	"net/http"
)

// Action is one /_reef/api operation.
type Action string

const (
	Login      Action = "login"        // POST /_reef/login
	Create     Action = "create"       // POST /requests
	List       Action = "list"         // GET  /requests
	Get        Action = "get"          // GET  /requests/{id}
	Answer     Action = "answer"       // POST /requests/{id}/answer
	Comment    Action = "comment"      // POST /requests/{id}/comment
	Values     Action = "values"       // POST /requests/{id}/values: a person's values for the change
	PutValues  Action = "values-round" // POST /requests/{id}/values-round: they go into the change
	StartTwin  Action = "start-twin"   // POST /requests/{id}/start-twin
	ValueList  Action = "value-list"   // GET  /requests/{id}/value-list: those that they can set
	Approve    Action = "approve"      // POST /requests/{id}/approve
	ApplyNow   Action = "apply-now"    // POST /requests/{id}/apply-now
	ApplyAgain Action = "apply-again"  // POST /requests/{id}/apply-again
	Rollout    Action = "rollout"      // POST /requests/{id}/rollout
	Reject     Action = "reject"       // POST /requests/{id}/reject
	Plan       Action = "plan"         // POST /requests/{id}/plan, /plan-step and /plan-steer
	Stop       Action = "stop"         // POST /requests/{id}/stop
	Revert     Action = "revert"       // POST /requests/{id}/revert
	Pickup     Action = "pickup"       // POST /requests/{id}/pickup
	Drop       Action = "drop"         // POST /requests/{id}/drop
	Share      Action = "share"        // POST /requests/{id}/share
	Events     Action = "events"       // GET  /requests/{id}/events
	Lost       Action = "lost"         // GET  /requests/{id}/lost: a unit's old values
	Diagram    Action = "diagram"      // GET  /requests/{id}/diagram?path=
	Logic      Action = "logic"        // GET  /logic/diagram?unit=&task=
	Stream     Action = "stream"       // GET  /stream
	Instance   Action = "instance"     // GET  /instance
	// Hold is leaving the newest change on an instance that follows a builder, and letting go again: POST
	// /instance/go-back and /instance/let-go.
	Hold Action = "hold"
	// ReadUnit is reading a unit's own controller: tags, alarms, the
	// running program. It has no route: only the MCP server's tools do it.
	ReadUnit Action = "read-unit"
)

// methods is the one method each action is served on. Every state-changing
// action is a POST, and a POST must carry an Origin. A GET may come with no
// Origin, and not only from a same-origin page: a cross-origin <img>,
// <script> or no-cors fetch sends none either, and the cookie goes with it.
// What protects a GET is that it changes nothing and that its answer can't
// be read cross-origin (no CORS grant). The HTTP layer must keep both true.
var methods = map[Action]string{
	Login:      http.MethodPost,
	Create:     http.MethodPost,
	List:       http.MethodGet,
	Get:        http.MethodGet,
	Answer:     http.MethodPost,
	Comment:    http.MethodPost,
	Values:     http.MethodPost,
	PutValues:  http.MethodPost,
	StartTwin:  http.MethodPost,
	ValueList:  http.MethodGet,
	Approve:    http.MethodPost,
	ApplyNow:   http.MethodPost,
	ApplyAgain: http.MethodPost,
	Rollout:    http.MethodPost,
	Reject:     http.MethodPost,
	Plan:       http.MethodPost,
	Stop:       http.MethodPost,
	Revert:     http.MethodPost,
	Pickup:     http.MethodPost,
	Drop:       http.MethodPost,
	Share:      http.MethodPost,
	Events:     http.MethodGet,
	Lost:       http.MethodGet,
	Diagram:    http.MethodGet,
	Logic:      http.MethodGet,
	Stream:     http.MethodGet,
	Instance:   http.MethodGet,
	Hold:       http.MethodPost,
	ReadUnit:   http.MethodGet,
}

// Kind is the kind of an origin or a listener.
type Kind string

const (
	Front Kind = "front" // :8080, the system home and the review card
	Unit  Kind = "unit"  // a live unit's listener
	Twin  Kind = "twin"  // a request's twin listener
	// Runner is a runner holding a token. It has no right
	// here: its routes are front.Runner's, which hold no api.Service, and
	// a call that carries a bearer never reaches Check. The kind exists so
	// the rule table says so, and a test checks every pair.
	Runner Kind = "runner"
	// Service is a program holding a service token, such as reef's
	// collector. It calls the service API
	// (/_reef/service/v1/), never /_reef/api, with a bearer and no
	// browser headers. It may file a request and read its own requests
	// and the instance, and never decide anything: a person always
	// approves.
	Service Kind = "service"
	// Agent is a person's own agent holding their personal access token.
	// It calls the MCP server (/_reef/mcp) and nothing else, with a bearer and no browser headers. It acts as its
	// person, and never decides anything: approve, reject, stop and revert
	// stay with the person on the front page.
	Agent Kind = "agent"
	// Follower is an instance that follows this builder, holding an instance token that was
	// given the right to requests. It calls the instance API (/_reef/instance/v1/), with a
	// bearer and no browser headers. It may file requests and list those that it filed, and
	// nothing else: they are read, answered and decided on the builder's own page.
	Follower Kind = "follower"
)

// rights is the rule table Twin origins get nothing.
var rights = map[Kind]map[Action]bool{
	Front: {Login: true, Create: true, List: true, Get: true, Answer: true, Comment: true, Values: true, ValueList: true, PutValues: true, StartTwin: true,
		Approve: true, ApplyNow: true, ApplyAgain: true, Rollout: true, Reject: true, Plan: true, Stop: true, Revert: true, Pickup: true, Drop: true, Share: true, Events: true, Lost: true, Diagram: true, Logic: true, Stream: true, Instance: true, Hold: true},
	// A live unit's pages may create and list requests. Stream is the
	// list's live updates for the requests panel, and carries only
	// request.state to a unit page (api.Visible). Logic is "Show logic":
	// the model of the unit's own program, read-only.
	Unit:   {Create: true, List: true, Logic: true, Stream: true},
	Twin:   {},
	Runner: {},
	// Get, Events and Instance answer a service only its own requests,
	// in a narrow view (api.Intake). No List, no Stream, no decision.
	Service: {Create: true, Get: true, Events: true, Instance: true},
	// Each right comes with the MCP tool that uses it.
	Agent: {Instance: true, List: true, Get: true, ReadUnit: true, Create: true, Answer: true, Comment: true},
	// List is of its own requests, in a narrow view (api.FollowerIntake).
	Follower: {Create: true, List: true},
}

// Listener is the listener a call arrived on.
type Listener struct {
	Kind Kind
	Unit string // for Kind Unit: the unit it serves; for Kind Twin in CheckPort: the request id
}

// Origins is what the server knows about its own listeners, as a fresh
// snapshot taken for each call: a twin that stopped must not keep a row. Each value is a
// serialized origin as browsers send it ("http://127.0.0.1:8080"): scheme,
// host and port, compared exactly.
type Origins struct {
	Front string
	Units map[string]string // origin → unit
	Twins map[string]string // origin → request id
}

// Req is one call to check.
type Req struct {
	Action Action
	Method string
	Origin string // the Origin header, "" if absent
	// FetchSite is the Sec-Fetch-Site header, "" if absent. With no
	// Origin, "cross-site" and "same-site" are refused: a page on another
	// port of the same host (a twin) is same-site.
	FetchSite string
	Listener  Listener
	Session   bool // a valid session cookie came with the call
	// Bearer is the kind of the valid token that came with the call, ""
	// for none: Service for a service token, Agent for a personal one. The
	// HTTP layer looked the token up. A token is a right on the listener of
	// its own kind and no other.
	Bearer  Kind
	Origins Origins
}

// Grant is what an allowed call may do.
type Grant struct {
	// Unit is the unit the call came from, for Create: the unit whose page
	// the Origin is. "" for a call from the front.
	Unit string
	From Kind
}

// Error codes, shared with the API's error body.
const (
	CodeUnauthenticated = "unauthenticated"
	CodeWrongOrigin     = "wrong_origin"
	CodeForbidden       = "forbidden"
)

// Error is a refusal.
type Error struct {
	Code string
	Msg  string
}

func (e *Error) Error() string { return "authz: " + e.Code + ": " + e.Msg }

// Status is the HTTP status for the refusal.
func (e *Error) Status() int {
	if e.Code == CodeUnauthenticated {
		return http.StatusUnauthorized
	}
	return http.StatusForbidden
}

func refuse(code, format string, a ...any) (Grant, error) {
	return Grant{}, &Error{Code: code, Msg: fmt.Sprintf(format, a...)}
}

// Check decides one call. It returns an *Error on a refusal.
func Check(r Req) (Grant, error) {
	want, ok := methods[r.Action]
	if !ok {
		return refuse(CodeForbidden, "unknown action %q", r.Action)
	}
	if r.Listener.Kind == Agent {
		return checkAgent(r)
	}
	if r.Method != want {
		return refuse(CodeForbidden, "%s needs %s, got %q", r.Action, want, r.Method)
	}
	if r.Listener.Kind == Service {
		return checkService(r)
	}
	if r.Listener.Kind == Follower {
		return checkFollower(r)
	}
	if r.Bearer != "" {
		return refuse(CodeUnauthenticated, "a token reaches no API route")
	}
	if r.Origins.Front == "" {
		return refuse(CodeForbidden, "the front origin is not configured")
	}

	// The listener first: a twin listener serves no API at all.
	switch r.Listener.Kind {
	case Front, Unit:
	case Twin:
		return refuse(CodeWrongOrigin, "twin listeners serve no API")
	case Runner:
		return refuse(CodeForbidden, "a runner token reaches no API route")
	default:
		return refuse(CodeWrongOrigin, "unknown listener kind %q", r.Listener.Kind)
	}

	from, unit, err := classify(r)
	if err != nil {
		return Grant{}, err
	}

	// A call arriving on a unit's listener must come from that unit's own
	// page: a page of another unit, of a twin or of the front is refused.
	if r.Listener.Kind == Unit && (from != Unit || unit != r.Listener.Unit) {
		return refuse(CodeWrongOrigin, "origin %q on the listener of unit %q", r.Origin, r.Listener.Unit)
	}

	if !rights[from][r.Action] {
		return refuse(CodeWrongOrigin, "%s is not allowed from a %s page", r.Action, from)
	}
	if !r.Session && r.Action != Login {
		return refuse(CodeUnauthenticated, "no session")
	}
	return Grant{Unit: unit, From: from}, nil
}

// checkService decides a call on the service API. A browser never makes
// one: it would send an Origin. A session cookie is no right there.
func checkService(r Req) (Grant, error) {
	if r.Origin != "" || r.FetchSite != "" {
		return refuse(CodeWrongOrigin, "the service API isn't for browsers")
	}
	if r.Bearer != Service {
		return refuse(CodeUnauthenticated, "no service token")
	}
	if !rights[Service][r.Action] {
		return refuse(CodeForbidden, "%s is not allowed for a service", r.Action)
	}
	return Grant{From: Service}, nil
}

// checkFollower decides a call about requests on the instance API. A browser never makes one,
// and a session cookie is no right there.
func checkFollower(r Req) (Grant, error) {
	if r.Origin != "" || r.FetchSite != "" {
		return refuse(CodeWrongOrigin, "the instance API isn't for browsers")
	}
	if r.Bearer != Follower {
		return refuse(CodeUnauthenticated, "no instance token")
	}
	if !rights[Follower][r.Action] {
		return refuse(CodeForbidden, "%s is not allowed for an instance", r.Action)
	}
	return Grant{From: Follower}, nil
}

// checkAgent decides a tool call on the MCP server. Every one is a POST,
// whatever its action, so the method rule here is POST and the action's own
// method says nothing. A browser never makes one, and a session cookie is
// no right there.
func checkAgent(r Req) (Grant, error) {
	if r.Method != http.MethodPost {
		return refuse(CodeForbidden, "the MCP server needs POST, got %q", r.Method)
	}
	if r.Origin != "" || r.FetchSite != "" {
		return refuse(CodeWrongOrigin, "the MCP server isn't for browsers")
	}
	if r.Bearer != Agent {
		return refuse(CodeUnauthenticated, "no personal access token")
	}
	if !rights[Agent][r.Action] {
		return refuse(CodeForbidden, "%s is not allowed for an agent", r.Action)
	}
	return Grant{From: Agent}, nil
}

// classify finds which kind of page the call came from.
func classify(r Req) (Kind, string, error) {
	o := r.Origin
	if o == "" {
		// Browsers send Origin on every POST. A GET without one may be
		// same-origin or a cross-origin no-cors load (see methods). Allow
		// it only for a read, taken as its listener, and only if
		// Sec-Fetch-Site doesn't say it came from another page. Old
		// browsers send no Sec-Fetch-Site; for them we rely on the read
		// changing nothing and being unreadable cross-origin.
		if r.Method != http.MethodGet {
			_, err := refuse(CodeWrongOrigin, "no Origin header on %s", r.Method)
			return "", "", err
		}
		if r.FetchSite == "cross-site" || r.FetchSite == "same-site" {
			_, err := refuse(CodeWrongOrigin, "no Origin header, and Sec-Fetch-Site is %s", r.FetchSite)
			return "", "", err
		}
		switch r.Listener.Kind {
		case Front:
			return Front, "", nil
		case Unit:
			return Unit, r.Listener.Unit, nil
		case Twin: // CheckPort only: Check refused a twin listener before
			return Twin, r.Listener.Unit, nil
		}
		_, err := refuse(CodeWrongOrigin, "no Origin header")
		return "", "", err
	}
	if o == r.Origins.Front {
		return Front, "", nil
	}
	if u, ok := r.Origins.Units[o]; ok && u != "" {
		return Unit, u, nil
	}
	if id, ok := r.Origins.Twins[o]; ok {
		return Twin, id, nil // a twin has no right in Check; CheckPort compares the id
	}
	// "null", another site, or a listener we don't know.
	_, err := refuse(CodeWrongOrigin, "unknown origin %q", o)
	return "", "", err
}

// IsRefusal reports whether err is a refusal from Check, and returns it.
func IsRefusal(err error) (*Error, bool) {
	var e *Error
	ok := errors.As(err, &e)
	return e, ok
}
