package main

// The service API end to end: a real `cuttle serve` with
// one assigned unit, service tokens from `cuttle service-token add`, a
// request filed with a ref, a person's approval, the Cuttle-Ref trailer on
// main, the lifecycle events, another service's view, and `cuttle status
// --json` with the same facts, its tree following the unit's commit.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// TestFakeNautProcess is not a test: it is the fake naut's `run` for the
// service e2e (servingNaut), a controller that answers serve's health
// check on NAUTILUS_ADDR. It is sick (no scans) when the unit's program
// was edited twice, so the second merge rolls back. With CUTTLE_TEST_FAKE_NAUT_WELL=1 it never is.
func TestFakeNautProcess(t *testing.T) {
	if os.Getenv("CUTTLE_TEST_FAKE_NAUT") != "1" {
		t.Skip("a helper process for TestServiceEndToEnd")
	}
	// serve started it, and it ends with serve: a serve that the test kills
	// can't stop it. (The script's -test.timeout ends it in any case.)
	serve := os.Getppid()
	go func() {
		for os.Getppid() == serve || os.Getenv("CUTTLE_TEST_FAKE_NAUT_STAYS") != "" {
			time.Sleep(200 * time.Millisecond)
		}
		os.Exit(0)
	}()
	b, _ := os.ReadFile(filepath.Join("programs", "main.st"))
	scans := 1
	if strings.Count(string(b), "(* edited *)") >= 2 && os.Getenv("CUTTLE_TEST_FAKE_NAUT_WELL") != "1" {
		scans = 0
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/meta", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) })
	mux.HandleFunc("/api/program", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"scans":%d,"programs":[]}`, scans)
	})
	mux.HandleFunc("/test/page", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, "<!doctype html><title>well</title><body><p>A pump</p></body>")
	})
	mux.HandleFunc("/test/program", func(w http.ResponseWriter, r *http.Request) { w.Write(b) })
	t.Fatal(http.ListenAndServe(os.Getenv("NAUTILUS_ADDR"), mux))
}

// servingNaut is fakeNaut whose `run` (started by serve, outside the
// sandbox) is TestFakeNautProcess in this test binary.
func servingNaut(t *testing.T) string {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(fakeNaut, "run) exec sleep 60 ;;",
		fmt.Sprintf("run) CUTTLE_TEST_FAKE_NAUT=1 exec %q -test.run='^TestFakeNautProcess$' -test.timeout=15m ;;", self), 1)
}

func TestServiceEndToEnd(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	e.script("naut", servingNaut(t))
	token := func(name string) (file, tok string) {
		file = filepath.Join(e.tmp, name+".token")
		if out, err := exec.Command(e.cuttle, "service-token", "add", "--state", e.state, "--name", name, "--out", file).CombinedOutput(); err != nil {
			t.Fatalf("service-token add %s: %v %s", name, err, out)
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return file, strings.TrimSpace(string(raw))
	}
	tf, tok := token("reef")
	_, otherTok := token("other")
	e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", e.script("agent", agentEdits))

	call := func(tok, method, path, ctype string, body io.Reader) (int, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, e.origin+"/_cuttle/service/v1"+path, body)
		req.Header.Set("Authorization", "Bearer "+tok)
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	svc := func(method, path, ctype string, body io.Reader) (int, []byte) {
		t.Helper()
		return call(tok, method, path, ctype, body)
	}
	file := func(ref string) (int, []byte) {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		mw.WriteField("text", "lift trip latency: expected < 2 s, observed 4.1 s")
		mw.WriteField("refs", `[{"kind":"reef-gap","id":"`+ref+`"}]`)
		mw.Close()
		return svc(http.MethodPost, "/requests", mw.FormDataContentType(), &body)
	}
	instance := func() api.InstanceV1 {
		t.Helper()
		st, b := svc(http.MethodGet, "/instance", "", nil)
		var doc api.InstanceV1
		if st != http.StatusOK || json.Unmarshal(b, &doc) != nil {
			t.Fatalf("instance: %d %s", st, b)
		}
		return doc
	}
	unitTree := func(commit string) string {
		t.Helper()
		out, err := exec.Command("git", "--git-dir", e.repo, "rev-parse", commit+":units/lift").Output()
		if err != nil {
			t.Fatalf("rev-parse %s:units/lift: %v", commit, err)
		}
		return strings.TrimSpace(string(out))
	}
	lift := func(doc api.InstanceV1) api.UnitV1 {
		t.Helper()
		if len(doc.Units) != 1 || doc.Units[0].Unit != "lift" {
			t.Fatalf("units %+v", doc.Units)
		}
		return doc.Units[0]
	}

	// The unit runs the seed commit, and its tree is that commit's.
	seed, err := exec.Command("git", "--git-dir", e.repo, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	seedCommit := strings.TrimSpace(string(seed))
	var u api.UnitV1
	waitFor(t, "lift to run healthy", 60*time.Second, func() bool {
		doc := instance()
		if len(doc.Units) == 0 {
			return false
		}
		u = lift(doc)
		return u.Health == api.OK
	})
	if u.Commit != seedCommit || u.Tree != unitTree(seedCommit) {
		t.Errorf("before: unit %+v, seed %s tree %s", u, seedCommit, unitTree(seedCommit))
	}

	st, b := file("lift/req-7.2/trip-latency")
	var created api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(b, &created) != nil {
		t.Fatalf("create: %d %s", st, b)
	}
	id := created.ID
	// The same ref again while it is open: 409 wrong_state.
	if st, b := file("lift/req-7.2/trip-latency"); st != http.StatusConflict || !bytes.Contains(b, []byte(api.CodeWrongState)) {
		t.Errorf("the same ref again: %d %s", st, b)
	}

	// Another service sees reef's request as it sees a missing one, byte
	// for byte, on the status and on the events.
	for _, p := range []string{"/requests/%s", "/requests/%s/events"} {
		st, b := call(otherTok, http.MethodGet, fmt.Sprintf(p, id), "", nil)
		mst, mb := call(otherTok, http.MethodGet, fmt.Sprintf(p, "r-20991231-0001"), "", nil)
		if st != http.StatusNotFound || mst != st || !bytes.Equal(b, mb) {
			t.Errorf("another service's %s: %d %s; missing: %d %s", p, st, b, mst, mb)
		}
	}

	// The service's token is nothing on the browser API.
	req, _ := http.NewRequest(http.MethodPost, e.origin+"/_cuttle/api/requests/"+id+"/approve", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Origin", e.origin)
	req.Header.Set("X-Cuttle-Req", "1")
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("approve with the service token: %v %v", resp, err)
	}

	// A person approves on the front.
	c, personal := e.fileRequest()
	if st, _ := svc(http.MethodGet, "/requests/"+personal, "", nil); st != http.StatusNotFound {
		t.Errorf("a person's request through the service API: %d", st)
	}
	approve := func(id string, want store.State) api.Detail {
		t.Helper()
		var d api.Detail
		waitFor(t, id+" in review", 90*time.Second, func() bool {
			d = c.detail(id)
			return d.State == store.Review
		})
		if st, b := c.do(http.MethodPost, "/_cuttle/api/requests/"+id+"/approve", "application/json",
			strings.NewReader(fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q}`, d.Round, d.Commit, d.Tree))); st != http.StatusOK {
			t.Fatalf("approve %s: %d %s", id, st, b)
		}
		waitFor(t, id+"'s apply", 90*time.Second, func() bool {
			d = c.detail(id)
			return d.Merge != "" && (d.State == store.Applied || d.State == store.ApplyFailed)
		})
		if d.State != want {
			t.Fatalf("%s is %s, want %s", id, d.State, want)
		}
		return d
	}
	if d := c.detail(id); d.By != "service:reef" || len(d.Refs) != 1 {
		t.Errorf("by %q refs %v", d.By, d.Refs)
	}
	d := approve(id, store.Applied)

	out, err := exec.Command("git", "--git-dir", e.repo, "log", "-1", "--format=%(trailers:key=Cuttle-Ref,valueonly)%(trailers:key=Cuttle-Approved-By,valueonly)", d.Merge).Output()
	if err != nil || strings.TrimSpace(string(out)) != "reef-gap:lift/req-7.2/trip-latency\nadmin" {
		t.Errorf("trailers %q %v", out, err)
	}

	st, b = svc(http.MethodGet, "/requests/"+id, "", nil)
	var rs api.RequestStatus
	if st != http.StatusOK || json.Unmarshal(b, &rs) != nil || rs.MergeCommit != d.Merge || bytes.Contains(b, []byte("observed 4.1")) {
		t.Errorf("status: %d %s", st, b)
	}
	// Its events: the lifecycle, with the approver and no agent or person
	// text.
	st, b = svc(http.MethodGet, "/requests/"+id+"/events", "", nil)
	var lr api.LifecycleResponse
	if st != http.StatusOK || json.Unmarshal(b, &lr) != nil || lr.ID != id || lr.State != store.Applied {
		t.Fatalf("events: %d %s", st, b)
	}
	approved := false
	for _, ev := range lr.Events {
		approved = approved || (ev.Kind == "approved" && ev.By == "admin")
	}
	if !approved {
		t.Errorf("no approved event by admin: %s", b)
	}
	for _, leak := range []string{"observed 4.1", "agent-running", "make the lift faster", "edited"} {
		if bytes.Contains(b, []byte(leak)) {
			t.Errorf("events carry %q: %s", leak, b)
		}
	}

	out, err = exec.Command(e.cuttle, "status", "--server", e.origin, "--token-file", tf, "--json").Output()
	var doc api.InstanceV1
	if err != nil || json.Unmarshal(out, &doc) != nil {
		t.Fatalf("cuttle status: %v %s", err, out)
	}
	if doc.Schema != api.SchemaInstanceV1 || doc.Instance != "a" || len(doc.Requests) != 1 || doc.Requests[0].ID != id || doc.Requests[0].MergeCommit != d.Merge {
		t.Errorf("status doc %s", out)
	}
	u = lift(doc)
	if u.Commit != d.Merge || u.Tree != unitTree(d.Merge) || u.Tree == unitTree(seedCommit) || u.Health != api.OK || u.ApplyResult != api.OK {
		t.Errorf("after the merge: unit %+v, merge %s tree %s", u, d.Merge, unitTree(d.Merge))
	}

	// A second merge leaves the unit sick, so it rolls back: main moves on,
	// the unit runs the first merge, and tree is the unit's, not main's.
	st, b = file("lift/req-7.3/second")
	if st != http.StatusCreated || json.Unmarshal(b, &created) != nil {
		t.Fatalf("create 2: %d %s", st, b)
	}
	d2 := approve(created.ID, store.ApplyFailed)
	u = lift(instance())
	if u.Commit != d.Merge || u.Tree != unitTree(d.Merge) || u.Tree == unitTree(d2.Merge) || u.ApplyResult != api.ApplyRolledBack {
		t.Errorf("after the rollback: unit %+v; first merge %s tree %s; main %s tree %s",
			u, d.Merge, unitTree(d.Merge), d2.Merge, unitTree(d2.Merge))
	}
}
