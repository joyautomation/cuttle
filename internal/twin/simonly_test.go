package twin

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

func startOne(t *testing.T, r *fakeRunner) (*Manager, []contract.TwinLink, error) {
	t.Helper()
	m := manager(t, r, time.Hour)
	m.startLimit = 2 * time.Second
	t.Cleanup(m.StopAll)
	links, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r", ExportDir: export(t), Units: []string{"lift"}})
	return m, links, err
}

func TestTwinRunsSimOnly(t *testing.T) {
	r := &fakeRunner{}
	_, links, err := startOne(t, r)
	if err != nil {
		t.Fatal(err)
	}
	argv := r.specs[0].Argv
	for _, a := range []string{"--sim-only", "--sim-drivers=offline", "--retain-from-project", "--state-dir"} {
		if !slices.Contains(argv, a) {
			t.Errorf("no %s in %v", a, argv)
		}
	}
	if links[0].Notes != nil {
		t.Errorf("notes when nothing is left out: %q", links[0].Notes)
	}
}

// A naut that doesn't say it runs sim-only gets no twin, and nothing of it stays.
func TestTwinNotStarted(t *testing.T) {
	quiet := func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"simOnly":{"kernelBackstop":"on"}}`) }
	for name, c := range map[string]struct {
		r    *fakeRunner
		want string
	}{
		"no header": {&fakeRunner{handler: quiet}, "without saying that it runs sim-only"},
		"ends":      {&fakeRunner{exit: true, output: "flag provided but not defined: -sim-only\n"}, "not defined: -sim-only). If it doesn't know --sim-only: Cuttle needs one built from Nautilus ebe6bf2b0 or newer"},
		"never": {&fakeRunner{handler: func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}}, "naut didn't answer in time"},
	} {
		t.Run(name, func(t *testing.T) {
			m, links, err := startOne(t, c.r)
			var no *contract.TwinRefused
			if !errors.As(err, &no) || no.Unit != "lift" || !strings.Contains(no.Why, c.want) || links != nil {
				t.Fatalf("%v %v", links, err)
			}
			if len(m.Pool.Owners()) != 0 || len(m.Origins()) != 0 || c.r.stopped != 1 {
				t.Fatalf("left behind: %v %v %d", m.Pool.Owners(), m.Origins(), c.r.stopped)
			}
		})
	}
}

func state(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Naut-Sim-Only", "1")
		io.WriteString(w, body)
	}
}

func signIn(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Naut-Sim-Only", "1")
	w.WriteHeader(http.StatusUnauthorized)
}

const (
	noBarrier = "naut's second barrier against the network is not on: naut didn't say that it is on"
	offline   = "No device is connected: inputs read their initial values, and on the plant the logic can fault until the device answers. I/O settings can't be opened."
)

func TestNotes(t *testing.T) {
	banner := func(more string) string {
		return "nautilus · \"u\" — tag API on http://127.0.0.1:18080 — sim-only: drivers not connected, nothing real is reached" + more + " — Ctrl+C to stop\n"
	}
	for name, c := range map[string]struct {
		handler http.HandlerFunc
		output  string
		want    []string
	}{
		"backstop off": {state(`{"simOnly":{"kernelBackstop":"off","reason":"no seccomp here"}}`), "",
			[]string{"naut's second barrier against the network is not on: no seccomp here"}},
		"no backstop named": {state(`{"simOnly":{}}`), "", []string{noBarrier}},
		"no block":          {state(`{"tags":{}}`), "", []string{noBarrier}},
		"block not first":   {state(`{"tags":{"a":1},"simOnly":{"kernelBackstop":"on"}}`), "", nil},
		"replaced": {state(`{"simOnly":{"kernelBackstop":"on","replaced":[
			{"key":"server.addr","action":"off"},{"key":"tasks[0].priority","action":"off"},{"key":"retain","action":"state-dir"},
			{"key":"driver","action":"off"},{"key":"drivers","action":"offline","name":"io"},{"key":"channels","action":"offline","name":"peer"},
			{"key":"cameras","action":"off"},{"key":"sparkplug","action":"off"},{"key":"opcua","action":"off"},{"key":"new.thing","action":"off"}]}}`), "",
			[]string{offline, `Switched off here: driver, channel "peer", cameras, and 3 more.`}},
		"screens": {state(`{"simOnly":{"kernelBackstop":"on","screens":{"built":true,"leftOut":[
			{"page":"/a","message":"why a"},{"page":"/b","message":"why b","partly":true}]}}}`), "",
			[]string{"Pages not shown: /a (why a)", "Pages that may show only in part: /b (why b)"}},
		"no screens": {state(`{"simOnly":{"kernelBackstop":"on","screens":{"built":false,"errors":["layout: why","more"],"leftOut":[]}}}`), "",
			[]string{"This unit's own screens are not shown at all, only the built-in dashboard: layout: why"}},
		"retained not used": {state(`{"simOnly":{"kernelBackstop":"on","retained":{"used":false,"reason":"retain.json: line 1 is wrong","dropped":[{},{}]}}}`), "",
			[]string{"The committed retained values are not used: retain.json: line 1 is wrong", "Committed retained values not taken: 2."}},
		"no retain section": {state(`{"simOnly":{"kernelBackstop":"on","retained":{"used":false,"reason":"it has no retain: section"}}}`), "", nil},
		"no retain file":    {state(`{"simOnly":{"kernelBackstop":"on","retained":{"used":false,"reason":"the project has no retain.json"}}}`), "", nil},

		"sign-in, all well": {signIn, "sim-only: server.addr has no effect\n" + banner(""), nil},
		"sign-in, backstop off": {signIn, banner(" — kernel backstop: off, only on Linux"),
			[]string{"naut's second barrier against the network is not on: only on Linux"}},
		"sign-in, no banner":  {signIn, "sim-only: server.addr has no effect\n", []string{noBarrier}},
		"sign-in, cut banner": {signIn, "nautilus · \"u\" — sim-only: drivers not connected\n", []string{noBarrier}},
		"sign-in, long banner": {signIn, "nautilus · \"" + strings.Repeat("u", maxLine) + "\" — sim-only: x — Ctrl+C to stop\n",
			[]string{noBarrier}},
		"sign-in, parts": {signIn, "sim-only: cameras has no effect\n" +
			"sim-only: driver \"io\" (plcnext) is not connected: its inputs hold\n" +
			"sim-only: channel \"peer\" (modbus) reaches no peer: its READ\n" +
			"sim-only: the project's retained values are not used: retain.json: bad\n" +
			"naut run: hmi: hmi/: 1 not shown, 1 may show in part in sim-only:\n  page /a: why a\n" +
			"naut run: hmi: what is not judged:\n  hmi/x: why\n" + banner(""),
			[]string{"Pages not shown: /a (why a)", offline, `Switched off here: cameras, channel "peer".`,
				"The committed retained values are not used: retain.json: bad"}},
		"sign-in, no screens": {signIn, "naut run: hmi: hmi/ is not judged in sim-only, so the built-in dashboard has \"/\":\n  layout: why\n  more\n" + banner(""),
			[]string{"This unit's own screens are not shown at all, only the built-in dashboard: layout: why"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, links, err := startOne(t, &fakeRunner{handler: c.handler, output: c.output})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(links[0].Notes, c.want) {
				t.Fatalf("got  %q\nwant %q", links[0].Notes, c.want)
			}
		})
	}
}

// naut prints its banner a moment after its first answer: the start waits for
// it, and no longer than that.
func TestLateBanner(t *testing.T) {
	from := time.Now()
	_, links, err := startOne(t, &fakeRunner{handler: signIn,
		late: "nautilus · \"u\" — sim-only: drivers not connected, nothing real is reached — Ctrl+C to stop\n"})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(from); links[0].Notes != nil || d > 1500*time.Millisecond {
		t.Fatalf("%v %q", d, links[0].Notes)
	}
}

// A unit's name is the change's to choose: one that puts the banner's last words
// where the line is cut must not hide that the backstop is off.
func TestCutBannerIsNotOn(t *testing.T) {
	head := "nautilus · \" sim-only: "
	pad := strings.Repeat("u", maxLine-len(head)-len("Ctrl+C to stop"))
	_, links, err := startOne(t, &fakeRunner{handler: signIn,
		output: head + pad + "Ctrl+C to stop\" — kernel backstop: off, x — Ctrl+C to stop\n"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(links[0].Notes, []string{noBarrier}) {
		t.Fatalf("%q", links[0].Notes)
	}
}

// naut's texts quote the unapproved change: bounded, and nothing in them that
// reorders or breaks the card's lines.
func TestNotesAreBounded(t *testing.T) {
	long := strings.Repeat("x", 5000)
	_, links, err := startOne(t, &fakeRunner{handler: state(`{"simOnly":{"kernelBackstop":"off","reason":"a\nb\u202ec` + long + `",
		"screens":{"built":true,"leftOut":[` + strings.Repeat(`{"page":"`+long+`","message":"`+long+`"},`, 50) + `{}]}}}`)})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(links[0].Notes, "|")
	if len(all) > 2000 || strings.ContainsAny(all, "\n\u202e") || !strings.Contains(all, "and 48 more") || !strings.Contains(all, "a b c") {
		t.Fatalf("%d %q", len(all), all)
	}
}

// naut's output comes in pieces of any size, and a line without an end stays bounded.
func TestOutputInPieces(t *testing.T) {
	s := newSaid()
	for _, p := range []string{"sim-only: cam", "eras has no", " effect\nsim-only: ", "opcua has no effect\n"} {
		s.Write([]byte(p))
	}
	for range 100 {
		s.Write([]byte(strings.Repeat("y", 1000)))
	}
	if f := s.facts(); !slices.Equal(f.off, []string{"cameras", "opcua"}) || len(s.line) > maxLine {
		t.Fatalf("%q %d", f.off, len(s.line))
	}
}
