package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"sync"
)

const (
	maxLine   = 4 << 20 // a message on stdin; serve takes 64 KiB, and says so
	maxAnswer = 4 << 20 // serve's are far smaller
	maxAtOnce = 16      // messages on their way; serve runs 4 calls at once
)

// bridge carries MCP messages between a client's pipes and Cuttle, one POST
// for each. It sends nothing twice: Cuttle takes only a filing that comes again
// within minutes as the same one, not an answer or a comment.
type bridge struct {
	url    string
	client *http.Client
	token  func() (string, error) // asked for each message, so a new token needs no restart
	log    io.Writer              // the client keeps it in its log file: never a token or a message

	outMu sync.Mutex
	out   io.Writer

	mu       sync.Mutex
	version  string                        // what initialize settled on, in a client older than 2026-07-28
	inFlight map[string]context.CancelFunc // by the request's id as the client wrote it
}

// message is what the bridge reads of one; it passes on the client's bytes.
type message struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		Name      string          `json:"name"`
		RequestID json.RawMessage `json:"requestId"`
		Meta      map[string]any  `json:"_meta"`
	} `json:"params"`
}

// call says whether the message wants an answer.
func (m message) call() bool { return len(m.ID) > 0 && string(m.ID) != "null" }

// run serves until in ends, then waits for the calls under way.
func (b *bridge) run(ctx context.Context, in io.Reader) error {
	b.inFlight = map[string]context.CancelFunc{}
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, maxAtOnce)
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, maxLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if line[0] == '[' {
			b.fail(nil, codeInvalid, "a batch of messages isn't served: send one a line")
			continue
		}
		if !json.Valid(line) {
			b.fail(nil, codeParse, "not JSON")
			continue
		}
		var m message
		if err := json.Unmarshal(line, &m); err != nil && m.Method == "" {
			b.fail(m.ID, codeInvalid, "not a message of MCP")
			continue
		}
		if m.Method == "" {
			continue // an answer, and Cuttle asks nothing
		}
		// Serve keeps no session in which to cancel: the call ends when its
		// POST does.
		if m.Method == "notifications/cancelled" {
			b.mu.Lock()
			if cancel := b.inFlight[string(m.Params.RequestID)]; cancel != nil {
				cancel()
			}
			b.mu.Unlock()
			continue
		}
		cctx, cancel := context.WithCancel(ctx)
		if m.call() {
			b.mu.Lock()
			b.inFlight[string(m.ID)] = cancel
			b.mu.Unlock()
		}
		body := bytes.Clone(line)
		wg.Go(func() {
			// Waits here, not in the loop, which must go on to read a cancel.
			select {
			case slots <- struct{}{}:
				b.forward(cctx, m, body)
				<-slots
			case <-cctx.Done():
			}
			if m.call() {
				b.mu.Lock()
				delete(b.inFlight, string(m.ID))
				b.mu.Unlock()
			}
			cancel()
		})
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		return fmt.Errorf("a message over %d MiB", maxLine>>20)
	}
	return sc.Err()
}

// JSON-RPC's codes, and ours for a call that Cuttle didn't answer.
const (
	codeParse   = -32700
	codeInvalid = -32600
	codeFailed  = -32000
)

// forward sends one message and writes its answer. A call gets exactly one,
// made here if Cuttle gave none, unless the client cancelled it.
func (b *bridge) forward(ctx context.Context, m message, body []byte) {
	ans, err := b.post(ctx, m, body)
	switch {
	case ctx.Err() != nil: // cancelled: the client wants no answer
	case err != nil && m.call():
		b.fail(m.ID, codeFailed, err.Error())
	case err != nil:
		fmt.Fprintln(b.log, "cuttle-mcp:", err)
	case m.call():
		b.write(ans)
	}
}

// post returns Cuttle's answer to a call, as one line of JSON.
func (b *bridge) post(ctx context.Context, m message, body []byte) ([]byte, error) {
	tok, err := b.token()
	if err != nil {
		return nil, fmt.Errorf("the token file: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	b.headers(req.Header, m)
	res, err := b.client.Do(req)
	if err != nil {
		return nil, errors.New(broke(err))
	}
	defer res.Body.Close()
	ans, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	switch {
	case err != nil:
		return nil, errors.New("Cuttle's answer broke off" + lookFirst)
	case !m.call() && res.StatusCode/100 == 2:
		return nil, nil
	case len(ans) > maxAnswer:
		return nil, errors.New("Cuttle's answer is too large" + lookFirst)
	}
	// An error of the protocol comes with a status of its own.
	line, id, ok := answerTo(ans, m.ID)
	switch {
	case !ok || !m.call():
		return nil, errors.New(explain(res))
	case !sameID(id, m.ID):
		return nil, errors.New("what came back answers another call" + lookFirst)
	case m.Method == "initialize":
		b.settled(line)
	}
	return line, nil
}

// versionShape is what a protocol version may look like in a header.
var versionShape = regexp.MustCompile(`^[0-9A-Za-z.-]{1,32}$`)

// headers repeats in the headers what MCP over HTTP wants there and a client
// on a pipe doesn't send: the protocol's version, the method and the tool's
// name. Since 2026-07-28 each message names its version; before, it is the one
// that initialize settled on.
func (b *bridge) headers(h http.Header, m message) {
	v, _ := m.Params.Meta["io.modelcontextprotocol/protocolVersion"].(string)
	if v == "" && m.Method != "initialize" {
		b.mu.Lock()
		v = b.version
		b.mu.Unlock()
	}
	if versionShape.MatchString(v) {
		h.Set("Mcp-Protocol-Version", v)
	}
	h.Set("Mcp-Method", headerValue(m.Method))
	if m.Method == "tools/call" {
		h.Set("Mcp-Name", headerValue(m.Params.Name))
	}
}

// headerValue is s as MCP writes it in a header: as it is, or in base64 if a
// header can't hold it or it looks like that already.
func headerValue(s string) string {
	plain := strings.TrimSpace(s) == s && !strings.HasPrefix(s, "=?base64?") &&
		!strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' })
	if plain {
		return s
	}
	return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?="
}

// answerTo is body as one line that answers call, if it is one JSON-RPC answer,
// and the id that body itself has. The line holds what an answer has and no
// more: with a "method" beside its result, a client could take it for a
// request, and Cuttle makes none.
func answerTo(body []byte, call json.RawMessage) (line []byte, id json.RawMessage, ok bool) {
	var v struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &v) != nil || v.JSONRPC != "2.0" {
		return nil, nil, false
	}
	has := func(m json.RawMessage) bool { return len(m) > 0 && string(m) != "null" }
	name, val := "result", v.Result
	if has(v.Error) {
		name, val = "error", v.Error
	}
	if has(v.Result) == has(v.Error) { // both, or neither
		return nil, nil, false
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"jsonrpc":"2.0","id":%s,"%s":`, call, name)
	if json.Compact(&b, val) != nil {
		return nil, nil, false
	}
	b.WriteByte('}')
	return b.Bytes(), v.ID, true
}

// sameID compares two ids by what they say: serve writes a call's id anew, so
// 1.0 comes back as 1, and "<" as "\u003c".
func sameID(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// settled keeps the version of an answer to initialize.
func (b *bridge) settled(line []byte) {
	var v struct {
		Result struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"result"`
	}
	if json.Unmarshal(line, &v) == nil {
		b.mu.Lock()
		b.version = v.Result.ProtocolVersion
		b.mu.Unlock()
	}
}

const lookFirst = "; if this call files or changes something, look whether it did before you try again"

// broke says why a message got no answer. It never repeats err: Go's quotes
// what the other side sent, such as a bad Location or a certificate's names,
// and that can be text meant for the agent, or the token sent back.
func broke(err error) string {
	var (
		op   *net.OpError
		dns  *net.DNSError
		cert *tls.CertificateVerificationError
	)
	// In the first five nothing was sent.
	switch {
	case errors.Is(err, errElsewhere):
		return "Cuttle can't be reached: over plain http, and the name in --url leads away from this machine: use https, or 127.0.0.1"
	case errors.As(err, &dns):
		return "Cuttle can't be reached: the name in --url can't be looked up"
	case errors.As(err, &cert):
		return "Cuttle can't be reached: the https certificate at this address isn't valid for it, or isn't trusted here"
	case errors.Is(err, http.ErrSchemeMismatch):
		return "Cuttle can't be reached: this address answers http, not https"
	case errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect"):
		return "Cuttle can't be reached: nothing takes the connection at this address, or the way there is closed"
	case errors.Is(err, context.DeadlineExceeded):
		return "Cuttle didn't answer in time" + lookFirst
	default:
		return "the connection broke, or what answered isn't Cuttle" + lookFirst
	}
}

// explain says what an answer that isn't MCP's means to the person. It quotes
// nothing of it: whatever answered may not be Cuttle.
func explain(res *http.Response) string {
	switch s := res.StatusCode; {
	case s/100 == 3:
		return "the address sends this on to another one, which cuttle-mcp doesn't follow: give Cuttle's own address as --url"
	case s == http.StatusUnauthorized:
		return "Cuttle refused the token: it has expired, was revoked, or is another Cuttle's. `cuttle pat add` on the Cuttle host makes a new one"
	case s == http.StatusNotFound:
		return "no MCP server at this address: check --url, and Cuttle's log, which says if it is off"
	case s == http.StatusRequestEntityTooLarge:
		return "the message is over 64 KiB, the most Cuttle takes"
	case s == http.StatusTooManyRequests:
		return "too many requests: wait a minute"
	case s/100 == 2 || s/100 == 5:
		// A proxy in between, such as tailscale serve, says 502 when Cuttle
		// stops in the middle of a call, so it may have been taken.
		return fmt.Sprintf("Cuttle answered with status %d and no MCP message", s) + lookFirst
	default:
		return fmt.Sprintf("Cuttle answered with status %d and no MCP message", s)
	}
}

func (b *bridge) fail(id json.RawMessage, code int, msg string) {
	if id == nil {
		id = json.RawMessage("null")
	}
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": msg}})
	if err != nil {
		fmt.Fprintln(b.log, "cuttle-mcp: an answer can't be written")
		return
	}
	b.write(line)
}

// write writes one message: a line each, never two at once.
func (b *bridge) write(line []byte) {
	b.outMu.Lock()
	defer b.outMu.Unlock()
	if _, err := b.out.Write(append(line, '\n')); err != nil {
		fmt.Fprintln(b.log, "cuttle-mcp: the client's pipe:", err)
	}
}
