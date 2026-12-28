package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

const twoInstances = "version: 1\ninstances: [{name: a}, {name: plc-2}]\n" +
	"assign: [{unit: lift, on: a}, {unit: pump, on: plc-2}]\nroles: [{role: builder, on: a}]\n"

var pumpUnit = map[string]string{
	"units/pump/nautilus.yaml":    "name: pump\n",
	"units/pump/programs/main.st": "PROGRAM main\nEND_PROGRAM\n",
}

// A change to a unit that another instance runs is never said to be applied: not on the
// card, in the list or to a service, not after a restart, and not for its revert. What
// reaches this instance too is applied here, and names the other unit.
func TestAUnitOnAnotherInstanceIsNotSaidToBeApplied(t *testing.T) {
	e := newE2ESystem(t, twoInstances, pumpUnit)
	e.script("naut", servingNaut(t))
	edit := func(unit ...string) string {
		s := "#!/bin/sh\necho agent-running\n"
		for _, u := range unit {
			s += "echo '(* edited *)' >> units/" + u + "/programs/main.st\n"
		}
		return s + "echo '@cost 0.01'\n"
	}
	agent := e.script("agent", edit("pump"))
	var srv *proc
	serve := func() {
		t.Helper()
		if srv != nil {
			srv.cmd.Process.Signal(syscall.SIGTERM)
			<-srv.done
		}
		srv = e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", agent)
	}
	var c *client
	get := func(path string) map[string]any {
		t.Helper()
		var v map[string]any
		if st, b := c.do("GET", "/_cuttle/api/"+path, "", nil); st != http.StatusOK || json.Unmarshal(b, &v) != nil {
			t.Fatalf("%s: %d %s", path, st, b)
		}
		return v
	}
	card := func(id string) map[string]any { return get("requests/" + id) }
	text := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	row := func(id string) string {
		t.Helper()
		for _, r := range get("requests")["requests"].([]any) {
			if r.(map[string]any)["id"] == id {
				return text(r)
			}
		}
		t.Fatalf("%s isn't in the list", id)
		return ""
	}
	until := func(id string, ok func(state string) bool) map[string]any {
		t.Helper()
		var d map[string]any
		waitFor(t, id, 90*time.Second, func() bool { d = card(id); return ok(d["state"].(string)) })
		return d
	}
	// approve gives the card as it is once the apply has ended.
	approve := func(id string) map[string]any {
		t.Helper()
		d := until(id, func(s string) bool { return s == "review" })
		body := text(map[string]any{"round": d["round"], "commit": d["commit"], "tree": d["tree"]})
		if st, b := c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json", strings.NewReader(body)); st != http.StatusOK {
			t.Fatalf("approve: %d %s", st, b)
		}
		return until(id, func(s string) bool { return s != "review" && s != "approved" && s != "applying" })
	}
	// says checks every place that tells how the request ended.
	says := func(id, state string, noneHere bool) {
		t.Helper()
		d := card(id)
		apply, _ := d["apply"].(map[string]any)
		if d["state"] != state || text(apply["elsewhere"]) != `[{"on":"plc-2","unit":"pump"}]` || (apply["none_here"] == true) != noneHere {
			t.Errorf("%s card: state %v, apply %s", id, d["state"], text(apply))
		}
		if r := row(id); !strings.Contains(r, `"state":"`+state+`"`) || !strings.Contains(r, `"on":"plc-2"`) {
			t.Errorf("%s list: %s", id, r)
		}
	}

	login := func() {
		t.Helper()
		jar, _ := cookiejar.New(nil)
		c = &client{t: t, origin: e.origin, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
		if st, b := c.do("POST", "/_cuttle/login", "application/json", strings.NewReader(`{"token":"`+e.frontToken+`"}`)); st != http.StatusNoContent {
			t.Fatalf("login: %d %s", st, b)
		}
	}

	serve()
	c, pumpOnly := e.fileText("make the pump faster")
	approve(pumpOnly)
	says(pumpOnly, "unconfirmed", true)

	serve() // the stored result is what is read
	login()
	says(pumpOnly, "unconfirmed", true)

	st, b := c.do("POST", "/_cuttle/api/requests/"+pumpOnly+"/revert", "application/json", strings.NewReader("{}"))
	var made struct{ ID string }
	if st != http.StatusCreated || json.Unmarshal(b, &made) != nil {
		t.Fatalf("revert: %d %s", st, b)
	}
	approve(made.ID)
	says(made.ID, "unconfirmed", true)

	tokenFile := filepath.Join(e.tmp, "svc.token")
	if out, err := exec.Command(e.cuttle, "service-token", "add", "--state", e.state, "--name", "reef", "--out", tokenFile).CombinedOutput(); err != nil {
		t.Fatalf("service-token add: %v %s", err, out)
	}

	pumpAgent := agent
	agent = e.script("agent-both", edit("lift", "pump"))
	serve()
	c, mixed := e.fileText("make both faster")
	approve(mixed)
	says(mixed, "applied-here", false)

	// A service sees only its own requests.
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	service := func(method, path, ctype string, body io.Reader) string {
		t.Helper()
		req, _ := http.NewRequest(method, e.origin+"/_cuttle/service/v1"+path, body)
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(raw)))
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			t.Fatalf("service %s: %d %s", path, resp.StatusCode, b)
		}
		return string(b)
	}
	login()
	file := func(ref string) string {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		mw.WriteField("text", "make it slower")
		mw.WriteField("refs", `[{"kind":"reef-gap","id":"`+ref+`"}]`)
		mw.Close()
		var filed struct{ ID string }
		if err := json.Unmarshal([]byte(service("POST", "/requests", mw.FormDataContentType(), &body)), &filed); err != nil {
			t.Fatal(err)
		}
		approve(filed.ID)
		return filed.ID
	}
	// A change that reaches both: applied here, and ok of nothing that isn't known.
	// (The fake naut takes a program edited twice for a sick one, so this edit is another.)
	agent = e.script("agent-again", strings.ReplaceAll(edit("lift", "pump"), "(* edited *)", "(* again *)"))
	serve()
	login()
	half := file("both/1")
	var status api.RequestStatus
	var life api.LifecycleResponse
	if err := errors.Join(json.Unmarshal([]byte(service("GET", "/requests/"+half, "", nil)), &status),
		json.Unmarshal([]byte(service("GET", "/requests/"+half+"/events", "", nil)), &life)); err != nil {
		t.Fatal(err)
	}
	if status.State != store.AppliedHere || status.Apply == nil || status.Apply.OK || len(status.Apply.Elsewhere) != 1 {
		t.Errorf("service status: %s %+v", status.State, status.Apply)
	}
	if n := len(life.Events); n == 0 || life.State != store.AppliedHere || life.Events[n-1].Kind != api.LifeApplied ||
		life.Events[n-1].OK == nil || *life.Events[n-1].OK || len(life.Events[n-1].Elsewhere) != 1 {
		t.Errorf("service events: %s %+v", life.State, life.Events)
	}
	agent = pumpAgent
	serve()
	login()
	filed := struct{ ID string }{file("pump/1")}
	for _, path := range []string{"/requests/" + filed.ID, "/requests/" + filed.ID + "/events", "/instance"} {
		got := service("GET", path, "", nil)
		if path == "/instance" { // every one of its requests; a unit's apply_result isn't one
			_, got, _ = strings.Cut(got, `"id":"`+filed.ID+`"`)
			got, _, _ = strings.Cut(got, "}")
		}
		if strings.Contains(got, `"applied"`) || !strings.Contains(got, `"unconfirmed"`) {
			t.Errorf("service %s: %s", path, got)
		}
	}
}

// A change that would leave serve unable to start again isn't merged.
func TestAChangeThatTakesTheBuilderAwayIsNotApproved(t *testing.T) {
	e := newE2ESystem(t, twoInstances, pumpUnit)
	e.script("naut", servingNaut(t))
	agent := e.script("agent", "#!/bin/sh\necho agent-running\nsed -i 's/role: builder, on: a/role: builder, on: plc-2/' system.yaml\necho '@cost 0.01'\n")
	e.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", agent)
	c, id := e.fileText("make plc-2 the builder")
	var d api.Detail
	waitFor(t, "review", 90*time.Second, func() bool { d = c.detail(id); return d.State == store.Review })
	body, _ := json.Marshal(api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree})
	st, b := c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json", bytes.NewReader(body))
	if st != http.StatusConflict || !strings.Contains(string(b), "could not start again") {
		t.Errorf("approve: %d %s", st, b)
	}
	if d := c.detail(id); d.State != store.Review || d.Merge != "" {
		t.Errorf("after it: %s %q", d.State, d.Merge)
	}
}

// serve runs only as the builder of its system.yaml, and says which instances it names.
func TestServeRefusesAnInstanceThatIsNotTheBuilder(t *testing.T) {
	e := newE2ESystem(t, twoInstances, pumpUnit)
	for name, want := range map[string]string{
		"plc-9": `system.yaml: no instance is named "plc-9" (CUTTLE_INSTANCE). It names: a, plc-2`,
		"plc-2": `system.yaml: instance "plc-2" (CUTTLE_INSTANCE) is not the builder, "a" is`,
	} {
		lo := unitPorts()
		args := []string{"serve", "--repo", e.repo, "--state", e.state, "--addr", "127.0.0.1:" + itoa(freePort(t)),
			"--naut", e.naut, "--port-lo", itoa(lo), "--port-hi", itoa(lo + 20)}
		p := start(t, "serve as "+name, []string{"CUTTLE_INSTANCE=" + name, "CUTTLE_TOKEN=" + e.frontToken}, e.cuttle, args...)
		select {
		case <-p.done:
		case <-time.After(60 * time.Second):
			t.Fatalf("%s: serve runs: %s", name, p.out)
		}
		if code := p.cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(p.out.String(), want) {
			t.Errorf("%s: exit %d: %s", name, code, p.out)
		}
	}
}
