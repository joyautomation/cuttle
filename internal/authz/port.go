package authz

import "net/http"

// What a call on a unit's own port does. They are no
// part of methods or rights, so Check refuses them: a port call is decided by
// CheckPort and nothing else.
const (
	PortRead    Action = "port.read"    // GET or HEAD
	PortOperate Action = "port.operate" // an operator's write (proxy's allowlist)
	PortChange  Action = "port.change"  // anything else: the program, the configuration, an unknown route
)

// PortReq is one call on a unit's or a twin's own port. Listener.Unit is the
// unit, or the twin's request id.
type PortReq struct {
	Req
	// Own is the listener's own origin. A page elsewhere is refused, another
	// unit's twin of the same request included.
	Own string
	// All is the option "a sign-in for everything on a unit's port".
	All bool
	// Authorization says the call carried an Authorization header. No bearer
	// is a sign-in here, so none is looked up.
	Authorization bool
	// OpensPage says a person is opening the page itself in a tab (a
	// top-level navigation): a link from the front is same-site, and is no
	// other page reading this one. On a twin's port a frame counts too: the
	// front shows a twin in one. The call doesn't say whose frame it is, so
	// the answer's frame-ancestors keeps it to the front.
	OpensPage bool
}

// NeedsSession says whether the call needs a Reef session.
func (r PortReq) NeedsSession() bool { return r.All || r.Action != PortRead && r.Action != PortOperate }

// CheckPort decides one call on a unit's own port, before the proxy changes
// anything in it. Every write, the open ones too, may come only from the
// page of that same listener, by the rules Check uses (classify): a twin,
// another unit, the front, another site and "null" are refused.
func CheckPort(r PortReq) error {
	if k := r.Listener.Kind; k != Unit && k != Twin || r.Listener.Unit == "" {
		return refusal(CodeWrongOrigin, "not a unit's port: %q", k)
	}
	read := false
	switch r.Action {
	case PortRead:
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			return refusal(CodeForbidden, "%s is no read", r.Method)
		}
		read = true
		r.Method = http.MethodGet // HEAD is a GET to classify
	case PortOperate, PortChange:
	default:
		return refusal(CodeForbidden, "unknown action %q", r.Action)
	}
	// A twin runs the commit under review, and its page is code nobody has
	// approved: its program can't be changed, signed in or not.
	if r.Listener.Kind == Twin && r.Action == PortChange {
		return refusal(CodeForbidden, "a twin runs the change under review and can't be changed here")
	}
	if r.NeedsSession() {
		if r.Authorization {
			return refusal(CodeUnauthenticated, "an Authorization header is no sign-in here")
		}
		if !r.Session {
			return refusal(CodeUnauthenticated, "no session")
		}
	}
	switch {
	case read && !r.All:
		return nil // reading is open, to whom it was open before
	case read && r.OpensPage && r.Origin == "":
		return nil
	case r.Action == PortOperate && !r.All && r.Origin == "" && r.FetchSite == "":
		return nil // a program, not a page: a browser sends Origin on a write
	}
	from, unit, err := classify(r.Req)
	if err != nil {
		return err
	}
	if from != r.Listener.Kind || unit != r.Listener.Unit || r.Origin != "" && r.Origin != r.Own {
		return refusal(CodeWrongOrigin, "origin %q on the port of %s %q", r.Origin, r.Listener.Kind, r.Listener.Unit)
	}
	return nil
}

func refusal(code, format string, a ...any) error {
	_, err := refuse(code, format, a...)
	return err
}
