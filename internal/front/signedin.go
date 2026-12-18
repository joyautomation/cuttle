package front

import "net/http"

// SignedIn says who the request's Cuttle session is, for a unit's own port.
// Only the session cookie counts: no token, a
// runner's, a service's or a personal one, is a session.
func (f *Front) SignedIn(r *http.Request) (string, bool) {
	if !f.hasSession(r) {
		return "", false
	}
	return f.User, true
}
