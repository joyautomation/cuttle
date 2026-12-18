package proxy

import (
	"net/url"
	"strings"
)

// route is one write route of naut, as its mux names it.
type route struct {
	method, path string
	action       string // naut's action (server/authorize.go), "" for a route it journals itself
	by           string // the stock screen or panel of naut's that uses it
}

// operatorWrites are the writes that need no Cuttle sign-in by default: the
// ones naut gives its operator or supervisor role and a stock screen of
// naut's, or naut itself, uses. It is an
// allowlist: any other write, a route a later naut adds included, needs a
// sign-in. The test reads the pinned naut's source again.
var operatorWrites = []route{
	{"POST", "/api/tags", "tag.write", "every button and setpoint (PumpFaceplate, WetWellPanel, the dashboard)"},
	{"POST", "/api/alarms/ack", "alarm.ack", "AlarmTable, AckButton"},
	{"POST", "/api/alarms/shelve", "alarm.shelve", "AlarmTable, ChatterShelveDialog"},
	{"POST", "/api/alarms/unshelve", "alarm.unshelve", "AlarmTable"},
	{"POST", "/api/notes", "note.add", "NotesPanel (AssetPage)"},
	{"POST", "/api/notes/{id}/revise", "note.revise", "NotesPanel (AssetPage)"},
	{"POST", "/api/notes/{id}/retract", "note.retract", "NotesPanel (AssetPage)"},
	{"POST", "/api/cameras/{id}/ptz", "camera.ptz", "PtzPad (AssetPage)"},
	{"POST", "/api/cameras/{id}/ptz/stop", "camera.ptz-stop", "PtzPad (AssetPage)"},
	{"POST", "/api/push/subscribe", "push.subscribe", "PushCard; naut takes it only from a person signed in to naut"},
	{"DELETE", "/api/push/subscribe", "push.unsubscribe", "PushCard"},
	{"POST", "/api/signin", "", "naut's own sign-in page"},
	{"POST", "/api/signout", "", "AccountChip"},
	{"POST", "/api/elevate", "", "the kit's password prompt"},
	{"POST", "/alarm-ack/{token}", "alarm.ack", "naut's alarm link page: the token is the credential"},
	{"POST", "/alarm-inbound/sms", "alarm.ack", "the SMS provider: its signature is the credential"},
	{"POST", "/alarm-inbound/voice/{token}", "alarm.ack", "the voice provider: its signature is the credential"},
}

// operatorWrite finds the operator route that method and the escaped path
// name. The path is compared as it is forwarded, never cleaned or decoded
// first: naut's mux decodes each segment before it matches, so
// /%61pi/program is a program change there, and here it is simply not in the
// list.
func operatorWrite(method, escaped string) (route, bool) {
	for _, rt := range operatorWrites {
		if rt.method == method && matchPath(rt.path, escaped) {
			return rt, true
		}
	}
	return route{}, false
}

func matchPath(pattern, escaped string) bool {
	ps, es := strings.Split(pattern, "/"), strings.Split(escaped, "/")
	if len(ps) != len(es) {
		return false
	}
	for i, p := range ps {
		if strings.HasPrefix(p, "{") {
			if !plainSegment(es[i]) {
				return false
			}
		} else if p != es[i] {
			return false
		}
	}
	return true
}

// plainSegment says whether an escaped path segment is one name to any
// reader: naut's client encodes ids, so %XX is fine, but not for a slash, a
// dot segment or a control character.
func plainSegment(s string) bool {
	d, err := url.PathUnescape(s)
	if err != nil || d == "" || d == "." || d == ".." {
		return false
	}
	for _, r := range d {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' {
			return false
		}
	}
	return true
}
