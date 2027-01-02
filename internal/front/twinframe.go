package front

import (
	"crypto/sha256"
	"encoding/base64"
	"html"
	"io"
	"net/http"

	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/proxy"
)

// TwinFramePath is a page of the front that holds one twin's page in a frame:
// ?at=<the twin's origin>. The front's own pages frame this one, and never a twin itself. A frame can
// send itself anywhere that the page around it allows, so the policy of this page names that one twin. What the
// twin's page frames in turn is not covered by it: the twin's port sees to that (internal/proxy/twinrules.go).
const TwinFramePath = "/_reef/twin-frame"

// The frame opens only after the twin's port has emptied the browser of what earlier pages of that port
// left. No answer, or a refusal: no frame. The random value keeps the first page from coming out of a cache
// that the browser didn't empty (plain http by address). allow-same-origin gives the twin its own origin, which its own
// writes need; it is never the front's.
const twinFrameScript = `
const at = document.documentElement.dataset.at;
fetch(at + '` + proxy.FreshPath + `', { credentials: 'include', cache: 'no-store', signal: AbortSignal.timeout(10000) }).then((r) => {
	if (r.status !== 204) throw new Error();
	const f = document.createElement('iframe');
	f.title = 'The twin';
	f.sandbox = 'allow-scripts allow-same-origin allow-forms';
	f.src = at + '/?reef=' + Array.from(crypto.getRandomValues(new Uint32Array(4)), (n) => n.toString(36)).join('');
	document.body.replaceChildren(f);
}).catch(() => { document.body.textContent = "The twin can't be shown here. Open it by its link."; });
`

const twinFrameStyle = `html,body{margin:0;height:100%;background:#161614;color:#e8e6e0;font:15px/1.5 system-ui,sans-serif}iframe{display:block;width:100%;height:100%;border:0}`

func cspHash(s string) string {
	h := sha256.Sum256([]byte(s))
	return "'sha256-" + base64.StdEncoding.EncodeToString(h[:]) + "'"
}

var twinFrameRules = "default-src 'none'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'; script-src " + cspHash(twinFrameScript) + "; style-src " + cspHash(twinFrameStyle)

// TwinFrame serves TwinFramePath. Only an origin that is a twin's now gets a page: never a running unit's.
func TwinFrame(origins func() authz.Origins) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", twinFrameRules)
		at := r.URL.Query().Get("at")
		o := origins()
		if at == "" || o.Twins[at] == "" || o.Units[at] != "" || at == o.Front {
			http.Error(w, "No such twin runs now.", http.StatusNotFound)
			return
		}
		h.Set("Content-Security-Policy", twinFrameRules+"; frame-src "+at+"; connect-src "+at)
		h.Set("Content-Type", "text/html; charset=utf-8")
		if r.Method != http.MethodHead {
			io.WriteString(w, `<!doctype html><html lang="en" data-at="`+html.EscapeString(at)+`"><meta charset="utf-8"><title>Twin</title><style>`+twinFrameStyle+`</style><body><script>`+twinFrameScript+`</script>`)
		}
	})
}
