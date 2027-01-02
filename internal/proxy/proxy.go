// Package proxy is the per-unit listener: a reverse proxy to one naut run
// that injects the overlay script into HTML and strips Reef's credentials
// before forwarding.
package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/joyautomation/reef/internal/session"
)

// MaxInject caps how much HTML the proxy buffers to inject. A larger body
// passes through unchanged.
const MaxInject = 8 << 20

// Config describes one unit listener.
type Config struct {
	// Target is the unit's naut run, e.g. http://127.0.0.1:18101.
	Target *url.URL
	// FrontOrigin is the reef front, e.g. http://127.0.0.1:8080. The
	// overlay and its API are served from there.
	FrontOrigin string
	// Twin marks a twin listener: the overlay script gets ?mode=twin, and
	// every answer twinRules.
	Twin bool
	// Socket, if set, is a unix socket the proxy dials instead of the
	// Target's host (the twin's forward). Target still names the
	// scheme and Host header.
	Socket string
	// Resolve, if set, gives the current target for each request (a unit's
	// naut run moves to a new port when it restarts). A nil answer is a 503.
	Resolve func() *url.URL
	// Guard decides every call before it is forwarded.
	Guard Guard
}

// New returns the handler for one unit listener.
func New(c Config) http.Handler {
	if c.Resolve != nil && c.Target == nil {
		c.Target = &url.URL{Scheme: "http", Host: "unit.invalid"}
	}
	if c.Twin {
		return twinRules(c.FrontOrigin, portHandler(c))
	}
	return portHandler(c)
}

func portHandler(c Config) http.Handler {
	inner := newProxy(c)
	if c.Resolve == nil {
		return runnerless(c.Guard.wrap(c.FrontOrigin, inner))
	}
	return runnerless(c.Guard.wrap(c.FrontOrigin, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c.Resolve() == nil {
			http.Error(w, "the unit is not running", http.StatusServiceUnavailable)
			return
		}
		inner.ServeHTTP(w, r)
	})))
}

func newProxy(c Config) http.Handler {
	rp := httputil.NewSingleHostReverseProxy(c.Target)
	// Streams (SSE) must not wait for a buffer to fill.
	rp.FlushInterval = -1
	if c.Socket != "" {
		sock := c.Socket
		rp.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			// Refuse anything but a socket: a replaced path must not be
			// dialed.
			if fi, err := os.Lstat(sock); err != nil || fi.Mode()&os.ModeSocket == 0 {
				return nil, errors.New("not a unix socket: " + sock)
			}
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}}
	}
	director := rp.Director
	rp.Director = func(r *http.Request) {
		stripCredentials(r.Header)
		// No connection turns into one that carries writes past the guard:
		// naut has no upgrade. Dropped, not refused: some clients offer h2c
		// on a plain read.
		r.Header.Del("Upgrade")
		for _, h := range methodOverrides {
			r.Header.Del(h)
		}
		// The browser may ask for compression; we must read the HTML.
		r.Header.Del("Accept-Encoding")
		if c.Guard.All && loadsWorker(r) {
			wholeWorker(r.Header)
		}
		director(r)
		if c.Resolve != nil {
			if u := c.Resolve(); u != nil {
				r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
				r.Host = u.Host
				// naut takes a page's write only if Origin names its Host,
				// which is now naut's own. The guard has checked that this
				// write is from the unit's own page; any other Origin goes
				// on as it came, and naut refuses it.
				if r.Context().Value(ctxOwnPage) != nil {
					r.Header.Set("Origin", u.Scheme+"://"+u.Host)
				}
			}
		}
	}
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		http.Error(w, "the unit is not reachable: "+http.StatusText(http.StatusBadGateway), http.StatusBadGateway)
	}
	rp.ModifyResponse = func(resp *http.Response) error {
		// A page another page framed could be clicked through: with a
		// session, its writes would pass as the unit's own.
		// (A twin's has its own rule, on every answer: twinRules.)
		if !c.Twin && resp.Request != nil && resp.Request.Context().Value(ctxSignedIn) != nil {
			resp.Header.Add("Content-Security-Policy", "frame-ancestors 'self'")
		}
		// So no cache gives a signed-in person the copy without it.
		resp.Header.Add("Vary", "Cookie")
		// Only with a sign-in for everything does the guard ask where a page
		// load came from.
		if c.Guard.All && resp.Request != nil && loadsWorker(resp.Request) {
			changeWorker(resp)
			return nil
		}
		return inject(resp, c)
	}
	return rp
}

// methodOverrides are the headers some servers take another method from. naut
// reads none; a later one must not see a write the guard took for a read.
var methodOverrides = []string{"X-Http-Method-Override", "X-Http-Method", "X-Method-Override"}

// stripCredentials removes every Reef's session cookie (keeping other cookies),
// Authorization and every X-Reef-* header.
func stripCredentials(h http.Header) {
	h.Del("Authorization")
	for k := range h {
		if strings.HasPrefix(http.CanonicalHeaderKey(k), session.HeaderPrefix) {
			delete(h, k)
		}
	}
	vals := h.Values("Cookie")
	if len(vals) == 0 {
		return
	}
	var keep []string
	for _, v := range vals {
		for _, part := range strings.Split(v, ";") {
			p := strings.TrimSpace(part)
			// The name as net/http reads it: "reef_session_a =x" is ours too.
			name, _, _ := strings.Cut(p, "=")
			if p == "" || strings.HasPrefix(strings.TrimSpace(name), session.CookieName) {
				continue
			}
			keep = append(keep, p)
		}
	}
	h.Del("Cookie")
	if len(keep) > 0 {
		h.Set("Cookie", strings.Join(keep, "; "))
	}
}

var bodyClose = regexp.MustCompile(`(?i)</body\s*>`)

// bodyless reports a response that carries no HTML to change.
func bodyless(resp *http.Response) bool {
	switch {
	case resp.Request != nil && resp.Request.Method == http.MethodHead:
		return true
	case resp.StatusCode < 200, resp.StatusCode == 204, resp.StatusCode == 206, resp.StatusCode == 304:
		return true
	}
	return resp.Header.Get("Content-Range") != ""
}

func inject(resp *http.Response, c Config) error {
	if bodyless(resp) {
		return nil
	}
	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || mt != "text/html" {
		return nil
	}
	var body io.Reader = resp.Body
	switch enc := strings.ToLower(resp.Header.Get("Content-Encoding")); enc {
	case "", "identity":
	case "gzip":
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			return err
		}
		body = zr
	default:
		log.Printf("reef: proxy: not injecting into %q-encoded HTML", enc)
		return nil
	}
	// Read one byte past the cap: over it, pass the whole body through.
	head, err := io.ReadAll(io.LimitReader(body, MaxInject+1))
	if err != nil {
		return err
	}
	gz := resp.Header.Get("Content-Encoding") == "gzip"
	if len(head) > MaxInject {
		if gz {
			// We already consumed part of a compressed stream: serve it
			// decoded rather than corrupt it.
			resp.Header.Del("Content-Encoding")
			resp.Header.Del("Content-Length")
			resp.ContentLength = -1
		}
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), body), resp.Body}
		return nil
	}
	resp.Body.Close()
	data := head
	if !bytes.Contains(data, []byte("/_reef/overlay.js")) {
		tag := []byte(overlayTag(c))
		if locs := bodyClose.FindAllIndex(data, -1); len(locs) > 0 {
			i := locs[len(locs)-1][0]
			data = append(data[:i:i], append(tag, data[i:]...)...)
		} else {
			data = append(data, tag...)
		}
	}
	resp.Header.Del("Content-Encoding")
	resp.Body = io.NopCloser(bytes.NewReader(data))
	resp.ContentLength = int64(len(data))
	resp.Header.Set("Content-Length", strconv.Itoa(len(data)))
	resp.Header.Del("Etag")
	return nil
}

func overlayTag(c Config) string {
	src := strings.TrimRight(c.FrontOrigin, "/") + "/_reef/overlay.js"
	if c.Twin {
		src += "?mode=twin"
	}
	return fmt.Sprintf(`<script type="module" src="%s"></script>`, src)
}

// runnerless answers 404 for the paths of the runner API, the instance API, the service API
// and the MCP server: all are served on the front listener only, and neither a bearer nor a request body or
// answer of theirs may pass between a caller and a unit's naut.
func runnerless(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := path.Clean("/" + r.URL.Path)
		if frontOnly(p, "/_reef/runner") || frontOnly(p, "/_reef/instance") || frontOnly(p, "/_reef/service") || frontOnly(p, "/_reef/mcp") {
			http.NotFound(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// frontOnly says whether the clean path p is prefix or under it.
func frontOnly(p, prefix string) bool { return p == prefix || strings.HasPrefix(p, prefix+"/") }
