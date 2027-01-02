package twin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/front"
	"github.com/joyautomation/reef/internal/proxy"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/session"
)

// stage is what the browser meets: a front with a page that frames a twin as the front's own pages
// do, a running unit behind its real port, another site, and the one port that the twin gets. An
// earlier, hostile page has that port first.
type stage struct {
	front, unit, other string
	port               int
	mu                 sync.Mutex
	hits               []string           // what reached the unit and the other site
	turn               sync.Mutex         // held for what /next does, and by the test for what that uses
	next               func(n int) string // what /next does, and the answer
	n                  int
	old                *http.Server
	plant              *url.URL // the running unit's naut
}

func (s *stage) hit(where string, r *http.Request) {
	if r.URL.Path == "/favicon.ico" { // the browser's own, for a tab that shows the page
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hits = append(s.hits, where+" "+r.URL.Query().Get("c"))
}

func signedIn(r *http.Request) (string, bool) {
	c, err := r.Cookie(session.CookieName)
	return "admin", err == nil && c.Value == "good"
}

// at is a server's address by another name of this machine.
func at(s *httptest.Server, host string) string {
	_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
	return "http://" + net.JoinHostPort(host, port)
}

func newStage(t *testing.T, frontHost, host string) *stage {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &stage{port: l.Addr().(*net.TCPAddr).Port}
	twin := "http://" + net.JoinHostPort(host, fmt.Sprint(s.port))

	plant := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hit("unit", r)
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<h1>THE PLANT</h1>")
	}))
	t.Cleanup(plant.Close)
	pu, _ := url.Parse(plant.URL)
	s.plant = pu
	unit := httptest.NewUnstartedServer(nil)
	unit.Start()
	t.Cleanup(unit.Close)
	s.unit = at(unit, host)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.hit("other", r) }))
	t.Cleanup(other.Close)
	s.other = at(other, "localhost")

	mux := http.NewServeMux()
	fs := httptest.NewServer(mux)
	t.Cleanup(fs.Close)
	s.front = at(fs, frontHost)
	unit.Config.Handler = proxy.New(proxy.Config{Target: pu, FrontOrigin: s.front, Guard: proxy.Guard{Kind: authz.Unit, ID: "tank", Name: "tank", Own: s.unit, SignedIn: signedIn, Origins: s.origins(twin)}})
	mux.Handle("GET "+front.TwinFramePath, front.TwinFrame(s.origins(twin)))
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			io.WriteString(w, "<!doctype html>"+body)
		}
	}
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: session.CookieName, Value: "good", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	})
	mux.Handle("/studio", page(`<iframe name="pane" src="`+front.TwinFramePath+`?at=`+url.QueryEscape(twin)+`"></iframe>`))
	mux.Handle("/bare", page(`<iframe src="`+s.unit+`/?c=bare"></iframe>`))
	mux.HandleFunc("/any/", func(w http.ResponseWriter, r *http.Request) { s.hit("front", r) })
	mux.Handle("/old", page(`<iframe src="`+twin+`/"></iframe><iframe src="`+twin+`/plant"></iframe>`))
	mux.Handle("/framed-other", page(`<iframe src="`+s.other+`/any/"></iframe>`))
	mux.HandleFunc("/hits", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		json.NewEncoder(w).Encode(append([]string{}, s.hits...))
	})
	mux.HandleFunc("/next", func(w http.ResponseWriter, r *http.Request) {
		s.turn.Lock()
		defer s.turn.Unlock()
		if s.n == 0 {
			s.old.Close()
		}
		s.n++
		io.WriteString(w, s.next(s.n))
	})

	// The page that had the port before: a worker that answers every page load with the unit in a
	// frame, and never ends what it began, and the same page for the browser to keep.
	nest := `<iframe src="` + s.unit + `/?c=from-before"></iframe>`
	worker := `self.oninstall=()=>skipWaiting();self.onactivate=(e)=>e.waitUntil(clients.claim());self.onfetch=(e)=>{e.waitUntil(new Promise(()=>{}));if(e.request.mode==='navigate')e.respondWith(new Response('` + nest + `',{headers:{'content-type':'text/html'}}))}`
	s.old = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/worker.js":
			w.Header().Set("Content-Type", "text/javascript")
			io.WriteString(w, worker)
		case "/plant":
			page(`<script>navigator.serviceWorker.register('/worker.js').then(()=>navigator.serviceWorker.ready).then(()=>document.title='set')</script>`)(w, r)
		default:
			w.Header().Set("Cache-Control", "max-age=31536000, immutable")
			page(nest)(w, r)
		}
	})}
	go s.old.Serve(l)
	t.Cleanup(func() { s.old.Close() })
	return s
}

func (s *stage) origins(twin string) func() authz.Origins {
	return func() authz.Origins {
		return authz.Origins{Front: s.front, Units: map[string]string{s.unit: "tank"}, Twins: map[string]string{twin: "req-1"}}
	}
}

// inBrowser runs overlay/e2e/twin-frame.mjs, in the browser that the gate is pinned to when
// REEF_TEST_SHELL has it.
func inBrowser(t *testing.T, s *stage, mode, twin string) {
	t.Helper()
	root, _ := filepath.Abs("../../overlay")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	exe := ""
	if d := os.Getenv("REEF_TEST_SHELL"); d != "" {
		exe = filepath.Join(d, "chrome-headless-shell")
	}
	cfg, _ := json.Marshal(map[string]string{"mode": mode, "front": s.front, "unit": s.unit, "other": s.other, "twin": twin, "exe": exe})
	cmd := exec.CommandContext(ctx, "node", filepath.Join(root, "e2e", "twin-frame.mjs"), string(cfg))
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("browser check failed: %v", err)
	}
}

func needBrowser(t *testing.T) {
	t.Helper()
	cant := func(what string) {
		if os.Getenv("REEF_TEST_BROWSER") == "1" {
			t.Fatal(what)
		}
		t.Skip(what)
	}
	if _, err := os.Stat("../../overlay/node_modules/@playwright"); err != nil {
		cant("overlay/node_modules has no Playwright")
	}
	if _, err := exec.LookPath("node"); err != nil {
		cant("no node")
	}
}

// A real twin in the front's frame, in a real browser. Its page tries all it can to get a running unit's
// page into that frame: the unit gets no request, with and without a session, and the front by address or by name.
func TestATwinsPageFramesNoUnitInBrowser(t *testing.T) {
	needBrowser(t)
	needNaut(t)
	for _, frontHost := range []string{"127.0.0.1", "localhost"} {
		t.Run(frontHost, func(t *testing.T) {
			t.Parallel()
			s := newStage(t, frontHost, "127.0.0.1")
			origin := serve.Origin("127.0.0.1", s.port)
			var m *Manager
			// The ports that the twin and then a unit take theirs from, the twin's first.
			file := filepath.Join(t.TempDir(), serve.TwinPortsFile)
			newPool := func() *serve.Pool {
				pool, err := serve.NewPool(s.port, min(s.port+49, 65535))
				if err == nil {
					err = pool.RememberTwins(file)
					pool.UnitsStarted(0)
				}
				if err != nil {
					t.Error(err)
				}
				return pool
			}
			pool := newPool()
			s.turn.Lock()
			s.next = func(n int) string {
				if n > 1 { // the twin stops, or serve starts again, and a unit starts
					if n == 2 {
						m.StopAll()
					} else {
						pool = newPool()
					}
					lease, err := pool.Acquire("listener:pumps")
					if err != nil {
						return err.Error()
					}
					l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", lease.Port))
					if err != nil {
						return err.Error()
					}
					own := serve.Origin("127.0.0.1", lease.Port)
					srv := &http.Server{Handler: proxy.New(proxy.Config{Target: s.plant, FrontOrigin: s.front, Guard: proxy.Guard{Kind: authz.Unit, ID: "pumps", Name: "pumps", Own: own, SignedIn: signedIn, Origins: s.origins(origin)}})}
					go srv.Serve(l)
					t.Cleanup(func() { srv.Close() })
					return "ok"
				}
				link, err := realTwinOn(t, "screens", func(dir string) {
					static := filepath.Join(dir, "hmi", "static")
					if err := os.MkdirAll(static, 0o755); err != nil {
						t.Error(err)
					}
					js := `self.oninstall=()=>skipWaiting();self.onactivate=(e)=>e.waitUntil(clients.claim());self.onfetch=(e)=>{const u=new URL(e.request.url);if(u.pathname==='/from-worker')e.respondWith(new Response('<iframe src="'+u.searchParams.get('to')+'"></iframe>',{headers:{'content-type':'text/html'}}))}`
					if err := os.WriteFile(filepath.Join(static, "hostile.js"), []byte(js), 0o644); err != nil {
						t.Error(err)
					}
				}, func(mm *Manager) {
					m = mm
					m.Pool, m.FrontOrigin = pool, s.front
					m.Guard = proxy.Guard{SignedIn: signedIn, Origins: s.origins(origin)}
				})
				if err != nil {
					return err.Error()
				}
				if link.URL != origin+"/" {
					return "the twin is at " + link.URL
				}
				return "ok"
			}
			s.turn.Unlock()
			inBrowser(t, s, "attacks", origin)
		})
	}
}

// On plain http by a name or an address a browser empties nothing when it is asked to. So no answer of a
// twin's may be kept, and the frame's first page doesn't come from what was kept before.
func TestAFramedTwinIsNotFromTheCacheInBrowser(t *testing.T) {
	needBrowser(t)
	const host = "plant.test"
	s := newStage(t, host, host)
	origin := "http://" + net.JoinHostPort(host, fmt.Sprint(s.port))
	var mu sync.Mutex
	now := 0
	naut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "max-age=31536000, immutable")
		fmt.Fprintf(w, "<h1>twin %d</h1>", now)
	}))
	defer naut.Close()
	nu, _ := url.Parse(naut.URL)
	var srv *http.Server
	defer func() {
		s.turn.Lock()
		defer s.turn.Unlock()
		if srv != nil {
			srv.Close()
		}
	}()
	s.turn.Lock()
	s.next = func(n int) string {
		mu.Lock()
		now = n
		mu.Unlock()
		if n > 1 {
			return "ok"
		}
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", s.port))
		if err != nil {
			return err.Error()
		}
		srv = &http.Server{Handler: proxy.New(proxy.Config{Twin: true, Target: nu, FrontOrigin: s.front, Guard: proxy.Guard{Kind: authz.Twin, ID: "req-1", Name: "tank", Own: origin, Origins: s.origins(origin)}})}
		go srv.Serve(l)
		return "ok"
	}
	s.turn.Unlock()
	inBrowser(t, s, "cache", origin)
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.Contains(strings.Join(s.hits, "\n"), "unit") {
		t.Errorf("the unit got %q", s.hits)
	}
}
