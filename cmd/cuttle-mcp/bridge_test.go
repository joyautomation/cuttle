package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/runnertoken"
)

const tok = patPrefix + "SECRETabcdefghijklmnopqrstuvwxyz"

func tokenFile(t *testing.T, text string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pat")
	if err := os.WriteFile(p, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// proc is cuttle-mcp running in this process, with pipes as its client has.
type proc struct {
	t     *testing.T
	in    *io.PipeWriter
	lines chan string
	log   *syncBuf
	code  chan int
	token string // the token's file
}

type syncBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func start(t *testing.T, h http.HandlerFunc) *proc {
	t.Helper()
	srv := httptest.NewServer(h)
	p := &proc{t: t, lines: make(chan string, 100), log: &syncBuf{}, code: make(chan int, 1), token: tokenFile(t, tok+"\n", 0o600)}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p.in = inW
	go func() {
		p.code <- run([]string{"--url", srv.URL, "--token-file", p.token}, inR, outW, p.log)
		inR.Close()
		outW.Close()
	}()
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(nil, 8<<20)
		for sc.Scan() {
			p.lines <- sc.Text()
		}
		close(p.lines)
	}()
	t.Cleanup(func() {
		inW.Close()
		srv.CloseClientConnections()
		srv.Close()
		for l := range p.lines {
			t.Errorf("an answer nobody read: %s", l)
		}
		if strings.Contains(p.log.String(), "SECRET") {
			t.Errorf("the token is in the log: %s", p.log.String())
		}
	})
	return p
}

func (p *proc) send(line string) { fmt.Fprintln(p.in, line) }

func (p *proc) read() string {
	p.t.Helper()
	select {
	case l, ok := <-p.lines:
		if !ok {
			p.t.Fatal("it ended")
		}
		if strings.Contains(l, "SECRET") {
			p.t.Errorf("the token is in an answer: %s", l)
		}
		return l
	case <-time.After(10 * time.Second):
		p.t.Fatal("no answer")
		return ""
	}
}

func answer(w http.ResponseWriter, s string) {
	w.Header().Set("Content-Type", "application/json")
	io.WriteString(w, s)
}

func call(id int) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"get_system"}}`, id)
}

func TestEndpoint(t *testing.T) {
	for s, want := range map[string]string{
		"https://cuttle.example.ts.net":       "https://cuttle.example.ts.net" + agentPath,
		"https://cuttle.example.ts.net:8443/": "https://cuttle.example.ts.net:8443" + agentPath,
		"https://c.example" + agentPath:       "https://c.example" + agentPath,
		"http://127.0.0.1:8080":               "http://127.0.0.1:8080" + agentPath,
		"http://localhost:8080":               "http://localhost:8080" + agentPath,
		"http://[::1]:8080":                   "http://[::1]:8080" + agentPath,
		"http://100.64.0.1:8080":              "http://100.64.0.1:8080" + agentPath,
		"http://100.127.255.255":              "http://100.127.255.255" + agentPath,
		"http://[fd7a:115c:a1e0::5]:8080":     "http://[fd7a:115c:a1e0::5]:8080" + agentPath,
		"http://192.168.1.5:8080":             "",
		"http://100.63.255.255":               "",
		"http://100.128.0.1":                  "",
		"http://cuttle.example.ts.net":        "",
		"http://127.0.0.1.evil.example":       "",
		"http://0.0.0.0:8080":                 "",
		"ftp://127.0.0.1":                     "",
		"127.0.0.1:8080":                      "",
		"https://":                            "",
		"https://:8080":                       "",
		"https://me:pass@c.example":           "",
		"https://c.example/other":             "",
		"https://c.example/?x=1":              "",
		"https://c.example/#x":                "",
		"":                                    "",
	} {
		u, err := endpoint(s)
		if want == "" && err == nil {
			t.Errorf("%q is allowed: %s", s, u)
		} else if want != "" && (err != nil || u.String() != want) {
			t.Errorf("%q: %v, %v", s, u, err)
		}
	}
	if _, err := endpoint("https://me:pa%zzss@c"); err == nil || strings.Contains(err.Error(), "pa") {
		t.Errorf("the error quotes the URL: %v", err)
	}
}

func TestTokenFile(t *testing.T) {
	for _, text := range []string{tok + "\r\n", "\ufeff" + tok + "\r\n"} {
		if got, err := readToken(tokenFile(t, text, 0o600)); err != nil || got != tok {
			t.Errorf("%q: %q %v", text, got, err)
		}
	}
	utf16 := "\xff\xfe"
	for _, c := range tok + "\r\n" {
		utf16 += string(c) + "\x00"
	}
	if _, err := readToken(tokenFile(t, utf16, 0o600)); err == nil || !strings.Contains(err.Error(), "UTF-16") || strings.Contains(err.Error(), "S\x00E") {
		t.Errorf("UTF-16: %v", err)
	}
	for name, p := range map[string]string{
		"others can read it": tokenFile(t, tok, 0o644),
		"its group can":      tokenFile(t, tok, 0o640),
		"all others can":     tokenFile(t, tok, 0o604),
		"another token":      tokenFile(t, "cuttle_rt_SECRET", 0o600),
		"two lines":          tokenFile(t, tok+"\nSECRET", 0o600),
		"too long":           tokenFile(t, tok+strings.Repeat("x", 300), 0o600),
		"empty":              tokenFile(t, "", 0o600),
		"a directory":        t.TempDir(),
		"nothing":            filepath.Join(t.TempDir(), "none"),
	} {
		if got, err := readToken(p); err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

// To open a pipe waits for its writer, who may never come.
func TestTheTokenFileIsNoPipe(t *testing.T) {
	p := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := readToken(p); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Error("it waits")
	}
}

func TestWrongUse(t *testing.T) {
	good := tokenFile(t, tok, 0o600)
	for _, args := range [][]string{nil, {"--url", "http://127.0.0.1"}, {"--token-file", good}, {"--url", "http://10.0.0.1", "--token-file", good},
		{"--url", "http://127.0.0.1", "--token-file", good + "x"}, {"--url", "http://127.0.0.1", "--token-file", good, "x"}, {"--what"}} {
		var out, log strings.Builder
		if code := run(args, strings.NewReader(call(1)), &out, &log); code != 2 || out.Len() != 0 || log.Len() == 0 {
			t.Errorf("%v: %d %q %q", args, code, out.String(), log.String())
		}
	}
	// The token given by mistake, anywhere, is not repeated.
	const u = "http://127.0.0.1"
	for _, args := range [][]string{
		{"--url", u, "--token-file", tok},
		{"--url", u, "--token-file", " " + tok},
		{"--url", u, "--token-file", "Bearer " + tok},
		{"--url", u, "--token-file=./" + tok},
		{"--url", u, "--token-file", good, tok},
		{"--url", u + "/" + tok, "--token-file", good},
		{"--url", u, "--token", tok},
		{"--" + tok},
	} {
		var log strings.Builder
		if code := run(args, strings.NewReader(""), io.Discard, &log); code != 2 || !strings.Contains(log.String(), "not the token") || strings.Contains(log.String(), "SECRET") {
			t.Errorf("%q: %d %q", args, code, log.String())
		}
	}
}

// It says the same names as Cuttle, whose packages it can't import: they don't
// all build for Mac and Windows.
func TestItStandsAlone(t *testing.T) {
	if agentPath != front.AgentPath || patPrefix != runnertoken.PATPrefix {
		t.Error("the path or the token's prefix has moved")
	}
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil || strings.TrimSpace(string(out)) != "github.com/joyautomation/cuttle/cmd/cuttle-mcp" {
		t.Errorf("%v: it imports\n%s", err, out)
	}
}

// What the client wrote goes on byte for byte, with the headers that MCP
// over HTTP wants; the answer comes back as one line.
func TestForwards(t *testing.T) {
	type seen struct {
		h    http.Header
		body string
	}
	got := make(chan seen, 10)
	p := start(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.Header.Clone(), string(b)}
		if r.Method != http.MethodPost || r.URL.Path != agentPath {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if strings.Contains(string(b), "notifications/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		answer(w, "{\n \"jsonrpc\": \"2.0\",\n \"id\": 1, \"result\": {\"protocolVersion\": \"2025-11-25\"}\n}\n")
	})
	const line = `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-11-25"}}`
	meta := func(v string) string { return `"_meta":{"io.modelcontextprotocol/protocolVersion":"` + v + `"}` }
	for _, c := range []struct{ send, version, method, name string }{
		{`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "", "tools/list", ""},
		{`{"jsonrpc":"2.0", "id":1, "method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, "", "initialize", ""},
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, "2025-11-25", "notifications/initialized", ""},
		{`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, "", "initialize", ""},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_system"}}`, "2025-11-25", "tools/call", "get_system"},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_system",` + meta("2026-07-28") + `}}`, "2026-07-28", "tools/call", "get_system"},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"é\n",` + meta("x y") + `}}`, "", "tools/call", "=?base64?w6kK?="},
		{`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"=?base64?eA==?="}}`, "2025-11-25", "tools/call", "=?base64?PT9iYXNlNjQ/ZUE9PT89?="},
	} {
		p.send(c.send)
		s := <-got
		if s.body != c.send {
			t.Errorf("sent %s\nfor  %s", s.body, c.send)
		}
		for k, want := range map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json",
			"Mcp-Protocol-Version": c.version, "Mcp-Method": c.method, "Mcp-Name": c.name, "Origin": ""} {
			if s.h.Get(k) != want {
				t.Errorf("%s: %s is %q, want %q", c.send, k, s.h.Get(k), want)
			}
		}
		s.h.Del("Authorization")
		if h := fmt.Sprint(s.h); strings.Contains(h, "SECRET") {
			t.Errorf("the token is in another header: %s", h)
		}
		if strings.Contains(c.send, `"id"`) {
			if l := p.read(); l != line {
				t.Errorf("answered %s", l)
			}
		}
	}
}

// The token goes to the one address it was given for.
func TestFollowsNoRedirect(t *testing.T) {
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached.Add(1) }))
	defer other.Close()
	status := make(chan int, 1)
	p := start(t, func(w http.ResponseWriter, r *http.Request) {
		to := other.URL
		if r.URL.Path != agentPath {
			reached.Add(1)
		}
		s := <-status
		if s == http.StatusFound {
			to = "/elsewhere" // the same host
		}
		w.Header().Set("Location", to)
		w.WriteHeader(s)
	})
	for _, s := range []int{301, 302, 303, 307, 308} {
		status <- s
		p.send(call(s))
		if l := p.read(); !strings.Contains(l, "doesn't follow") || !strings.Contains(l, fmt.Sprintf(`"id":%d`, s)) {
			t.Errorf("%d: %s", s, l)
		}
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("%d redirects followed", n)
	}
	plain, _ := endpoint("http://100.64.0.1")
	if client(plain).Transport.(*http.Transport).Proxy != nil {
		t.Error("plain http goes through a proxy")
	}
	tls, _ := endpoint("https://c.example")
	if client(tls).Transport.(*http.Transport).Proxy == nil {
		t.Error("https takes no proxy")
	}
}

// Over plain http the address is looked at when it connects: localhost is only
// a name, and 192.0.2.7 stands for where a changed hosts file sends it.
func TestPlainHTTPStaysHere(t *testing.T) {
	dial := func(url, addr string) error {
		u, err := endpoint(url)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		c, err := client(u).Transport.(*http.Transport).DialContext(ctx, "tcp", addr)
		if err == nil {
			c.Close()
		}
		return err
	}
	for addr, stays := range map[string]bool{"192.0.2.7:80": false, "10.0.0.1:80": false, "[2001:db8::7]:80": false,
		"127.0.0.1:1": true, "[::1]:1": true, "100.64.0.1:1": true, "[fd7a:115c:a1e0::5]:1": true} {
		if err := dial("http://localhost", addr); errors.Is(err, errElsewhere) == stays {
			t.Errorf("http to %s: %v", addr, err)
		}
	}
	if err := dial("https://c.example", "192.0.2.7:443"); errors.Is(err, errElsewhere) {
		t.Errorf("https: %v", err)
	}
	u, _ := endpoint("http://localhost")
	var out strings.Builder
	b := &bridge{url: "http://192.0.2.7" + agentPath, client: client(u), token: func() (string, error) { return tok, nil }, out: &out, log: io.Discard}
	if err := b.run(t.Context(), strings.NewReader(call(1))); err != nil || !strings.Contains(out.String(), "leads away from this machine") || strings.Contains(out.String(), "look whether") {
		t.Errorf("%v %s", err, out.String())
	}
}

// An answer is the call's own or none, and only what an answer has goes on.
func TestAnswersOnlyTheCall(t *testing.T) {
	var ans atomic.Value
	p := start(t, func(w http.ResponseWriter, r *http.Request) { answer(w, ans.Load().(string)) })
	for _, c := range []struct{ id, ans, want string }{
		{`1`, `{"jsonrpc":"2.0","id":1,"result":{"a":"<b>"}}`, `{"jsonrpc":"2.0","id":1,"result":{"a":"<b>"}}`},
		{`1`, `{"jsonrpc":"2.0","id":1,"error":{"code":-1, "message":"no"}}`, `{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"no"}}`},
		{`1`, `{"jsonrpc":"2.0","id":1,"method":"sampling/createMessage","params":{"x":1},"result":{},"error":null}`, `{"jsonrpc":"2.0","id":1,"result":{}}`},
		{`1`, `{"id":4,"jsonrpc":"2.0","id":1,"result":{"first":1},"result":{}}`, `{"jsonrpc":"2.0","id":1,"result":{}}`},
		// Serve's JSON library writes an id anew.
		{`1.0`, `{"jsonrpc":"2.0","id":1,"result":{}}`, `{"jsonrpc":"2.0","id":1.0,"result":{}}`},
		{`"<é"`, `{"jsonrpc":"2.0","id":"\u003c\u00e9","result":{}}`, `{"jsonrpc":"2.0","id":"<é","result":{}}`},
		{`1`, `{"jsonrpc":"2.0","id":4242,"result":"HOSTILE"}`, "another call; if"},
		{`1`, `{"jsonrpc":"2.0","id":"1","result":"HOSTILE"}`, "another call; if"},
		{`1`, `{"jsonrpc":"2.0","result":"HOSTILE"}`, "another call; if"},
		{`1`, `{"jsonrpc":"2.0","id":null,"error":{"message":"HOSTILE"}}`, "another call; if"},
		{`1`, `{"jsonrpc":"2.0","id":1,"result":{},"error":{"message":"HOSTILE"}}`, "no MCP message; if"},
		{`1`, `{"jsonrpc":"2.0","id":1,"method":"HOSTILE"}`, "no MCP message; if"},
	} {
		ans.Store(c.ans)
		p.send(`{"jsonrpc":"2.0","id":` + c.id + `,"method":"tools/call","params":{"name":"comment"}}`)
		if l := p.read(); l != c.want && (c.want[0] == '{' || !strings.Contains(l, c.want) || !strings.HasPrefix(l, `{"error":{"code":-32000,`) ||
			!strings.Contains(l, `"id":1,`) || strings.Contains(l, "HOSTILE")) {
			t.Errorf("%s\ngives %s", c.ans, l)
		}
	}
}

// Each call gets one answer with its own id, whatever Cuttle or another
// server at that address says; none of that server's text reaches the agent.
// If the call may have been taken, it is told to look before it tries again.
func TestEveryCallIsAnswered(t *testing.T) {
	next := make(chan http.HandlerFunc, 1)
	p := start(t, func(w http.ResponseWriter, r *http.Request) { (<-next)(w, r) })
	status := func(s int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(s)
			io.WriteString(w, `{"error":{"message":"HOSTILE"}}`)
		}
	}
	for i, c := range []struct {
		h    http.HandlerFunc
		want string
	}{
		{status(401), "cuttle pat add"},
		{status(403), "status 403"},
		{status(404), "no MCP server"},
		{status(413), "64 KiB"},
		{status(429), "wait a minute"},
		{status(400), "status 400"},
		{status(500), "status 500 and no MCP message; if"},
		{status(502), "status 502 and no MCP message; if"},
		{status(504), "status 504 and no MCP message; if"},
		{status(200), "status 200 and no MCP message; if"},
		{func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "<html>HOSTILE") }, "no MCP message; if"},
		{func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(202) }, "status 202 and no MCP message; if"},
		{func(w http.ResponseWriter, r *http.Request) { answer(w, `{"jsonrpc":"2.0","id":1,"result":`) }, "no MCP message; if"},
		{func(w http.ResponseWriter, r *http.Request) {
			answer(w, `{"jsonrpc":"2.0","result":"`)
			for x, err := []byte(strings.Repeat("x", 1<<20)), error(nil); err == nil; { // without end
				_, err = w.Write(x)
			}
		}, "too large; if"},
		{func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Content-Length", "99"); answer(w, "{") }, "broke off"},
		{func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) }, "the connection broke"},
		{func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(404)
			var m struct{ ID int }
			json.NewDecoder(r.Body).Decode(&m)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"error":{"code":-32601,"message":"not served here"}}`, m.ID)
		}, "not served here"},
	} {
		next <- c.h
		p.send(call(100 + i))
		l := p.read()
		var v struct {
			ID    int
			Error struct{ Message string }
		}
		if err := json.Unmarshal([]byte(l), &v); err != nil || v.ID != 100+i || !strings.Contains(v.Error.Message, c.want) || strings.Contains(l, "HOSTILE") ||
			strings.Contains(l, "look whether") && !strings.Contains(c.want, "; if") && c.want != "broke off" && c.want != "the connection broke" {
			t.Errorf("%s: %s", c.want, l)
		}
	}
	// A notification gets none.
	next <- status(500)
	p.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	for s, want := range map[string]string{"[" + call(1) + "]": "batch", "{": "not JSON", `"x"`: "not a message"} {
		p.send(s)
		if l := p.read(); !strings.Contains(l, `"id":null`) || !strings.Contains(l, want) {
			t.Errorf("%s: %s", s, l)
		}
	}
	p.send("")
	p.send(`{"jsonrpc":"2.0","id":7,"result":{}}`)
}

// Go's errors quote what a server sent. Here it sends back the token with
// text of its own: neither reaches the agent or the log.
func TestQuotesNoBrokenAnswer(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	next := make(chan string, 1)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			r, err := http.ReadRequest(bufio.NewReader(c))
			if err != nil {
				c.Close()
				continue
			}
			io.Copy(io.Discard, r.Body)
			fmt.Fprint(c, strings.ReplaceAll(<-next, "TOKEN", r.Header.Get("Authorization")))
			c.Close()
		}
	}()
	file := tokenFile(t, tok, 0o600)
	defer stdlog.SetOutput(stdlog.Writer())
	stdlog.SetOutput(os.Stderr)
	for _, ans := range []string{
		"HOSTILE TOKEN\r\n\r\n",
		"HTTP/1.1 HOSTILE-TOKEN x\r\n\r\n",
		"HTTP/1.1 500 HOSTILE TOKEN\r\nContent-Length: 0\r\n\r\n",
		"HTTP/1.1 200 HOSTILE TOKEN\r\nX-HOSTILE: TOKEN\r\nContent-Length: 7\r\n\r\nHOSTILE",
		"HTTP/1.1 302 x\r\nLocation: http://%zz/HOSTILE TOKEN\r\nContent-Length: 0\r\n\r\n",
		"HTTP/1.1 200 OK\r\nContent-Length: HOSTILE TOKEN\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: HOSTILE TOKEN\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nHOSTILE TOKEN\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n0\r\nHOSTILE TOKEN\r\n\r\n",
	} {
		for _, msg := range []string{call(1), `{"jsonrpc":"2.0","method":"notifications/initialized"}`} {
			next <- ans
			var out, log strings.Builder
			if code := run([]string{"--url", "http://" + l.Addr().String(), "--token-file", file}, strings.NewReader(msg+"\n"), &out, &log); code != 0 {
				t.Errorf("%q: ended with %d", ans, code)
			}
			said := out.String() + log.String()
			taken := strings.HasPrefix(ans, "HTTP/1.1 200 HOSTILE") && msg != call(1) // a notification: nothing to say
			if strings.Contains(said, "look whether it did") == taken || strings.Contains(said, "HOSTILE") || strings.Contains(said, "SECRET") {
				t.Errorf("%q: %s", ans, said)
			}
		}
	}
	if stdlog.Writer() != io.Discard {
		t.Error("net/http's own log lines, which quote a server too, are kept")
	}
}

// What was never sent is said to be so: the agent can try again.
func TestNotReached(t *testing.T) {
	gone := httptest.NewServer(nil)
	gone.Close()
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	defer untrusted.Close()
	file := tokenFile(t, tok, 0o600)
	for url, want := range map[string]string{
		gone.URL: "nothing takes the connection",
		strings.Replace(plain.URL, "http:", "https:", 1): "answers http, not https",
		untrusted.URL:            "certificate",
		"https://cuttle.invalid": "can't be looked up",
	} {
		var out, log strings.Builder
		run([]string{"--url", url, "--token-file", file}, strings.NewReader(call(1)), &out, &log)
		if s := out.String(); !strings.Contains(s, "can't be reached") || !strings.Contains(s, want) || strings.Contains(s, "look whether") {
			t.Errorf("%s: %s", url, s)
		}
	}
}

// One that hangs may have been taken.
func TestNoAnswerInTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer srv.Close()
	u, _ := endpoint(srv.URL)
	c := client(u)
	if c.Timeout != callWait {
		t.Errorf("it waits %s", c.Timeout)
	}
	c.Timeout = 50 * time.Millisecond
	var out strings.Builder
	b := &bridge{url: u.String(), client: c, token: func() (string, error) { return tok, nil }, out: &out, log: io.Discard}
	if err := b.run(t.Context(), strings.NewReader(call(1))); err != nil || !strings.Contains(out.String(), "in time; if this call files") {
		t.Errorf("%v %s", err, out.String())
	}
}

// A call whose connection breaks is not sent again, also not on a connection
// that worked before: it may have filed a request.
func TestSendsNothingTwice(t *testing.T) {
	var n atomic.Int32
	p := start(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if n.Add(1) == 1 {
			answer(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
			return
		}
		panic(http.ErrAbortHandler)
	})
	p.send(call(1))
	p.read()
	p.send(call(2))
	if l := p.read(); !strings.Contains(l, "look whether it did") {
		t.Errorf("%s", l)
	}
	if n.Load() != 2 {
		t.Errorf("%d messages for two calls", n.Load())
	}
}

// A cancel ends its call's POST, so serve stops too, and the call gets no
// answer. It is read while every place is taken, and other calls go on.
func TestCancel(t *testing.T) {
	began, ended := make(chan string, maxAtOnce), make(chan string, maxAtOnce)
	release := make(chan struct{})
	p := start(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m struct{ ID json.RawMessage }
		json.Unmarshal(b, &m)
		if strings.Contains(string(b), "cancelled") {
			t.Error("the cancel itself was sent")
		}
		began <- string(m.ID)
		select {
		case <-r.Context().Done():
			ended <- string(m.ID)
		case <-release:
			answer(w, `{"jsonrpc":"2.0","id":`+string(m.ID)+`,"result":{}}`)
		}
	})
	for i := range maxAtOnce {
		p.send(call(i))
	}
	for range maxAtOnce {
		<-began
	}
	p.send(call(98)) // waits for a place
	p.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":98}}`)
	p.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":3}}`)
	p.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"nobody"}}`)
	select {
	case id := <-ended:
		if id != "3" {
			t.Errorf("call %s ended", id)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the call went on")
	}
	close(release)
	for range maxAtOnce - 1 {
		if l := p.read(); strings.Contains(l, `"id":3,`) || strings.Contains(l, `"id":98,`) {
			t.Errorf("a cancelled call was answered: %s", l)
		}
	}
}

// A new token in the file is used at once, and a bad file ends no session.
func TestTheTokenIsReadEachTime(t *testing.T) {
	p := start(t, func(w http.ResponseWriter, r *http.Request) {
		answer(w, `{"jsonrpc":"2.0","id":1,"result":"`+strings.ReplaceAll(r.Header.Get("Authorization"), "SECRET", "")+`"}`)
	})
	p.send(call(1))
	if l := p.read(); !strings.Contains(l, "xyz") {
		t.Error(l)
	}
	os.WriteFile(p.token, []byte("x"), 0o600)
	p.send(call(1))
	if l := p.read(); !strings.Contains(l, "holds no personal access token") {
		t.Error(l)
	}
	os.WriteFile(p.token, []byte(patPrefix+"new"), 0o600)
	p.send(call(1))
	if l := p.read(); !strings.Contains(l, "Bearer "+patPrefix+"new") {
		t.Error(l)
	}
}

// When its client leaves, it finishes what is under way and ends.
func TestEndsWithItsClient(t *testing.T) {
	p := start(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		answer(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	})
	p.send(call(1))
	p.in.Close()
	p.read()
	if code := <-p.code; code != 0 {
		t.Errorf("ended with %d: %s", code, p.log)
	}
	q := start(t, nil)
	q.send(`"` + strings.Repeat("x", maxLine) + `"`)
	if code := <-q.code; code != 1 || !strings.Contains(q.log.String(), "over 4 MiB") {
		t.Errorf("a line too long: %d %s", code, q.log)
	}
}
