package front

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/session"
)

func said(s string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, s) })
}

// opened is a stream that gave its first line.
func opened(t *testing.T, s *httptest.Server, f *Front) *bufio.Reader {
	t.Helper()
	return openedAs(t, s, f.newSession())
}

func openedAs(t *testing.T, s *httptest.Server, id string) *bufio.Reader {
	t.Helper()
	req, _ := http.NewRequest("GET", s.URL+"/_reef/api/stream", nil)
	req.Header.Set("Origin", frontO)
	req.AddCookie(&http.Cookie{Name: session.Cookie(""), Value: id})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	b := bufio.NewReader(resp.Body)
	if l, err := b.ReadString('\n'); err != nil || l != ": ok\n" {
		t.Fatalf("%q %v", l, err)
	}
	return b
}

func ends(t *testing.T, b *bufio.Reader) {
	t.Helper()
	done := make(chan error, 1)
	go func() { _, err := io.Copy(io.Discard, b); done <- err }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the stream broke off: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the stream of the role before goes on")
	}
}

// An instance that follows becomes the builder, and the other way round, without a new listener or sign-in.
func TestTurn(t *testing.T) {
	s, was, f := setup(t)
	here := &fakeHere{}
	f.Here = here
	id := f.newSession()
	get := func(path string) (int, string) {
		r := do(t, s, f, "GET", path, frontO, nil, map[string]string{"Cookie": session.Cookie("") + "=" + id}, false)
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	own := map[string]string{"/_reef/runner/v1/x": "runner", "/_reef/instance/v1/x": "instances", "/_reef/service/v1/x": "service", AgentPath: "agent"}
	for p := range own {
		if code, _ := get(p); code != 404 {
			t.Errorf("%s as a follower: %d", p, code)
		}
	}
	first := opened(t, s, f)

	builds := &fakeSvc{events: make(chan api.StreamEvent, 4)}
	f.Turn(Role{Service: builds, Instance: func(context.Context) api.InstanceStatus { return api.InstanceStatus{Instance: "the builder"} },
		Runner: said("runner"), Instances: said("instances"), ServiceAPI: said("service"), Agent: said("agent")})
	ends(t, first)
	for p, want := range own {
		if code, b := get(p); code != 200 || b != want {
			t.Errorf("%s as the builder: %d %q", p, code, b)
		}
	}
	if code, b := get("/_reef/api/instance"); code != 200 || !strings.Contains(b, "the builder") {
		t.Errorf("the instance: %d %s", code, b)
	}
	was.calls = nil
	if code, _ := get("/_reef/api/requests"); code != 200 || len(was.calls) > 0 || !slices.ContainsFunc(builds.calls, func(c string) bool { return strings.Contains(c, "list") }) {
		t.Errorf("the list: %d, asked of the old service %v, of the new one %v", code, was.calls, builds.calls)
	}
	if r := do(t, s, f, "POST", "/_reef/api/instance/go-back", frontO, strings.NewReader(`{"commit":"c1"}`), nil, true); r.StatusCode != 409 || len(here.got) > 0 {
		t.Errorf("go back on the builder: %d %v", r.StatusCode, here.got)
	}

	second := opened(t, s, f)
	builds.events <- api.StreamEvent{Seq: "7", Name: "instance", Instance: &api.InstanceStatus{Instance: "the builder"}}
	for got := ""; !strings.Contains(got, "the builder"); {
		l, err := second.ReadString('\n')
		if err != nil {
			t.Fatalf("the new role's event doesn't come: %q %v", got, err)
		}
		got += l
	}
	f.Turn(Role{Service: was, Here: here, Instance: f.Instance})
	ends(t, second)
	if code, _ := get(AgentPath); code != 404 {
		t.Errorf("the agent's route as a follower again: %d", code)
	}
	if r := do(t, s, f, "POST", "/_reef/api/instance/go-back", frontO, strings.NewReader(`{"commit":"c1"}`), nil, true); r.StatusCode != 200 || len(here.got) != 1 {
		t.Errorf("go back as a follower again: %d %v", r.StatusCode, here.got)
	}
}

// Requests while the role turns are all answered, each by one role.
func TestTurnUnderLoad(t *testing.T) {
	s, _, f := setup(t)
	role := func(name string) Role {
		return Role{Service: &fakeSvc{events: make(chan api.StreamEvent)}, Agent: said(name),
			Instance: func(context.Context) api.InstanceStatus { return api.InstanceStatus{Instance: name} }}
	}
	f.Turn(role("one"))
	stop, all := make(chan struct{}), sync.WaitGroup{}
	// A session for each, not for each request: a new one pushes the oldest out once there are maxSessions.
	streams := f.newSession()
	for range 4 {
		mine := map[string]string{"Cookie": sessionCookie() + "=" + f.newSession()}
		all.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				for _, p := range []string{"/_reef/api/instance", AgentPath} {
					r := do(t, s, f, "GET", p, frontO, nil, mine, false)
					b, err := io.ReadAll(r.Body)
					if r.Body.Close(); err != nil || r.StatusCode != 200 || strings.Contains(string(b), "one") == strings.Contains(string(b), "two") {
						t.Errorf("%s: %d %q %v", p, r.StatusCode, b, err)
						return
					}
				}
			}
		})
	}
	for i := range 200 {
		b := openedAs(t, s, streams)
		f.Turn(role([]string{"one", "two"}[i%2]))
		ends(t, b)
	}
	close(stop)
	all.Wait()
}
