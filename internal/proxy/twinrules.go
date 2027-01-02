package proxy

import (
	"io"
	"net/http"
	"strings"
)

// A twin runs a change that nobody has approved, and the front shows its page in a frame.
// That page must not be able to put a running unit's page there, where a person would take
// its buttons for the twin's. The front's page around it (front.TwinFrame) keeps the twin's own frame
// on the twin. The rules here, on a twin's port and on no running unit's, keep the frames that the
// twin's page makes inside itself there too, now and for what an earlier page of the same port left behind.

// FreshPath on a twin's port empties the browser of what earlier pages of that port left in
// it: a service worker, or a cached page, could show a page without the rules below. The port may
// have been another unit's before. Only the front's page may call it, and does so before it opens the twin.
const FreshPath = "/_reef/fresh"

// endedWorker stands in for every service worker's script on a twin's port. A worker of the twin's
// could answer page loads with pages that lack the policy. It ends itself; a refusal instead
// would fail the registration that naut's own page makes.
const endedWorker = `self.addEventListener('install',()=>self.skipWaiting());self.addEventListener('activate',(e)=>e.waitUntil(self.registration.unregister()));
`

// twinRules puts the rules of a twin's port around h, which is everything else it serves, refusals included.
func twinRules(front string, h http.Handler) http.Handler {
	front = strings.TrimRight(front, "/")
	policy := "frame-src 'self'; object-src 'none'; frame-ancestors 'self' " + front
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &twinWriter{ResponseWriter: w, policy: policy}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == FreshPath && r.Header.Get("Origin") == front:
			// Without credentials in the call, Chrome leaves everything as it is.
			tw.Header().Set("Access-Control-Allow-Origin", front)
			tw.Header().Set("Access-Control-Allow-Credentials", "true")
			// Not "cookies": they are shared by every port of this host, Reef's session too.
			tw.Header().Set("Clear-Site-Data", `"cache", "storage"`)
			tw.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.Header.Get("Service-Worker") == "script":
			tw.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			io.WriteString(tw, endedWorker)
		default:
			h.ServeHTTP(tw, r)
			tw.rules() // an answer with no body and no status is sent after this
		}
	})
}

// twinWriter puts the rules on the final answer, whoever gives it. Not earlier: a
// 1xx answer of the twin's makes net/http's proxy drop every header that was set before.
type twinWriter struct {
	http.ResponseWriter
	policy string
	done   bool
}

func (t *twinWriter) rules() {
	if t.done {
		return
	}
	t.done = true
	h := t.Header()
	// Beside naut's own, not in its place: a browser holds to every policy it gets.
	h.Add("Content-Security-Policy", t.policy)
	// In place of naut's. Where a browser doesn't heed Clear-Site-Data (plain http by address), a
	// page of this twin could otherwise wait in the cache for the next twin on the port. Of all answers: such a
	// browser doesn't say either which of them it loads as a page.
	h.Set("Cache-Control", "no-store")
	h.Del("Expires")
}

func (t *twinWriter) WriteHeader(code int) {
	if code >= 200 || code == http.StatusSwitchingProtocols {
		t.rules()
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *twinWriter) Write(b []byte) (int, error) {
	t.rules()
	return t.ResponseWriter.Write(b)
}

func (t *twinWriter) Flush() {
	t.rules()
	http.NewResponseController(t.ResponseWriter).Flush()
}

func (t *twinWriter) Unwrap() http.ResponseWriter { return t.ResponseWriter }
