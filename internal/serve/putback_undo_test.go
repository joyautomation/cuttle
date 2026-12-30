package serve

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

const (
	hadSP = `{"paramBases":{"SP":50},"paramEdits":{"SP":{"by":"q","atMs":5}},"tags":{"SP":86420}}`
	putSP = `{"paramBases":{},"paramEdits":{},"tags":{"SP":71.5}}`
)

// diedInARevert is a unit that had hadSP, whose Cuttle died in the start of a revert, commit, with
// names put in, and is back after age.
func diedInARevert(t *testing.T, commit string, age time.Duration, names ...string) *savedHost {
	t.Helper()
	s := lostBoth(t)
	s.saves(hadSP)
	s.h.SaveRetain()
	if err := s.chooses(names...); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", commit, approvedAt)
	s.diesAt("copied", func() { s.apply(commit, "c3", nil) })
	if !strings.Contains(s.saved(), "71.5") {
		t.Fatalf("nothing was put in, so this shows nothing: %s", s.saved())
	}
	s.copiesAge(age)
	return s
}

func (s *savedHost) copiesAge(age time.Duration) {
	s.t.Helper()
	at := time.Now().Add(-age)
	for _, c := range s.h.copies("u") {
		if err := os.Chtimes(filepath.Join(s.h.beforeDir("u"), c.name), at, at); err != nil {
			s.t.Fatal(err)
		}
	}
}

// diesAt ends Cuttle at step of f, and starts the next one.
func (s *savedHost) diesAt(step string, f func()) {
	s.t.Helper()
	old, died := testHookStep, false
	func() {
		defer func() { testHookStep = old; recover() }()
		testHookStep = func(at string) {
			if at == step {
				died = true
				panic("died")
			}
		}
		f()
	}()
	if !died || len(s.h.Running()) != 0 {
		s.t.Fatalf("it didn't die at %q", step)
	}
	s.again()
}

// fails is one more try of the revert to c2, whose roll-back comes too late for the copy.
func (s *savedHost) fails() contract.UnitApply {
	s.t.Helper()
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	ua := s.apply("c2", "", map[string]string{"u": "c3"})
	if ua.OK || !ua.RolledBack || ua.Commit != "c3" || ua.Undone != nil && ua.Undone.Back {
		s.t.Fatalf("%+v", ua)
	}
	return ua
}

func (s *savedHost) wantsPut(has, became string) {
	s.t.Helper()
	if got := s.has(); got != has {
		s.t.Errorf("it started on %s, want %s", got, has)
	}
	if got := s.became(); got != became {
		s.t.Errorf("became %s, want %s", got, became)
	}
}

const late = 11 * time.Minute

// Too late for the copy, the version before the revert starts on what the revert left, but for what
// Cuttle put there itself.
func TestALateRollBackTakesThePutBackOut(t *testing.T) {
	s := diedInARevert(t, "c2", late, "SP", "Pulses")
	ua := s.fails()
	s.wantsPut(hadSP, contract.PutUndone+" Pulses SP")
	if b, _ := json.Marshal(ua.Undone); strings.Contains(string(b), "SP") || strings.Contains(string(b), "Pulses") {
		t.Errorf("the roll-back's list has them as lost: %s", b)
	}
	if s.saved() != hadSP {
		t.Errorf("Cuttle's file has %s", s.saved())
	}
	if fi, err := os.Stat(s.h.putPath("u", "r-1")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the file: %v %v", fi, err)
	}
}

func TestALateRollBackLeavesWhatThePutBackIsNot(t *testing.T) {
	t.Run("changed on the failed version", func(t *testing.T) {
		s := diedInARevert(t, "c2", late, "SP", "Pulses")
		s.leftover(`{"tags":{"SP":45,"Pulses":9007199254740993}}`)
		s.fails()
		s.wantsPut(`{"tags":{"SP":45}}`, contract.PutLeft+" SP, "+contract.PutUndone+" Pulses")
	})
	t.Run("there already", func(t *testing.T) {
		s := lostBoth(t)
		if err := s.chooses("SP", "Pulses"); err != nil {
			t.Fatal(err)
		}
		s.keeps(`{"tags":{"SP":86420,"Pulses":9007199254740993}}`)
		s.saves(`{"tags":{"SP":86420,"Pulses":9007199254740993}}`)
		s.h.UsePutBack("u", "r-1", "c2", approvedAt)
		s.diesAt("copied", func() { s.apply("c2", "c3", nil) })
		s.copiesAge(late)
		s.fails()
		s.wantsPut(`{"tags":{"Pulses":9007199254740993,"SP":86420}}`, contract.PutDone+" Pulses, "+contract.PutUndone+" SP")
	})
}

// Cuttle dies between the note and the file, or after the file and before Done.
func TestALateRollBackAfterADeathInThePutBack(t *testing.T) {
	for _, step := range []string{"put noted", "put in"} {
		t.Run(step, func(t *testing.T) {
			s := lostBoth(t)
			s.saves(hadSP)
			s.h.SaveRetain()
			if err := s.chooses("SP"); err != nil {
				t.Fatal(err)
			}
			s.h.UsePutBack("u", "r-1", "c2", approvedAt)
			s.diesAt(step, func() { s.apply("c2", "c3", nil) })
			s.copiesAge(late)
			s.fails()
			s.wantsPut(hadSP, contract.PutUndone+" SP")
		})
	}
}

// The revert is tried once more after its values were taken out. They go in again if it runs well,
// and out again if it fails: the result never says put-back over the present value.
func TestAnotherTryAfterThePutBackWasTakenOut(t *testing.T) {
	for _, step := range []string{"undo noted", "taken out", "copied", "it can't start"} {
		for _, well := range []bool{true, false} {
			t.Run(fmt.Sprint(step, " ", well), func(t *testing.T) {
				s := diedInARevert(t, "c2", late, "SP")
				s.h.UsePutBack("u", "r-1", "c2", approvedAt)
				if step == "it can't start" {
					// The version before the revert neither: the file counts as the revert's again.
					inTheWay := s.h.recordPath("u") + ".tmp"
					onStep(t, "taken out", func() { os.MkdirAll(inTheWay, 0o700) })
					if ua := s.apply("c2", "", map[string]string{"u": "c3"}); ua.OK || ua.RolledBack || !strings.HasSuffix(s.kinds(), kindNotRun) {
						t.Fatalf("%+v, %s", ua, s.kinds())
					}
					if got := s.became(); got != contract.PutUndone+" SP" {
						t.Errorf("before the next try: %s", got)
					}
					os.RemoveAll(inTheWay)
					s.again()
				} else {
					back := false
					s.diesAtBack(step, &back)
				}
				s.h.UsePutBack("u", "r-1", "c2", approvedAt)
				if !well {
					ua := s.apply("c2", "", map[string]string{"u": "c3"})
					if ua.OK || !ua.RolledBack || s.has() != hadSP {
						t.Errorf("it has %s; %+v", s.has(), ua)
					}
					// After a roll-back on the copy the builder says undone, by that.
					if got := s.became(); got != contract.PutUndone+" SP" && !(got == contract.PutDone+" SP" && (ua.Undone == nil || ua.Undone.Back)) {
						t.Errorf("became %s; %+v", got, ua.Undone)
					}
					return
				}
				s.r.Host = s.h // c2 isn't sick any more
				if ua := s.reverts("c2", "", map[string]string{"u": "c3"}); !ua.OK {
					t.Fatalf("%+v", ua)
				}
				s.wantsPut(putSP, contract.PutDone+" SP")
			})
		}
	}
}

// diesAtBack ends Cuttle at step of the roll-back of c2, and starts the next one.
func (s *savedHost) diesAtBack(step string, back *bool) {
	s.t.Helper()
	old, died := testHookStep, false
	func() {
		defer func() { testHookStep = old; recover() }()
		testHookStep = func(at string) {
			if *back = *back || at == "noted"; *back && at == step {
				died = true
				panic("died")
			}
		}
		s.apply("c2", "", map[string]string{"u": "c3"})
	}()
	if !died {
		s.t.Fatalf("it didn't die at %q", step)
	}
	s.again()
}

// If the undo can't be written the start goes on, and the result says that the values stay.
func TestAPutBackThatCannotBeTakenOut(t *testing.T) {
	for _, what := range []string{".back", "u.json"} {
		t.Run(what, func(t *testing.T) {
			s := diedInARevert(t, "c2", late, "SP")
			back, old := false, testHookStep
			testHookStep = func(at string) { back = back || at == "noted" }
			testHookWrite = func(p string) error {
				if back && strings.HasSuffix(p, what) {
					return syscall.EIO
				}
				return nil
			}
			defer func() { testHookStep = old; testHookWrite = func(string) error { return nil } }()
			s.fails()
			s.wantsPut(putSP, contract.PutLeft+" SP")
		})
	}
}

// What was put in for a version stays with it, and with all that come after it once it was well,
// also when nobody follows the choice and it wasn't dropped.
func TestAPutBackThatWentWellStays(t *testing.T) {
	t.Run("the same commit", func(t *testing.T) {
		s := diedInARevert(t, "c4", 0, "SP")
		s.apply("c4", "", nil)
		s.wantsPut(putSP, contract.PutDone+" SP")
	})
	t.Run("a newer one", func(t *testing.T) {
		s := diedInARevert(t, "c4", 0, "SP")
		s.h.UsePutBack("u", "r-1", "c4", approvedAt)
		if ua := s.reverts("c4", "", nil); !ua.OK {
			t.Fatalf("%+v", ua)
		}
		s.h.SaveRetain()
		s.again()
		s.apply("c5", "", nil)
		s.wantsPut(putSP, contract.PutDone+" SP")
	})
}

// A start on another commit, which nobody ties to the choice, takes the values out too.
func TestAnyOtherStartTakesThePutBackOut(t *testing.T) {
	s := diedInARevert(t, "c4", 0, "SP")
	s.apply("c3", "", nil)
	s.wantsPut(hadSP, contract.PutUndone+" SP")
}

// The old value that a person enters after a roll-back is theirs: the next try finds it there, and
// its own roll-back leaves it.
func TestAPersonsValueIsNoPutBack(t *testing.T) {
	const theirs = `{"tags":{"SP":71.5}}`
	for _, age := range []time.Duration{0, late} { // the first roll-back: with the copy, and too late for it
		t.Run(fmt.Sprint(age), func(t *testing.T) {
			s := diedInARevert(t, "c2", age, "SP")
			s.h.UsePutBack("u", "r-1", "c2", approvedAt)
			if ua := s.apply("c2", "", map[string]string{"u": "c3"}); !ua.RolledBack || s.has() != hadSP {
				t.Fatalf("%+v %s", ua, s.has())
			}
			s.saves(theirs)
			s.h.SaveRetain()
			s.again()
			s.h.UsePutBack("u", "r-1", "c2", approvedAt)
			s.diesAt("copied", func() { s.apply("c2", "", map[string]string{"u": "c3"}) })
			s.copiesAge(late)
			s.fails()
			s.wantsPut(theirs, contract.PutDone+" SP")
		})
	}
}

// A file that couldn't be read again isn't written.
func TestAPutBackNoteIsNotTooBig(t *testing.T) {
	s := newSavedHost(t)
	big := json.RawMessage(`"` + strings.Repeat("x", MaxSaved) + `"`)
	f := putFile{Notes: []putNote{{Place: []string{"tags", "SP"}, Had: big}}}
	if err := s.h.writePut("u", "r-1", f); !errors.Is(err, errTooBig) || len(s.h.PutBacks()) != 0 {
		t.Errorf("%v", err)
	}
}

// A revert that never started is rolled back on the copy, so that also works when the choice's file
// can't be written any more.
func TestAPutBackOfARevertThatNeverStarted(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	inTheWay := s.h.recordPath("u") + ".tmp"
	old, in := testHookStep, false
	defer func() { testHookStep = old; testHookWrite = func(string) error { return nil } }()
	testHookStep = func(step string) {
		switch step {
		case "put in":
			in = strings.Contains(s.saved(), "71.5")
			os.MkdirAll(inTheWay, 0o700)
		case "noted":
			os.RemoveAll(inTheWay)
		}
	}
	testHookWrite = func(p string) error {
		if in && strings.HasSuffix(p, ".back") {
			return syscall.EIO
		}
		return nil
	}
	ua := s.apply("c2", "c3", nil)
	if !in || ua.OK || !ua.RolledBack || s.has() != `{"tags":{"SP":86420}}` {
		t.Errorf("put in: %v; it has %s; %+v", in, s.has(), ua)
	}
}

// The version before the revert can't start either, and this same Cuttle tries the revert once more.
// The undo was written, or it wasn't.
func TestAnotherTryOfAPutBackBySameCuttle(t *testing.T) {
	for _, noted := range []bool{true, false} {
		t.Run(fmt.Sprint(noted), func(t *testing.T) {
			s := diedInARevert(t, "c2", late, "SP")
			s.h.UsePutBack("u", "r-1", "c2", approvedAt)
			inTheWay, back, old := s.h.recordPath("u")+".tmp", false, testHookStep
			testHookStep = func(at string) {
				if back = back || at == "noted"; back && at == "copied" {
					os.MkdirAll(inTheWay, 0o700)
				}
			}
			testHookWrite = func(p string) error {
				if back && !noted && strings.HasSuffix(p, ".back") {
					return syscall.EIO
				}
				return nil
			}
			ua := s.apply("c2", "", map[string]string{"u": "c3"})
			testHookStep, testHookWrite = old, func(string) error { return nil }
			if ua.OK || ua.RolledBack || !strings.HasSuffix(s.kinds(), kindNotRun) {
				t.Fatalf("%+v, %s", ua, s.kinds())
			}
			os.RemoveAll(inTheWay)
			s.r.Host = s.h
			if ua := s.reverts("c2", "", map[string]string{"u": "c3"}); !ua.OK {
				t.Fatalf("%+v", ua)
			}
			s.wantsPut(putSP, contract.PutDone+" SP")
			// From here on it is in, and no start puts it in again.
			s.saves(hadSP)
			s.h.Stop("u")
			if _, err := s.h.StartKeep(s.h.Ctx, "u", "c2", false); err != nil {
				t.Fatal(err)
			}
			s.wantsPut(hadSP, contract.PutDone+" SP")
		})
	}
}

// The undo was noted and not done, so the next try finds the value there. That counts as put in.
func TestAPutBackFoundThereIsNotPutInAgain(t *testing.T) {
	s := diedInARevert(t, "c2", late, "SP")
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	back := false
	s.diesAtBack("undo noted", &back)
	s.r.Host = s.h
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	if ua := s.reverts("c2", "", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	s.saves(hadSP)
	s.h.SaveRetain()
	s.again()
	s.r.Host = s.h
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	s.apply("c2", "", nil)
	s.wantsPut(hadSP, contract.PutDone+" SP")
}

// No copy could be made, and Cuttle died before it noted that. The next start doesn't put in either.
func TestAPutBackWithoutACopyAfterADeath(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	testHookWrite = func(p string) error {
		if strings.HasSuffix(p, ".start.json") || strings.HasSuffix(p, trialFile) {
			return syscall.EIO
		}
		return nil
	}
	defer func() { testHookWrite = func(string) error { return nil } }()
	s.h.Stop("u")
	s.diesAt("put in", func() { s.h.StartKeep(s.h.Ctx, "u", "c4", false) })
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	s.apply("c4", "", nil)
	s.wantsPut(`{"tags":{"SP":86420}}`, contract.PutNoCopy+" SP")
}

// The first try put in both. One is as before by the second, which puts that in anew: a late roll-back takes out both.
func TestAPutBackKeepsTheNotesOfACutTry(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP", "Pulses"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	s.diesAt("put in", func() { s.apply("c2", "c3", nil) })
	s.leftover(`{"tags":{"SP":71.5}}`)
	s.copiesAge(late)
	s.fails()
	s.wantsPut(`{"tags":{"SP":86420}}`, contract.PutUndone+" Pulses SP")
}

// A second try dies between its note and the file. What the first one did says nothing of it.
func TestAPutBackDiesInItsSecondTry(t *testing.T) {
	s := diedInARevert(t, "c2", 0, "SP")
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	if ua := s.apply("c2", "", map[string]string{"u": "c3"}); !ua.RolledBack || s.has() != hadSP {
		t.Fatalf("%+v %s", ua, s.has())
	}
	s.diesAt("put noted", func() { s.apply("c2", "c3", nil) })
	s.r.Host = s.h
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	if ua := s.reverts("c2", "", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	s.wantsPut(putSP, contract.PutDone+" SP")
}

// The next start is on a commit above the revert, and follows the choice: the value is there already,
// and it is that commit's from then on.
func TestAPutBackFollowedByANewerCommit(t *testing.T) {
	s := diedInARevert(t, "c4", 0, "SP")
	s.h.UsePutBack("u", "r-1", "c5", approvedAt)
	s.diesAt("copied", func() { s.apply("c5", "", nil) })
	if s.saved() != putSP {
		t.Fatalf("the start that follows the choice took it out: %s", s.saved())
	}
	s.apply("c5", "", nil) // nobody ties it
	s.wantsPut(putSP, contract.PutDone+" SP")
}

// What an undo did is said of its own choice only.
func TestAnUndonePutBackIsItsOwn(t *testing.T) {
	for name, tie := range map[string]func(h *NautHost){
		"another request":  func(h *NautHost) { h.UsePutBack("u", "r-2", "c5", approvedAt) },
		"another approval": func(h *NautHost) { h.UsePutBack("u", "r-1", "c5", approvedAt.Add(1)) },
	} {
		t.Run(name, func(t *testing.T) {
			s := diedInARevert(t, "c4", 0, "SP")
			tie(s.h)
			s.apply("c3", "", nil)
			s.h.mu.Lock()
			defer s.h.mu.Unlock()
			if u := s.h.puts["u"]; len(u.done) > 0 || u.undone {
				t.Errorf("%+v", u)
			}
		})
	}
}

func TestTheListWithoutThePutBack(t *testing.T) {
	s := diedInARevert(t, "c4", 0, "SP")
	if got := string(s.h.withoutPuts("u", "c4", []byte(putSP))); got != putSP {
		t.Errorf("its own version: %s", got)
	}
	if got := string(s.h.withoutPuts("u", "c3", []byte(putSP))); got != hadSP {
		t.Errorf("another: %s", got)
	}
}

// A program that is called like a tag: naut's notes on the tag aren't on the program's variable.
func TestAPutBackOfAVariableLeavesTheNotesOnATag(t *testing.T) {
	v := PutValue{Name: "Main.N", Place: []string{"locals", "Main", "N"}, Was: raw("3"), Seen: raw("7")}
	out, _, notes, err := putBack([]byte(`{"locals":{"Main":{"N":7}},"paramBases":{"Main":1},"tags":{"Main":2}}`), []PutValue{v}, nil)
	if want := `{"locals":{"Main":{"N":3}},"paramBases":{"Main":1},"tags":{"Main":2}}`; err != nil || string(out) != want || len(notes) != 1 || notes[0].About != nil {
		t.Errorf("%s %+v %v", out, notes, err)
	}
}

// After a cut try the value was as before again, with other notes of naut's. The second try puts it in
// anew, and what a late roll-back brings back is what that one replaced.
func TestTheNewestNoteOfAPutBackCounts(t *testing.T) {
	const since = `{"paramBases":{"SP":51},"tags":{"SP":86420}}`
	s := lostBoth(t)
	s.saves(hadSP)
	s.h.SaveRetain()
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	s.diesAt("put in", func() { s.apply("c2", "c3", nil) })
	s.leftover(since)
	s.copiesAge(late)
	s.fails()
	s.wantsPut(since, contract.PutUndone+" SP")
}

// Cuttle died before it noted what the start did, and nobody ties the next one: the value is still
// that version's.
func TestAPutBackStaysAfterADeathBeforeDone(t *testing.T) {
	s := lostBoth(t)
	if err := s.chooses("SP"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	s.diesAt("put in", func() { s.apply("c4", "c3", nil) })
	s.apply("c4", "", nil)
	if got := s.has(); got != `{"tags":{"SP":71.5}}` {
		t.Errorf("it started on %s", got)
	}
}

// A start that follows the choice takes nothing out, also when it can't note that.
func TestAFollowedPutBackThatCannotBeNoted(t *testing.T) {
	s := diedInARevert(t, "c4", 0, "SP")
	s.h.UsePutBack("u", "r-1", "c5", approvedAt)
	testHookWrite = func(p string) error {
		if strings.HasSuffix(p, ".back") {
			return syscall.EIO
		}
		return nil
	}
	defer func() { testHookWrite = func(string) error { return nil } }()
	s.apply("c5", "", nil)
	s.wantsPut(putSP, contract.PutDone+" SP")
}

// Known limit: the revert was well, Cuttle died before it had the result, and the next start of it,
// late, fails. A version that was well keeps its values, so the old one stays, and the result says so.
func TestAPutBackThatWasWellOnceStaysAfterALateFailure(t *testing.T) {
	s := diedInARevert(t, "c2", 0, "SP")
	s.r.Host = s.h
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	if ua := s.reverts("c2", "", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	s.h.SaveRetain()
	s.again() // c2 is sick again
	s.copiesAge(late)
	ua := s.fails()
	s.wantsPut(putSP, contract.PutDone+" SP")
	if ua.Undone == nil || ua.Undone.Back { // by this the builder says put-left
		t.Errorf("%+v", ua.Undone)
	}
}

// The revert ran well, and Cuttle died before it had the result. The next start is on a later commit
// that holds the revert: what a person entered meanwhile stays, also the very value from before.
func TestAPutBackIsNotDoneAgainOnALaterCommit(t *testing.T) {
	s := diedInARevert(t, "c4", 0, "SP")
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	if ua := s.reverts("c4", "", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	s.saves(hadSP)
	s.h.SaveRetain()
	s.again()
	s.h.UsePutBack("u", "r-1", "c5", approvedAt)
	s.apply("c5", "", nil)
	s.wantsPut(hadSP, contract.PutDone+" SP")
}

// A second try, after a roll-back, finds nothing saved. What the first one did says nothing of it.
func TestASecondTryOfAPutBackWithNothingSaved(t *testing.T) {
	s := diedInARevert(t, "c2", 0, "SP")
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	if ua := s.apply("c2", "", map[string]string{"u": "c3"}); !ua.RolledBack || s.became() != contract.PutDone+" SP" {
		t.Fatalf("%+v %s", ua, s.became())
	}
	s.h.Stop("u")
	if err := os.Remove(s.h.retainPath("u")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.StartKeep(s.h.Ctx, "u", "c2", false); err != nil {
		t.Fatal(err)
	}
	if got := s.became(); got != contract.PutChanged+" SP" {
		t.Errorf("became %s", got)
	}
}

// Known limit: the revert was well, but that its notes end couldn't be written. A start on another commit
// takes the value out then. The builder drops the choice before any other apply, and that is enough. So it
// takes a Cuttle that dies before it has the result as well, or a file that can't be removed either.
func TestAPutBackWhoseNotesCannotEnd(t *testing.T) {
	for _, then := range []string{"another commit", "another commit after a death", "its own commit", "dropped"} {
		t.Run(then, func(t *testing.T) {
			s := diedInARevert(t, "c4", 0, "SP")
			s.h.UsePutBack("u", "r-1", "c4", approvedAt)
			testHookWrite = func(p string) error {
				if strings.HasSuffix(p, ".back") {
					return syscall.EIO
				}
				return nil
			}
			defer func() { testHookWrite = func(string) error { return nil } }()
			ua := s.reverts("c4", "", nil)
			testHookWrite = func(string) error { return nil }
			if f, _ := s.h.readPut("u", "r-1"); !ua.OK || len(f.Notes) == 0 {
				t.Fatalf("%+v; %+v", ua, f)
			}
			s.h.SaveRetain()
			commit, want := "c5", hadSP
			switch then {
			case "another commit after a death":
				s.again()
			case "its own commit":
				s.again()
				commit, want = "c4", putSP
			case "dropped":
				if err := s.h.DropPutBack("u", "r-1"); err != nil {
					t.Fatal(err)
				}
				want = putSP
			}
			s.apply(commit, "", nil) // nobody ties it
			if got := s.has(); got != want {
				t.Errorf("it started on %s, want %s", got, want)
			}
		})
	}
}

// The undo was noted and not done. The next start is on a later commit that holds the revert, and finds the
// value there: it is that commit's from then on, also when nobody ties its next start.
func TestAPutBackFoundThereIsTheLaterCommits(t *testing.T) {
	s := diedInARevert(t, "c4", 0, "SP")
	s.diesAt("undo noted", func() { s.apply("c3", "", nil) })
	if s.saved() != putSP {
		t.Fatalf("it was taken out: %s", s.saved())
	}
	s.h.UsePutBack("u", "r-1", "c5", approvedAt)
	s.diesAt("copied", func() { s.apply("c5", "", nil) })
	s.apply("c5", "", nil)
	s.wantsPut(putSP, contract.PutDone+" SP")
}

// Another version ran since the one that the values went in for, and neither a copy nor its mark can be
// written now: what that start did says nothing of this one.
func TestAPutBackOnALaterCommitWithoutACopy(t *testing.T) {
	s := diedInARevert(t, "c4", 0, "SP")
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	if ua := s.reverts("c4", "", nil); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	s.apply("c3", "", nil)
	s.saves(hadSP)
	s.h.SaveRetain()
	s.again()
	s.h.UsePutBack("u", "r-1", "c5", approvedAt)
	testHookWrite = func(p string) error {
		if strings.HasSuffix(p, ".json") && filepath.Dir(p) == s.h.beforeDir("u") || strings.HasSuffix(p, trialFile) {
			return syscall.EIO
		}
		return nil
	}
	defer func() { testHookWrite = func(string) error { return nil } }()
	s.apply("c5", "", nil)
	s.wantsPut(hadSP, contract.PutNoCopy+" SP")
}

// Cuttle dies between the undo's two writes, so the next try's copy from before has the value that Cuttle
// put in. The roll-back's list doesn't say of it that a person wrote another one since.
func TestTheListAfterADeathInTheUndo(t *testing.T) {
	s := diedInARevert(t, "c2", late, "SP")
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	back := false
	s.diesAtBack("undo noted", &back)
	s.h.UsePutBack("u", "r-1", "c2", approvedAt)
	ua := s.apply("c2", "", map[string]string{"u": "c3"})
	if ua.OK || !ua.RolledBack || ua.Undone != nil && !ua.Undone.Back { // nil: nothing to list
		t.Fatalf("%+v %+v", ua, ua.Undone)
	}
	s.wantsPut(hadSP, contract.PutUndone+" SP")
	if b, _ := json.Marshal(ua.Undone); strings.Contains(string(b), "SP") {
		t.Errorf("the roll-back's list has it: %s", b)
	}
}

// A person entered the very value that Cuttle put in, after it did: naut notes an entry on a setpoint, and
// Cuttle's put-in leaves none. So that one stays, whatever starts next.
func TestAnUndoLeavesWhatAPersonEntered(t *testing.T) {
	const theirs = `{"paramEdits":{"SP":{"by":"q","atMs":9,"val":71.5}},"tags":{"SP":71.5}}`
	t.Run("alone", func(t *testing.T) {
		s := diedInARevert(t, "c2", late, "SP")
		s.leftover(theirs)
		ua := s.fails()
		s.wantsPut(theirs, contract.PutLeft+" SP")
		if b, _ := json.Marshal(ua.Undone); !strings.Contains(string(b), "SP") {
			t.Errorf("the roll-back's list doesn't have it: %s", b)
		}
	})
	t.Run("beside one that goes", func(t *testing.T) {
		s := diedInARevert(t, "c2", late, "SP", "Pulses")
		s.leftover(strings.Replace(theirs, `"tags":{`, `"tags":{"Pulses":9007199254740993,`, 1))
		s.fails()
		s.wantsPut(theirs, contract.PutLeft+" SP, "+contract.PutUndone+" Pulses")
	})
	t.Run("another start, and a revert that runs well then", func(t *testing.T) {
		s := diedInARevert(t, "c4", 0, "SP")
		s.leftover(theirs)
		s.apply("c3", "", nil)
		s.wantsPut(theirs, contract.PutLeft+" SP")
		s.h.UsePutBack("u", "r-1", "c4", approvedAt)
		if ua := s.reverts("c4", "", nil); !ua.OK {
			t.Fatalf("%+v", ua)
		}
		s.wantsPut(theirs, contract.PutDone+" SP")
	})
	t.Run("the notes couldn't end", func(t *testing.T) {
		s := diedInARevert(t, "c4", 0, "SP")
		s.h.UsePutBack("u", "r-1", "c4", approvedAt)
		testHookWrite = func(p string) error {
			if strings.HasSuffix(p, ".back") {
				return syscall.EIO
			}
			return nil
		}
		defer func() { testHookWrite = func(string) error { return nil } }()
		ua := s.reverts("c4", "", nil)
		testHookWrite = func(string) error { return nil }
		if f, _ := s.h.readPut("u", "r-1"); !ua.OK || len(f.Notes) == 0 {
			t.Fatalf("%+v; %+v", ua, f)
		}
		s.saves(theirs)
		s.h.SaveRetain()
		s.again()
		s.apply("c5", "", nil)
		if got := s.has(); got != theirs {
			t.Errorf("it started on %s", got)
		}
	})
}

// Whose entry it is goes by naut's name for the value, which for a member is its path.
func TestAnUndoFindsTheEntryOnAMember(t *testing.T) {
	v := PutValue{Name: "P1.SP", Place: []string{"members", "P1", "SP"}, Type: "REAL", Was: raw("4.5"), Seen: raw("5")}
	n := PutValue{Name: "Main.N", Place: []string{"locals", "Main", "N"}, Was: raw("3"), Seen: raw("7")}
	out, _, notes, err := putBack([]byte(`{"locals":{"Main":{"N":7}},"members":{"P1":{"SP":{"type":"REAL","value":5}}}}`), []PutValue{v, n}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for edits, want := range map[string]int{`{"P1.SP":{"by":"q"}}`: 1, `{"SP":{"by":"q"},"P1":{"by":"q"}}`: 2, `{"Main.N":{"by":"q"},"Main":{"by":"q"},"":{"by":"q"}}`: 2} {
		b := strings.Replace(string(out), "{", `{"paramEdits":`+edits+",", 1)
		if back, gone, _, err := takeOut([]byte(b), putFile{Values: []PutValue{v, n}, Notes: notes}); err != nil || len(gone) != want {
			t.Errorf("%s: %v %v %s", edits, gone, err, back)
		}
	}
}

// Two values can have one name: a member "B.C" of A, and C of an instance "A.B". What is said goes by place.
func TestAnUndoOfTwoValuesWithOneName(t *testing.T) {
	a := PutValue{Name: "A.B.C", Place: []string{"members", "A", "B.C"}, Type: "REAL", Was: raw("1"), Seen: raw("5")}
	b := PutValue{Name: "A.B.C", Place: []string{"members", "A.B", "C"}, Type: "REAL", Was: raw("2"), Seen: raw("6")}
	for _, c := range []struct{ name, had, then, want string }{
		{"one changed since", `{"A":{"B.C":{"type":"REAL","value":5}},"A.B":{"C":{"type":"REAL","value":6}}}`, `"value":7`,
			contract.PutLeft + " A.B.C, " + contract.PutUndone + " A.B.C"},
		{"one there already", `{"A":{"B.C":{"type":"REAL","value":5}},"A.B":{"C":{"type":"REAL","value":2}}}`, `"value":2`,
			contract.PutDone + " A.B.C, " + contract.PutUndone + " A.B.C"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, lines, notes, err := putBack([]byte(`{"members":`+c.had+`}`), []PutValue{a, b}, nil)
			if err != nil {
				t.Fatal(err)
			}
			f := putFile{Values: []PutValue{a, b}, Notes: notes, Done: lines}
			_, gone, _, err := takeOut([]byte(strings.Replace(string(out), `"value":2`, c.then, 1)), f)
			if err != nil || len(gone) != 1 {
				t.Fatalf("%v %v", gone, err)
			}
			says := func() string {
				var out []string
				for _, l := range f.undoneAs(gone, nil) {
					out = append(out, l.Kind+" "+strings.Join(l.Names, " "))
				}
				slices.Sort(out) // as the result has them
				return strings.Join(out, ", ")
			}
			if got := says(); got != c.want {
				t.Errorf("says %q, want %q", got, c.want)
			}
			// The same once more, as after a death between the undo's two writes.
			f.Done, f.Undone = f.undoneAs(gone, nil), true
			if got := says(); got != c.want {
				t.Errorf("then says %q, want %q", got, c.want)
			}
		})
	}
}

// A second try found the value changed, while the note of the first one is still there: it has one line then.
func TestAnUndoOfAValueThatASecondTryFoundChanged(t *testing.T) {
	v := tagPut("SP", "71.5", "44")
	f := putFile{Values: []PutValue{v}, Notes: []putNote{{Place: v.Place, Had: raw("44")}}, Done: []putLine{{Kind: contract.PutChanged, Names: []string{"SP"}}}}
	if got := f.undoneAs(nil, nil); len(got) != 1 || got[0].Kind != contract.PutLeft || strings.Join(got[0].Names, " ") != "SP" {
		t.Errorf("says %+v", got)
	}
}

// naut has one entry for two values with one name. That the first is given it back doesn't make the second a
// person's, and doing the second doesn't take it away again.
func TestAnUndoOfTwoValuesWithOneEntry(t *testing.T) {
	const saved = `{"members":{"A":{"B.C":{"type":"REAL","value":5}},"A.B":{"C":{"type":"REAL","value":6}}},"paramBases":{"A.B.C":4},"paramEdits":{"A.B.C":{"by":"q"}}}`
	vs := []PutValue{
		{Name: "A.B.C", Place: []string{"members", "A", "B.C"}, Type: "REAL", Was: raw("1"), Seen: raw("5")},
		{Name: "A.B.C", Place: []string{"members", "A.B", "C"}, Type: "REAL", Was: raw("2"), Seen: raw("6")},
	}
	out, _, notes, err := putBack([]byte(saved), vs, nil)
	if err != nil {
		t.Fatal(err)
	}
	back, gone, theirs, err := takeOut(out, putFile{Values: vs, Notes: notes})
	if err != nil || len(theirs) > 0 || len(gone) != 2 || string(back) != saved {
		t.Errorf("%v %v %v\n%s, want\n%s", gone, theirs, err, back, saved)
	}
}

// naut noted an initial value on what was put in, where it had none before: that goes with the value.
func TestAnUndoTakesNautsNoteOnThePutBackToo(t *testing.T) {
	v := tagPut("SP", "71.5", "44")
	f := putFile{Values: []PutValue{v}, Notes: []putNote{{Place: v.Place, Had: raw("44")}}}
	back, gone, _, err := takeOut([]byte(`{"paramBases":{"SP":50},"tags":{"SP":71.5}}`), f)
	if want := `{"paramBases":{},"tags":{"SP":44}}`; err != nil || len(gone) != 1 || string(back) != want {
		t.Errorf("%v %v %s, want %s", gone, err, back, want)
	}
}

// Notes that didn't end are gone through once more. By then a value can be gone since the first time, there again
// from a person, or still there: the result has to say what is so, and not what the first time said of another one.
func TestASecondUndoOfTheSameNotes(t *testing.T) {
	const theirs = `{"paramEdits":{"SP":{"by":"q","atMs":9,"val":71.5}},"tags":{"SP":71.5}}`
	both := strings.Replace(theirs, `"tags":{`, `"tags":{"Pulses":9007199254740993,`, 1)
	const leftAndUndone = contract.PutLeft + " SP, " + contract.PutUndone + " Pulses"
	died := func(t *testing.T, step, saved string) *savedHost {
		s := diedInARevert(t, "c4", 0, "SP", "Pulses")
		if saved != "" {
			s.leftover(saved)
		}
		s.diesAt(step, func() { s.apply("c3", "", nil) })
		if f, _ := s.h.readPut("u", "r-1"); len(f.Notes) != 2 || !f.Undone {
			t.Fatalf("this shows nothing: %+v", f)
		}
		return s
	}
	t.Run("one is gone, one is a person's", func(t *testing.T) {
		s := died(t, "taken out", both)
		if got := s.saved(); got != theirs {
			t.Fatalf("after the death the file is %s", got)
		}
		s.apply("c3", "", nil)
		s.wantsPut(theirs, leftAndUndone)
	})
	t.Run("a person entered one that was gone", func(t *testing.T) {
		s := died(t, "taken out", "")
		if got := s.became(); got != contract.PutUndone+" Pulses SP" {
			t.Fatalf("after the death it says %s", got)
		}
		s.leftover(theirs)
		s.apply("c3", "", nil)
		s.wantsPut(theirs, leftAndUndone)
	})
	for name, saved := range map[string]string{"it was noted only, and can't be done now": "", "the same beside a person's": both} {
		t.Run(name, func(t *testing.T) {
			s := died(t, "undo noted", "")
			if saved != "" {
				s.leftover(saved)
			}
			had := s.saved()
			testHookWrite = func(p string) error {
				if strings.HasSuffix(p, "u.json") {
					return syscall.EIO
				}
				return nil
			}
			defer func() { testHookWrite = func(string) error { return nil } }()
			s.apply("c3", "", nil)
			s.wantsPut(had, contract.PutLeft+" Pulses SP")
		})
	}
}

// The same for two values with one name: each takes its own line, whichever comes first.
func TestASecondUndoOfTwoValuesWithOneName(t *testing.T) {
	a, b := []string{"members", "A", "B.C"}, []string{"members", "A.B", "C"}
	f := putFile{Undone: true, Values: []PutValue{{Name: "A.B.C", Place: a}, {Name: "A.B.C", Place: b}}, Notes: []putNote{{Place: a}, {Place: b}},
		Done: []putLine{{Kind: contract.PutUndone, Names: []string{"A.B.C"}}, {Kind: contract.PutLeft, Names: []string{"A.B.C"}}}}
	for _, p := range [][]string{a, b} {
		for what, got := range map[string][]putLine{"gone": f.undoneAs([][]string{p}, nil), "a person's": f.undoneAs(nil, [][]string{p})} {
			if len(got) != 2 || got[0].Kind == got[1].Kind || len(got[0].Names) != 1 || len(got[1].Names) != 1 {
				t.Errorf("%v is %s: %+v", p, what, got)
			}
		}
	}
}

// Of two with one name, one was there before the put-back: its line stays when the other one changes from undone to left.
func TestASecondUndoBesideOneThatWasThere(t *testing.T) {
	a, b := []string{"members", "A", "B.C"}, []string{"members", "A.B", "C"}
	f := putFile{Undone: true, Values: []PutValue{{Name: "A.B.C", Place: a}, {Name: "A.B.C", Place: b}}, Notes: []putNote{{Place: b}},
		Done: []putLine{{Kind: contract.PutDone, Names: []string{"A.B.C"}}, {Kind: contract.PutUndone, Names: []string{"A.B.C"}}}}
	if got := f.undoneAs(nil, [][]string{b}); len(got) != 2 || got[0].Kind != contract.PutDone || got[1].Kind != contract.PutLeft {
		t.Errorf("says %+v", got)
	}
}

// Of what a note has about a value only naut's two notes go back into the file.
func TestAnUndoWritesOnlyNautsNotes(t *testing.T) {
	v := tagPut("SP", "71.5", "44")
	f := putFile{Values: []PutValue{v}, Notes: []putNote{{Place: v.Place, Had: raw("44"), About: map[string]json.RawMessage{
		"alarms": raw("1"), "tags": raw("2"), "paramBases": raw("50"), "paramEdits": raw(`{"by":"q"}`)}}}}
	back, _, _, err := takeOut([]byte(`{"alarms":{"A":{"acked":true}},"tags":{"SP":71.5}}`), f)
	if want := `{"alarms":{"A":{"acked":true}},"paramBases":{"SP":50},"paramEdits":{"SP":{"by":"q"}},"tags":{"SP":44}}`; err != nil || string(back) != want {
		t.Errorf("%v %s, want %s", err, back, want)
	}
}
