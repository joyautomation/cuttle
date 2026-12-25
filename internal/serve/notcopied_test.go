package serve

// Saved values that are too large to copy, or whose copy can't be written: it is said while
// the unit runs, and the copy made before stays.

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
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
	if ua.OK || !ua.Untouched || ua.Commit != "c1" || !strings.Contains(ua.Error, "over 16 MiB") || !strings.Contains(ua.Error, "Restarting Cuttle applies the change") {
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
	l, err := s.h.Lost(s.h.Ctx, "u", "c3", k)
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
