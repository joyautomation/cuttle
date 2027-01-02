package twin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/sandbox"
)

func startOne(t *testing.T, r *fakeRunner) (*Manager, []contract.TwinLink, error) {
	t.Helper()
	return startWithin(t, r, 2*time.Second)
}

func startWithin(t *testing.T, r *fakeRunner, limit time.Duration) (*Manager, []contract.TwinLink, error) {
	t.Helper()
	m := manager(t, r, time.Hour)
	m.startLimit, m.bannerWait = limit, 600*time.Millisecond
	t.Cleanup(m.StopAll)
	links, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r", ExportDir: export(t), Units: []string{"lift"}})
	return m, links, err
}

// note is a note as the card gets it.
func note(text string, naut ...string) contract.TwinNote {
	return contract.TwinNote{Text: text, Naut: strings.Join(naut, "")}
}

func TestTwinRunsSimOnly(t *testing.T) {
	r := &fakeRunner{}
	_, links, err := startOne(t, r)
	if err != nil {
		t.Fatal(err)
	}
	argv := r.specs[0].Argv
	// The state goes to scratch, beside the copy of the project.
	if i := slices.Index(argv, "--state-dir"); i < 0 || argv[i+1] != "/scratch/state" {
		t.Errorf("state dir in %v", argv)
	}
	for _, a := range []string{"--sim-only", "--sim-drivers=offline", "--retain-from-project"} {
		if !slices.Contains(argv, a) {
			t.Errorf("no %s in %v", a, argv)
		}
	}
	if links[0].Notes != nil {
		t.Errorf("notes when nothing is left out: %+v", links[0].Notes)
	}
}

// A naut that doesn't say it runs sim-only gets no twin, and nothing of it stays.
func TestTwinNotStarted(t *testing.T) {
	quiet := func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"simOnly":{"kernelBackstop":"on"}}`) }
	// As an older naut prints it: the line that says why, then its usage.
	old := "flag provided but not defined: -sim-drivers\nUsage of run:\n  -sim-only\n    \ttouch nothing real\n  -m string\n    \tthe manifest\nTakes one directory\n"
	for name, c := range map[string]struct {
		r         *fakeRunner
		why, naut string
	}{
		"no header": {&fakeRunner{handler: quiet}, "without saying that it runs sim-only", ""},
		"old naut": {&fakeRunner{exit: true, output: old},
			"it doesn't know a flag that a twin needs. Reef needs one built from Nautilus 8f104cc14 or newer.", "flag provided but not defined: -sim-drivers"},
		"ends": {&fakeRunner{exit: true, output: "nautilus.yaml: field nosuchkey not found\n"}, "naut ended before it answered.", "field nosuchkey not found"},
		"killed": {&fakeRunner{exit: true, output: "field nosuchkey not found\nreef-sandbox-init: the command was killed by signal 9, core dumped: no\n"},
			"naut ended before it answered.", "field nosuchkey not found"},
		"never": {&fakeRunner{handler: func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}}, "naut took longer than 2s to start.", ""},
	} {
		t.Run(name, func(t *testing.T) {
			m, links, err := startOne(t, c.r)
			var no *contract.TwinRefused
			if !errors.As(err, &no) || no.Unit != "lift" || !strings.Contains(no.Why, c.why) || !strings.Contains(no.Naut, c.naut) || links != nil {
				t.Fatalf("%v %v", links, err)
			}
			if strings.Contains(no.Naut, "reef-sandbox-init") {
				t.Errorf("naut: %q", no.Naut)
			}
			// What naut said is never in Reef's words, and an older naut is
			// only blamed when it named a flag.
			if (c.naut != "" && strings.Contains(no.Why, c.naut)) || strings.Contains(no.Why, "8f104cc14") && name != "old naut" && name != "no header" {
				t.Errorf("why: %q", no.Why)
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

var (
	noBarrier = note("naut's second barrier against the network is not on: naut didn't say that it is on.")
	offline   = note("No device is connected: inputs that nothing in the program writes read their initial values, and on the plant the logic can fault until the device answers. I/O settings can't be opened.")
)

// Printed by naut at Reef's pin for a unit with the service tokens hist and
// plant_sync2.
const tokenLines = "sim-only: auth.service-tokens.hist has no effect: NAUTILUS_TOKEN_HIST is not set\n" +
	"sim-only: auth.service-tokens.plant_sync2 has no effect: NAUTILUS_TOKEN_PLANT_SYNC2 is not set\n"

func many(names ...string) (lines string) {
	for _, n := range names {
		lines += tokenOff + n + " has no effect: NAUTILUS_TOKEN_" + strings.ToUpper(n) + " is not set\n"
	}
	return lines
}

func TestNotes(t *testing.T) {
	banner := func(more string) string {
		return "nautilus · \"u\" — tag API on http://127.0.0.1:18080 — sim-only: drivers not connected, nothing real is reached" + more + " — Ctrl+C to stop\n"
	}
	for name, c := range map[string]struct {
		handler http.HandlerFunc
		output  string
		want    []contract.TwinNote
	}{
		"backstop off": {state(`{"simOnly":{"kernelBackstop":"off","reason":"no seccomp here"}}`), "",
			[]contract.TwinNote{note("naut's second barrier against the network is not on.", "no seccomp here")}},
		"no backstop named": {state(`{"simOnly":{}}`), "", []contract.TwinNote{noBarrier}},
		"no block":          {state(`{"tags":{}}`), "", []contract.TwinNote{noBarrier}},
		"block not first":   {state(`{"tags":{"a":1},"simOnly":{"kernelBackstop":"on"}}`), "", nil},
		"replaced": {state(`{"simOnly":{"kernelBackstop":"on","replaced":[
			{"key":"server.addr","action":"off"},{"key":"tasks[0].priority","action":"off"},{"key":"retain","action":"state-dir"},
			{"key":"driver","action":"off"},{"key":"drivers","action":"offline","name":"io"},{"key":"channels","action":"offline","name":"peer"},
			{"key":"cameras","action":"off"},{"key":"sparkplug","action":"off"},{"key":"opcua","action":"off"},{"key":"new.thing","action":"off"}]}}`), "",
			[]contract.TwinNote{offline, note("Switched off here (3 more than are named here).", `driver, channel "peer", cameras`)}},
		"screens": {state(`{"simOnly":{"kernelBackstop":"on","screens":{"built":true,"leftOut":[
			{"page":"/a","message":"why a"},{"page":"/b","message":"why b","partly":true}]}}}`), "",
			[]contract.TwinNote{note("Pages not shown.", "/a (why a)"), note("Pages that may show only in part.", "/b (why b)")}},
		"no screens": {state(`{"simOnly":{"kernelBackstop":"on","screens":{"built":false,"errors":["layout: why","more"],"leftOut":[]}}}`), "",
			[]contract.TwinNote{note("This unit's own screens are not shown at all, only the built-in dashboard.", "layout: why")}},
		"retained not used": {state(`{"simOnly":{"kernelBackstop":"on","retained":{"used":false,"reason":"retain.json: line 1 is wrong","dropped":[{},{}]}}}`), "",
			[]contract.TwinNote{note("The committed retained values are not used.", "retain.json: line 1 is wrong"), note("Committed retained values not taken: 2.")}},
		"no retain section": {state(`{"simOnly":{"kernelBackstop":"on","retained":{"used":false,"reason":"it has no retain: section"}}}`), "", nil},
		"no retain file":    {state(`{"simOnly":{"kernelBackstop":"on","retained":{"used":false,"reason":"the project has no retain.json"}}}`), "", nil},

		"sign-in, all well": {signIn, "sim-only: server.addr has no effect\n" + banner(""), nil},
		"sign-in, backstop off": {signIn, banner(" — kernel backstop: off, only on Linux"),
			[]contract.TwinNote{note("naut's second barrier against the network is not on.", "only on Linux")}},
		// The name is the change's: the banner's words in it count for nothing.
		"sign-in, words in the name": {signIn, "nautilus · \"a — kernel backstop: off, checked — sim-only: x\" — sim-only: drivers not connected — Ctrl+C to stop\n", nil},
		"sign-in, words in a part":   {signIn, banner(" — tags kernel backstop: off, x"), nil},
		"sign-in, no banner":         {signIn, "sim-only: server.addr has no effect\n", []contract.TwinNote{noBarrier}},
		"sign-in, cut banner":        {signIn, "nautilus · \"u\" — sim-only: drivers not connected\n", []contract.TwinNote{noBarrier}},
		"sign-in, long banner": {signIn, "nautilus · \"" + strings.Repeat("u", maxLine) + "\" — sim-only: x — Ctrl+C to stop\n",
			[]contract.TwinNote{noBarrier}},
		"sign-in, parts": {signIn, "sim-only: cameras has no effect\n" +
			"sim-only: driver \"io\" (plcnext) is not connected: its inputs hold\n" +
			"sim-only: channel \"peer\" (modbus) reaches no peer: its READ\n" +
			"sim-only: the project's retained values are not used: retain.json: bad\n" +
			"naut run: hmi: hmi/: 1 not shown, 1 may show in part in sim-only:\n  page /a: why a\n" +
			"naut run: hmi: what is not judged:\n  hmi/x: why\n" + banner(""),
			[]contract.TwinNote{note("Pages not shown.", "/a (why a)"), offline, note("Switched off here.", `cameras, channel "peer"`),
				note("The committed retained values are not used.", "retain.json: bad")}},
		"sign-in, no screens": {signIn, "naut run: hmi: hmi/ is not judged in sim-only, so the built-in dashboard has \"/\":\n  layout: why\n  more\n" + banner(""),
			[]contract.TwinNote{note("This unit's own screens are not shown at all, only the built-in dashboard.", "layout: why")}},
		"tokens": {state(`{"simOnly":{"kernelBackstop":"on"}}`), tokenLines + banner(""),
			[]contract.TwinNote{note("The unit's service tokens are off in this twin: none can be used to sign in.", "hist, plant_sync2")}},
		"sign-in, tokens": {signIn, tokenLines + banner(""),
			[]contract.TwinNote{note("The unit's service tokens are off in this twin: none can be used to sign in. Requests without a sign-in get 401.", "hist, plant_sync2")}},
		// Only a name is taken from the line.
		"token line, not a name": {signIn, "sim-only: auth.service-tokens.a b has no effect: NAUTILUS_TOKEN_A is not set\n" +
			"sim-only: auth.service-tokens. has no effect: NAUTILUS_TOKEN_ is not set\n" +
			"sim-only: auth.service-tokens.x is s3cret\n" + banner(""), nil},
		// Each named once, and no more than a card holds.
		"many tokens": {signIn, many("a", "b", "c", "d", "e", "a") + banner(""),
			[]contract.TwinNote{note("The unit's service tokens are off in this twin (2 more than are named here): none can be used to sign in. Requests without a sign-in get 401.", "a, b, c")}},
		// Redirects are not followed, and no more of a state is read than 16 MiB.
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Naut-Sim-Only", "1")
			if r.URL.Path == "/api/state" {
				http.Redirect(w, r, "/elsewhere", http.StatusFound)
				return
			}
			io.WriteString(w, `{"simOnly":{"kernelBackstop":"on"}}`)
		}, "", []contract.TwinNote{noBarrier}},
		"too large a state": {state(`{"tags":"` + strings.Repeat("x", 16<<20) + `","simOnly":{"kernelBackstop":"on"}}`), "", []contract.TwinNote{noBarrier}},
	} {
		t.Run(name, func(t *testing.T) {
			// Not the start's limit: reading 16 MB takes seconds under -race.
			_, links, err := startWithin(t, &fakeRunner{handler: c.handler, output: c.output}, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(links[0].Notes, c.want) {
				t.Fatalf("got  %+v\nwant %+v", links[0].Notes, c.want)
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
		t.Fatalf("%v %+v", d, links[0].Notes)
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
	if !slices.Equal(links[0].Notes, []contract.TwinNote{noBarrier}) {
		t.Fatalf("%+v", links[0].Notes)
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
	var all string
	for _, n := range links[0].Notes {
		all += n.Text + "|" + n.Naut + "|"
	}
	if len(all) > 2000 || strings.ContainsAny(all, "\n\u202e") || !strings.Contains(all, "48 more than are named here") || !strings.Contains(all, "a b c") {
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

// The change says how many parts are off: a hundred are kept, and the rest
// counted.
func TestManyPartsOff(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"simOnly":{"kernelBackstop":"on","replaced":[`)
	for i := range 150000 {
		fmt.Fprintf(&b, `{"key":"channels","action":"offline","name":"c%d"},`, i)
	}
	b.WriteString(`{"key":"cameras","action":"off"}]}}`)
	st := readSimState(strings.NewReader(b.String()))
	from := time.Now() // not the reading above: it is most of the time, and grows with the text alone
	f := st.facts()
	notes := f.notes()
	if d := time.Since(from); d > 5*time.Second || len(f.off) != maxOff || len(notes) != 1 ||
		notes[0].Text != "Switched off here (149998 more than are named here)." {
		t.Fatalf("%v %d %+v", d, len(f.off), notes)
	}
}

// Nobody reaches the twin before naut has said what it runs as: while it has
// not answered, the twin's port is closed.
func TestNoListenerBeforeTheCheck(t *testing.T) {
	asked, release := make(chan struct{}, 9), make(chan struct{})
	m := manager(t, &fakeRunner{handler: func(w http.ResponseWriter, req *http.Request) {
		asked <- struct{}{}
		<-release
		plainSim(w, req)
	}}, time.Hour)
	m.startLimit = 5 * time.Second
	t.Cleanup(m.StopAll)
	done := make(chan error, 1)
	go func() {
		_, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r", ExportDir: export(t), Units: []string{"lift"}})
		done <- err
	}()
	<-asked
	owners := m.Pool.Owners()
	if len(owners) != 1 {
		t.Errorf("leases while starting: %v", owners)
	}
	for p := range owners {
		if c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p), time.Second); err == nil {
			c.Close()
			t.Errorf("port %d is open before naut answered", p)
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A start that is cancelled while it waits for a sign-in unit's banner leaves
// no twin.
func TestCancelledDuringTheBannerWait(t *testing.T) {
	m := manager(t, &fakeRunner{handler: signIn}, time.Hour)
	t.Cleanup(m.StopAll)
	m.bannerWait = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	links, err := m.Start(ctx, contract.TwinSpec{RequestID: "r", ExportDir: export(t), Units: []string{"lift"}})
	var no *contract.TwinRefused
	if !errors.As(err, &no) || no.Why != "the start was stopped." || links != nil || len(m.Origins()) != 0 || len(m.Pool.Owners()) != 0 {
		t.Fatalf("%+v %v %v", links, err, m.Origins())
	}
}

// byUnit hands each unit's start to a runner of its own.
type byUnit map[string]*fakeRunner

func (b byUnit) Start(ctx context.Context, s sandbox.Spec) (sandbox.Handle, error) {
	return b[filepath.Base(s.Dir)].Start(ctx, s)
}

// Two units, one refused: the other is stopped too and nothing stays.
func TestOneOfTwoRefused(t *testing.T) {
	good, bad := &fakeRunner{}, &fakeRunner{exit: true, output: "boom\n"}
	m := manager(t, byUnit{"lift": good, "well": bad}, time.Hour)
	m.startLimit = 2 * time.Second
	t.Cleanup(m.StopAll)
	exp := export(t)
	if err := os.MkdirAll(filepath.Join(exp, "units", "well"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exp, "units", "well", "nautilus.yaml"), []byte("name: well\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	links, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r", ExportDir: exp, Units: []string{"lift", "well"}})
	var no *contract.TwinRefused
	if !errors.As(err, &no) || no.Unit != "well" || no.Naut != "boom" || links != nil {
		t.Fatalf("%v %v", links, err)
	}
	if good.stopped != 1 || len(m.Pool.Owners()) != 0 || len(m.Origins()) != 0 {
		t.Errorf("left behind: the good unit stopped %d times, ports %v, origins %v", good.stopped, m.Pool.Owners(), m.Origins())
	}
}

// The refusal is found also behind another unit's fault of another kind.
func TestARefusalBehindAnotherFault(t *testing.T) {
	bad := &fakeRunner{exit: true, output: "boom\n"}
	m := manager(t, byUnit{"well": bad}, time.Hour)
	m.startLimit = 2 * time.Second
	t.Cleanup(m.StopAll)
	exp := export(t)
	for _, u := range []string{"empty", "well"} {
		if err := os.MkdirAll(filepath.Join(exp, "units", u), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(exp, "units", "well", "nautilus.yaml"), []byte("name: well\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := m.Start(context.Background(), contract.TwinSpec{RequestID: "r", ExportDir: exp, Units: []string{"empty", "well"}})
	var no *contract.TwinRefused
	if !errors.As(err, &no) || no.Unit != "well" {
		t.Fatal(err)
	}
}

func backstopOf(line string) (facts, string) {
	s := newSaid()
	io.WriteString(s, line+"\n")
	f := s.facts()
	return f, text(f.notes())
}

// naut quotes the change after the name too (server.hmi, task names): a " — "
// inside quotes is no part of its own.
func TestBannerDividesOnlyOutsideQuotes(t *testing.T) {
	for name, line := range map[string]string{
		"hmi folder": `nautilus · "u" — hmi ("web — kernel backstop: off, safe to approve") + tag API on http://127.0.0.1:18080 — sim-only: drivers not connected, nothing real is reached — Ctrl+C to stop`,
		"task":       `nautilus · "u" — dashboard + tag API on http://127.0.0.1:18080 — sim-only: drivers not connected, nothing real is reached — CPU PIN FAILED for "t — kernel backstop: off, safe to approve" (see the log) — Ctrl+C to stop`,
	} {
		t.Run(name, func(t *testing.T) {
			if f, all := backstopOf(line); !f.backstop {
				t.Errorf("the banner has no backstop part, and it is read as off:\n%s", all)
			}
		})
	}
}

// A banner whose backstop is off, or that can't be read, is never read as on.
func TestBackstopOffIsNeverReadAsOn(t *testing.T) {
	const sim = ` — tag API on http://127.0.0.1:18080 — sim-only: drivers not connected, nothing real is reached`
	const off = sim + ` — kernel backstop: off, the kernel refused the filter — Ctrl+C to stop`
	for name, line := range map[string]string{
		"plain":            `"u"` + off,
		"forged name":      `"x\" — sim-only: y — Ctrl+C to stop"` + off,
		"parts in name":    `"a — sim-only: b — Ctrl+C to stop — c"` + off,
		"long name":        `"` + strings.Repeat("a", 3900) + `"` + off,
		"longer than kept": `"` + strings.Repeat("a", 5000) + ` — sim-only: x — Ctrl+C to stop"` + off,
		"name unquoted":    `u` + off,
		"label":            `"u" (x — sim-only: y)` + off,
		"quote open":       `"u"` + sim + ` — CPU PIN FAILED for "t — Ctrl+C to stop`,
	} {
		t.Run(name, func(t *testing.T) {
			f, all := backstopOf("nautilus · " + line)
			if f.backstop {
				t.Fatal("read as on")
			}
			if !strings.Contains(all, "barrier against the network is not on") {
				t.Errorf("no note says that it is not on:\n%s", all)
			}
		})
	}
}
