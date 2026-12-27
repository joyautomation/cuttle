package gitws_test

// Personal and pool runners end to end:
// a real builder over a real repo, the browser API of two people (admin
// and bob) and the runner API, all over HTTP. Every check of "whose words
// a round carries" reads the context.tar a runner fetches over the real
// route, with one canary per channel, and the pool runner's context is
// the positive control: it carries each canary.

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter/fake"
	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/budget"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/contextb"
	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/gitws"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

const loginToken = "e2e-login-0123456789abcdef"

// browser is one person's logged-in session on a front of their own (the
// test seam for a second user: one login user per front today).
type browser struct {
	t      *testing.T
	origin string
	hc     *http.Client
}

func newBrowser(t *testing.T, svc api.Service, user string, runner http.Handler) *browser {
	t.Helper()
	var origin string
	f := &front.Front{Service: svc, Token: loginToken, User: user,
		Origins:  func() authz.Origins { return authz.Origins{Front: origin} },
		Instance: func(context.Context) api.InstanceStatus { return api.InstanceStatus{Instance: "dev-1"} },
		SpoolDir: t.TempDir(), Runner: runner}
	srv := httptest.NewServer(f.Handler())
	t.Cleanup(srv.Close)
	origin = srv.URL
	jar, _ := cookiejar.New(nil)
	b := &browser{t: t, origin: origin, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
	if st, body := b.do("POST", "/_cuttle/login", "application/json", strings.NewReader(`{"token":"`+loginToken+`"}`)); st != http.StatusNoContent {
		t.Fatalf("login as %s: %d %s", user, st, body)
	}
	return b
}

func (b *browser) do(method, path, ctype string, body io.Reader) (int, []byte) {
	b.t.Helper()
	req, _ := http.NewRequest(method, b.origin+path, body)
	req.Header.Set("X-Cuttle-Req", "1")
	req.Header.Set("Origin", b.origin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := b.hc.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

// post sends a JSON op on a request and returns the status and body.
func (b *browser) post(id, op string, body any) (int, []byte) {
	b.t.Helper()
	j, _ := json.Marshal(body)
	return b.do("POST", "/_cuttle/api/requests/"+id+"/"+op, "application/json", bytes.NewReader(j))
}

// bobsWhere is where bob's requests point, a canary in each free part.
const bobsWhere = `{"page":"/bob-page-canary","element":"BOB-ELEMENT-CANARY","file":"BOB-WHERE-FILE-CANARY","query":"?bob-query-canary"}`

// file files a request with text, and a text attachment when name isn't "".
func (b *browser) file(text, name, content string) string {
	b.t.Helper()
	return b.fileAt(text, name, content, `{"page":"/"}`)
}

func (b *browser) fileAt(text, name, content, where string) string {
	b.t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("text", text)
	mw.WriteField("where", where)
	if name != "" {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="attachments"; filename="`+name+`"`)
		h.Set("Content-Type", "text/plain")
		w, _ := mw.CreatePart(h)
		w.Write([]byte(content))
	}
	mw.Close()
	st, out := b.do("POST", "/_cuttle/api/requests", mw.FormDataContentType(), &body)
	var c api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(out, &c) != nil {
		b.t.Fatalf("create: %d %s", st, out)
	}
	return c.ID
}

func (b *browser) detail(id string) api.Detail {
	b.t.Helper()
	st, out := b.do("GET", "/_cuttle/api/requests/"+id, "", nil)
	var d api.Detail
	if st != http.StatusOK || json.Unmarshal(out, &d) != nil {
		b.t.Fatalf("detail: %d %s", st, out)
	}
	return d
}

// token is one runner token: its bearer, what the registry says of it,
// and the lease shape its runner reads.
type token struct {
	bearer string
	c      runnerapi.Caller
	leases int
}

func bearer(tag string) string {
	return runnerapi.TokenPrefix + tag + strings.Repeat("A", 43-len(tag))
}

// take long-polls once: a lease, or nil for 204.
func (k token) take(ctx context.Context, t *testing.T, base string) *runnerapi.Lease {
	t.Helper()
	h := &e2eHTTP{base: base, bearer: k.bearer}
	wait := 1
	info := runnerapi.Runner{Version: "test", Agent: "fake", AgentVersion: "1", Auth: k.c.Auth, Model: "test", NautVersion: "test"}
	var l runnerapi.Lease
	code, err := h.call(ctx, "POST", runnerapi.TakePath(), "application/json",
		runnerapi.TakeBody{WaitS: &wait, Process: "0123456789abcdef0123456789abcdef", Runner: info, Leases: k.leases}, &l)
	if err != nil {
		t.Fatalf("%s take: %v", k.c.Name, err)
	}
	if code == http.StatusNoContent {
		return nil
	}
	return &l
}

// started waits until Cuttle serves runner calls: Run answers each with a 500
// "cuttle is starting" until it has read the saved leases. It asks with a lease
// that nobody holds, which changes nothing, and takes no other answer for a
// start that is still under way.
func started(ctx context.Context, t *testing.T, base string, k token) {
	t.Helper()
	h := &e2eHTTP{base: base, bearer: k.bearer}
	none := runnerapi.ContextPath(runnerapi.LeasePrefix+strings.Repeat("a", 26), 1)
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		code, err := h.call(ctx, "GET", none, "", nil, nil)
		switch {
		case err == nil:
			t.Fatalf("a lease that nobody holds: %d", code)
		case strings.Contains(err.Error(), runnerapi.CodeLeaseLost):
			return
		case !strings.Contains(err.Error(), "cuttle is starting") || time.Now().After(end):
			t.Fatalf("waiting for Cuttle to start: %v", err)
		}
	}
}

// contextOf fetches a lease's context.tar over the route, as name → body.
func contextOf(ctx context.Context, t *testing.T, base string, k token, l *runnerapi.Lease) map[string]string {
	t.Helper()
	h := &e2eHTTP{base: base, bearer: k.bearer}
	var raw []byte
	if _, err := h.call(ctx, "GET", runnerapi.ContextPath(l.Lease, l.Round), "", nil, &raw); err != nil {
		t.Fatalf("context: %v", err)
	}
	out := map[string]string{}
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[hd.Name] = string(b)
	}
	return out
}

// bobsCanaries are bob's words on a request, one per channel: text,
// attachment name, attachment body, and where's page, element and file
// (the page in lower case, as a path). where's query reaches no round,
// not even a pool's, so it is no channel.
var bobsCanaries = []string{"BOB-TEXT-CANARY", "BOB-NAME-CANARY", "BOB-BODY-CANARY",
	"bob-page-canary", "BOB-ELEMENT-CANARY", "BOB-WHERE-FILE-CANARY"}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// carries reports whether any entry's name or body holds s.
func carries(files map[string]string, s string) bool {
	for n, b := range files {
		if strings.Contains(n, s) || strings.Contains(b, s) {
			return true
		}
	}
	return false
}

func TestPersonalAndPoolOverRealRoutes(t *testing.T) {
	ctx := context.Background()
	t.Setenv(sandbox.UnsafeEnv, "1")
	tmp := t.TempDir()
	repoDir := filepath.Join(tmp, "system.git")
	if err := gitws.Init(ctx, repoDir); err != nil {
		t.Fatal(err)
	}
	repo, err := gitws.Open(ctx, repoDir, filepath.Join(tmp, "scratch"), t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	seedMain(t, repoDir, map[string]string{
		"system.yaml":                 "version: 1\n",
		"AGENTS.md":                   "rules\n",
		"units/lift/nautilus.yaml":    "name: lift\n",
		"units/lift/programs/main.st": "PROGRAM main END_PROGRAM\n",
	})
	// The agent asks once when the brief says QUESTION-ME and holds no
	// answer yet; otherwise it edits the program.
	script := filepath.Join(tmp, "agent.sh")
	os.WriteFile(script, []byte(`#!/bin/sh
BRIEF=$(cat)
if echo "$BRIEF" | grep -q QUESTION-ME && ! echo "$BRIEF" | grep -q "^A: "; then
  printf -- '- Which pump?\n' > QUESTIONS.md
  echo "## Summary"; echo "Asked."
  exit 0
fi
echo "PROGRAM main (* $$ *) END_PROGRAM" > units/lift/programs/main.st
echo "## Summary"; echo "Changed."
`), 0o700)
	state := filepath.Join(tmp, "state")
	st, err := store.OpenState(state)
	if err != nil {
		t.Fatal(err)
	}
	st.Logf = nil
	defer st.Close()
	led, err := budget.Open(filepath.Join(t.TempDir(), "ledger.json"), 1000, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &builder.Builder{
		Store: st, WS: repo, Gate: &passGate{}, Twins: noTwins{}, Applier: &okApplier{}, ContextBuilder: &contextb.Builder{},
		State: state, Attachments: filepath.Join(state, "attachments"), NautVersion: "test",
		Timeout: 10 * time.Second, Logf: func(f string, a ...any) { t.Logf(f, a...) },
	}
	svc, err := builder.NewService(st, b, "dev-1", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc.Logf = t.Logf
	agent := &fake.Fake{Runner: &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Agent}}, Script: script, Grace: 50 * time.Millisecond, Ledger: led}

	// The tokens, as runners.json would hold them: admin's subscription
	// runner (personal), the same runner before leases 2, and a pool.
	adminSub := token{bearer("adminsub"), runnerapi.Caller{TokenID: "rt-adminsub", Name: "admin-desk", Owner: "admin",
		Auth: runnerapi.AuthSubscription, Scope: runnerapi.ScopePersonal}, runnerapi.LeaseVersion}
	adminOld := adminSub
	adminOld.leases = 0
	pool := token{bearer("pool"), runnerapi.Caller{TokenID: "rt-pool", Name: "pool-box", Owner: "admin",
		Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePool}, runnerapi.LeaseVersion}
	callers := map[string]runnerapi.Caller{adminSub.bearer: adminSub.c, pool.bearer: pool.c}
	rh := (&front.Runner{Server: b, Logf: t.Logf, Lookup: func(s string) (runnerapi.Caller, error) {
		if c, ok := callers[s]; ok {
			return c, nil
		}
		return runnerapi.Caller{}, fmt.Errorf("unknown")
	}}).Handler()
	admin := newBrowser(t, svc, "admin", rh)
	bob := newBrowser(t, svc, "bob", nil)
	base := admin.origin

	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { b.Run(runCtx); close(done) }()
	defer func() { stop(); <-done }()
	started(ctx, t, base, pool)

	until := func(id string, want store.State) {
		t.Helper()
		var r store.Request
		for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if r, _ = st.Get(id); r.State == want || r.State.Terminal() {
				break
			}
		}
		if r.State != want {
			t.Fatalf("%s: state %s (%s), want %s", id, r.State, r.FailedReason, want)
		}
	}
	work := func(k token, l *runnerapi.Lease) {
		t.Helper()
		if err := e2eRound(runCtx, &e2eHTTP{base: base, bearer: k.bearer}, k.c, agent, l, filepath.Join(t.TempDir(), l.Lease)); err != nil {
			t.Fatalf("%s round: %v", k.c.Name, err)
		}
	}

	// 1. bob's request: admin's subscription runner never gets it.
	r1 := bob.fileAt("BOB-TEXT-CANARY trip the pump", "BOB-NAME-CANARY.txt", "BOB-BODY-CANARY", bobsWhere)
	if l := adminSub.take(ctx, t, base); l != nil {
		t.Fatalf("admin's subscription runner took bob's request: %+v", l)
	}

	// 2. admin picks it up, in admin's words. A pool runner skips it now,
	// as does admin's runner from before leases 2.
	if st, out := admin.post(r1, "pickup", api.PickupBody{Text: "ADMIN-WORDS: add a trip to the lift"}); st != http.StatusOK {
		t.Fatalf("pickup: %d %s", st, out)
	}
	// bob, its requester, may drop the pick before a round;
	// admin picks it up again.
	if st, out := bob.post(r1, "drop", nil); st != http.StatusOK {
		t.Fatalf("bob drops admin's pick: %d %s", st, out)
	}
	if st, out := admin.post(r1, "pickup", api.PickupBody{Text: "ADMIN-WORDS: add a trip to the lift"}); st != http.StatusOK {
		t.Fatalf("pickup again: %d %s", st, out)
	}
	// A second request of bob's, never picked up: the pool's, with all of
	// bob's words (the positive control for the canaries above).
	r4 := bob.fileAt("BOB-TEXT-CANARY second", "BOB-NAME-CANARY.txt", "BOB-BODY-CANARY", bobsWhere)
	l := pool.take(ctx, t, base)
	if l == nil || l.Request != r4 {
		t.Fatalf("the pool runner got %+v, want %s (and never the picked-up %s)", l, r4, r1)
	}
	files := contextOf(ctx, t, base, pool, l)
	if !strings.Contains(strings.Join(keys(files), " "), "context.md") {
		t.Errorf("no context.md in the pool's context: %v", keys(files))
	}
	for _, c := range bobsCanaries {
		if !carries(files, c) {
			t.Errorf("the pool's context lacks %s: the canary check sees nothing", c)
		}
	}
	work(pool, l)
	until(r4, store.Review)
	if l := pool.take(ctx, t, base); l != nil {
		t.Fatalf("the pool runner took %+v", l)
	}
	if l := adminOld.take(ctx, t, base); l != nil {
		t.Fatalf("a runner that reads no picked_by took %+v", l)
	}

	// 3. admin's runner takes it, and its context carries none of bob's
	// words: not his text, not his attachment's name or body.
	l = adminSub.take(ctx, t, base)
	if l == nil || l.Request != r1 || l.By != "bob" || l.Owner != "admin" || l.PickedBy != "admin" || l.Scope != runnerapi.ScopePersonal {
		t.Fatalf("admin's runner: %+v", l)
	}
	files = contextOf(ctx, t, base, adminSub, l)
	for _, c := range bobsCanaries {
		if carries(files, c) {
			t.Errorf("admin's subscription round carries %s", c)
		}
	}
	if !carries(files, "ADMIN-WORDS") {
		t.Error("the brief lacks the picker's words")
	}
	work(adminSub, l)
	until(r1, store.Review)

	// 4. In review: bob, its requester, can't decide it; admin approves
	// it as any request of theirs.
	d := admin.detail(r1)
	ab := api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree}
	if st, _ := bob.post(r1, "approve", ab); st != http.StatusForbidden {
		t.Errorf("bob approved admin's pick: %d", st)
	}
	if st, _ := bob.post(r1, "comment", api.CommentBody{Text: "BOB-COMMENT"}); st != http.StatusForbidden {
		t.Errorf("bob commented on admin's pick: %d", st)
	}
	if st, out := admin.post(r1, "approve", ab); st != http.StatusOK {
		t.Errorf("admin approves: %d %s", st, out)
	}

	// 5. The owner rule on admin's own request: bob's comment sends it to the pool.
	r2 := admin.file("admin's own change", "", "")
	l = adminSub.take(ctx, t, base)
	if l == nil || l.Request != r2 || l.PickedBy != "" {
		t.Fatalf("admin's runner, own request: %+v", l)
	}
	work(adminSub, l)
	until(r2, store.Review)
	if st, out := bob.post(r2, "comment", api.CommentBody{Text: "BOB-COMMENT-CANARY"}); st != http.StatusOK {
		t.Fatalf("bob's comment: %d %s", st, out)
	}
	until(r2, store.Queued)
	if l := adminSub.take(ctx, t, base); l != nil {
		t.Fatalf("admin's runner took a request carrying bob's comment: %+v", l)
	}
	l = pool.take(ctx, t, base)
	if l == nil || l.Request != r2 || !carries(contextOf(ctx, t, base, pool, l), "BOB-COMMENT-CANARY") {
		t.Fatalf("the pool runner: %+v", l)
	}
	work(pool, l)
	until(r2, store.Review)

	// 6. And bob's answer: admin's runner asks, bob answers, the pool
	// works the rest.
	r3 := admin.file("QUESTION-ME", "", "")
	l = adminSub.take(ctx, t, base)
	if l == nil || l.Request != r3 {
		t.Fatalf("admin's runner, r3: %+v", l)
	}
	work(adminSub, l)
	until(r3, store.Questions)
	if st, out := bob.post(r3, "answer", api.AnswerBody{Answers: []api.QA{{Q: "Which pump?", A: "BOB-ANSWER-CANARY"}}}); st != http.StatusOK {
		t.Fatalf("bob's answer: %d %s", st, out)
	}
	until(r3, store.Queued)
	if l := adminSub.take(ctx, t, base); l != nil {
		t.Fatalf("admin's runner took a request carrying bob's answer: %+v", l)
	}
	l = pool.take(ctx, t, base)
	if l == nil || l.Request != r3 || !carries(contextOf(ctx, t, base, pool, l), "BOB-ANSWER-CANARY") {
		t.Fatalf("the pool runner, r3: %+v", l)
	}
	work(pool, l)
	until(r3, store.Review)
}
