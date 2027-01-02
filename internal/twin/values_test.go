package twin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/sandbox"
)

// startAt and others are values of testdata/values.
func startAt(v string) contract.TwinValue {
	return contract.TwinValue{ID: "setpoint/START/init", Value: v, Tag: "Start", Type: "number"}
}

// setNaut is a fake naut with one setpoint, Start, that an import changes.
type setNaut struct {
	mu      sync.Mutex
	start   string
	calls   []string
	plain   map[string]bool // paths whose answers don't say sim-only
	hangUp  bool            // it closes the connection after each answer
	wait    chan struct{}   // an import waits for it
	entered chan struct{}   // and says here that it does
	refuse  string          // an import's answer, with a 422
	long    bool
}

func (n *setNaut) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if r.URL.Path == "/api/state" {
		plainSim(w, r)
		return
	}
	n.calls = append(n.calls, r.Method+" "+r.URL.Path)
	if !n.plain[r.Method] {
		w.Header().Set("Naut-Sim-Only", "1")
	}
	if n.hangUp {
		w.Header().Set("Connection", "close")
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/parameters":
		if n.long {
			io.WriteString(w, `{"x":"`+strings.Repeat("x", maxAnswer)+`"}`)
			return
		}
		io.WriteString(w, `{"parameters":[{"name":"Start","value":`+n.start+`,"min":0,"max":100},{"name":"Text","value":"a"},{"name":"On","value":true}]}`)
	case "POST /api/parameters/import":
		if n.wait != nil {
			n.entered <- struct{}{}
			n.mu.Unlock()
			select {
			case <-n.wait:
			case <-r.Context().Done():
			}
			n.mu.Lock()
		}
		if n.plain[r.Method] { // a naut that isn't in sim-only and doesn't take it: only the header is looked at here
			return
		}
		if n.refuse != "" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			io.WriteString(w, n.refuse)
			return
		}
		b, _ := io.ReadAll(r.Body)
		_, v, _ := strings.Cut(string(b), `"Start":`)
		n.start, _, _ = strings.Cut(v, "}")
		io.WriteString(w, `{"applied":true}`)
	default:
		http.NotFound(w, r)
	}
}

func (n *setNaut) asked() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string{}, n.calls...)
}

// started is a manager with a twin of req-1 with that naut, and what Set is asked for it.
func started1(t *testing.T, n *setNaut, manifest string) (*Manager, contract.TwinSet) {
	t.Helper()
	m := manager(t, &fakeRunner{handler: n.ServeHTTP}, time.Hour)
	t.Cleanup(m.StopAll)
	exp := export(t)
	if manifest != "" {
		if err := os.WriteFile(filepath.Join(exp, "units", "lift", "nautilus.yaml"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "req-1", Commit: "c1", Run: 7, ExportDir: exp, Units: []string{"lift"}}); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.calls = nil // the start's own read
	n.mu.Unlock()
	return m, contract.TwinSet{RequestID: "req-1", Commit: "c1", Run: 7, Unit: "lift", Values: []contract.TwinValue{startAt("62.5")}}
}

func TestSetGivesTheTwinAValueAndReadsItBack(t *testing.T) {
	n := &setNaut{start: "50"}
	m, set := started1(t, n, "")
	ran, err := m.Set(context.Background(), set)
	want := map[string]string{"Start/init": "62.5", "Start/min": "0", "Start/max": "100", "On/init": "true"}
	if err != nil || !maps.Equal(ran.Values, want) {
		t.Fatalf("%v, %v", ran, err)
	}
	if got := strings.Join(n.asked(), ", "); got != "GET /api/parameters, POST /api/parameters/import, GET /api/parameters" {
		t.Fatal(got)
	}
}

// What isn't for the twin that runs reaches no twin at all.
func TestSetWithNoSuchTwin(t *testing.T) {
	n := &setNaut{start: "50"}
	m, good := started1(t, n, "")
	for name, change := range map[string]func(*contract.TwinSet){
		"another request": func(s *contract.TwinSet) { s.RequestID = "req-2" },
		"another commit":  func(s *contract.TwinSet) { s.Commit = "c2" },
		"another start":   func(s *contract.TwinSet) { s.Run = 8 },
		"another unit":    func(s *contract.TwinSet) { s.Unit = "tank" },
	} {
		set := good
		change(&set)
		if _, err := m.Set(context.Background(), set); !errors.Is(err, contract.ErrNoTwin) {
			t.Errorf("%s: %v", name, err)
		}
	}
	m.Stop("req-1")
	if _, err := m.Set(context.Background(), good); !errors.Is(err, contract.ErrNoTwin) {
		t.Errorf("after the stop: %v", err)
	}
	if got := n.asked(); len(got) != 0 {
		t.Errorf("the twin was asked: %v", got)
	}
}

// While a twin is being stopped it is there still, and takes nothing.
func TestSetWhileTheTwinStops(t *testing.T) {
	n := &setNaut{start: "50"}
	r := &heldRunner{fakeRunner: fakeRunner{handler: n.ServeHTTP}, stopping: make(chan struct{}), release: make(chan struct{})}
	m := manager(t, r, time.Hour)
	if _, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "req-1", Commit: "c1", ExportDir: export(t), Units: []string{"lift"}}); err != nil {
		t.Fatal(err)
	}
	had := len(n.asked())
	done := make(chan struct{})
	go func() { m.Stop("req-1"); close(done) }()
	<-r.stopping
	_, err := m.Set(context.Background(), contract.TwinSet{RequestID: "req-1", Commit: "c1", Unit: "lift", Values: []contract.TwinValue{startAt("62.5")}})
	close(r.release)
	<-done
	if !errors.Is(err, contract.ErrNoTwin) || len(n.asked()) != had {
		t.Fatalf("%v, %v", err, n.asked())
	}
}

// A stop in the middle of a Set ends it, and the Set says that there is no twin.
func TestAStopDuringASet(t *testing.T) {
	n := &setNaut{start: "50", wait: make(chan struct{}), entered: make(chan struct{}, 1)}
	m, set := started1(t, n, "")
	ch := make(chan error, 1)
	go func() { _, err := m.Set(context.Background(), set); ch <- err }()
	<-n.entered
	m.Stop("req-1")
	if err := <-ch; !errors.Is(err, contract.ErrNoTwin) {
		t.Fatal(err)
	}
}

func TestSetsAtOnceAndAStop(t *testing.T) {
	n := &setNaut{start: "50"}
	m, set := started1(t, n, "")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				if _, err := m.Set(context.Background(), set); errors.Is(err, contract.ErrNoTwin) {
					return
				} else if err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Go(func() { m.Stop("req-1") })
	wg.Wait()
}

func TestSetThatTheTwinDoesntTake(t *testing.T) {
	for name, c := range map[string]struct {
		naut     *setNaut
		manifest string
		limit    time.Duration
		say      string
		asked    int
	}{
		"no sim-only at first":       {&setNaut{plain: map[string]bool{"GET": true}}, "", 0, "without saying that it runs sim-only", 1},
		"no sim-only for the import": {&setNaut{plain: map[string]bool{"POST": true}}, "", 0, "without saying that it runs sim-only", 2},
		"another connection":         {&setNaut{hangUp: true}, "", 0, "closed the connection", 1},
		"refused":                    {&setNaut{refuse: `{"results":[{"name":"Start","reason":"out of range\u202e"}]}`}, "", 0, "422: Start: out of range ", 2},
		"a sign-in":                  {&setNaut{}, "name: lift\nauth:\n  session: 8h\n", 0, "asks for a sign-in", 0},
		"too long":                   {&setNaut{long: true}, "", 0, "too long", 1},
		"it hangs":                   {&setNaut{wait: make(chan struct{}), entered: make(chan struct{}, 1)}, "", 200 * time.Millisecond, "deadline exceeded", 2},
	} {
		t.Run(name, func(t *testing.T) {
			c.naut.start = "50"
			m, set := started1(t, c.naut, c.manifest)
			m.setLimit = c.limit
			_, err := m.Set(context.Background(), set)
			if err == nil || errors.Is(err, contract.ErrNoTwin) || !strings.Contains(err.Error(), c.say) || strings.Contains(err.Error(), "\u202e") {
				t.Errorf("%v", err)
			}
			if got := c.naut.asked(); len(got) != c.asked || c.naut.start != "50" {
				t.Errorf("asked %v, and it has %s", got, c.naut.start)
			}
		})
	}
	// What a running twin takes none of isn't even asked.
	n := &setNaut{start: "50"}
	m, set := started1(t, n, "")
	set.Values = append(set.Values, contract.TwinValue{ID: "setpoint/START/max", Value: "90"})
	if _, err := m.Set(context.Background(), set); err == nil || len(n.asked()) != 0 {
		t.Errorf("%v %v", err, n.asked())
	}
}

// The values go into the twin's own copy, and the export, which the next start is made from, stays as it was.
func TestStartWritesTheValuesIntoTheCopy(t *testing.T) {
	r := &fakeRunner{}
	m := manager(t, r, time.Hour)
	defer m.StopAll()
	exp := t.TempDir()
	dir := filepath.Join(exp, "units", "values")
	if err := errors.Join(os.CopyFS(dir, os.DirFS("testdata/values")), os.WriteFile(filepath.Join(exp, "system.yaml"), []byte("version: 1\n"), 0o644)); err != nil {
		t.Fatal(err)
	}
	was, _ := os.ReadFile(filepath.Join(dir, "nautilus.yaml"))
	links, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "req-1", ExportDir: exp, Units: []string{"values"}, Values: map[string][]contract.TwinValue{"values": {
		startAt("62.5"), {ID: "setpoint/START/max", Value: "80"}, {ID: "alarm/high/on-delay", Value: "9s"}, {ID: "setpoint/GONE/init", Value: "1"}, {ID: "setpoint/COUNT/init", Value: "77"}}}})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(r.specs[0].ReadWrite[0].Src, "project", "units", "values", "nautilus.yaml"))
	want := strings.NewReplacer("init: 50.0, min: 0, max: 100", "init: 62.5, min: 0, max: 80", "on-delay: 5s", "on-delay: 9s").Replace(string(was))
	if string(got) != want {
		t.Errorf("the twin's file:\n%s", got)
	}
	if left := links[0].Ran.Left; len(left) != 2 || left["setpoint/GONE/init"] == "" || left["setpoint/COUNT/init"] == "" {
		t.Errorf("left %v", left)
	}
	if now, _ := os.ReadFile(filepath.Join(dir, "nautilus.yaml")); string(now) != string(was) {
		t.Error("the export was changed")
	}
}

func TestHowManyTwins(t *testing.T) {
	r := &fakeRunner{}
	m := manager(t, r, time.Hour)
	defer m.StopAll()
	m.Most = 2
	free, freeErr := int64(1<<40), error(nil)
	m.FreeMemory = func() (int64, error) { return free, freeErr }
	start := func(id string) error {
		_, err := m.Start(context.Background(), contract.TwinSpec{RequestID: id, ExportDir: export(t), Units: []string{"lift"}})
		return err
	}
	refused := func(id, wait, say string) {
		t.Helper()
		err := start(id)
		var no *contract.TwinRefused
		if !errors.As(err, &no) || !strings.Contains(no.Why, say) || no.Unit != "lift" || no.Wait != wait {
			t.Errorf("%s: %v", id, err)
		}
	}
	if err := errors.Join(start("req-1"), start("req-2")); err != nil {
		t.Fatal(err)
	}
	refused("req-3", contract.WaitPlace, "at most 2 requests have a twin at once. These requests have one: req-1, req-2.")
	free = 0
	if err := start("req-1"); err != nil {
		t.Errorf("one that runs starts anew in its place: %v", err)
	}
	m.Stop("req-2")
	// What req-1's twin may still take is kept for it: all of its limit but for what it uses.
	need := 2*sandbox.TwinMemory() + spareMemory
	free = need - 1
	refused("req-3", contract.WaitMemory, "there are 3071 MiB of memory left, and a twin of this change needs 2048 beside the 1024 that the running twins may still take")
	r.used.Store(300 << 20)
	need -= 300 << 20
	free = need - 1
	refused("req-3", contract.WaitMemory, "needs 2048 beside the 724 that")
	r.used.Store(5 << 30) // never less than nothing
	free = sandbox.TwinMemory() + spareMemory - 1
	refused("req-3", contract.WaitMemory, "needs 2048, so that")
	r.used.Store(300 << 20)
	if r.stopped != 2 {
		t.Errorf("%d twins were ended, and not only req-1's first and req-2", r.stopped)
	}
	free = need
	if err := start("req-3"); err != nil {
		t.Error(err)
	}
	m.Stop("req-3")
	free, freeErr = 0, errors.New("unreadable")
	if err := start("req-3"); err != nil {
		t.Errorf("memory that can't be read: only the number counts: %v", err)
	}
	refused("req-4", contract.WaitPlace, "at most 2")
}

func TestWhetherAUnitAsksWhoSomebodyIs(t *testing.T) {
	for name, c := range map[string]struct {
		manifest string
		want     bool
	}{
		"no auth":         {"name: lift\n", false},
		"auth":            {"name: lift\nauth:\n  session: 8h\n", true},
		"too large":       {"name: lift\n#" + strings.Repeat("x", maxManifest), true},
		"can't be parsed": {"name: [\n", true},
		"not there":       {"", true},
	} {
		dir := t.TempDir()
		if c.manifest != "" {
			if err := os.WriteFile(filepath.Join(dir, "nautilus.yaml"), []byte(c.manifest), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := asksWho(dir); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if !asksWho(filepath.Join(t.TempDir(), "gone")) {
		t.Error("no folder")
	}
}

// A link in the twin's copy leads the values nowhere.
func TestValuesGoThroughNoLink(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out.yaml")
	was, err := os.ReadFile("testdata/values/nautilus.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := errors.Join(os.WriteFile(out, was, 0o644), os.Symlink(out, filepath.Join(dir, "nautilus.yaml"))); err != nil {
		t.Fatal(err)
	}
	left, err := writeValues(dir, []contract.TwinValue{startAt("62.5")})
	if err == nil && left["setpoint/START/init"] == "" {
		t.Error("nothing says that the value isn't in it")
	}
	if now, _ := os.ReadFile(out); string(now) != string(was) {
		t.Error("a file outside was written")
	}
}

func TestHowMuchIsKeptOfWhatATwinSays(t *testing.T) {
	var say string
	get := func() (map[string]string, error) {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(simHeader, "1")
			io.WriteString(w, say)
		}))
		defer srv.Close()
		c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		}}}
		defer c.CloseIdleConnections()
		return parameters(context.Background(), c)
	}
	most := strings.Repeat("n", maxName)
	say = `{"parameters":[{"name":"` + most + `","value":1},{"name":"` + most + `n","value":2},{"name":"Start","value":3}]}`
	if got, err := get(); err != nil || !maps.Equal(got, map[string]string{most + "/init": "1", "Start/init": "3"}) {
		t.Errorf("long names: %d values, %v", len(got), err)
	}
	var b strings.Builder
	for i := range maxHeld/3 + 500 {
		fmt.Fprintf(&b, `,{"name":"%d","value":1,"min":1,"max":1,"desc":"%0100d"}`, i, i) // some 150 bytes, as naut's are
	}
	say = `{"parameters":[` + b.String()[1:] + `]}`
	if got, err := get(); err != nil || len(got) != maxHeld {
		t.Errorf("many: %d values, %v", len(got), err)
	}
	say = strings.Repeat(" ", 4<<20-2) + "{}"
	if _, err := get(); err != nil {
		t.Errorf("the longest answer: %v", err)
	}
	say += " "
	if _, err := get(); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("one byte more: %v", err)
	}
}
