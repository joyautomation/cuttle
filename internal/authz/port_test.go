package authz

import (
	"fmt"
	"net/http"
	"testing"
)

const twin2 = "http://127.0.0.1:18151" // another unit's twin of the same request

func portReq(a Action, kind Kind, origin string) PortReq {
	o := origins
	o.Twins = map[string]string{twin: "r-1", twin2: "r-1"}
	m := http.MethodPost
	if a == PortRead {
		m = http.MethodGet
	}
	l, own := Listener{Kind: Unit, Unit: "lift-station"}, lift
	if kind == Twin {
		l, own = Listener{Kind: Twin, Unit: "r-1"}, twin
	}
	return PortReq{Req: Req{Action: a, Method: m, Origin: origin, Listener: l, Session: true, Origins: o}, Own: own}
}

func portCode(t *testing.T, r PortReq) string {
	t.Helper()
	return code(t, CheckPort(r))
}

// Every action from every page, on a unit's port and a twin's, with both
// settings, signed in and out.
func TestPortRuleTable(t *testing.T) {
	const none, ok = "", ""
	pages := map[string]string{"own": "", "twin": twin, "twin2": twin2, "unit": lift, "other unit": over, "front": front,
		"site": "https://evil.example", "null": "null", "none": none}
	for _, kind := range []Kind{Unit, Twin} {
		own := map[Kind]string{Unit: lift, Twin: twin}[kind]
		for name, origin := range pages {
			if name == "own" {
				origin = own
			}
			isOwn := origin == own
			for _, a := range []Action{PortRead, PortOperate, PortChange} {
				for _, all := range []bool{false, true} {
					for _, session := range []bool{false, true} {
						r := portReq(a, kind, origin)
						r.All, r.Session = all, session
						want := ok
						switch {
						case kind == Twin && a == PortChange:
							want = CodeForbidden
						case (all || a == PortChange) && !session:
							want = CodeUnauthenticated
						case a == PortRead && !all, isOwn:
						case origin == none && (a == PortRead || a == PortOperate && !all):
						default:
							want = CodeWrongOrigin
						}
						if got := portCode(t, r); got != want {
							t.Errorf("%s port, %s from %s, all=%v session=%v: %q, want %q", kind, a, name, all, session, got, want)
						}
					}
				}
			}
		}
	}
}

// Sec-Fetch-Site with no Origin: a browser's call, so no program's.
func TestPortFetchSite(t *testing.T) {
	for _, site := range []string{"", "none", "same-origin", "same-site", "cross-site"} {
		w := portReq(PortOperate, Unit, "")
		w.FetchSite = site
		if got, want := portCode(t, w) == "", site == ""; got != want {
			t.Errorf("an open write, no Origin, Sec-Fetch-Site %q: allowed=%v, want %v", site, got, want)
		}
		for _, kind := range []Kind{Unit, Twin} {
			rd := portReq(PortRead, kind, "")
			rd.All, rd.FetchSite = true, site
			other := site == "same-site" || site == "cross-site"
			if got := portCode(t, rd) == ""; got == other {
				t.Errorf("%s: a read with all, Sec-Fetch-Site %q: allowed=%v", kind, site, got)
			}
			rd.OpensPage = true // a link from the front
			if c := portCode(t, rd); c != "" {
				t.Errorf("%s: opening the page with all, Sec-Fetch-Site %q: %s", kind, site, c)
			}
			rd.Origin = twin2
			if portCode(t, rd) == "" {
				t.Errorf("%s: OpensPage let another page's read through", kind)
			}
		}
		// Opening a page is no excuse for a write.
		w.OpensPage = true
		w.Action = PortChange
		if portCode(t, w) == "" {
			t.Errorf("a change that says it opens a page, Sec-Fetch-Site %q: allowed", site)
		}
	}
}

func TestPortNoBearerIsASignIn(t *testing.T) {
	for _, session := range []bool{false, true} {
		r := portReq(PortChange, Unit, lift)
		r.Session, r.Authorization = session, true
		if c := portCode(t, r); c != CodeUnauthenticated {
			t.Errorf("session=%v: a change with Authorization: %q", session, c)
		}
	}
	r := portReq(PortOperate, Unit, lift) // needs none, so the header says nothing
	r.Authorization = true
	if c := portCode(t, r); c != "" {
		t.Errorf("an operator's write with Authorization: %s", c)
	}
	r.All = true
	if c := portCode(t, r); c != CodeUnauthenticated {
		t.Errorf("the same with all: %q", c)
	}
}

func TestPortHeadIsARead(t *testing.T) {
	r := portReq(PortRead, Unit, "")
	r.All, r.Method = true, http.MethodHead
	if c := portCode(t, r); c != "" {
		t.Errorf("HEAD: %s", c)
	}
	r.Method = http.MethodPost
	if c := portCode(t, r); c != CodeForbidden {
		t.Errorf("a POST called a read: %q", c)
	}
}

// The port's actions and the API's never stand in for each other, and only a
// unit's or a twin's listener has a port rule.
func TestPortAndAPIApart(t *testing.T) {
	for _, a := range []Action{PortRead, PortOperate, PortChange} {
		for _, l := range []Listener{{Kind: Front}, {Kind: Unit, Unit: "lift-station"}} {
			r := req(a, front, l)
			r.Method = ""
			if _, err := Check(r); err == nil {
				t.Errorf("Check allows %s on %v", a, l)
			}
		}
	}
	for _, a := range allActions {
		if portCode(t, portReq(a, Unit, lift)) == "" {
			t.Errorf("CheckPort allows %s", a)
		}
	}
	for _, l := range []Listener{{}, {Kind: Front, Unit: "x"}, {Kind: Agent, Unit: "x"}, {Kind: Unit}, {Kind: Twin}} {
		for _, a := range []Action{PortRead, PortOperate, PortChange} {
			r := portReq(a, Unit, "")
			r.Listener = l
			if portCode(t, r) == "" {
				t.Errorf("CheckPort allows %s on listener %v", a, fmt.Sprint(l))
			}
		}
	}
}

// Cuttle's list of addresses and the listener must agree on whose page it
// is: a port that has gone to something else since is nobody's own page.
func TestPortListAndListenerAgree(t *testing.T) {
	for name, c := range map[string]struct {
		o    Origins
		want string
	}{
		"the control":               {Origins{Units: map[string]string{lift: "x"}}, ""},
		"another unit has it now":   {Origins{Units: map[string]string{lift: "y"}}, CodeWrongOrigin},
		"a twin of the same id has": {Origins{Twins: map[string]string{lift: "x"}}, CodeWrongOrigin},
	} {
		r := portReq(PortOperate, Unit, lift)
		r.Origins, r.Listener.Unit = c.o, "x"
		if got := portCode(t, r); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
