package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

func refusedLine(attrs string) string {
	return "2026/12/24 06:08:29 WARN " + refusedMsg + " " + attrs + "\n"
}

// kindsOf is a list as "kind: names", for a test to compare.
func kindsOf(l *contract.Lost) map[string]string {
	out := map[string]string{}
	if l != nil {
		for _, x := range l.Lines {
			out[x.Kind] = strings.Join(x.Names, " ")
		}
	}
	return out
}

func parsed(t *testing.T, s string) savedState {
	t.Helper()
	var out savedState
	if err := parseSaved([]byte(s), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestLost(t *testing.T) {
	const levelRefused = `tag=LevelSP type=DINT saved=71.5 keeps=62 refused=1 error="tag LevelSP: want INT, got a number"`
	const tagsErr = "retained tags not restored, their saved values do not fit (1; the values that fit were restored): tag LevelSP"
	unread := "2026/12/24 06:08:29 ERROR " + unreadMsg + " store=file error=\"unexpected end\"\n"
	sub := "2026/12/24 06:08:29 WARN " + substituteMsg + " substitute=PT id=7 error=\"PT is no longer a driver-bound input\"\n"
	long := `"` + strings.Repeat("ä<", 60) + `"`
	for _, c := range []struct {
		name, before, after, log, lastErr string
		unknown                           bool
		want                              map[string]string
		started                           string // of the first value
	}{
		{name: "nothing", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":2,"B":3}}`},
		{name: "retyped", before: `{"tags":{"LevelSP":71.5}}`, after: `{"tags":{"LevelSP":62}}`, log: refusedLine(levelRefused), lastErr: tagsErr,
			want: map[string]string{contract.LostType: "LevelSP"}, started: "62"},
		{name: "retyped, and the program changed it since", before: `{"tags":{"LevelSP":71.5}}`, after: `{"tags":{"LevelSP":63}}`, log: refusedLine(levelRefused), lastErr: tagsErr,
			want: map[string]string{contract.LostType: "LevelSP"}},
		{name: "no save in time", before: `{"tags":{"LevelSP":71.5}}`, log: refusedLine(levelRefused), lastErr: tagsErr,
			want: map[string]string{contract.LostType: "LevelSP", contract.LostNotCompared: ""}},
		{name: "gone", before: `{"tags":{"Old":8.5},"locals":{"main":{"Runs":3}},"members":{"P1":{"SP":{"type":"REAL","value":4}}}}`, after: `{"tags":{}}`,
			want: map[string]string{contract.LostGone: "Old P1.SP main.Runs"}},
		{name: "a null now is not gone, and a null before was no value", before: `{"tags":{"A":1.5,"B":null}}`, after: `{"tags":{"A":null}}`},
		{name: "a line with a name that we hadn't", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":1}}`,
			log: refusedLine(`tag=Forged type=DINT saved=1 keeps=2 refused=1 error=x`)},
		{name: "a line with another value than we had", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":5}}`,
			log: refusedLine(`tag=A type=DINT saved=9 keeps=5 refused=1 error=x`)},
		{name: "a line for a value that is as it was", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":1}}`,
			log: refusedLine(`tag=A type=DINT saved=1 keeps=5 refused=1 error=x`)},
		{name: "a line that lies about the start", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":7}}`,
			log: refusedLine(`tag=A type=DINT saved=1 keeps=5 refused=1 error=x`), want: map[string]string{contract.LostType: "A"}},
		{name: "the line in another text", before: `{"tags":{"LevelSP":71.5}}`, after: `{"tags":{"LevelSP":62}}`,
			log: "2026/12/24 06:08:29 INFO note text=\"" + strings.TrimSpace(refusedLine(strings.ReplaceAll(levelRefused, `"`, `\"`))) + "\"\n"},
		{name: "the line behind other text", before: `{"tags":{"LevelSP":71.5}}`, after: `{"tags":{"LevelSP":62}}`, log: "note " + refusedLine(levelRefused)},
		{name: "a further attribute", before: `{"tags":{"LevelSP":71.5}}`, after: `{"tags":{"LevelSP":62}}`, log: refusedLine(levelRefused + " more=1")},
		{name: "naut counts more than it names", before: `{"tags":{"LevelSP":71.5}}`, after: `{"tags":{"LevelSP":62}}`,
			log: refusedLine(strings.Replace(levelRefused, "refused=1", "refused=2", 1)), lastErr: tagsErr,
			want: map[string]string{contract.LostType: "LevelSP", contract.LostSome: ""}, started: "62"},
		{name: "naut counts and the log is gone", before: `{"tags":{"LevelSP":71.5}}`, after: `{"tags":{"LevelSP":62}}`, lastErr: tagsErr,
			want: map[string]string{contract.LostSome: ""}},
		{name: "a save that failed is no lost value", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":1}}`, lastErr: "no space left on device"},
		{name: "nor is a program edit", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":1}}`, lastErr: `retained program for unknown task "x"`},
		{name: "unread", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":1}}`, log: unread, lastErr: "unexpected end", want: map[string]string{contract.LostAll: ""}},
		{name: "unread, says only the log", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":1}}`, log: unread},
		{name: "unread, and nobody else to ask", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":1}}`, log: unread, unknown: true, want: map[string]string{contract.LostSome: ""}},
		{name: "nobody to ask, and the log is whole", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":2}}`, unknown: true},
		{name: "nobody to ask, and the log was cut", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":2}}`, log: cutLine + "\n", unknown: true,
			want: map[string]string{contract.LostNotCompared: ""}},
		{name: "the log was cut, and naut says that nothing was refused", before: `{"tags":{"A":1}}`, after: `{"tags":{"A":2}}`, log: cutLine + "\n"},
		{name: "a substitute that naut ended", before: `{"substitutes":{"entries":[{"id":7,"name":"PT","untilMs":99999999999999}]}}`, after: `{}`, log: sub,
			want: map[string]string{contract.LostSubstitute: "PT"}},
		{name: "one that a person ended", before: `{"substitutes":{"entries":[{"id":7,"name":"PT","untilMs":99999999999999}]}}`, after: `{}`},
		{name: "one that was over", before: `{"substitutes":{"entries":[{"id":7,"name":"PT","untilMs":5}]}}`, after: `{}`, log: sub},
		{name: "a member", before: `{"members":{"P1":{"[1].SP":{"type":"REAL","value":4}}}}`, after: `{"members":{"P1":{"[1].SP":{"type":"DINT","value":0}}}}`,
			log:  "2026/12/24 06:08:29 WARN " + memberMsg + ` member=P1[1].SP why="its type changed from REAL to DINT"` + "\n",
			want: map[string]string{contract.LostType: "P1[1].SP"}},
		{name: "a long text is cut as naut cuts it", before: `{"tags":{"Txt":` + long + `}}`, after: `{"tags":{"Txt":0}}`,
			log:  refusedLine(`tag=Txt type=DINT saved=` + fmt.Sprintf("%q", clipped(json.RawMessage(long))) + ` keeps=0 refused=1 error=x`),
			want: map[string]string{contract.LostType: "Txt"}, started: "0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "log")
			if err := os.WriteFile(path, []byte(c.log), 0o600); err != nil {
				t.Fatal(err)
			}
			var after *savedState
			if c.after != "" {
				a := parsed(t, c.after)
				after = &a
			}
			l, vs := lost(parsed(t, c.before), after, readLoad(path), c.lastErr, !c.unknown, time.Now())
			if c.want == nil {
				c.want = map[string]string{}
			}
			if got := kindsOf(l); !reflect.DeepEqual(got, c.want) || (l == nil) != (len(c.want) == 0) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			if started := ""; len(vs) > 0 {
				if started = string(vs[0].Started); started != c.started {
					t.Fatalf("started at %q, want %q", started, c.started)
				}
			}
		})
	}
}

// apply3 applies c3, a healthy version that saves after once it runs, and whose naut logs log.
func (s *savedHost) apply3(after, log string) contract.UnitApply {
	s.t.Helper()
	h := s.h
	go func() {
		for range 2000 {
			if h.Running()["u"] == "c3" {
				f, err := os.OpenFile(h.logPath("u"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
				if err == nil {
					f.WriteString(log)
					f.Close()
				}
				if after != "" {
					s.saves(after)
				}
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	return s.apply("c3", "c1", nil)
}

const spRefused = `tag=SP type=DINT saved=71.5 keeps=86420 refused=1 error="tag SP: want INT, got a number"`

func TestAnApplySaysWhatWasLost(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	ua := s.apply3(`{"tags":{"SP":86420}}`, refusedLine(spRefused))
	want := map[string]string{contract.LostType: "SP", contract.LostGone: "Pulses"}
	if !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), want) || ua.Lost.N == 0 || ua.Lost.At.IsZero() {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
	b, _ := json.Marshal(ua)
	for _, v := range []string{"71.5", "86420", "9007199254740993"} {
		if strings.Contains(string(b), v) {
			t.Errorf("the result gives %s away: %s", v, b)
		}
	}
	vs, why := s.h.LostValues(s.h.Ctx, "u", "c3", *ua.Lost)
	if why != "" || len(vs) != 2 || string(vs[0].Was) != "9007199254740993" || string(vs[1].Was) != "71.5" || string(vs[1].Started) != "86420" {
		t.Fatalf("values: %+v %q", vs, why)
	}
	if fi, err := os.Stat(s.h.lostPath("u", ua.Lost.N)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the file with the values: %v %v", fi, err)
	}
	other := *ua.Lost
	other.At = other.At.Add(time.Second)
	if vs, _ := s.h.LostValues(s.h.Ctx, "u", "c3", other); vs != nil {
		t.Fatalf("another copy's with the same number: %+v", vs)
	}
	if vs, _ := s.h.LostValues(s.h.Ctx, "u", "c9", *ua.Lost); vs != nil {
		t.Fatalf("another commit's: %+v", vs)
	}
}

func TestNothingLostSaysNothing(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if ua := s.apply3(stateB, ""); !ua.OK || ua.Lost != nil {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
}

// Without anything saved there is nothing to wait for; with something, the wait has an end.
func TestTheWaitForTheFirstSave(t *testing.T) {
	s := newSavedHost(t)
	s.apply("c1", "", nil)
	s.saves(`{"tags":{}}`)
	begun := time.Now()
	if ua := s.apply3("", ""); !ua.OK || ua.Lost != nil || time.Since(begun) > lostWait {
		t.Fatalf("nothing saved: %+v after %s", ua, time.Since(begun))
	}
	s = newSavedHost(t)
	s.runsA()
	begun = time.Now()
	ua := s.apply3("", "")
	if !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), map[string]string{contract.LostNotCompared: ""}) || time.Since(begun) > 20*time.Second {
		t.Fatalf("no save: %+v, lost %+v after %s", ua, ua.Lost, time.Since(begun))
	}
}

// A look that was cut short is no answer: the next start of Cuttle looks again, in the lines
// that the first load left in the log.
func TestAfterADeathTheNextStartSaysWhatWasLost(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	ctx := s.h.Ctx
	var stop func()
	s.h.Ctx, stop = context.WithCancel(ctx)
	k, err := s.start3(s.h.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.h.read["u"] {
		t.Fatal("the lines of this load may be cut before they were read")
	}
	// naut names one of two.
	os.WriteFile(s.h.logPath("u"), []byte(refusedLine(strings.Replace(spRefused, "refused=1", "refused=2", 1))), 0o600)
	stop()
	if l, _, err := s.h.Lost(s.h.Ctx, "u", "c3", k); l != nil || !errors.Is(err, contract.ErrCutOff) {
		t.Fatalf("cut short: %+v %v", l, err)
	}
	s.leftover(`{"tags":{"SP":86420,"Pulses":9007199254740993}}`)
	s.again()
	s.h.Ctx = ctx
	k, err = s.start3(s.h.Ctx)
	if err != nil || !k.Own {
		t.Fatalf("%+v %v", k, err)
	}
	s.saves(`{"tags":{"SP":86420,"Pulses":9007199254740993} }`)
	// This start's naut has no trouble with the saved values: that says nothing of the first load.
	want := map[string]string{contract.LostType: "SP", contract.LostSome: ""}
	for range 2 { // and the same again from the file, whatever became of the log
		if l, _, err := s.h.Lost(s.h.Ctx, "u", "c3", k); err != nil || !reflect.DeepEqual(kindsOf(l), want) {
			t.Fatalf("lost %+v %v", l, err)
		}
		os.WriteFile(s.h.logPath("u"), nil, 0o600)
	}
}

// The same, and the log was cut meanwhile: nobody can say whether a value that differs was
// refused.
func TestALogThatWasCutIsSaid(t *testing.T) {
	for after, want := range map[string]map[string]string{
		`{"tags":{"SP":86420,"Pulses":9007199254740993} }`: {contract.LostNotCompared: ""},
		`{"tags":{"SP":71.5,"Pulses":9007199254740993} }`:  {},
	} {
		s := newSavedHost(t)
		s.runsA()
		if _, err := s.start3(s.h.Ctx); err != nil {
			t.Fatal(err)
		}
		s.leftover(after)
		s.again()
		k, err := s.start3(s.h.Ctx)
		if err != nil || !k.Own {
			t.Fatalf("%+v %v", k, err)
		}
		os.WriteFile(s.h.logPath("u"), make([]byte, 4*maxLog+1), 0o600)
		s.h.TrimLogs()
		s.saves(after + " ")
		if l, _, err := s.h.Lost(s.h.Ctx, "u", "c3", k); err != nil || !reflect.DeepEqual(kindsOf(l), want) {
			t.Errorf("%s: %+v %v, want %v", after, l, err, want)
		}
	}
}

// Without a log, or with something else in its place, nobody can say what naut refused.
func TestNoLogIsSaid(t *testing.T) {
	dir := t.TempDir()
	if !readLoad(filepath.Join(dir, "none")).blind || !readLoad(dir).blind {
		t.Error("no log, or a folder, passes for a log without lines")
	}
	path := filepath.Join(dir, "log")
	os.WriteFile(path, nil, 0o600)
	if readLoad(path).blind {
		t.Error("an empty log is what a load without trouble leaves")
	}
}

// bare lets the named commits have no retain: section, and gone be missing from the repo.
func (s *savedHost) bare(gone string, commits ...string) {
	export := s.h.Export
	s.h.Export = func(ctx context.Context, commit, dir string) error {
		if commit == gone {
			return errors.New("no such commit")
		}
		err := export(ctx, commit, dir)
		if err == nil && slices.Contains(commits, commit) {
			err = os.WriteFile(filepath.Join(dir, "units", "u", "nautilus.yaml"), []byte("name: u\n"), 0o600)
		}
		return err
	}
}

// A version without retain: never saves: nobody waits for it, and every value is named. The
// next one without it lost nothing: the values were gone before, and its revert has none.
func TestAVersionThatSavesNothing(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3", "c4")
	ua := s.apply("c3", "c1", nil)
	want := map[string]string{contract.LostGone: "Pulses SP", contract.LostNoStore: ""}
	if !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), want) {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
	for _, c := range [][2]string{{"c4", "c3"}, {"c3", "c4"}} {
		if ua := s.apply(c[0], c[1], nil); !ua.OK || ua.Lost != nil {
			t.Fatalf("%s after %s: %+v, lost %+v", c[0], c[1], ua, ua.Lost)
		}
	}
	if d, _ := os.ReadDir(filepath.Join(s.h.StateDir, "exports")); len(d) != 1 {
		t.Errorf("%d exports, want the running one", len(d))
	}
}

// Whether the version before saved can't be read: the names, and no word of a revert.
func TestAVersionThatSavesNothingAfterOneUnknown(t *testing.T) {
	want := map[string]string{contract.LostGone: "Pulses SP", contract.LostNoStoreUnsure: ""}
	s := newSavedHost(t)
	s.runsA()
	s.bare("c1", "c3")
	if ua := s.apply("c3", "", nil); !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), want) {
		t.Errorf("not in the repo: %+v, lost %+v", ua, ua.Lost)
	}
	s = newSavedHost(t) // the first copy of this state names no version
	os.MkdirAll(filepath.Dir(s.h.retainPath("u")), 0o700)
	os.WriteFile(s.h.retainPath("u"), []byte(stateA), 0o600)
	s.bare("", "c3", "unknown") // a branch may have that name
	if ua := s.apply("c3", "", nil); !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), want) {
		t.Errorf("no name: %+v, lost %+v", ua, ua.Lost)
	}
}

// endsAt is a context that is over from the n-th time that somebody asks.
type endsAt struct {
	context.Context
	n int
}

func (c *endsAt) Err() error {
	if c.n--; c.n <= 0 {
		return context.Canceled
	}
	return nil
}

// A look that was cut short isn't kept, whoever cut it.
func TestALookThatWasCutShortIsNotKept(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	k, err := s.start3(s.h.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	over, cancel := context.WithCancel(s.h.Ctx)
	cancel()
	if l, _, err := s.h.Lost(over, "u", "c3", k); err != nil || !reflect.DeepEqual(kindsOf(l), map[string]string{contract.LostNotCompared: ""}) {
		t.Errorf("the apply was cancelled: %+v %v", l, err)
	}
	// The save is there, the unit doesn't answer, and Cuttle ends right after the save was read.
	s.saves(stateB + " ")
	s.h.mu.Lock()
	os.WriteFile(filepath.Join(s.h.roots["u"], "answer"), []byte("500"), 0o600)
	s.h.mu.Unlock()
	ctx := s.h.Ctx
	s.h.Ctx = &endsAt{ctx, 2}
	l, _, err := s.h.Lost(ctx, "u", "c3", k)
	s.h.Ctx = ctx
	if l != nil || !errors.Is(err, contract.ErrCutOff) {
		t.Errorf("Cuttle ended: %+v %v", l, err)
	}
	if all, _ := filepath.Glob(filepath.Join(s.h.beforeDir("u"), "*.lost")); len(all) != 0 {
		t.Errorf("kept: %q", all)
	}
}

func TestSavesNothing(t *testing.T) {
	dir := t.TempDir()
	h := &NautHost{places: map[string]savesAnswer{"u": saves(dir)}}
	if h.savesNothing("u") || h.savesNothing("x") {
		t.Error("no manifest says nothing")
	}
	for body, want := range map[string]bool{"name: a\n": true, "name: a\nretain:\n": true, "name: a\nretain: {}\n": false,
		"name: a\nretain: ~\n": true, "x: &x ~\nretain: *x\n": true, "name: a\nretain: { file: x.json }\n": true, "x: &x { file: x.json }\nretain: { <<: *x }\n": true,
		"name: a\nretain: { file: ./retain.json }\n": false, "name: a\nretain: { file: }\n": false, "name: a\nretain: [x]\n": false, "a: [\n": false, "": false} {
		os.WriteFile(filepath.Join(dir, "nautilus.yaml"), []byte(body), 0o600)
		h.places["u"] = saves(dir)
		if got := h.savesNothing("u"); got != want {
			t.Errorf("%q: %v", body, got)
		}
	}
}

// start3 stops what runs and starts c3, as an apply does.
func (s *savedHost) start3(ctx context.Context) (reconcile.Kept, error) {
	s.t.Helper()
	if s.h.Running()["u"] != "" {
		if err := s.h.Stop("u"); err != nil {
			s.t.Fatal(err)
		}
	}
	return s.h.StartKeep(ctx, "u", "c3", false)
}

// No trouble with the list may turn a healthy unit back.
func TestTroubleWithTheListLeavesTheUnitAlone(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	onStep(t, "copied", func() { os.MkdirAll(s.h.lostPath("u", 1), 0o700); os.MkdirAll(s.h.lostPath("u", 2), 0o700) })
	ua := s.apply3(`{"tags":{"Pulses":9007199254740993}}`, "")
	if !ua.OK || ua.RolledBack || kindsOf(ua.Lost)[contract.LostGone] != "SP" {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
	if vs, why := s.h.LostValues(s.h.Ctx, "u", "c3", *ua.Lost); vs != nil || why != "" {
		t.Fatalf("%+v %q", vs, why)
	}
}

func TestTrimLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "u.log")
	f := openLog(path)
	if f == nil {
		t.Fatal("no log")
	}
	defer f.Close()
	f.WriteString(strings.Repeat("a", 90) + strings.Repeat("b", 20))
	if err := trimLog(path, 200); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); len(b) != 110 {
		t.Fatalf("cut too early: %d", len(b))
	}
	if err := trimLog(path, 50); err != nil {
		t.Fatal(err)
	}
	f.WriteString("next\n") // the controller goes on writing
	if b, _ := os.ReadFile(path); string(b) != cutLine+"\nnext\n" {
		t.Fatalf("the log: %q", b)
	}
	if b, _ := os.ReadFile(path + ".1"); string(b) != strings.Repeat("a", 30)+strings.Repeat("b", 20) {
		t.Fatalf("what was cut: %q", b)
	}
	// Nothing that isn't a plain file is opened.
	link := filepath.Join(t.TempDir(), "l.log")
	os.Symlink(path, link)
	if g := openLog(link); g != nil {
		t.Fatal("a link was opened")
	}
}

// The load's lines stay in the log until they were read.
func TestALogIsNotCutBeforeItWasRead(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	big := make([]byte, maxLog+1)
	os.WriteFile(s.h.logPath("u"), big, 0o600)
	size := func() int64 { fi, _ := os.Stat(s.h.logPath("u")); return fi.Size() }
	s.h.mu.Lock()
	s.h.read["u"] = false
	s.h.mu.Unlock()
	if s.h.TrimLogs(); size() != maxLog+1 {
		t.Fatal("cut before it was read")
	}
	s.h.logRead("u")
	if s.h.TrimLogs(); size() != int64(len(cutLine)+1) {
		t.Fatal("not cut")
	}
}

func TestOnlyTheNewestListsStay(t *testing.T) {
	h := &NautHost{StateDir: t.TempDir()}
	os.MkdirAll(h.beforeDir("u"), 0o700)
	for n := 1; n <= keepLost+2; n++ {
		os.WriteFile(h.lostPath("u", n), nil, 0o600)
	}
	h.pruneLost("u")
	if _, err := os.Stat(h.lostPath("u", 2)); err == nil {
		t.Error("the second is still there")
	}
	if _, err := os.Stat(h.lostPath("u", 3)); err != nil {
		t.Error("the third is gone")
	}
}

// Nobody gets the values who couldn't read the unit's live ones: it asks for a sign-in, it says
// nothing, or it is stopped and didn't show them when it ran.
func TestWhoGetsTheLostValues(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	ua := s.apply3(`{"tags":{"Pulses":9007199254740993}}`, "")
	if !ua.OK || ua.Lost == nil {
		t.Fatalf("%+v", ua)
	}
	s.h.mu.Lock()
	answer := filepath.Join(s.h.roots["u"], "answer")
	s.h.mu.Unlock()
	check := func(what string, n int, why string) {
		t.Helper()
		if vs, w := s.h.LostValues(s.h.Ctx, "u", "c3", *ua.Lost); len(vs) != n || w != why {
			t.Errorf("%s: %+v %q", what, vs, w)
		}
	}
	check("open", 1, "")
	for code, why := range map[string]string{"401": LostSignIn, "403": LostSignIn, "500": LostNoWord} {
		os.WriteFile(answer, []byte(code), 0o600)
		check(code, 0, why)
	}
	os.Remove(answer)
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	check("stopped, and it was open", 1, "")
	s = newSavedHost(t)
	s.runsA()
	onStep(t, "copied", func() {
		dirs, _ := filepath.Glob(filepath.Join(s.h.StateDir, "exports", "*", "units", "u"))
		for _, d := range dirs {
			os.WriteFile(filepath.Join(d, "answer"), []byte("401"), 0o600)
		}
	})
	if ua = s.apply3(`{"tags":{"Pulses":9007199254740993}}`, ""); !ua.OK || ua.Lost == nil {
		t.Fatalf("%+v", ua)
	}
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	check("stopped, and it asked for a sign-in", 0, LostNoWord)
}

func TestASavedFileThatCantBeReadIsSaid(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	os.Remove(s.h.retainPath("u"))
	os.Mkdir(s.h.retainPath("u"), 0o700)
	ua := s.apply("c3", "", nil)
	if !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), map[string]string{contract.LostAll: ""}) {
		t.Fatalf("%+v, lost %+v", ua, ua.Lost)
	}
}
