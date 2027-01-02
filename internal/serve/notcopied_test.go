package serve

// Saved values that are too large to copy, or whose copy can't be written: it is said while
// the unit runs, and the copy made before stays.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
)

// sized is state padded to n bytes, as naut's indented save of many values is.
func sized(state string, n int) string {
	return state + strings.Repeat(" ", n-len(state))
}

func (s *savedHost) copied() string {
	b, _ := os.ReadFile(s.h.retainPath("u"))
	return string(b)
}

func TestTheCapOfTheSavedValues(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	said := logs(t)
	just := sized(stateB, MaxSaved)
	s.saves(just)
	s.h.SaveRetain()
	if s.copied() != just || s.h.NotCopied("u") != nil {
		t.Fatalf("at the cap: %d bytes copied, %+v", len(s.copied()), s.h.NotCopied("u"))
	}
	fi, err := os.Stat(s.h.retainPath("u"))
	if err != nil {
		t.Fatal(err)
	}

	s.saves(sized(stateA, MaxSaved+1))
	for range 3 {
		s.h.SaveRetain()
	}
	if s.copied() != just {
		t.Fatal("over the cap, the copy made before changed")
	}
	n := s.h.NotCopied("u")
	if n == nil || n.Why != contract.NotCopiedTooBig || n.Copy == nil || !n.Copy.Equal(fi.ModTime()) {
		t.Fatalf("over the cap: %+v", n)
	}
	if got := strings.Count(said.String(), "are not copied"); got != 1 {
		t.Errorf("said %d times: %s", got, said.String())
	}

	// An apply doesn't stop the unit: its next start would be on older values.
	ua := s.apply("c3", "c1", nil)
	if ua.OK || !ua.Untouched || ua.Commit != "c1" || !strings.Contains(ua.Error, "over 16 MiB") || !strings.Contains(ua.Error, "Restarting Reef applies the change") {
		t.Fatalf("apply over the cap: %+v", ua)
	}
	if want := "the copy written " + fi.ModTime().Format("2006-01-02 15:04 MST"); !strings.Contains(ua.Error, want) {
		t.Errorf("the refusal doesn't name %q: %s", want, ua.Error)
	}

	s.saves(stateA)
	s.h.SaveRetain()
	if s.copied() != stateA || s.h.NotCopied("u") != nil {
		t.Fatalf("small again: %d bytes copied, %+v", len(s.copied()), s.h.NotCopied("u"))
	}
	if got := strings.Count(said.String(), "are copied again"); got != 1 {
		t.Errorf("said %d times: %s", got, said.String())
	}
}

func TestACopyThatCantBeWrittenIsSaid(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	said := logs(t)
	testHookWrite = func(path string) error {
		if path == s.h.retainPath("u") {
			return errors.New("no room (this test's)")
		}
		return nil
	}
	t.Cleanup(func() { testHookWrite = func(string) error { return nil } })
	s.saves(stateB)
	s.h.SaveRetain()
	s.h.SaveRetain()
	if n := s.h.NotCopied("u"); n == nil || n.Why != contract.NotCopiedFailed || n.Copy == nil || s.copied() != stateA {
		t.Fatalf("%+v, copy %s", n, s.copied())
	}
	if got := strings.Count(said.String(), "are not copied"); got != 1 {
		t.Errorf("said %d times: %s", got, said.String())
	}
	// The run ends, and so does what is said of its copies.
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if n := s.h.NotCopied("u"); n != nil {
		t.Errorf("after the stop: %+v", n)
	}
}

// Between the old cap of 4 MiB and the new one, a roll-back still starts on the copy, whole.
func TestARollBackOfLargeSavedValues(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	large := sized(stateA, 5<<20)
	s.saves(large)
	s.failedSaves()
	ua := s.apply("c2", "c1", nil)
	if ua.OK || !ua.RolledBack || ua.NoCopy || ua.Undone == nil || !ua.Undone.Back {
		t.Fatalf("%+v", ua)
	}
	for _, l := range ua.Undone.Lines {
		if l.Kind == contract.UndoneUnknown {
			t.Errorf("what the roll-back undid is not known: %+v", ua.Undone.Lines)
		}
	}
	if s.has() != large {
		t.Errorf("the old version started on %d bytes, not the %d that it saved", len(s.has()), len(large))
	}
}

// A run that is over is not said to be copied or not: its file is kept, and that is logged.
func TestALeftoverOverTheCapIsNotSaidOfTheNewRun(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	said := logs(t)
	s.saves(sized(stateB, MaxSaved+1))
	s.again()
	if ua := s.apply("c1", "", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	s.h.SaveRetain()
	if n := s.h.NotCopied("u"); n != nil {
		t.Errorf("of the new run: %+v", n)
	}
	if got := s.keptIn(); !reflect.DeepEqual(got, []string{stateB}) {
		t.Errorf("the file of the run that was left is not named: %v", got)
	}
	got := said.String()
	if strings.Count(got, "could not be copied") != 1 || strings.Contains(got, "are not copied") || strings.Contains(got, "copied again") {
		t.Error(got)
	}
}

// Between 4 MiB and the cap, what a change didn't take over is still compared.
func TestWhatLargeSavedValuesLost(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.saves(sized(`{"tags":{"SP":71.5,"Old":8.5}}`, 5<<20))
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	k, err := s.start3(s.h.Ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.saves(sized(`{"tags":{"SP":71.5}}`, 5<<20))
	l, _, err := s.h.Lost(s.h.Ctx, "u", "c3", k)
	if got := kindsOf(l); err != nil || got[contract.LostGone] != "Old" {
		t.Errorf("%v %v", got, err)
	}
}

// And a list of them that is as large is read back.
func TestALargeListOfLostValuesIsRead(t *testing.T) {
	h := &NautHost{StateDir: t.TempDir()}
	b := []byte(sized(`{"commit":"c3"}`, 5<<20))
	if err := writeSynced(h.lostPath("u", 1), b); err != nil {
		t.Fatal(err)
	}
	if f, ok := h.readLost("u", 1); !ok || f.Commit != "c3" {
		t.Errorf("%+v %v", f, ok)
	}
}

// The copy that an apply makes of its own says to the page what the timer would.
func TestTheCopyOfAnApplyIsSaidToo(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.saves(sized(stateB, MaxSaved+1))
	if ua := s.apply("c3", "c1", nil); !ua.Untouched {
		t.Fatalf("%+v", ua)
	}
	if n := s.h.NotCopied("u"); n == nil || n.Why != contract.NotCopiedTooBig {
		t.Fatalf("%+v", n)
	}
}

// A copy that can't be looked at is not said to be missing.
func TestACopyThatCantBeReadIsNotSaidToBeMissing(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	dir := filepath.Dir(s.h.retainPath("u"))
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o600); err != nil { // nothing under it can be looked at
		t.Fatal(err)
	}
	s.saves(sized(stateB, MaxSaved+1))
	err := s.h.TryKeep("u")
	if err == nil || !strings.Contains(err.Error(), "can't be read now") || strings.Contains(err.Error(), "initial values") {
		t.Errorf("the refusal: %v", err)
	}
	if n := s.h.NotCopied("u"); n == nil || !n.Unread || n.Copy != nil {
		t.Errorf("the notice: %+v", n)
	}
}

// What an earlier roll-back undid is still listed when the values are past 4 MiB.
func TestTheEarlierRollBackOfLargeSavedValuesIsListed(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	before := sized(stateA, 5<<20)
	s.saves(before)
	onStep(t, "copied", func() { s.waitSaves(sized(stateB, 5<<20)) })
	if ua := s.apply("c2", "c1", nil); !ua.RolledBack {
		t.Fatalf("%+v", ua)
	}
	// The next serve, with no apply that was OK in between: its first list of the unit holds
	// what was undone before it.
	s.again()
	ua := s.apply("c2", "", map[string]string{"u": "c1"})
	if !ua.RolledBack || ua.Undone == nil {
		t.Fatalf("%+v", ua)
	}
	want := contract.UndoneLine{Kind: contract.UndoneRest, Names: []string{"SP"}}
	if !slices.ContainsFunc(ua.Undone.Lines, func(l contract.UndoneLine) bool { return reflect.DeepEqual(l, want) }) {
		t.Errorf("what the first roll-back undid is not listed: %+v", ua.Undone.Lines)
	}
}

// A file that holds more than its size said is not read past the cap.
func TestAReadStopsAtTheCap(t *testing.T) {
	// A file of /proc says it is empty.
	if _, err := readCapped("/proc/self/status", 10); !errors.Is(err, errTooBig) {
		t.Error(err)
	}
}

// keptIn is what the files of the unit's kept runs hold, without their padding.
func (s *savedHost) keptIn() (out []string) {
	s.t.Helper()
	for _, k := range s.h.Kept("u") {
		b, err := os.ReadFile(filepath.Join(s.h.StateDir, k.File))
		if err != nil {
			s.t.Fatal(err)
		}
		out = append(out, strings.TrimSpace(string(b)))
	}
	return out
}

func (s *savedHost) exports() int {
	e, _ := os.ReadDir(filepath.Join(s.h.StateDir, "exports"))
	return len(e)
}

// endsOver is a run that saves state, too large to copy, and ends; then the unit starts again.
func (s *savedHost) endsOver(state string) {
	s.t.Helper()
	s.saves(sized(state, MaxSaved+1))
	if err := s.h.Stop("u"); err != nil {
		s.t.Fatal(err)
	}
	if ua := s.apply("c1", "", nil); !ua.OK {
		s.t.Fatalf("%+v", ua)
	}
}

func (s *savedHost) keptAre(what string, want ...string) {
	s.t.Helper()
	if got := s.keptIn(); !reflect.DeepEqual(got, want) {
		s.t.Fatalf("%s: kept %v, not %v", what, got, want)
	}
}

func TestWhichKeptFilesStay(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	if k := s.h.Kept("u"); k != nil {
		t.Fatalf("nothing failed: %+v", k)
	}
	s.endsOver(`{"n":1}`)
	k := s.h.Kept("u")
	if len(k) != 1 || k[0].Copy == nil || k[0].Size != MaxSaved+1 || k[0].Replaceable {
		t.Fatalf("the first one: %+v", k)
	}
	// Ten rounds of one trouble: each run goes on a small copy, which works, then grows again.
	for i := 2; i <= 11; i++ {
		s.saves(sized(stateA, 100+i)) // a copy that works, of a run after a kept one
		s.h.SaveRetain()
		if s.h.NotCopied("u") != nil || s.copied() != sized(stateA, 100+i) {
			t.Fatalf("round %d: not copied", i)
		}
		s.endsOver(fmt.Sprintf(`{"n":%d}`, i))
		s.keptAre("in one trouble", `{"n":1}`, fmt.Sprintf(`{"n":%d}`, i))
		if s.exports() != 3 {
			t.Fatalf("round %d: %d exports", i, s.exports())
		}
	}
	if k := s.h.Kept("u"); k[0].Replaceable || !k[1].Replaceable {
		t.Errorf("which may be replaced: %+v", k)
	}

	// A run that ends well, and a copy of the next one: the trouble is over.
	s.saves(stateA)
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	s.keptAre("a good stop removes nothing", `{"n":1}`, `{"n":11}`)
	s.apply("c1", "", nil)
	s.saves(stateB)
	s.h.SaveRetain()
	if k := s.h.Kept("u"); k[1].Replaceable {
		t.Errorf("after it: %+v", k)
	}
	s.endsOver(`{"m":1}`)
	s.keptAre("a new one", `{"n":1}`, `{"n":11}`, `{"m":1}`)
	s.endsOver(`{"m":2}`)
	s.endsOver(`{"m":3}`)
	s.keptAre("and only its own newest is replaced", `{"n":1}`, `{"n":11}`, `{"m":1}`, `{"m":3}`)

	// A person takes the files: nothing more is said of them.
	for _, k := range s.h.Kept("u") {
		if err := os.RemoveAll(filepath.Join(s.h.StateDir, "exports", strings.Split(k.File, "/")[1])); err != nil {
			t.Fatal(err)
		}
	}
	if k := s.h.Kept("u"); k != nil {
		t.Errorf("%+v", k)
	}
}

// twoOfOneTrouble is a unit that two runs in a row have left with values not copied.
func twoOfOneTrouble(t *testing.T) *savedHost {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.endsOver(`{"n":1}`)
	s.endsOver(`{"n":2}`)
	return s
}

// failWrites makes every write of path fail, until the returned call.
func failWrites(t *testing.T, path string) func() {
	testHookWrite = func(p string) error {
		if p == path {
			return errors.New("no room (this test's)")
		}
		return nil
	}
	undo := func() { testHookWrite = func(string) error { return nil } }
	t.Cleanup(undo)
	return undo
}

// goodEnd stops the run with values that are copied, and starts the unit again.
func (s *savedHost) goodEnd(state string) {
	s.t.Helper()
	s.saves(state)
	if err := s.h.Stop("u"); err != nil {
		s.t.Fatal(err)
	}
	s.starts()
}

func (s *savedHost) starts() {
	s.t.Helper()
	if ua := s.apply("c1", "", nil); !ua.OK {
		s.t.Fatalf("%+v", ua)
	}
}

// stopsOver ends the run with values that are too large to copy.
func (s *savedHost) stopsOver(state string) {
	s.t.Helper()
	s.saves(sized(state, MaxSaved+1))
	if err := s.h.Stop("u"); err != nil {
		s.t.Fatal(err)
	}
}

func TestAGoodStopAndANewStartBeginANewPeriod(t *testing.T) {
	s := twoOfOneTrouble(t)
	s.goodEnd(stateB) // and copies nothing after: what it saves is what was copied
	if k := s.h.Kept("u"); k[1].Replaceable {
		t.Errorf("after it: %+v", k)
	}
	s.endsOver(`{"n":3}`)
	s.keptAre("a new one", `{"n":1}`, `{"n":2}`, `{"n":3}`)
}

// Whatever can't be written while the mark is closed to Reef, what an ended period
// kept stays.
func TestAGoodStopWithTheMarkNotWritableKeepsTheFiles(t *testing.T) {
	s := twoOfOneTrouble(t)
	undo := failWrites(t, s.h.markPath("u"))
	s.goodEnd(stateA)
	undo()
	s.saves(stateB)
	s.h.SaveRetain()
	s.endsOver(`{"n":3}`)
	s.keptAre("nothing removed", `{"n":1}`, `{"n":2}`, `{"n":3}`)
}

func TestACopyWithTheMarkNotWritableKeepsTheFiles(t *testing.T) {
	s := twoOfOneTrouble(t)
	s.goodEnd(stateA)
	undo := failWrites(t, s.h.markPath("u"))
	s.saves(stateB)
	s.h.SaveRetain()
	undo()
	s.h.SaveRetain()
	s.endsOver(`{"n":3}`)
	s.keptAre("nothing removed", `{"n":1}`, `{"n":2}`, `{"n":3}`)
}

func TestADeathAfterACopyKeepsTheFiles(t *testing.T) {
	s := twoOfOneTrouble(t)
	s.goodEnd(stateA)
	s.saves(stateB)
	if err := writeSynced(s.h.retainPath("u"), []byte(stateB)); err != nil {
		t.Fatal(err)
	}
	s.again()
	s.starts()
	s.endsOver(`{"n":3}`)
	s.keptAre("nothing removed", `{"n":1}`, `{"n":2}`, `{"n":3}`)
}

// The mark can't be written at the end of a kept run: nothing is removed then, or by the
// next such end, whose run didn't come after the one that the mark names last.
func TestAKeptEndThatCantBeNotedKeepsTheFiles(t *testing.T) {
	s := twoOfOneTrouble(t)
	before := s.exports()
	s.saves(sized(`{"n":3}`, MaxSaved+1))
	undo := failWrites(t, s.h.markPath("u"))
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	undo()
	s.starts()
	s.keptAre("as it was", `{"n":1}`, `{"n":2}`)
	s.endsOver(`{"n":4}`)
	s.keptAre("nothing removed", `{"n":1}`, `{"n":2}`, `{"n":4}`)
	if s.exports() != before+2 {
		t.Errorf("%d exports after %d", s.exports(), before)
	}
}

// What a start loaded is only said: not noting it changes nothing else.
func TestAStartThatCantBeNotedStillGoesOnWithThePeriod(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.stopsOver(`{"n":1}`)
	if k := s.h.Kept("u"); len(k) != 1 || k[0].Started || k[0].Copy != nil || k[0].Unread {
		t.Fatalf("before a start: %+v", k)
	}
	undo := failWrites(t, s.h.markPath("u"))
	s.starts()
	undo()
	if k := s.h.Kept("u"); k[0].Started {
		t.Errorf("%+v", k)
	}
	s.endsOver(`{"n":2}`)
	s.endsOver(`{"n":3}`)
	s.keptAre("one trouble", `{"n":1}`, `{"n":3}`)
}

func TestAStartThatCantWriteItsRecordKeepsTheFiles(t *testing.T) {
	s := twoOfOneTrouble(t)
	s.stopsOver(`{"n":3}`)
	inTheWay := s.h.recordPath("u") + ".tmp"
	if err := os.Mkdir(inTheWay, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.h.Start(s.h.Ctx, "u", "c1"); err == nil {
		t.Fatal("it started")
	}
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	s.starts()
	// Nothing ran in between, so the next run comes after the kept one.
	s.endsOver(`{"n":4}`)
	s.keptAre("one trouble", `{"n":1}`, `{"n":4}`)
}

// It takes its record back: nothing ran in between, so the next run comes after the kept one.
func TestAStartThatFailsAfterAKeptEndGoesOnWithThePeriod(t *testing.T) {
	s := twoOfOneTrouble(t)
	s.stopsOver(`{"n":3}`)
	sup := s.h.Sup
	s.h.Sup = NewSupervisor(nil) // it starts nothing
	if err := s.h.Start(s.h.Ctx, "u", "c1"); err == nil {
		t.Fatal("it started")
	}
	s.h.Sup = sup
	s.starts()
	s.endsOver(`{"n":4}`)
	s.keptAre("one trouble", `{"n":1}`, `{"n":4}`)
}

func TestADeathAfterTheRecordKeepsTheFiles(t *testing.T) {
	s := twoOfOneTrouble(t)
	s.stopsOver(`{"n":3}`)
	func() {
		defer func() { recover() }()
		onStep(t, "recorded", func() { panic("died") })
		s.h.Start(s.h.Ctx, "u", "c1")
	}()
	s.again()
	s.starts()
	s.endsOver(`{"n":4}`)
	s.keptAre("nothing removed", `{"n":1}`, `{"n":3}`, `{"n":4}`)
}

// The record of a good run can't be renamed: it is still the run before the next one, and
// the older record, of a kept run, must not be taken for it.
func TestARecordThatCantBeRenamedAfterAGoodRunKeepsTheFiles(t *testing.T) {
	s := twoOfOneTrouble(t)
	s.stopsOver(`{"n":3}`) // the older record now names this run
	s.starts()
	undo := failWrites(t, s.h.lastPath("u"))
	s.saves(stateA) // the good run
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	undo()
	// The next serve would otherwise finish the rename before the start reads it.
	undo = failWrites(t, s.h.lastPath("u"))
	s.starts()
	undo()
	s.endsOver(`{"n":4}`)
	s.keptAre("nothing removed", `{"n":1}`, `{"n":3}`, `{"n":4}`)
}

// A record that is there and can't be read says nothing: the older one is not asked.
func TestADamagedRecordIsNotPassedOverForAnOlderOne(t *testing.T) {
	s := twoOfOneTrouble(t)
	s.stopsOver(`{"n":3}`) // the older record now names this run
	if err := os.WriteFile(s.h.recordPath("u"), []byte(`{"exp`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := s.h.nextAfter("u"); got != "" {
		t.Errorf("after %q", got)
	}
}

// A run whose record names another run is not known to come after anything.
func TestAKeptEndWithoutItsOwnRecordKeepsTheFiles(t *testing.T) {
	s := twoOfOneTrouble(t)
	latest := strings.Split(s.h.Kept("u")[1].File, "/")[1]
	b := []byte(`{"export":"other-1","after":"` + latest + `"}`)
	if err := os.WriteFile(s.h.recordPath("u"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	s.endsOver(`{"n":3}`)
	s.keptAre("nothing removed", `{"n":1}`, `{"n":2}`, `{"n":3}`)
}

// What a start loaded is said on the run before it: the copy that it used, not the one
// that was there when the run was found to have ended.
func TestWhatTheStartAfterAKeptRunLoadedIsSaid(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.stopsOver(stateB)
	later := time.Date(2026, 10, 5, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(s.h.retainPath("u"), later, later); err != nil {
		t.Fatal(err)
	}
	s.starts()
	if k := s.h.Kept("u"); len(k) != 1 || !k[0].Started || k[0].Copy == nil || !k[0].Copy.Equal(later) || k[0].Unread {
		t.Errorf("%+v", k)
	}
}

// Exports from before there was a mark are neither named nor removed.
func TestAKeptExportWithoutAMarkIsLeftAlone(t *testing.T) {
	s := newSavedHost(t)
	old := filepath.Join(s.h.StateDir, "exports", "old-1", "units", "u")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, retainFile), []byte(stateA), 0o600); err != nil {
		t.Fatal(err)
	}
	s.runsA()
	s.h.SaveRetain()
	s.endsOver(`{"n":1}`)
	s.endsOver(`{"n":2}`)
	s.endsOver(`{"n":3}`)
	s.keptAre("only what was marked", `{"n":1}`, `{"n":3}`)
	if _, err := os.Stat(filepath.Join(old, retainFile)); err != nil {
		t.Error(err)
	}
}

// A serve that ended after it marked a run, and before it forgot it, finds the run again.
func TestARunThatIsMarkedIsNotRemoved(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.endsOver(`{"n":1}`)
	export := filepath.Join(s.h.StateDir, "exports", strings.Split(s.h.Kept("u")[0].File, "/")[1])
	root := filepath.Join(export, "units", "u")
	// This time its values can be copied.
	if err := os.WriteFile(filepath.Join(root, retainFile), []byte(stateA), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.h.dropExport("u", root, export, savesSome); err != nil {
		t.Fatal(err)
	}
	s.keptAre("still there", stateA)
}

func TestNoKeptFileIsRemovedWithoutTheMark(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.endsOver(`{"n":1}`)
	s.endsOver(`{"n":2}`)
	testHookWrite = func(path string) error {
		if path == s.h.markPath("u") {
			return errors.New("no room (this test's)")
		}
		return nil
	}
	t.Cleanup(func() { testHookWrite = func(string) error { return nil } })
	before := s.exports()
	s.endsOver(`{"n":3}`)
	if got := s.keptIn(); !reflect.DeepEqual(got, []string{`{"n":1}`, `{"n":2}`}) || s.exports() != before+1 {
		t.Fatalf("%v, %d exports after %d", got, s.exports(), before)
	}
}

func TestAPersonWhoTookTheFirstKeptFileLosesNoOther(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.endsOver(`{"n":1}`)
	s.endsOver(`{"n":2}`)
	if err := os.Remove(filepath.Join(s.h.StateDir, s.h.Kept("u")[0].File)); err != nil {
		t.Fatal(err)
	}
	s.endsOver(`{"n":3}`)
	// The folder that the person took the file out of is theirs to remove.
	if got := s.keptIn(); !reflect.DeepEqual(got, []string{`{"n":2}`, `{"n":3}`}) || s.exports() != 4 {
		t.Fatalf("%v, %d exports", got, s.exports())
	}
}

// A sick unit over the cap is restarted by a change; which copy it went on with is said.
func TestASickUnitOverTheCapSaysWhichCopyItStartedOn(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(s.h.retainPath("u"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.h.Start(s.h.Ctx, "u", "c2"); err != nil { // the version that fails its health check
		t.Fatal(err)
	}
	s.saves(sized(stateB, MaxSaved+1))
	if ua := s.apply("c3", "c2", nil); !ua.OK || ua.Untouched {
		t.Fatalf("%+v", ua)
	}
	k := s.h.Kept("u")
	if len(k) != 1 || k[0].Copy == nil || !k[0].Copy.Equal(fi.ModTime()) || s.has() != stateA {
		t.Fatalf("%+v, on %d bytes", k, len(s.has()))
	}
}

// Before anybody approves: a change to a running unit over the cap is not said to fit it.
func TestTheCheckBeforeApprovalOfAUnitOverTheCap(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.saves(sized(stateB, MaxSaved+1))
	s.h.SaveRetain()
	if why, has := s.h.HasSaved("u"); !has || why != contract.SavedOverCap {
		t.Errorf("%q %v", why, has)
	}
	if b, a := s.h.DryBefore("u", t.TempDir()); b != nil || a == nil || a.Why != contract.SavedOverCap {
		t.Errorf("%d bytes, %+v", len(b), a)
	}
}

// A list of kept files that can't be read is set aside, not written over.
func TestAListOfKeptFilesThatCantBeReadIsSetAside(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.endsOver(`{"n":1}`)
	const broken = `{"first":tru`
	if err := os.WriteFile(s.h.markPath("u"), []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	s.endsOver(`{"n":2}`)
	aside, err := filepath.Glob(s.h.markPath("u") + ".bad-*")
	if err != nil || len(aside) != 1 {
		t.Fatalf("%v %v", aside, err)
	}
	if b, _ := os.ReadFile(aside[0]); string(b) != broken || s.exports() != 3 {
		t.Errorf("%s, %d exports", b, s.exports())
	}
}

// A kept run whose record could not be renamed is found again by the next start: it is
// named once.
func TestAKeptRunThatIsFoundAgainIsNamedOnce(t *testing.T) {
	s := twoOfOneTrouble(t)
	undo := failWrites(t, s.h.lastPath("u"))
	s.stopsOver(`{"n":3}`)
	undo()
	s.starts()
	s.keptAre("once each", `{"n":1}`, `{"n":3}`)
}
