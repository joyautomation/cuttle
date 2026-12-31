package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/front"
)

// A real builder takes a request with b's token over the runners' address: a pool runner works
// it, the card says where it came from, and the token lists it and does nothing else.
func TestARequestFromAnInstance(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	p := newPair(t, "--runner-addr", addr)
	b := p.login(p.origin, p.frontToken)
	waitFor(t, "the first go-ahead", 30*time.Second, func() bool { return gitOut(t, p.server, "for-each-ref", "refs/cuttle/go") != "" })
	token := func(name string, more ...string) string {
		out := filepath.Join(p.tmp, name+".token")
		os.Remove(out)
		p.run(true, append([]string{"instance-token", "add", "--state", p.e2e.state, "--name", name, "--out", out}, more...)...)
		tok, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(tok))
	}
	call := func(method, url, tok string, body io.Reader, ct string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, url, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", ct)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, out
	}
	at := "http://" + addr + front.FiledPath
	file := func(tok, unit string) (int, []byte) {
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		mw.WriteField("text", "Edit well")
		mw.WriteField("unit", unit)
		mw.WriteField("where", `{"page":"/pumps"}`)
		mw.Close()
		return call("POST", at, tok, &body, mw.FormDataContentType())
	}

	plain := token("b")
	if code, out := file(plain, "well"); code != http.StatusForbidden {
		t.Errorf("a token that only reports: %d %s", code, out)
	}
	p.run(true, "instance-token", "revoke", "--state", p.e2e.state, "--name", "b")
	tok := token("b", "--requests")
	if code, out := file(tok, "lift"); code != http.StatusBadRequest {
		t.Errorf("for a's unit: %d %s", code, out)
	}
	if code, out := file(token("a", "--requests"), ""); code != http.StatusForbidden || !strings.Contains(string(out), api.CodeWrongInstance) {
		t.Errorf("under the builder's own name: %d %s", code, out)
	}
	code, out := file(tok, "well")
	var got api.FiledResponse
	if code != http.StatusCreated || json.Unmarshal(out, &got) != nil || got.ID == "" || got.Already || got.Front != "" { // the front is on loopback
		t.Fatalf("filed: %d %s", code, out)
	}
	if code, out := file(tok, "well"); code != http.StatusOK || !strings.Contains(string(out), got.ID) || !strings.Contains(string(out), "already") {
		t.Errorf("again: %d %s", code, out)
	}
	waitFor(t, "its checks to pass", 2*time.Minute, func() bool { return b.detail(got.ID).State == "review" })
	if d := b.detail(got.ID); d.By != "admin on b" || d.FromInstance != "b" || d.Where.Unit != "well" || d.Where.Instance != "b" || d.Where.Page != "/pumps" {
		t.Errorf("the card: %+v", d.Request)
	}
	code, out = call("GET", at, tok, nil, "")
	var l api.FiledList
	if code != http.StatusOK || json.Unmarshal(out, &l) != nil || len(l.Requests) != 1 || l.Requests[0].ID != got.ID || l.Requests[0].State != "review" {
		t.Errorf("the list: %d %s", code, out)
	}
	for _, path := range []string{"/approve", "/answer", "/comment", ""} {
		for _, base := range []string{p.origin + "/_cuttle/api/requests/", at + "/"} {
			if code, out := call("POST", base+got.ID+path, tok, strings.NewReader("{}"), "application/json"); code < 400 {
				t.Errorf("%s%s: %d %s", base, path, code, out)
			}
		}
	}
	if s := b.detail(got.ID).State; s != "review" {
		t.Errorf("the token moved it to %s", s)
	}
	p.approveID(b, got.ID)
	waitFor(t, "the merge", time.Minute, func() bool { return b.detail(got.ID).Merge != "" })
	if rec := gitOut(t, p.repo, "show", "main:.cuttle/requests/"+got.ID+".md"); !strings.Contains(rec, `"from_instance": "b"`) || !strings.Contains(rec, "> Edit well") {
		t.Errorf("the record:\n%s", rec)
	}
	p.run(true, "instance-token", "revoke", "--state", p.e2e.state, "--name", "b")
	if code, _ := file(tok, "well"); code != http.StatusUnauthorized {
		t.Errorf("revoked: %d", code)
	}
}
