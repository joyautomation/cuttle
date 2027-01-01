// Package session names what Reef puts on the wire that must never reach a
// naut run child: the session cookie and the X-Reef-* headers. The front
// (which sets them) and the proxy (which strips them) both import this.
package session

// CookieName starts the name of every session cookie of a Reef. A browser sends a cookie to
// every port of a host, so two instances on one host each have a name of their own (Cookie),
// and what goes to a unit is stripped of all of them, the other instance's too.
const CookieName = "reef_session"

// Cookie is the name of instance's session cookie.
func Cookie(instance string) string { return CookieName + "_" + instance }

// HeaderPrefix starts every Reef-private request header.
const HeaderPrefix = "X-Reef-"
