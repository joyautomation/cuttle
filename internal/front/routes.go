package front

import "net/http"

// route is one entry of a handler tree. Every tree of this package is made from a list of
// them, since a ServeMux doesn't tell what is in it, and a test tries every token at every
// route.
type route struct {
	pattern string // net/http's
	handler http.Handler
}

// muxOf is the one place in this package that makes a ServeMux.
func muxOf(rs []route) *http.ServeMux {
	mux := http.NewServeMux()
	for _, r := range rs {
		mux.Handle(r.pattern, r.handler)
	}
	return mux
}

// orNone is h, or 404 when there is none.
func orNone(h http.Handler) http.Handler {
	if h == nil {
		return http.HandlerFunc(http.NotFound)
	}
	return h
}
