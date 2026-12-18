package front

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnertoken"
)

// AgentPath is the MCP server's one route.
const AgentPath = "/_cuttle/mcp"

// maxAgentBody caps one MCP message.
const maxAgentBody = 64 << 10

// bodyWait is how long a message may take to arrive: serve's own limit is
// minutes, for uploads. A variable for the test.
var bodyWait = 10 * time.Second

// Agent stands before the MCP server, which a person's own agent calls with
// their personal access token. The order matters: a browser is refused, then
// the bearer is checked, then the call is counted, and only then is anything
// read from the body, so the MCP library sees no byte from a caller without a
// token, and a slow body counts too. It reads no cookie.
// /_cuttle/api, the runner API and the service API refuse its token.
type Agent struct {
	// Lookup checks a bearer: the token's name and its owner, or an error
	// for an unknown, expired or revoked token, or a token file that can't
	// be trusted.
	Lookup func(bearer string) (name, owner string, err error)
	// Admit counts one request of c's against its token's limit
	// (mcpserver.Admit), or returns how long until there is room.
	Admit func(c api.Caller) (wait time.Duration)
	// Serve answers one MCP message from c's agent (mcpserver.ServeAgent).
	Serve func(w http.ResponseWriter, r *http.Request, c api.Caller)
}

// Handler returns the MCP route's handler.
func (h *Agent) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		w = noStore{w}
		// First, since net/http reads what is left of a body before it sends
		// any answer, a refusal too. It ends with the body: net/http clears it
		// to watch for the client leaving, so a long call goes on.
		if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(bodyWait)); err != nil {
			writeErr(w, err)
			return
		}
		// As authz.checkAgent, which asks again at each tool call. Not any
		// Sec-Fetch-* header, as browser does: Node's own fetch sends
		// Sec-Fetch-Mode. A browser sends Origin on every POST.
		if r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" || r.Method == http.MethodOptions {
			writeErr(w, &api.Error{Code: api.CodeWrongOrigin, Message: "the MCP server isn't for browsers"})
			return
		}
		c, ok := h.caller(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeErr(w, &api.Error{Code: api.CodeUnauthenticated, Message: "a personal access token is needed"})
			return
		}
		if wait := h.Admit(c); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
		if r.Method != http.MethodPost {
			// No stream to listen on, and no session to end.
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAgentBody))
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				writeErr(w, &api.Error{Code: api.CodeTooLarge, Message: "the message is over 64 KiB"})
				return
			}
			badRequest(w, "the message can't be read")
			return
		}
		// One message a call, so one line in the log and one count against
		// the limits. The protocol has dropped batches.
		if bytes.HasPrefix(bytes.TrimLeft(b, " \t\r\n"), []byte("[")) {
			badRequest(w, "a batch of messages isn't served: send one")
			return
		}
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
		// The token's work is done: nothing past here can log or pass it on.
		r.Header.Del("Authorization")
		r.Header.Del("Cookie")
		h.Serve(w, r, c)
	})
}

// noStore puts Cache-Control: no-store on an answer when it is sent: the MCP
// library sets its own, and the answers carry program source.
type noStore struct{ http.ResponseWriter }

func (w noStore) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(status)
}

func (w noStore) Write(b []byte) (int, error) {
	w.Header().Set("Cache-Control", "no-store") // too late after WriteHeader, which did it
	return w.ResponseWriter.Write(b)
}

// Unwrap is for http.ResponseController's deadlines.
func (w noStore) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// caller checks the bearer. Failures say nothing more.
func (h *Agent) caller(r *http.Request) (api.Caller, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(tok, runnertoken.PATPrefix) || len(tok) > 256 || h.Lookup == nil {
		return api.Caller{}, false
	}
	name, owner, err := h.Lookup(tok)
	if err != nil || name == "" || owner == "" {
		return api.Caller{}, false
	}
	return api.Caller{User: owner, From: authz.Agent, Token: name}, true
}
