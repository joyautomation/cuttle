package diagram

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// fakeNaut stands in for naut diagram model. It runs in the unit's dir (the
// sandbox's /work). It reads the file it is given, and a block it USEs from
// a second file, so a run with stdin alone (or with no neighbours) would
// show it. The files hang, big, nocmd and err switch behaviours; LOG is the
// run log, one line per start and end.
const fakeNaut = `#!/bin/sh
echo "start $2 $3 $4" >> LOGFILE
if [ "$1" = compose ]; then
  [ -f nocompose ] && exit 1
  [ -f compose2 ] && exit 2
  [ -f compose3 ] && exit 3
  [ -f bigcompose ] && { head -c 5000 /dev/zero | tr '\0' x; exit 0; }
  # As the real one: the project is the folder of the file named; its
  # libraries are the PROGRAM-less .st files in that folder and under its lib/.
  for f in $(ls *.st lib/*.st 2>/dev/null); do grep -q PROGRAM "$f" || cat "$f"; done
  cat "$2"; exit 0
fi
[ "$1 $2" = "diagram model" ] || { echo "usage: naut ..." >&2; exit 2; }
[ -f nocmd ] && { echo "unknown command diagram" >&2; exit 2; }
[ -f kill137 ] && exit 137
[ -f exit3 ] && exit 3
[ -f hang ] && { echo $$ > PIDFILE; sleep 30; }
sleep ${NAPSEC:-0}
if [ "$3" = "-" ]; then
  cat >/dev/null
  echo '{"schema":1,"file":"","lang":"ld","model":{"name":"","blank":true}}'
  echo "end" >> LOGFILE
  exit 0
fi
[ -f "$3" ] || { echo '{"schema":1,"file":"'"$3"'","error":{"code":"read","message":"no file"}}'; exit 2; }
[ -f big ] && { head -c 5000 /dev/zero | tr '\0' x; exit 0; }
[ -f err ] && { printf '{"schema":1,"file":"x","lang":"ld","error":{"code":"parse","message":"bad\\u001b[31m thing\\n"}}'; exit 1; }
blk=$(sed -n 's/^USE \(.*\)$/\1/p' "$3")
pins=""
for d in "$(dirname "$3")" lib; do [ -n "$blk" ] && [ -f "$d/$blk" ] && pins=$(cat "$d/$blk" | tr -d '\n"'); done
body=$(cat "$3" | tr -d '\n"')
echo '{"schema":1,"file":"'"$3"'","lang":"'"${3##*.}"'","model":{"name":"M","text":"'"$body"'","pins":"'"$pins"'","extra":1},"notDrawn":[{"name":"Helper","kind":"FUNCTION_BLOCK","line":9}],"newField":true}'
echo "end" >> LOGFILE
`

type ws struct {
	mu      sync.Mutex
	commits map[string]map[string]string
	exports int
	files   int           // File reads
	err     error         // Export fails with this
	block   bool          // Export waits for its context
	boom    bool          // Export panics
	hold    chan struct{} // Export waits for this to close
}

func (w *ws) File(ctx context.Context, commit, p string, max int64) ([]byte, error) {
	w.mu.Lock()
	w.files++
	w.mu.Unlock()
	c, ok := w.commits[commit]
	if !ok {
		return nil, errors.New("no such commit")
	}
	b, ok := c[p]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return []byte(b), nil
}

func (w *ws) Stays(context.Context, string) ([]string, error) { return []string{}, nil }

func (w *ws) Export(ctx context.Context, commit, dst string) error {
	w.mu.Lock()
	w.exports++
	err, block, boom, hold := w.err, w.block, w.boom, w.hold
	w.mu.Unlock()
	if boom {
		panic("boom")
	}
	if block {
		<-ctx.Done()
		return ctx.Err()
	}
	if hold != nil {
		<-hold
	}
	if err != nil {
		return err
	}
	for p, body := range w.commits[commit] {
		f := filepath.Join(dst, p)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func setup(t *testing.T, commits map[string]map[string]string) (*Modeler, *ws, string) {
	t.Helper()
	t.Setenv(sandbox.UnsafeEnv, "1")
	dir := t.TempDir()
	log := filepath.Join(dir, "runs.log")
	naut := filepath.Join(dir, "naut")
	if err := os.WriteFile(naut, []byte(strings.ReplaceAll(strings.ReplaceAll(fakeNaut, "LOGFILE", log), "PIDFILE", filepath.Join(dir, "naut.pid"))), 0o755); err != nil {
		t.Fatal(err)
	}
	w := &ws{commits: commits}
	return &Modeler{Naut: naut, Version: "nautilus test", WS: w, Scratch: filepath.Join(dir, "scratch"), Timeout: 10 * time.Second,
		KeyShaped: builder.KeyShapedString, Runner: &sandbox.Unsafe{Allow: []sandbox.Profile{sandbox.Gate}}}, w, log
}

func runs(t *testing.T, log string) int {
	t.Helper()
	b, _ := os.ReadFile(log)
	return strings.Count(string(b), "start ")
}

const ld = "units/lift/seal.ld"

func model(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("model %s: %v", raw, err)
	}
	return m
}

// A block the file USEs sits in a second file that differs between the two
// commits: each side must see its own commit's block, which needs the export
// of the unit on disk and not the file alone.
func TestUserBlockInASecondFile(t *testing.T) {
	m, _, _ := setup(t, map[string]map[string]string{
		"base": {ld: "USE blk.ld\nrung a\n", "units/lift/lib/blk.ld": "pins IN\n"},
		"head": {ld: "USE blk.ld\nrung a\n", "units/lift/lib/blk.ld": "pins IN, OUT\n"},
	})
	r := m.Diagram(context.Background(), "base", "head", ld)
	if r.Lang != "ld" || r.Base.Fallback != "" || r.Head.Fallback != "" {
		t.Fatalf("%+v", r)
	}
	b, h := model(t, r.Base.Model), model(t, r.Head.Model)
	if b["pins"] != "pins IN" || h["pins"] != "pins IN, OUT" {
		t.Errorf("pins: base %v head %v", b["pins"], h["pins"])
	}
	if b["extra"] != float64(1) {
		t.Errorf("the model must pass unchanged: %v", b)
	}
	if len(r.Head.NotDrawn) != 1 || r.Head.NotDrawn[0].Name != "Helper" || r.Head.NotDrawn[0].Line != 9 {
		t.Errorf("notDrawn: %+v", r.Head.NotDrawn)
	}
	if r.Base.Missing || r.Head.Missing {
		t.Errorf("both files exist: %+v", r)
	}
}

// An added file is empty stdin at the base, which naut calls blank.
func TestMissingAtOneCommit(t *testing.T) {
	m, _, _ := setup(t, map[string]map[string]string{
		"base": {"units/lift/nautilus.yaml": "x"},
		"head": {ld: "rung a\n"},
	})
	r := m.Diagram(context.Background(), "base", "head", ld)
	if !r.Base.Missing || r.Head.Missing {
		t.Fatalf("missing: %+v", r)
	}
	if b := model(t, r.Base.Model); b["blank"] != true {
		t.Errorf("a missing file is the blank model: %v", b)
	}
	if r.Lang != "ld" {
		t.Errorf("lang %q", r.Lang)
	}
	// And a deleted one, with the unit directory itself gone at the head.
	m, _, _ = setup(t, map[string]map[string]string{"base": {ld: "rung\n"}, "head": {"system.yaml": "x"}})
	r = m.Diagram(context.Background(), "base", "head", ld)
	if r.Base.Missing || !r.Head.Missing || r.Head.Fallback != "" {
		t.Errorf("deleted: %+v", r)
	}
}

func TestFallbacks(t *testing.T) {
	for name, c := range map[string]struct {
		extra string // a control file in the unit
		path  string
		want  string
	}{
		"naut without the command": {"nocmd", ld, "no diagram model"},
		"error envelope":           {"err", ld, "(parse)"},
		"oversized":                {"big", ld, "larger than"},
		"odd file name":            {"", "units/lift/programs/a b.ld", "can't be drawn"},
		"not a unit file":          {"", "system.yaml", "can't be drawn"},
		"dash name":                {"", "units/lift/programs/-x.ld", "can't be drawn"},
		"dotdot":                   {"", "units/lift/../x/y.ld", "can't be drawn"},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{ld: "rung\n"}
			if c.extra != "" {
				files["units/lift/"+c.extra] = "x"
			}
			m, _, _ := setup(t, map[string]map[string]string{"base": files, "head": files})
			if name == "oversized" {
				m.MaxOut = 1000
			}
			r := m.Diagram(context.Background(), "base", "head", c.path)
			for _, s := range []string{r.Base.Fallback, r.Head.Fallback} {
				if !strings.Contains(s, c.want) {
					t.Errorf("fallback %q does not say %q", s, c.want)
				}
			}
			if r.Base.Model != nil || r.Head.Model != nil {
				t.Errorf("a fallback side carries no model: %+v", r)
			}
			if strings.ContainsAny(r.Head.Fallback, "\x1b\n") {
				t.Errorf("control characters in %q", r.Head.Fallback)
			}
		})
	}
}

// A timeout is not cached as final; a good answer is, per commit, path and
// naut version.
func TestCacheAndTimeout(t *testing.T) {
	files := map[string]string{ld: "rung\n", "units/lift/hang": "x"}
	m, _, log := setup(t, map[string]map[string]string{"base": files, "head": files})
	m.Timeout = 300 * time.Millisecond
	for i := 1; i <= 2; i++ {
		r := m.Diagram(context.Background(), "base", "head", ld)
		if !strings.Contains(r.Head.Fallback, "took longer") {
			t.Fatalf("call %d: %+v", i, r)
		}
		if got := runs(t, log); got != 2*i {
			t.Errorf("after call %d: %d runs; a timeout must run again", i, got)
		}
	}
	good := map[string]string{ld: "rung\n"}
	m, _, log = setup(t, map[string]map[string]string{"base": good, "head": good})
	m.Diagram(context.Background(), "base", "head", ld)
	m.Diagram(context.Background(), "base", "head", ld)
	if got := runs(t, log); got != 2 {
		t.Errorf("%d runs for two reads; the answer is cached", got)
	}
	m.Version = "nautilus other"
	m.Diagram(context.Background(), "base", "head", ld)
	if got := runs(t, log); got != 4 {
		t.Errorf("%d runs after a naut version change; want 4", got)
	}
}

func TestCacheIsBounded(t *testing.T) {
	files := map[string]string{}
	paths := []string{}
	for _, n := range []string{"a", "b", "c", "d"} {
		p := "units/lift/" + n + ".ld"
		files[p] = "rung " + n
		paths = append(paths, p)
	}
	m, _, _ := setup(t, map[string]map[string]string{"base": files, "head": files})
	m.Cache = 3
	for _, p := range paths {
		m.Diagram(context.Background(), "base", "head", p)
	}
	if n := m.lru.Len(); n != 3 {
		t.Errorf("%d cache entries, want 3", n)
	}
	if len(m.idx) != 3 {
		t.Errorf("index %d", len(m.idx))
	}
}

// Six readers of one file make one run per side. Distinct files never run
// more than MaxRuns at once.
func TestOneRunPerKeyAndAtMostTwoAtOnce(t *testing.T) {
	files := map[string]string{ld: "rung\n"}
	var ps []string
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		p := "units/lift/" + n + ".ld"
		files[p] = "rung " + n
		ps = append(ps, p)
	}
	m, _, log := setup(t, map[string]map[string]string{"base": files, "head": files})
	// The fake naut sleeps, so the runs overlap.
	b, _ := os.ReadFile(m.Naut)
	os.WriteFile(m.Naut, []byte(strings.Replace(string(b), "${NAPSEC:-0}", "0.4", 1)), 0o755)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); m.Diagram(context.Background(), "base", "head", ld) }()
	}
	wg.Wait()
	if got := runs(t, log); got != 2 {
		t.Errorf("%d runs for six readers of one file; want one per side (2)", got)
	}
	os.Remove(log)
	for _, p := range ps {
		wg.Add(1)
		go func() { defer wg.Done(); m.Diagram(context.Background(), "base", "head", p) }()
	}
	wg.Wait()
	data, _ := os.ReadFile(log)
	open, peak := 0, 0
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(l, "start") {
			open++
		} else {
			open--
		}
		peak = max(peak, open)
	}
	if peak > 2 {
		t.Errorf("%d naut runs at once; at most 2", peak)
	}
	if peak < 2 {
		t.Logf("runs never overlapped (peak %d); the cap was not exercised", peak)
	}
}

func TestSplitRefusesWhatNautShouldNeverSee(t *testing.T) {
	for _, p := range []string{"", "units", "units/x", "units/x/a.ld/", "units/x/.hidden.ld", "units/x/a.st", "/units/x/a.ld", "units//x/a.ld", "units/x/y/../a.ld", "units/-x/a.ld"} {
		if _, _, ok := split(p); ok {
			t.Errorf("%q was accepted", p)
		}
	}
	if u, rel, ok := split("units/lift/programs/seal.ld"); !ok || u != "lift" || rel != "programs/seal.ld" {
		t.Errorf("%v %v %v", u, rel, ok)
	}
}

func TestParseRefusesWhatItDoesNotUnderstand(t *testing.T) {
	for name, c := range map[string]struct{ out, want string }{
		"empty":        {``, "no diagram model"},
		"not json":     {`<html>`, "no diagram model"},
		"other schema": {`{"schema":2,"lang":"ld","model":{}}`, "schema 2"},
		"wrong lang":   {`{"schema":1,"lang":"fbd","model":{}}`, "fbd"},
		"model array":  {`{"schema":1,"lang":"ld","model":[1]}`, "no model"},
		"no model":     {`{"schema":1,"lang":"ld"}`, "no model"},
	} {
		r, _ := (&Modeler{KeyShaped: builder.KeyShapedString}).parse([]byte(c.out), 1, "programs/a.ld")
		if !strings.Contains(r.side.Fallback, c.want) {
			t.Errorf("%s: %q", name, r.side.Fallback)
		}
	}
	r, _ := (&Modeler{KeyShaped: builder.KeyShapedString}).parse([]byte(`{"schema":1,"lang":"ld","model":{ "a" : 1 },"notDrawn":[{"name":"x\u0001y","kind":"PROGRAM","line":1}]}`), 0, "a.ld")
	if string(r.side.Model) != `{"a":1}` || r.side.NotDrawn[0].Name != "xy" {
		t.Errorf("%+v", r.side)
	}
}

func scratchEmpty(t *testing.T, m *Modeler) {
	t.Helper()
	left, _ := filepath.Glob(filepath.Join(m.Scratch, "diagram-*"))
	if len(left) > 0 {
		t.Errorf("scratch dirs left behind: %v", left)
	}
}

const keyLine = "sk-ant-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// What the card's text diff hides, the model does not show: in any string of
// it, after the JSON is decoded (so a PEM body across lines, and a tab after
// "Bearer", count), in an object key, and in a notDrawn name.
func TestKeyShapedStringsAreNotShown(t *testing.T) {
	m := &Modeler{KeyShaped: builder.KeyShapedString}
	for name, model := range map[string]string{
		"rung comment":  `{"rungs":[{"comment":"` + keyLine + `"}]}`,
		"var init":      `{"vars":[{"name":"k","init":"x ` + keyLine + ` y"}]}`,
		"runner token":  `{"comments":[{"text":"cuttle_rt_0123456789abcdefABCD"}]}`,
		"bearer tab":    `{"comments":[{"text":"Bearer\tabcdefghijklmnopqrstuvwxyz"}]}`,
		"pem":           `{"comments":[{"text":"-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----"}]}`,
		"object key":    `{"` + keyLine + `":1}`,
		"deep in array": `{"a":[[{"b":["` + keyLine + `"]}]]}`,
	} {
		r, final := m.parse([]byte(`{"schema":1,"lang":"ld","model":`+model+`}`), 0, "a.ld")
		if r.side.Model != nil || !strings.Contains(r.side.Fallback, "key or token") || !final {
			t.Errorf("%s: %+v final %v", name, r.side, final)
		}
		if strings.Contains(r.side.Fallback, "sk-ant") {
			t.Errorf("%s: the fallback shows the string", name)
		}
	}
	r, _ := m.parse([]byte(`{"schema":1,"lang":"ld","model":{"x":"sk-ant is a prefix","y":"Bearer token"}}`), 0, "a.ld")
	if r.side.Model == nil {
		t.Errorf("prose is not a key: %+v", r.side)
	}
	r, _ = m.parse([]byte(`{"schema":1,"lang":"ld","model":{},"notDrawn":[{"name":"`+keyLine+`","kind":"PROGRAM","line":1}]}`), 0, "a.ld")
	if r.side.Model != nil || !strings.Contains(r.side.Fallback, "key or token") {
		t.Errorf("notDrawn: %+v", r.side)
	}
	r, _ = m.parse([]byte(`{"schema":1,"lang":"ld","error":{"code":"parse","message":"`+keyLine+`"}}`), 1, "a.ld")
	if strings.Contains(r.side.Fallback, "sk-ant") {
		t.Errorf("error message shows the string: %q", r.side.Fallback)
	}
}

// A Modeler with no key check is not set up: it never shows a model.
func TestNoKeyCheckNoDiagram(t *testing.T) {
	m, _, _ := setup(t, map[string]map[string]string{"base": {ld: "rung\n"}, "head": {ld: "rung\n"}})
	m.KeyShaped = nil
	if r := m.Diagram(context.Background(), "base", "head", ld); r.Head.Model != nil || r.Head.Fallback == "" {
		t.Errorf("%+v", r)
	}
}

// A panic in a side is a fault of ours: the caller gets a fallback, the
// flight entry and the slot are gone, and the next read runs.
func TestPanicInASide(t *testing.T) {
	files := map[string]string{ld: "rung\n"}
	m, w, _ := setup(t, map[string]map[string]string{"base": files, "head": files})
	w.boom = true
	r := m.Diagram(context.Background(), "base", "head", ld)
	if r.Head.Fallback == "" || r.Base.Fallback == "" || r.Head.Model != nil {
		t.Fatalf("%+v", r)
	}
	if len(m.flight) != 0 || len(m.slots) != 0 || m.lru.Len() != 0 {
		t.Errorf("flight %d slots %d cache %d", len(m.flight), len(m.slots), m.lru.Len())
	}
	scratchEmpty(t, m)
	w.mu.Lock()
	w.boom = false
	w.mu.Unlock()
	done := make(chan struct{})
	go func() { r = m.Diagram(context.Background(), "base", "head", ld); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the next read is stuck")
	}
	if r.Head.Model == nil {
		t.Errorf("after the panic: %+v", r)
	}
}

// The time limit covers the export: it holds a slot too.
func TestExportIsTimed(t *testing.T) {
	files := map[string]string{ld: "rung\n"}
	m, w, _ := setup(t, map[string]map[string]string{"base": files, "head": files})
	w.block = true
	m.Timeout = 300 * time.Millisecond
	start := time.Now()
	r := m.Diagram(context.Background(), "base", "head", ld)
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %s", d)
	}
	if !strings.Contains(r.Head.Fallback, "took longer") {
		t.Errorf("%+v", r)
	}
	if len(m.slots) != 0 || m.lru.Len() != 0 {
		t.Errorf("slots %d cache %d", len(m.slots), m.lru.Len())
	}
	scratchEmpty(t, m)
}

// Only what naut said is final. A naut killed from outside, or an exit with
// no envelope, is tried again; "no such command" (exit 2, no output) stays.
func TestOnlyNautsOwnAnswerIsFinal(t *testing.T) {
	for _, c := range []struct {
		ctl   string
		final bool
	}{{"kill137", false}, {"exit3", false}, {"nocmd", true}, {"", true}} {
		files := map[string]string{ld: "rung\n"}
		if c.ctl != "" {
			files["units/lift/"+c.ctl] = "x"
		}
		m, _, log := setup(t, map[string]map[string]string{"base": files, "head": files})
		m.Diagram(context.Background(), "base", "head", ld)
		m.Diagram(context.Background(), "base", "head", ld)
		want := 2
		if !c.final {
			want = 4
		}
		if got := runs(t, log); got != want {
			t.Errorf("%q: %d runs for two reads, want %d", c.ctl, got, want)
		}
	}
	// And it recovers: the cause goes, the next read draws.
	files := map[string]string{ld: "rung\n", "units/lift/kill137": "x"}
	m, w, _ := setup(t, map[string]map[string]string{"base": files, "head": files})
	if r := m.Diagram(context.Background(), "base", "head", ld); !strings.Contains(r.Head.Fallback, "try again") {
		t.Errorf("%+v", r.Head)
	}
	w.mu.Lock()
	delete(w.commits["base"], "units/lift/kill137")
	delete(w.commits["head"], "units/lift/kill137")
	w.mu.Unlock()
	if r := m.Diagram(context.Background(), "base", "head", ld); r.Head.Model == nil {
		t.Errorf("did not recover: %+v", r.Head)
	}
}

// Busy and an export that failed are not remembered.
func TestBusyAndExportFailureAreNotCached(t *testing.T) {
	files := map[string]string{ld: "rung\n"}
	m, w, _ := setup(t, map[string]map[string]string{"base": files, "head": files})
	m.init()
	// The short limit is for the wait for a slot only: the calls after it run
	// naut, which a slow machine takes longer to do.
	ordinary := m.Timeout
	m.Timeout = 200 * time.Millisecond
	for i := 0; i < cap(m.slots); i++ {
		m.slots <- struct{}{}
	}
	r := m.Diagram(context.Background(), "base", "head", ld)
	if !strings.Contains(r.Head.Fallback, "busy") || m.lru.Len() != 0 {
		t.Fatalf("%+v cache %d", r.Head, m.lru.Len())
	}
	for i := 0; i < cap(m.slots); i++ {
		<-m.slots
	}
	m.Timeout = ordinary
	w.err = errors.New("disk")
	if r := m.Diagram(context.Background(), "base", "head", ld); r.Head.Fallback == "" || m.lru.Len() != 0 {
		t.Fatalf("%+v cache %d", r.Head, m.lru.Len())
	}
	scratchEmpty(t, m)
	w.mu.Lock()
	w.err = nil
	w.mu.Unlock()
	if r := m.Diagram(context.Background(), "base", "head", ld); r.Head.Model == nil || r.Head.Fallback != "" {
		t.Errorf("after both: %+v", r.Head)
	}
}

// A timed-out naut does not outlive its run.
func TestTimeoutStopsNaut(t *testing.T) {
	files := map[string]string{ld: "rung\n", "units/lift/hang": "x"}
	m, _, _ := setup(t, map[string]map[string]string{"base": files, "head": files})
	m.Timeout = 300 * time.Millisecond
	m.Diagram(context.Background(), "base", "head", ld)
	b, err := os.ReadFile(filepath.Join(filepath.Dir(m.Naut), "naut.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	t.Cleanup(func() { syscall.Kill(-pid, syscall.SIGKILL); syscall.Kill(pid, syscall.SIGKILL) })
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if syscall.Kill(pid, 0) == nil {
		t.Errorf("naut %d still runs after the timeout", pid)
	}
	scratchEmpty(t, m)
}

// A reader that goes away does not fail the readers that joined its run, and
// a joiner that goes away returns at once while the run goes on.
func TestCancelledReaders(t *testing.T) {
	files := map[string]string{ld: "rung\n"}
	m, _, log := setup(t, map[string]map[string]string{"base": files, "head": files})
	b, _ := os.ReadFile(m.Naut)
	os.WriteFile(m.Naut, []byte(strings.Replace(string(b), "${NAPSEC:-0}", "1", 1)), 0o755)

	lead, cancelLead := context.WithCancel(context.Background())
	var led, joined api0
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); led.r = m.Diagram(lead, "base", "head", ld) }()
	time.Sleep(150 * time.Millisecond)
	cancelLead()
	go func() { defer wg.Done(); joined.r = m.Diagram(context.Background(), "base", "head", ld) }()
	wg.Wait()
	if joined.r.Head.Model == nil || joined.r.Base.Model == nil {
		t.Errorf("the joiner of a cancelled leader got %+v", joined.r)
	}
	if got := runs(t, log); got != 2 {
		t.Errorf("%d runs; the leader's cancel must not end or repeat the run", got)
	}

	// A joiner that cancels comes back at once.
	m, _, _ = setup(t, map[string]map[string]string{"base": files, "head": files})
	b, _ = os.ReadFile(m.Naut)
	os.WriteFile(m.Naut, []byte(strings.Replace(string(b), "${NAPSEC:-0}", "2", 1)), 0o755)
	go m.Diagram(context.Background(), "base", "head", ld)
	time.Sleep(150 * time.Millisecond)
	jc, cancelJ := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancelJ()
	start := time.Now()
	r := m.Diagram(jc, "base", "head", ld)
	if d := time.Since(start); d > time.Second {
		t.Errorf("a cancelled joiner waited %s", d)
	}
	if !strings.Contains(r.Head.Fallback, "cancelled") {
		t.Errorf("%+v", r.Head)
	}
}

type api0 struct{ r api.DiagramResponse }

// Scratch is swept of a crashed run's dirs once, and only of ours.
func TestScratchSweptOnce(t *testing.T) {
	files := map[string]string{ld: "rung\n"}
	m, _, _ := setup(t, map[string]map[string]string{"base": files, "head": files})
	os.MkdirAll(filepath.Join(m.Scratch, "diagram-crashed", "export"), 0o755)
	os.MkdirAll(filepath.Join(m.Scratch, "other"), 0o755)
	m.Diagram(context.Background(), "base", "head", ld)
	if _, err := os.Stat(filepath.Join(m.Scratch, "diagram-crashed")); err == nil {
		t.Error("the crashed run's dir is still there")
	}
	if _, err := os.Stat(filepath.Join(m.Scratch, "other")); err != nil {
		t.Error("a dir that isn't ours was removed")
	}
	scratchEmpty(t, m)
}

// The cache is bounded by the bytes of its models too.
func TestCacheBytesBound(t *testing.T) {
	files := map[string]string{}
	var ps []string
	for _, n := range []string{"a", "b", "c", "d"} {
		p := "units/lift/" + n + ".ld"
		files[p] = "rung " + n
		ps = append(ps, p)
	}
	m, _, _ := setup(t, map[string]map[string]string{"base": files, "head": files})
	m.CacheBytes = 4 * 1024 // an entry is its model plus 1 KiB: room for two or three
	for _, p := range ps {
		m.Diagram(context.Background(), "base", "head", p)
	}
	if m.bytes > m.CacheBytes || m.lru.Len() >= 8 || m.bytes < 0 {
		t.Errorf("bytes %d (limit %d), %d entries", m.bytes, m.CacheBytes, m.lru.Len())
	}
	n := 0
	for e := m.lru.Front(); e != nil; e = e.Next() {
		n += e.Value.(*entry).size
	}
	if n != m.bytes {
		t.Errorf("accounted %d bytes, entries hold %d", m.bytes, n)
	}
}

// The card's file in a subfolder (programs/) is drawn with the library blocks of the unit's lib/ at
// each side's own commit, under its own name; what naut says about it names that file too.
func TestSubfolderFileSeesEachSidesLibrary(t *testing.T) {
	const p = "units/lift/programs/seal.ld"
	m, _, _ := setup(t, map[string]map[string]string{
		"base": {p: "USE blk.ld\nrung a\n", "units/lift/lib/blk.ld": "pins IN\n", "units/lift/nautilus.yaml": "tasks: []\n"},
		"head": {p: "USE blk.ld\nrung a\n", "units/lift/lib/blk.ld": "pins IN, OUT\n", "units/lift/nautilus.yaml": "tasks: []\n"},
	})
	r := m.Diagram(context.Background(), "base", "head", p)
	if r.Path != p || r.Base.Fallback != "" || r.Head.Fallback != "" {
		t.Fatalf("%+v", r)
	}
	if b, h := model(t, r.Base.Model), model(t, r.Head.Model); b["pins"] != "pins IN" || h["pins"] != "pins IN, OUT" {
		t.Errorf("pins: base %v head %v", b["pins"], h["pins"])
	}
}

// endless is a Runner whose runs print and never end, whatever is done to them.
type endless struct{}

func (endless) Start(_ context.Context, sp sandbox.Spec) (sandbox.Handle, error) {
	sp.Stdout.Write([]byte("{}"))
	return endless{}, nil
}
func (endless) Wait() (int, error)       { time.Sleep(5 * time.Hour); return 0, nil }
func (endless) Stop(time.Duration) error { time.Sleep(5 * time.Hour); return nil }

func TestASandboxThatNeverEnds(t *testing.T) {
	m, _, _ := setup(t, map[string]map[string]string{"base": {ld: "rung a\n"}, "head": {ld: "rung b\n"}})
	m.Runner = endless{}
	synctest.Test(t, func(t *testing.T) {
		from := time.Now()
		r := m.Diagram(t.Context(), "base", "head", ld)
		if d, most := time.Since(from), 2*(m.Timeout+sandbox.DefaultGrace+sandbox.StopLimit)+time.Second; d > most {
			t.Errorf("it took %v, at most %v", d, most)
		}
		if !strings.Contains(r.Head.Fallback, "took longer than") || r.Head.Model != nil {
			t.Errorf("%+v", r.Head)
		}
		time.Sleep(20 * time.Hour)
	})
}
