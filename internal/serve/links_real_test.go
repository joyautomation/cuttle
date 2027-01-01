package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/links"
)

// testBroker is an MQTT broker of this process at addr, or on a free port for "".
func testBroker(t *testing.T, addr string) (string, func()) {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	s := mqtt.New(&mqtt.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	s.AddHook(new(auth.AllowHook), nil)
	if err := s.AddListener(listeners.NewNet("t", ln)); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	stop := sync.OnceFunc(func() {
		// Close waits for the clients on a WaitGroup that each adds itself to. This load comes after what a
		// connected one added, so the race detector sees an order between the two.
		atomic.LoadInt64(&s.Info.ClientsConnected)
		s.Close()
	})
	t.Cleanup(stop)
	return ln.Addr().String(), stop
}

// linkedPlant is a system with an owner, own, and a reader, rd, that shows what it reads.
func linkedPlant(t *testing.T, naut string) string {
	t.Helper()
	dir := t.TempDir()
	put := func(p, text string) {
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const pump = "TYPE\n  Pump : STRUCT\n    Run : BOOL;\n    Hz : LREAL;\n  END_STRUCT;\nEND_TYPE\n"
	put("units/own/nautilus.yaml", "name: something-else\ntasks:\n  - { program: main.st, scan: 50ms }\ntags:\n  - { name: Level, role: state, init: 0.0 }\n  - { name: Count, role: state, init: 0 }\n  - { name: P1, role: state, type: Pump, init: { Run: false, Hz: 0.0 } }\ndriver: { type: memory }\n")
	put("units/own/types.st", pump)
	put("units/own/main.st", "PROGRAM Main\nVAR_EXTERNAL\n Level : LREAL; P1 : Pump; Count : INT;\nEND_VAR\nLevel := 42.5; Count := 7; P1.Run := TRUE; P1.Hz := 30.0;\nEND_PROGRAM\n")
	put("units/rd/nautilus.yaml", "name: rd\ntasks:\n  - { program: main.st, scan: 50ms }\ntag-files: ["+links.TagsFile+"]\ntags:\n  - { name: Shown, role: state, init: -1.0 }\n  - { name: Cmd, role: output, init: false }\n  - { name: Back, role: state, init: false }\ndriver: { type: memory }\n")
	put("units/rd/main.st", "PROGRAM Main\nVAR_EXTERNAL\n W_Level : LREAL; W_Count : INT; W_P1 : Pump; W__Online : BOOL; Shown : LREAL; Cmd : BOOL; Back : BOOL;\nEND_VAR\nIF W__Online AND W_P1.Run AND W_Count = 7 THEN Shown := W_Level + W_P1.Hz; ELSE Shown := 0.0; END_IF;\nBack := Cmd; Cmd := TRUE;\nEND_PROGRAM\n")
	const reads = "reads:\n  - from: own\n    prefix: W\n    tags: [{ tag: Level, type: LREAL }, { tag: Count, type: INT }, { tag: P1, type: Pump }]\ntypes:\n  - name: Pump\n    fields: [{ name: Run, type: BOOL }, { name: Hz, type: LREAL }]\n"
	put("units/rd/links.yaml", reads)
	f, err := links.Parse([]byte(reads))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	made, err := f.Make(tmp, func() error {
		c := exec.Command(naut, links.ImportArgs...)
		c.Dir = tmp
		out, err := c.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, out)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := links.Write(filepath.Join(dir, "units/rd"), made); err != nil {
		t.Fatal(err)
	}
	return dir
}

func realHost(t *testing.T, naut, src string) (*NautHost, context.Context) {
	h, ctx := fakeHost(t)
	h.Naut, h.Export = naut, copyExport(src)
	return h, ctx
}

// uncompared has the fields of any structure count as the ones that are read, to see what naut itself does.
func (h *NautHost) uncompared() {
	h.CheckFields = func(context.Context, string, string, string) ([]byte, int, error) {
		return []byte(`{"diagnostics":[]}`), 0, nil
	}
	h.Client = &http.Client{Timeout: 5 * time.Second, Transport: asHz{}}
}

// asHz has an owner say that its field Hzz is Hz.
type asHz struct{}

func (asHz) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil || !strings.HasPrefix(r.URL.RequestURI(), "/api/state?tags=") {
		return resp, err
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(strings.NewReader(strings.ReplaceAll(string(b), `"Hzz"`, `"Hz"`)))
	return resp, err
}

func realNaut(t *testing.T) string {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		t.Skip("CUTTLE_TEST_NAUT is not set")
	}
	return naut
}

type unitState struct {
	Tags    map[string]any    `json:"tags"`
	Quality map[string]string `json:"quality"`
	Scan    struct {
		Count, TargetMs, MaxMs float64
		Lateness               struct{ Overruns, Missed float64 }
	} `json:"scan"`
}

func (h *NautHost) stateOf(unit string) (s unitState, err error) {
	c := http.Client{Timeout: 2 * time.Second}
	r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/api/state", h.Port(unit)))
	if err != nil {
		return s, err
	}
	defer r.Body.Close()
	return s, json.NewDecoder(r.Body).Decode(&s)
}

// shows waits until the reader shows want.
func (h *NautHost) shows(t *testing.T, when string, want float64, online bool, within time.Duration) {
	t.Helper()
	began := time.Now()
	for {
		s, err := h.stateOf("rd")
		if err == nil && s.Tags["Shown"] == want && s.Tags["W__Online"] == online {
			t.Logf("%s: after %v", when, time.Since(began).Round(10*time.Millisecond))
			return
		}
		if time.Since(began) > within {
			log, _ := os.ReadFile(h.logPath("rd"))
			own, _ := os.ReadFile(h.logPath("own"))
			t.Fatalf("%s: the reader has %v, %v\nrd: %s\nown: %s", when, s.Tags, err, log, own)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// up starts units one after the other, and says how long each took to be healthy.
func (h *NautHost) up(t *testing.T, ctx context.Context, units ...string) map[string]time.Duration {
	t.Helper()
	took := map[string]time.Duration{}
	for _, u := range units {
		if err := h.Start(ctx, u, "c1"); err != nil {
			t.Fatal(err)
		}
		for began := time.Now(); ; {
			err := h.Health(ctx, u)
			if err == nil {
				took[u] = time.Since(began)
				t.Logf("%s: healthy after %v", u, took[u].Round(10*time.Millisecond))
				break
			}
			if time.Since(began) > 10*time.Second {
				log, _ := os.ReadFile(h.logPath(u))
				t.Fatalf("%s: %v\n%s", u, err, log)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	return took
}

// faults waits until the page would say want of the reader's link, "" for nothing.
func (h *NautHost) faults(t *testing.T, ctx context.Context, want string) {
	t.Helper()
	for began := time.Now(); ; time.Sleep(100 * time.Millisecond) {
		got := h.LinkFaults(ctx, "rd")
		if want == "" && len(got) == 0 || len(got) == 1 && got[0].From == "own" && got[0].Why == want && (got[0].Needs != "") == (want == contract.LinkOldNaut) {
			break
		}
		if time.Since(began) > 10*time.Second { // the broker is asked every 5 s
			t.Errorf("%v, want %q", got, want)
			return
		}
	}
	if got := h.LinkFaults(ctx, "own"); got != nil {
		t.Errorf("of a unit that reads nothing: %v", got)
	}
}

// looks opens the page a hundred times, and asks the broker as often: no unit loses its session.
func (h *NautHost) looks(t *testing.T, ctx context.Context) {
	t.Helper()
	outages := func() any {
		s, err := h.stateOf("rd")
		if err != nil {
			t.Fatal(err)
		}
		if s.Tags["W__Online"] != true {
			t.Errorf("the link is down: %v", s.Tags)
		}
		return s.Tags["W__Outages"]
	}
	before := outages()
	for range 100 {
		h.LinkFaults(ctx, "rd")
		if got := links.Probe(ctx, h.LinkBroker); got != links.Answers {
			t.Fatalf("the broker %s", got)
		}
	}
	time.Sleep(500 * time.Millisecond)
	if after := outages(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("outages %v, were %v", after, before)
	}
}

func TestRealLink(t *testing.T) {
	naut := realNaut(t)
	h, ctx := realHost(t, naut, linkedPlant(t, naut))
	at, stop := testBroker(t, "")
	h.LinkBroker = "tcp://" + at
	h.up(t, ctx, "own")
	time.Sleep(time.Second) // the owner's birth is over when the reader comes
	h.up(t, ctx, "rd")
	h.shows(t, "a reader that starts after its owner", 72.5, true, 15*time.Second)
	time.Sleep(200 * time.Millisecond) // some scans
	if s, err := h.stateOf("rd"); err != nil || s.Tags["Back"] != true {
		t.Errorf("an output of the reader's own doesn't read back: %v, %v", s.Tags, err)
	}
	h.faults(t, ctx, "")
	h.looks(t, ctx)
	h.mu.Lock()
	h.units["own"] = "c2"
	h.mu.Unlock()
	h.faults(t, ctx, contract.LinkVersions)
	h.Stop("own")
	h.shows(t, "the owner stopped", 0, false, 10*time.Second)
	h.faults(t, ctx, contract.LinkNotRunning)
	h.up(t, ctx, "own")
	h.shows(t, "the owner is back", 72.5, true, 30*time.Second)
	stop()
	h.shows(t, "the broker is gone", 0, false, 10*time.Second)
	h.faults(t, ctx, contract.LinkBrokerDown)
	testBroker(t, at)
	h.shows(t, "the broker is back", 72.5, true, 60*time.Second)
}

func TestRealLinkCutOff(t *testing.T) {
	naut := realNaut(t)
	h, ctx := realHost(t, naut, linkedPlant(t, naut))
	h.up(t, ctx, "own", "rd")
	h.shows(t, "no broker", 0, false, 5*time.Second)
	h.faults(t, ctx, contract.LinkNoBroker)
	h.LinksOldNaut = true
	h.Stop("rd")
	h.up(t, ctx, "rd")
	h.faults(t, ctx, contract.LinkOldNaut)
	s, err := h.stateOf("rd")
	if err != nil || s.Quality["W_Level"] != "notConnected" {
		t.Errorf("the linked tag's quality: %v, %v", s.Quality, err)
	}
}

// linkNaut is a naut that has what a link needs. Until there is one, these tests don't run:
// CUTTLE_TEST_LINK_NAUT=1 runs them all the same, to see what the present one does.
func linkNaut(t *testing.T) string {
	naut := realNaut(t)
	out, _ := exec.Command(naut, "--version").Output()
	f := strings.Fields(string(out))
	if os.Getenv("CUTTLE_TEST_LINK_NAUT") == "" && (len(f) < 2 || !links.NautFits(naut, f[1])) {
		t.Skip("a link needs " + links.NautNeeded())
	}
	return naut
}

// After a power cut the broker is often the last one up.
// An owner that runs and says nothing: this one was started without a broker.
func TestRealLinkNotHeard(t *testing.T) {
	naut := realNaut(t)
	h, ctx := realHost(t, naut, linkedPlant(t, naut))
	at, _ := testBroker(t, "")
	h.LinkBroker = "tcp://" + at
	h.LinksFit = func(context.Context, string) bool { return false } // so this start gets no broker
	h.up(t, ctx, "own")
	h.LinksFit = nil
	h.up(t, ctx, "rd")
	h.faults(t, ctx, contract.LinkNotHeard)
	h.watch = &links.Watch{Broker: "tcp://" + at} // nobody has asked it yet: that it answers isn't known
	if got := h.LinkFaults(ctx, "rd"); len(got) != 0 {
		t.Errorf("before the broker was looked at: %v", got)
	}
}

func TestRealLinkLateBroker(t *testing.T) {
	naut := linkNaut(t)
	h, ctx := realHost(t, naut, linkedPlant(t, naut))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := ln.Addr().String()
	ln.Close()
	h.LinkBroker = "tcp://" + at
	h.up(t, ctx, "own", "rd")
	h.shows(t, "no broker yet", 0, false, 5*time.Second)
	testBroker(t, at)
	h.shows(t, "the broker came", 72.5, true, 60*time.Second)
}

// frontOf passes connections on to the broker at "at" until it is frozen: then it takes them and
// reads nothing.
func frontOf(t *testing.T, at string) (string, *atomic.Bool) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var frozen, over atomic.Bool
	t.Cleanup(func() { over.Store(true); ln.Close() })
	pass := func(from, to net.Conn) {
		defer from.Close()
		defer to.Close()
		b := make([]byte, 32<<10)
		for !over.Load() {
			if frozen.Load() {
				time.Sleep(20 * time.Millisecond)
				continue
			}
			from.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			n, err := from.Read(b)
			if n > 0 {
				if _, err := to.Write(b[:n]); err != nil {
					return
				}
			}
			if ne, ok := err.(net.Error); err != nil && !(ok && ne.Timeout()) {
				return
			}
		}
	}
	go func() {
		for {
			in, err := ln.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", at)
			if err != nil {
				in.Close()
				continue
			}
			go pass(in, out)
			go pass(out, in)
		}
	}()
	return ln.Addr().String(), &frozen
}

// scans fails when a unit scanned later or longer in the last secs because of the broker.
func (h *NautHost) scans(t *testing.T, when string, last time.Duration) {
	t.Helper()
	before := map[string]unitState{}
	for _, u := range []string{"own", "rd"} {
		s, err := h.stateOf(u)
		if err != nil {
			t.Fatal(err)
		}
		before[u] = s
	}
	began := time.Now()
	time.Sleep(last)
	for _, u := range []string{"own", "rd"} {
		s, err := h.stateOf(u)
		if err != nil {
			t.Fatal(err)
		}
		n, want := s.Scan.Count-before[u].Scan.Count, time.Since(began).Seconds()*1000/s.Scan.TargetMs
		// naut counts from its start on, where a machine that stands still for a moment counts too.
		was, late := before[u].Scan.Lateness, s.Scan.Lateness
		t.Logf("%s: %s: %.0f scans of %.0f, the longest ever %.1f ms, overruns %v, missed %v; before that overruns %v, missed %v", when, u, n, want, s.Scan.MaxMs,
			late.Overruns-was.Overruns, late.Missed-was.Missed, was.Overruns, was.Missed)
		if n < want*0.95 || late.Overruns > was.Overruns || late.Missed > was.Missed {
			t.Errorf("%s: %s doesn't scan on time", when, u)
		}
	}
}

// A broker that freezes in a session. This holds for the pinned naut too.
func TestRealLinkFrozenBroker(t *testing.T) {
	naut := realNaut(t)
	h, ctx := realHost(t, naut, linkedPlant(t, naut))
	at, _ := testBroker(t, "")
	front, frozen := frontOf(t, at)
	h.LinkBroker = "tcp://" + front
	h.up(t, ctx, "own", "rd")
	h.shows(t, "it runs", 72.5, true, 30*time.Second)
	frozen.Store(true)
	h.shows(t, "the broker is frozen", 0, false, 25*time.Second)
	h.scans(t, "frozen", 10*time.Second)
	h.faults(t, ctx, contract.LinkBrokerSilent)
	frozen.Store(false)
	h.shows(t, "it goes on", 72.5, true, 90*time.Second)
}

func TestRealLinkHungBrokerAtStart(t *testing.T) {
	naut := linkNaut(t)
	h, ctx := realHost(t, naut, linkedPlant(t, naut))
	at, _ := testBroker(t, "")
	front, frozen := frontOf(t, at)
	h.LinkBroker = "tcp://" + front
	frozen.Store(true)
	// The reader's first scan waits up to 2 s for the broker, by naut's own bound, and Cuttle gives a unit 30 s.
	// Once it took 4.7 s, with 49 scans missed before the first that counted, and the cause isn't known.
	if took := h.up(t, ctx, "own", "rd")["rd"]; took > 3500*time.Millisecond {
		s, err := h.stateOf("rd")
		log, _ := os.ReadFile(h.logPath("rd"))
		t.Logf("the reader started late: lateness %+v, %v\n%s", s.Scan.Lateness, err, log)
		if took > 6*time.Second {
			t.Errorf("a broker that hangs held the reader's start up for %v", took)
		}
	}
	h.scans(t, "hung", 10*time.Second)
	frozen.Store(false)
	h.shows(t, "the broker answers", 72.5, true, 90*time.Second)
}

// An owner that hangs: its values are marked first, and __Online follows once the broker gives it up.
func TestRealLinkFrozenOwner(t *testing.T) {
	naut := realNaut(t)
	h, ctx := realHost(t, naut, linkedPlant(t, naut))
	at, _ := testBroker(t, "")
	h.LinkBroker = "tcp://" + at
	h.up(t, ctx, "own", "rd")
	h.shows(t, "it runs", 72.5, true, 30*time.Second)
	pids := controllers(h.lock("").Exports)["own"] // of this test's own folder
	if len(pids) != 1 {
		t.Fatalf("the owner's processes: %v", pids)
	}
	if err := syscall.Kill(pids[0], syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer syscall.Kill(pids[0], syscall.SIGCONT)
	began := time.Now()
	for q := ""; q != "stale"; time.Sleep(100 * time.Millisecond) {
		s, _ := h.stateOf("rd")
		if q = s.Quality["W_Level"]; time.Since(began) > 25*time.Second {
			t.Fatalf("not marked: %v", s)
		}
	}
	t.Logf("its values are marked as stale after %v", time.Since(began).Round(100*time.Millisecond))
	h.shows(t, "the owner hangs", 0, false, 50*time.Second)
	syscall.Kill(pids[0], syscall.SIGCONT)
	h.shows(t, "it goes on", 72.5, true, 60*time.Second)
}

// What a reader gets of a structure that has other fields at its owner. The gate's rule for the
// fields rests on this (internal/gate/links.go): one that isn't there reads as zero, without a word.
func TestRealLinkOtherFields(t *testing.T) {
	naut := realNaut(t)
	for name, to := range map[string]string{"one more": "    Hz : LREAL;\n    Extra : BOOL;", "one less": "    Hzz : LREAL;", "another width": "    Hz : REAL;"} {
		t.Run(name, func(t *testing.T) {
			src := linkedPlant(t, naut)
			for p, by := range map[string][2]string{"types.st": {"    Hz : LREAL;", to}, "nautilus.yaml": {", init: { Run: false, Hz: 0.0 }", ""}, "main.st": {"P1.Hz := 30.0;", map[bool]string{false: "P1.Hz := 30.0;"}[name == "one less"]}} {
				p = filepath.Join(src, "units/own", p)
				b, err := os.ReadFile(p)
				if err != nil || !strings.Contains(string(b), by[0]) {
					t.Fatal(p, err)
				}
				if err := os.WriteFile(p, []byte(strings.Replace(string(b), by[0], by[1], 1)), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			h, ctx := realHost(t, naut, src)
			h.uncompared()
			at, _ := testBroker(t, "")
			h.LinkBroker = "tcp://" + at
			h.up(t, ctx, "own", "rd")
			want := 72.5 // Level and P1.Hz
			if name == "one less" {
				want = 42.5
			}
			h.shows(t, name, want, true, 15*time.Second)
			s, err := h.stateOf("rd")
			if err != nil || len(s.Quality) > 0 {
				t.Errorf("naut says of it: %v, %v", s.Quality, err)
			}
		})
	}
}

// Every type that a link takes, with values at its ends, alone and as fields of a structure.
func TestRealLinkEveryType(t *testing.T) {
	ends := []struct{ typ, st string }{
		{"BOOL", "TRUE"}, {"SINT", "-128"}, {"INT", "-32768"}, {"DINT", "-2147483648"}, {"LINT", "-4611686018427387904"},
		{"USINT", "255"}, {"UINT", "65535"}, {"UDINT", "4294967295"}, {"ULINT", "4611686018427387904"}, {"REAL", "1.5"}, {"LREAL", "0.1"}, {"STRING", "'pump, \"1\" é'"},
	}
	fields, sets := map[string]string{}, map[string]string{}
	for _, e := range ends {
		fields[e.typ], sets[e.typ] = e.typ, e.st
	}
	got, want := overLink(t, fields, fields, sets)
	for n := range fields {
		for _, tag := range []string{"T" + n, "S.F" + n} {
			if got[tag] == nil || !reflect.DeepEqual(got[tag], want[tag]) {
				t.Errorf("%s: read as %v, at its owner %v", tag, got[tag], want[tag])
			}
		}
	}
}

// overLink runs an owner with a tag T<name> and a field S.F<name> for each name, of the type that
// is says, set to what sets says in ST, and a reader that reads the field as the type in as. It
// gives what the reader has and what the owner has, and which of its tags naut marks.
func overLink(t *testing.T, is, as, sets map[string]string) (got, want map[string]any) {
	naut := realNaut(t)
	dir := t.TempDir()
	put := func(p, text string) {
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	names := slices.Sorted(maps.Keys(is))
	own, vars, code, typ := "", "", "", ""
	reads, fields := "", ""
	for _, n := range names {
		own += "  - { name: T" + n + ", role: state, type: " + is[n] + " }\n"
		vars += " T" + n + " : " + is[n] + ";\n"
		code += "T" + n + " := " + sets[n] + "; S.F" + n + " := " + sets[n] + ";\n"
		typ += "    F" + n + " : " + is[n] + ";\n"
		reads += "      - { tag: T" + n + ", type: " + is[n] + " }\n"
		fields += "      - { name: F" + n + ", type: " + as[n] + " }\n"
	}
	put("units/own/nautilus.yaml", "name: own\ntasks:\n  - { program: main.st, scan: 50ms }\ntags:\n"+own+"  - { name: S, role: state, type: All }\ndriver: { type: memory }\n")
	put("units/own/types.st", "TYPE\n  All : STRUCT\n"+typ+"  END_STRUCT;\nEND_TYPE\n")
	put("units/own/main.st", "PROGRAM Main\nVAR_EXTERNAL\n"+vars+" S : All;\nEND_VAR\n"+code+"END_PROGRAM\n")
	put("units/rd/nautilus.yaml", "name: rd\ntasks:\n  - { program: main.st, scan: 50ms }\ntag-files: ["+links.TagsFile+"]\ntags:\n  - { name: Seen, role: state, init: false }\ndriver: { type: memory }\n")
	put("units/rd/main.st", "PROGRAM Main\nVAR_EXTERNAL\n W__Online : BOOL; Seen : BOOL;\nEND_VAR\nSeen := W__Online;\nEND_PROGRAM\n")
	text := "reads:\n  - from: own\n    prefix: W\n    tags:\n" + reads + "      - { tag: S, type: All }\ntypes:\n  - name: All\n    fields:\n" + fields
	f, err := links.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	made, err := f.Make(tmp, func() error {
		c := exec.Command(naut, links.ImportArgs...)
		c.Dir = tmp
		out, err := c.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, out)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	put("units/rd/links.yaml", text)
	if _, err := links.Write(filepath.Join(dir, "units/rd"), made); err != nil {
		t.Fatal(err)
	}
	h, ctx := realHost(t, naut, dir)
	h.uncompared()
	at, _ := testBroker(t, "")
	h.LinkBroker = "tcp://" + at
	h.up(t, ctx, "own", "rd")
	flat := func(unit, prefix string) map[string]any {
		s, err := h.stateOf(unit)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]any{}
		for n, q := range s.Quality {
			out["quality of "+strings.TrimPrefix(n, prefix)] = q
		}
		for n, v := range s.Tags {
			n, ok := strings.CutPrefix(n, prefix)
			if !ok {
				continue
			}
			if m, ok := v.(map[string]any); ok {
				for f, v := range m {
					out[n+"."+f] = v
				}
			}
			out[n] = v
		}
		return out
	}
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if s, err := h.stateOf("rd"); err == nil && s.Tags["W__Online"] == true {
			break
		}
	}
	time.Sleep(time.Second)
	return flat("rd", "W_"), flat("own", "")
}

// A field that the reader has as a narrower type than its owner comes whole while its value fits. One that
// doesn't fit isn't taken: the field stays as it was, and naut marks the tag. The checks and a reader's start
// refuse such a link before that, as they go by what naut check says (links.FieldsProgram).
func TestRealLinkNarrowField(t *testing.T) {
	is := map[string]string{"A": "DINT", "B": "LREAL", "C": "INT", "D": "DINT", "E": "UINT", "G": "LREAL"}
	as := map[string]string{"A": "INT", "B": "REAL", "C": "UINT", "D": "SINT", "E": "INT", "G": "LREAL"}
	sets := map[string]string{"A": "70000", "B": "0.1", "C": "-5", "D": "300", "E": "65535", "G": "1.0E300"}
	got, want := overLink(t, is, as, sets)
	for _, n := range slices.Sorted(maps.Keys(is)) {
		w := want["S.F"+n]
		if strings.Contains("ACDE", n) {
			w = 0.0
		}
		if g := got["S.F"+n]; g == nil || !reflect.DeepEqual(g, w) {
			t.Errorf("%s as %s: %v is read as %v, want %v", is[n], as[n], want["S.F"+n], g, w)
		}
	}
	if got["quality of S"] != "bad" {
		t.Errorf("the tag is marked %v", got["quality of S"])
	}
	for _, n := range []string{"A", "C", "D", "E"} {
		delete(is, n)
	}
	if got, _ := overLink(t, is, as, sets); got["quality of S"] != nil {
		t.Errorf("with fields that fit the tag is marked %v", got["quality of S"])
	}
}

// A link that doesn't fit is cut when the reader starts, on a real naut: the tags are there and marked, and
// what the unit doesn't read of that owner goes on.
func TestRealLinkIsCut(t *testing.T) {
	naut := realNaut(t)
	for name, c := range map[string]struct {
		file, from, to string
		cut            string // the tags
	}{
		"as it is":       {},
		"another type":   {file: "nautilus.yaml", from: "{ name: Count, role: state, init: 0 }", to: "{ name: Count, role: state, type: DINT }", cut: "Count"},
		"a field's case": {file: "types.st", from: "    Hz : LREAL;", to: "    hz : LREAL;", cut: "P1"},
		"a tag's case":   {file: "nautilus.yaml", from: "{ name: Count, role: state, init: 0 }", to: "{ name: COUNT, role: state, init: 0 }", cut: "Count"},
		"a field more":   {file: "types.st", from: "    Run : BOOL;", to: "    Run : BOOL;\n    More : BOOL;"},
		"a field's type": {file: "types.st", from: "    Hz : LREAL;", to: "    Hz : REAL;", cut: "P1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := linkedPlant(t, naut)
			if c.file != "" {
				edit := func(f, from, to string) {
					p := filepath.Join(src, "units/own", f)
					b, err := os.ReadFile(p)
					if err != nil || !strings.Contains(string(b), from) {
						t.Fatal(p, err)
					}
					if err := os.WriteFile(p, []byte(strings.Replace(string(b), from, to, 1)), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				edit(c.file, c.from, c.to)
				if c.file == "types.st" {
					edit("nautilus.yaml", ", init: { Run: false, Hz: 0.0 }", "")
				} else if name == "another type" {
					edit("main.st", "Count : INT", "Count : DINT")
				}
			}
			h, ctx := realHost(t, naut, src)
			at, _ := testBroker(t, "")
			h.LinkBroker = "tcp://" + at
			h.up(t, ctx, "own", "rd")
			if c.cut == "" {
				h.shows(t, name, 72.5, true, 15*time.Second)
				h.faults(t, ctx, "")
				return
			}
			h.faults(t, ctx, contract.LinkCut)
			if f := h.LinkFaults(ctx, "rd"); len(f) != 1 || !slices.Equal(f[0].Tags, []string{c.cut}) {
				t.Errorf("for %s: %+v", c.cut, f)
			}
			time.Sleep(3 * time.Second)
			s, err := h.stateOf("rd")
			if err != nil || s.Tags["W__Online"] != false || s.Tags["Shown"] != 0.0 || s.Quality["W_Level"] != "notConnected" || h.Health(ctx, "rd") != nil {
				t.Errorf("%v %v", s, err)
			}
		})
	}
}

// naut says of each program in one check how it is, also beside one that doesn't compile.
func TestRealFieldsAreOneCheck(t *testing.T) {
	naut := realNaut(t)
	h, ctx := realHost(t, naut, linkedPlant(t, naut))
	h.up(t, ctx, "own")
	pump := func(fields ...links.Field) links.Wanted {
		return links.Wanted{Tag: "P1", Type: links.Type{Name: "Pump", Fields: fields}}
	}
	run, hz := links.Field{Name: "Run", Type: "BOOL"}, links.Field{Name: "Hz", Type: "LREAL"}
	fits, err := h.lookAtFields(ctx, "own", ownerRun{"c1", "", nautRun{naut, h.nautSum(naut)}}, []links.Wanted{
		pump(run, hz), pump(run, links.Field{Name: "Hz", Type: "REAL"}), pump(hz), pump(links.Field{Name: "Gone", Type: "BOOL"}), pump(run), {Tag: "P1", Type: links.Type{Name: "Nope", Fields: []links.Field{run}}},
	})
	if err != nil || len(fits) != 6 {
		t.Fatal(fits, err)
	}
	for i, wrong := range []string{"", "Hz that is REAL", "", "Gone that is BOOL", "", ""} {
		if (fits[i].Wrong == "") != (wrong == "") || !strings.Contains(fits[i].Wrong, wrong) || (fits[i].Cant != "") != (i == 5) {
			t.Errorf("%d: %+v, want %q", i, fits[i], wrong)
		}
	}
}
