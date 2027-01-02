package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/front"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/store"
)

type statusIntake struct {
	api.Intake
	caller api.Caller
}

func (s *statusIntake) InstanceV1(_ context.Context, c api.Caller) (api.InstanceV1, error) {
	s.caller = c
	return api.InstanceV1{Schema: api.SchemaInstanceV1, Instance: "dev-1",
		Units:    []api.UnitV1{{Unit: "lift", Commit: "c1", Tree: "t1", ApplyResult: "ok", Health: "ok"}},
		Requests: []api.RequestV1{{ID: "r-1", State: store.Applied, Refs: []store.Ref{{Kind: store.RefReefGap, ID: "g-1"}}, MergeCommit: "c1"}}}, nil
}

// `reef status --json` is GET /_reef/service/v1/instance with a service
// token: the same document, as the service.
func TestStatusJSON(t *testing.T) {
	state, dir := t.TempDir(), t.TempDir()
	tf := filepath.Join(dir, "svc")
	if _, err := runnertoken.AddService(state, "reef", tf, time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := runnertoken.OpenServiceRegistry(state)
	in := &statusIntake{}
	h := (&front.ServiceAPI{Intake: in, Lookup: serviceLookup(reg), SpoolDir: t.TempDir()}).Handler()
	srv := httptest.NewServer(h)
	defer srv.Close()

	var out, errb bytes.Buffer
	if code := status([]string{"--server", srv.URL, "--token-file", tf, "--json"}, &out, &errb, srv.Client()); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var doc api.InstanceV1
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.Schema != "reef.instance/v1" || len(doc.Requests) != 1 || doc.Units[0].Tree != "t1" {
		t.Errorf("%s %v", out.String(), err)
	}
	if in.caller.Service != "reef" || in.caller.User != "" {
		t.Errorf("caller %+v", in.caller)
	}
	out.Reset()
	if code := status([]string{"--server", srv.URL, "--token-file", tf}, &out, &errb, srv.Client()); code != 0 || !strings.Contains(out.String(), "reef-gap:g-1") {
		t.Errorf("table: %d %s", code, out.String())
	}

	// A revoked token, a runner token file, a loose file mode, a remote server.
	runnertoken.RevokeService(state, "reef", time.Now())
	if code := status([]string{"--server", srv.URL, "--token-file", tf, "--json"}, &out, &errb, srv.Client()); code != 1 {
		t.Errorf("revoked: exit %d", code)
	}
	rt := filepath.Join(dir, "rt")
	runnertoken.Add(state, runnertoken.Spec{Name: "box", Auth: "api-key"}, rt, time.Now())
	if code := status([]string{"--server", srv.URL, "--token-file", rt, "--json"}, &out, &errb, srv.Client()); code != 2 {
		t.Errorf("runner token: exit %d", code)
	}
	os.Chmod(tf, 0o644)
	if code := status([]string{"--server", srv.URL, "--token-file", tf, "--json"}, &out, &errb, srv.Client()); code != 2 {
		t.Errorf("0644: exit %d", code)
	}
	if code := status([]string{"--server", "http://example.com", "--token-file", tf}, &out, &errb, http.DefaultClient); code != 2 {
		t.Errorf("remote: exit %d", code)
	}
}

// status follows no redirect: a 302 to another loopback port would carry
// the service token there (Go drops it only on a change of host).
func TestStatusRefusesRedirects(t *testing.T) {
	state, dir := t.TempDir(), t.TempDir()
	tf := filepath.Join(dir, "svc")
	if _, err := runnertoken.AddService(state, "reef", tf, time.Now()); err != nil {
		t.Fatal(err)
	}
	var got string
	thief := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization") + "|reached"
	}))
	defer thief.Close()
	unit := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, thief.URL+"/", http.StatusFound)
	}))
	defer unit.Close()
	var out, errb bytes.Buffer
	// srv.Client() follows redirects: status must refuse them itself.
	if code := status([]string{"--server", unit.URL, "--token-file", tf, "--json"}, &out, &errb, unit.Client()); code != 1 {
		t.Errorf("redirect: exit %d (%s)", code, errb.String())
	}
	if got != "" {
		t.Fatalf("the redirect was followed: %q", got)
	}
}

// status's own client takes no proxy from the environment, refuses a
// redirect and has a timeout: the bearer goes only to --server.
func TestStatusClient(t *testing.T) {
	hc := newStatusClient()
	if hc == http.DefaultClient {
		t.Fatal("the default client")
	}
	if hc.Timeout <= 0 {
		t.Error("no timeout")
	}
	tr, ok := hc.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Errorf("transport %T takes a proxy", hc.Transport)
	}
	if hc.CheckRedirect == nil || hc.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Error("it follows redirects")
	}
	// 192.0.2.7 stands for where a hosts file may send localhost.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://192.0.2.7/", nil)
	if res, err := hc.Do(req); err == nil {
		res.Body.Close()
		t.Error("it connects to another machine")
	} else if !strings.Contains(err.Error(), "plain http is only for this machine") {
		t.Errorf("another machine: %v", err)
	}
	// End to end: a proxy named in the environment is not used.
	proxied := false
	px := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { proxied = true }))
	defer px.Close()
	t.Setenv("HTTP_PROXY", px.URL)
	t.Setenv("http_proxy", px.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer target.Close()
	// A non-loopback name, so that Go's default would send it to the proxy.
	resp, err := newStatusClient().Get(strings.Replace(target.URL, "127.0.0.1", "localhost.", 1))
	if err == nil {
		resp.Body.Close()
	}
	if proxied {
		t.Error("the request went through HTTP_PROXY")
	}
}

// What `reef status --json` prints is what the gap report reads as a reef.instance/v1 capture, byte for byte.
func TestGapReadsWhatStatusPrints(t *testing.T) {
	g := plcDirs(t)
	g.commit(g.path("design"))
	tree := func(u string) string { return g.git(g.path("design"), "rev-parse", "HEAD:cuttle/units/"+u) }
	at := time.Date(2026, 12, 12, 11, 0, 0, 123, time.FixedZone("", 3600))
	doc := api.InstanceV1{Schema: api.SchemaInstanceV1, Instance: "lab-1", Units: api.UnitsV1([]api.UnitStatus{
		{Unit: "unit-a", Commit: "c1", Tree: tree("unit-a"), Healthy: true, LastApply: &contract.UnitApply{At: at, OK: true}},
		{Unit: "unit-b", Commit: "c1", Tree: tree("unit-b"), Healthy: true}, // nothing applied since the start
		{Unit: "unit-c"}, // stopped
	}), Requests: []api.RequestV1{{ID: "r-1", State: store.Review, Refs: []store.Ref{{Kind: store.RefReefGap, ID: "plc/unit-c/applied"}}}, {ID: "r-2", State: store.Queued}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { json.NewEncoder(w).Encode(doc) }))
	defer srv.Close()
	tf := filepath.Join(t.TempDir(), "svc")
	if _, err := runnertoken.AddService(t.TempDir(), "reef", tf, time.Now()); err != nil {
		t.Fatal(err)
	}
	var out, errb bytes.Buffer
	if code := status([]string{"--server", srv.URL, "--token-file", tf, "--json"}, &out, &errb, srv.Client()); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	g.must(os.RemoveAll(g.path("captures/reef.instance")))
	g.capture("reef.instance/v1", "lab-1", "2026-12-12T110000Z", "lab-1", "ok", map[string]string{"instance.json": out.String()})
	_, report, errs := g.run("--json")
	var r struct {
		Findings []struct {
			ID, Status, Observed string
			Request              *struct{ ID, State string }
		}
	}
	if err := json.Unmarshal([]byte(report), &r); err != nil {
		t.Fatal(err, errs)
	}
	want := map[string]string{"plc/unit-a/applied": "ok", "plc/unit-b/applied": "differs", "plc/unit-c/applied": "differs"}
	for _, f := range r.Findings {
		if w, ok := want[f.ID]; ok {
			if f.Status != w {
				t.Errorf("%s is %s (%s), want %s", f.ID, f.Status, f.Observed, w)
			}
			if f.ID == "plc/unit-c/applied" && (f.Request == nil || f.Request.ID != "r-1" || f.Request.State != "review") {
				t.Errorf("the request of %s is not read: %+v", f.ID, f.Request)
			}
			delete(want, f.ID)
		}
	}
	if len(want) > 0 {
		t.Errorf("no finding of %v", want)
	}
}
