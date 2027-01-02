package twin

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/serve"
)

// fakeRunner stands in for the sandbox: it records the Spec, creates each In
// forward's socket (as the contract says) and serves a tiny HTML page there.
type fakeRunner struct {
	mu      sync.Mutex
	specs   []sandbox.Spec
	stopped int

	// What the next run is like, when not a naut that says nothing differs.
	handler http.HandlerFunc
	output  string       // what it prints as it starts
	exit    bool         // it ends without answering
	waitErr error        // what Wait gives once it has ended
	late    string       // what it prints a moment after it starts to answer
	used    atomic.Int64 // the memory that each run has in use
}

// plainSim answers as a naut in sim-only with nothing left out.
func plainSim(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Naut-Sim-Only", "1")
	if r.URL.Path == "/api/state" {
		io.WriteString(w, `{"simOnly":{"kernelBackstop":"on","replaced":[{"key":"server.addr","action":"off"}]},"tags":{}}`)
		return
	}
	w.Header().Set("Content-Type", "text/html")
	io.WriteString(w, "<body>twin</body>")
}

type fakeHandle struct {
	r      *fakeRunner
	srv    *http.Server
	done   chan struct{}
	exited bool
	end    sync.Once // a real handle may be stopped twice too
}

func (r *fakeRunner) Start(_ context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	r.mu.Lock()
	r.specs = append(r.specs, s)
	r.mu.Unlock()
	h := &fakeHandle{r: r, done: make(chan struct{})}
	if r.output != "" {
		io.WriteString(s.Stdout, r.output)
	}
	if r.exit {
		close(h.done)
		h.exited = true
		return h, nil
	}
	handler := r.handler
	if handler == nil {
		handler = plainSim
	}
	if r.late != "" {
		time.AfterFunc(300*time.Millisecond, func() { io.WriteString(s.Stdout, r.late) })
	}
	for _, f := range s.Forwards {
		ln, err := net.Listen("unix", f.Socket)
		if err != nil {
			return nil, err
		}
		h.srv = &http.Server{Handler: handler}
		go h.srv.Serve(ln)
	}
	return h, nil
}

func (h *fakeHandle) MemoryUsed() int64 { return h.r.used.Load() }

func (h *fakeHandle) Wait() (int, error) { <-h.done; return 0, h.r.waitErr }
func (h *fakeHandle) Stop(time.Duration) error {
	h.r.mu.Lock()
	h.r.stopped++
	h.r.mu.Unlock()
	if h.srv != nil {
		h.srv.Close()
	}
	if !h.exited {
		h.end.Do(func() { close(h.done) })
	}
	return nil
}

func export(t *testing.T) string {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "units", "lift"), 0o755)
	os.WriteFile(filepath.Join(d, "units", "lift", "nautilus.yaml"), []byte("name: lift\n"), 0o644)
	os.WriteFile(filepath.Join(d, "system.yaml"), []byte("version: 1\n"), 0o644)
	return d
}

func manager(t *testing.T, r sandbox.Runner, idle time.Duration) *Manager {
	pool, _ := serve.NewPool(19000, 19090)
	return &Manager{Runner: r, Naut: "/nonexistent/naut", StateDir: t.TempDir(), Pool: pool,
		// The fakes print no banner unless a test says so.
		FrontOrigin: "http://127.0.0.1:8080", Idle: idle, bannerWait: 50 * time.Millisecond}
}

func TestStartRunsInTwinProfileAndProxiesWithTwinOverlay(t *testing.T) {
	r := &fakeRunner{}
	m := manager(t, r, time.Hour)
	defer m.StopAll()
	links, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "req-1", ExportDir: export(t), Units: []string{"lift"}})
	if err != nil || len(links) != 1 || links[0].Unit != "lift" {
		t.Fatalf("%v %v", links, err)
	}
	sp := r.specs[0]
	if sp.Profile != sandbox.Twin {
		t.Fatalf("profile %q", sp.Profile)
	}
	if len(sp.Forwards) != 1 || sp.Forwards[0].Dir != sandbox.In || sp.Env["NAUTILUS_ADDR"] != "127.0.0.1:18080" {
		t.Fatalf("%+v", sp)
	}
	if len(sp.ReadWrite) != 1 || !strings.HasPrefix(sp.ReadWrite[0].Dst, "/scratch") || len(sp.ReadOnly) != 1 ||
		sp.ReadOnly[0] != (sandbox.Bind{Src: "/nonexistent/naut", Dst: NautPath}) || sp.Argv[0] != NautPath {
		t.Fatalf("binds: %+v", sp)
	}
	// The twin runs from a private copy: naut writes into its project dir.
	if _, err := os.Stat(filepath.Join(sp.ReadWrite[0].Src, "project", "units", "lift", "nautilus.yaml")); err != nil {
		t.Fatal(err)
	}
	for k := range sp.Env {
		if k != "NAUTILUS_ADDR" {
			t.Fatalf("unexpected env %s", k)
		}
	}
	resp, err := http.Get(links[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "overlay.js?mode=twin") {
		t.Fatalf("%s", b)
	}
}

func TestStopFreesPortAndScratch(t *testing.T) {
	r := &fakeRunner{}
	m := manager(t, r, time.Hour)
	links, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r2", ExportDir: export(t), Units: []string{"lift"}})
	if err != nil {
		t.Fatal(err)
	}
	scr := r.specs[0].ReadWrite[0].Src
	m.Stop("r2")
	if r.stopped != 1 || len(m.Pool.Owners()) != 0 {
		t.Fatalf("stopped=%d owners=%v", r.stopped, m.Pool.Owners())
	}
	if _, err := os.Stat(scr); !os.IsNotExist(err) {
		t.Fatal("scratch left behind")
	}
	if _, err := http.Get(links[0].URL); err == nil {
		t.Fatal("listener still up")
	}
}

func TestStartReplacesExistingTwin(t *testing.T) {
	r := &fakeRunner{}
	m := manager(t, r, time.Hour)
	defer m.StopAll()
	for i := 0; i < 2; i++ {
		if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r3", ExportDir: export(t), Units: []string{"lift"}}); err != nil {
			t.Fatal(err)
		}
	}
	if r.stopped != 1 || len(m.Pool.Owners()) != 1 {
		t.Fatalf("stopped=%d owners=%v", r.stopped, m.Pool.Owners())
	}
}

func TestIdleTwinStops(t *testing.T) {
	r := &fakeRunner{}
	m := manager(t, r, 80*time.Millisecond)
	freed := make(chan error, 9)
	m.Most = 1
	m.Freed = func() { freed <- m.Place(contract.TwinSpec{RequestID: "another"}) }
	if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r4", ExportDir: export(t), Units: []string{"lift"}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	tw := m.twins["r4"]
	m.mu.Unlock()
	for i := 0; i < 200; i++ {
		r.mu.Lock()
		n := r.stopped
		r.mu.Unlock()
		if n == 1 {
			select {
			case err := <-freed:
				if err != nil {
					t.Errorf("told before the place was free: %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Error("nobody was told that a place is free")
			}
			m.Stop("r4") // has ended already
			m.end(tw)    // as a Stop does that waited for the same end
			if len(freed) != 0 {
				t.Error("told twice")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("idle twin did not stop")
}

func TestBadNamesAndMissingUnitRefused(t *testing.T) {
	r := &fakeRunner{}
	m := manager(t, r, time.Hour)
	for _, spec := range []contract.TwinSpec{
		{RequestID: "../x", ExportDir: export(t), Units: []string{"lift"}},
		{RequestID: "ok", ExportDir: export(t), Units: []string{"../lift"}},
		{RequestID: "ok", ExportDir: export(t), Units: []string{"nope"}},
	} {
		if _, err := m.Start(context.Background(), spec); err == nil {
			t.Errorf("accepted %+v", spec)
		}
	}
	if len(r.specs) != 0 || len(m.Pool.Owners()) != 0 {
		t.Fatalf("started=%d owners=%v", len(r.specs), m.Pool.Owners())
	}
}

func TestExportWithSymlinkRefused(t *testing.T) {
	d := export(t)
	os.Symlink("/etc/passwd", filepath.Join(d, "units", "lift", "evil"))
	m := manager(t, &fakeRunner{}, time.Hour)
	if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r5", ExportDir: d, Units: []string{"lift"}}); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestActivityKeepsTwinAlive(t *testing.T) {
	r := &fakeRunner{}
	m := manager(t, r, 300*time.Millisecond)
	defer m.StopAll()
	links, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r6", ExportDir: export(t), Units: []string{"lift"}})
	if err != nil {
		t.Fatal(err)
	}
	end := time.Now().Add(900 * time.Millisecond)
	for time.Now().Before(end) {
		resp, err := http.Get(links[0].URL)
		if err != nil {
			t.Fatalf("twin stopped while in use: %v", err)
		}
		resp.Body.Close()
		time.Sleep(50 * time.Millisecond)
	}
}

func TestSocketIsNotInAnyBoundDirectory(t *testing.T) {
	r := &fakeRunner{}
	m := manager(t, r, time.Hour)
	defer m.StopAll()
	if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r7", ExportDir: export(t), Units: []string{"lift"}}); err != nil {
		t.Fatal(err)
	}
	sp := r.specs[0]
	sock := sp.Forwards[0].Socket
	for _, b := range append(append([]sandbox.Bind{}, sp.ReadOnly...), sp.ReadWrite...) {
		if strings.HasPrefix(sock, strings.TrimRight(b.Src, "/")+"/") {
			t.Fatalf("socket %s is inside the bound dir %s: the twin could replace it", sock, b.Src)
		}
	}
	fi, err := os.Stat(filepath.Dir(sock))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("socket dir: %v %v", fi, err)
	}
}

func TestTwinSeesOnlyItsOwnUnit(t *testing.T) {
	d := export(t)
	os.MkdirAll(filepath.Join(d, "units", "other"), 0o755)
	os.WriteFile(filepath.Join(d, "units", "other", "nautilus.yaml"), []byte("name: other\n"), 0o644)
	r := &fakeRunner{}
	m := manager(t, r, time.Hour)
	defer m.StopAll()
	if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r8", ExportDir: d, Units: []string{"lift"}}); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(r.specs[0].ReadWrite[0].Src, "project")
	if _, err := os.Stat(filepath.Join(proj, "units", "other")); err == nil {
		t.Fatal("the twin of one unit can read another unit")
	}
	if _, err := os.Stat(filepath.Join(proj, "system.yaml")); err != nil {
		t.Fatal("system.yaml missing:", err)
	}
}

func TestHeldOpenRequestKeepsTwinAlive(t *testing.T) {
	release := make(chan struct{})
	r := &slowRunner{release: release}
	m := manager(t, r, 150*time.Millisecond)
	defer m.StopAll()
	links, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r9", ExportDir: export(t), Units: []string{"lift"}})
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan struct{})
	go func() {
		resp, err := http.Get(links[0].URL + "stream")
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		close(got)
	}()
	time.Sleep(600 * time.Millisecond) // four idle periods with the request held open
	r.mu.Lock()
	n := r.stopped
	r.mu.Unlock()
	if n != 0 {
		t.Fatal("the twin was stopped while a request was in flight")
	}
	close(release)
	<-got
}

// slowRunner is fakeRunner whose page holds the request open until released.
type slowRunner struct {
	fakeRunner
	release chan struct{}
}

func (r *slowRunner) Start(_ context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	r.mu.Lock()
	r.specs = append(r.specs, s)
	r.mu.Unlock()
	h := &fakeHandle{r: &r.fakeRunner, done: make(chan struct{})}
	ln, err := net.Listen("unix", s.Forwards[0].Socket)
	if err != nil {
		return nil, err
	}
	h.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/state" {
			plainSim(w, req)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.release
	})}
	go h.srv.Serve(ln)
	return h, nil
}
