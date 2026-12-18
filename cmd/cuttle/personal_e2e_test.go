package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// TestPersonalRequestEndToEnd: over a real serve and runners. A
// pool runner polls and leaves two "only my runner" requests alone. It
// takes the first once its requester shares it; the second goes to the
// requester's own runner when that connects.
func TestPersonalRequestEndToEnd(t *testing.T) {
	e := newE2E(t)
	e.serve(nil)
	runner := func(name string, scope string) {
		t.Helper()
		tok := filepath.Join(e.tmp, name+".token")
		if out, err := exec.Command(e.cuttle, "runner-token", "add", "--state", e.state, "--name", name, "--out", tok, "--scope", scope).CombinedOutput(); err != nil {
			t.Fatalf("runner-token add: %v\n%s", err, out)
		}
		start(t, name, nil, e.cuttle, "runner", "--server", e.origin, "--token-file", tok,
			"--fake-agent", e.script("agent-"+name, agentEdits), "--naut", e.naut, "--state", filepath.Join(e.tmp, name+"-state"))
	}
	c, plain := e.fileRequest()
	file := func() string {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		mw.WriteField("text", "mine")
		mw.WriteField("where", `{"page":"/"}`)
		mw.WriteField("personal", "true")
		mw.Close()
		st, b := c.do(http.MethodPost, "/_cuttle/api/requests", mw.FormDataContentType(), &body)
		var created api.CreateResponse
		if st != http.StatusCreated || json.Unmarshal(b, &created) != nil {
			t.Fatalf("create: %d %s", st, b)
		}
		return created.ID
	}
	shared, kept := file(), file()
	waits := func(id string) {
		t.Helper()
		d := c.detail(id)
		if d.State != store.Queued || !d.Personal || len(d.Rounds) != 0 || d.Waiting == nil || d.Waiting.Why != api.WaitYourRunner ||
			d.Waiting.Text != "waiting for your runner: you have none" {
			t.Fatalf("%s: %s personal %v, %d rounds, waiting %+v", id, d.State, d.Personal, len(d.Rounds), d.Waiting)
		}
	}

	// The plain request shows the pool runner works; then it polls on.
	runner("box", "pool")
	acceptedBy(t, c, plain, "box")
	waitFor(t, "the plain request's review", 60*time.Second, func() bool { return c.detail(plain).State == store.Review })
	time.Sleep(time.Second) // several sweeps: they would have been taken by now
	waits(shared)
	waits(kept)

	if st, b := c.do(http.MethodPost, "/_cuttle/api/requests/"+shared+"/share", "application/json", strings.NewReader("")); st != http.StatusOK {
		t.Fatalf("share: %d %s", st, b)
	}
	if d := acceptedBy(t, c, shared, "box"); d.Personal {
		t.Error("shared, and still personal")
	}
	waitFor(t, "the shared request's review", 60*time.Second, func() bool { return c.detail(shared).State == store.Review })
	waits(kept)

	runner("desk", "personal")
	if d := acceptedBy(t, c, kept, "desk"); !d.Personal || len(d.Rounds) != 1 {
		t.Errorf("personal %v, rounds %+v", d.Personal, d.Rounds)
	}
}

// TestOwnRunnerBackToBack: a person files three requests,
// and their own runner works them all, though a pool runner polls the whole
// time. Without the hold the second goes to the pool runner, which polls
// already when the first one's gate passes.
func TestOwnRunnerBackToBack(t *testing.T) {
	e := newE2E(t)
	e.serve(nil)
	runner := func(name, scope string) {
		t.Helper()
		tok := filepath.Join(e.tmp, name+".token")
		if out, err := exec.Command(e.cuttle, "runner-token", "add", "--state", e.state, "--name", name, "--out", tok, "--scope", scope).CombinedOutput(); err != nil {
			t.Fatalf("runner-token add: %v\n%s", err, out)
		}
		// Slow enough for the pool runner to poll before the first ends.
		start(t, name, nil, e.cuttle, "runner", "--server", e.origin, "--token-file", tok,
			"--fake-agent", e.script("agent-"+name, agentEdits+"sleep 3\n"), "--naut", e.naut, "--state", filepath.Join(e.tmp, name+"-state"))
	}
	c, first := e.fileRequest()
	_, second := e.fileRequest()
	_, third := e.fileRequest()
	runner("desk", "personal")
	waitFor(t, "the desk's first round", 60*time.Second, func() bool { return c.detail(first).State == store.Working })
	runner("box", "pool")
	for _, id := range []string{first, second, third} {
		waitFor(t, id+"'s review", 90*time.Second, func() bool { return c.detail(id).State == store.Review })
		if d := c.detail(id); len(d.Rounds) != 1 || d.Rounds[0].Runner != "desk" {
			t.Errorf("%s: rounds %+v, want one on the desk", id, d.Rounds)
		}
	}
}
