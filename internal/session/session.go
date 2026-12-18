// Package session names what Cuttle puts on the wire that must never reach a
// naut run child: the session cookie and the X-Cuttle-* headers. The front
// (which sets them) and the proxy (which strips them) both import this.
package session

// CookieName is Cuttle's session cookie.
const CookieName = "cuttle_session"

// HeaderPrefix starts every Cuttle-private request header.
const HeaderPrefix = "X-Cuttle-"
