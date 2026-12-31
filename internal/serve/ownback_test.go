package serve

// Which values a version gets that is rolled back to, when versions without a place ran since.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

// dead is Cuttle killed in the health wait of to, a version without a place that runs, before any
// result of it is kept.
func (s *savedHost) dead(to, prev string, bare ...string) {
	s.t.Helper()
	if prev != "" {
		if err := s.h.Stop("u"); err != nil {
			s.t.Fatal(err)
		}
	}
	if _, err := s.h.StartKeep(s.h.Ctx, "u", to, false); err != nil {
		s.t.Fatal(err)
	}
	s.setAsideNow()
	s.again()
	s.bare("", bare...)
}

// initial says what a result has when the version gone back to started from its initial values.
func (s *savedHost) initial(what string, ua contract.UnitApply, names string) {
	s.t.Helper()
	u := ua.Undone
	if !ua.RolledBack || s.has() != freshStart {
		s.t.Fatalf("%s: %+v, started on %s (%s)", what, ua, s.has(), s.kinds())
	}
	if u == nil || u.Back || len(u.Lines) == 0 || u.Lines[0].Kind != contract.UndoneInitial || !strings.Contains(fmt.Sprint(u.Lines), names) || u.At.IsZero() {
		s.t.Errorf("%s: the result says %+v", what, u)
	}
}

// What a following instance does: it dies in the health wait of c3, c1 is still the last good version,
// and at its start there is a go-ahead for c2 already, which fails.
func TestARollBackPastVersionsWithoutAPlace(t *testing.T) {
	for _, n := range []int{1, 2, 7} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			all := []string{"c2"}
			for i := range n {
				all = append(all, fmt.Sprint("w", i))
			}
			s.bare("", all...)
			prev := "c1"
			for _, w := range all[1:] {
				s.dead(w, prev, all...)
				prev = ""
			}
			ua := s.apply("c2", "", map[string]string{"u": "c1"})
			if !ua.RolledBack || ua.Undone != nil || s.has() != stateA {
				t.Fatalf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
			}
		})
	}
}

// The failed version has a place: what it saved goes, and c1 has its own.
func TestARollBackPastOneWithoutAPlaceFromOneThatSaves(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.bare("", "c3")
	s.dead("c3", "c1", "c3")
	s.failedSaves()
	if ua := s.apply("c2", "", map[string]string{"u": "c1"}); !ua.RolledBack || ua.Undone == nil || !ua.Undone.Back || s.has() != stateA {
		t.Fatalf("%+v, undone %+v, started on %s (%s)", ua, ua.Undone, s.has(), s.kinds())
	}
}

// c5 has a place and ran in between. It saved nothing, so the copies are as empty as those of the others.
func TestARollBackPastAVersionThatHasAPlace(t *testing.T) {
	for _, more := range []bool{false, true} {
		s := newSavedHost(t)
		s.runsBare("c3", "c4", "c2")
		if ua := s.apply("c5", "c3", nil); !ua.OK {
			t.Fatalf("%+v", ua)
		}
		s.h.mu.Lock()
		root := s.h.roots["u"]
		s.h.mu.Unlock()
		if err := errors.Join(os.Remove(filepath.Join(root, retainFile)), os.RemoveAll(s.h.retainPath("u"))); err != nil {
			t.Fatal(err)
		}
		prev := "c5"
		if more {
			if ua := s.apply("c4", "c5", nil); !ua.OK {
				t.Fatalf("%+v", ua)
			}
			prev = "c4"
		}
		if err := s.h.Stop("u"); err != nil {
			t.Fatal(err)
		}
		if s.saved() != "" {
			t.Fatalf("this shows nothing: %s is saved after %s", s.saved(), prev)
		}
		s.initial(fmt.Sprint("one more: ", more), s.apply("c2", "", map[string]string{"u": "c1"}), "SP")
	}
}

// Nothing is taken when a version since can't be read, or isn't known.
func TestARollBackThatCannotTellSaysSo(t *testing.T) {
	setup := func(t *testing.T) *savedHost {
		s := newSavedHost(t)
		s.runsA()
		s.bare("", "c2", "c3")
		s.dead("c3", "c1", "c2", "c3")
		return s
	}
	t.Run("unread", func(t *testing.T) {
		s := setup(t)
		s.without(".start")
		s.bare("c3")
		var b bytes.Buffer
		log.SetOutput(&b)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })
		s.initial("unread", s.apply("c2", "", map[string]string{"u": "c1"}), "SP")
		if !strings.Contains(b.String(), "u: the values in the copy") || !strings.Contains(b.String(), "can't be read") {
			t.Errorf("the log says %s", b.String())
		}
	})
	t.Run("a gap", func(t *testing.T) {
		s := setup(t)
		s.keep("c4", "c4", kindStart)
		s.initial("a gap", s.apply("c2", "", map[string]string{"u": "c1"}), "SP")
	})
	t.Run("another version's", func(t *testing.T) {
		s := setup(t)
		s.initial("another version's", s.apply("c2", "", map[string]string{"u": "c6"}), "SP")
	})
	t.Run("never ran", func(t *testing.T) {
		s := setup(t)
		s.keep("c3", "c5", kindStart)
		s.keep("c5", "c3", kindNotRun)
		if ua := s.apply("c2", "", map[string]string{"u": "c1"}); !ua.RolledBack || ua.Undone != nil || s.has() != stateA {
			t.Errorf("c5 never ran: %+v, started on %s", ua.Undone, s.has())
		}
	})
}

// c3 has a place, and somebody removed the saved file: that was no set-aside.
func TestALateRollBackDoesNotBringBackWhatAPersonRemoved(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.StartKeep(s.h.Ctx, "u", "c2", false); err != nil {
		t.Fatal(err)
	}
	s.again()
	s.h.endAll(t)
	if err := os.Remove(s.h.retainPath("u")); err != nil {
		t.Fatal(err)
	}
	s.copiesAge(sameTry + time.Minute)
	if own, old := s.ownCopy("c1", reconcile.Kept{Own: true}); own != nil || old == nil {
		t.Errorf("own %v, old %v", own, old)
	}
}

func (s *savedHost) ownCopy(commit string, k reconcile.Kept) (own, old *savedCopy) {
	w := s.h.goBack(s.h.Ctx, "u", commit, k, s.h.copyFor("u", k), false)
	return w.own, w.old
}

// endAll ends the leftovers and what they saved is copied, as at a start.
func (h *NautHost) endAll(t *testing.T) {
	t.Helper()
	if err := h.clear(context.Background(), "u"); err != nil {
		t.Fatal(err)
	}
}

// c1 ran again since and saved nothing: nothing of its own was lost.
func TestARollBackToAVersionThatHadNothing(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3", "c2")
	s.keep("c3", "c1", kindStart)
	s.keep("c1", "c3", kindStart)
	if own, old := s.ownCopy("c1", reconcile.Kept{}); own != nil || old != nil {
		t.Errorf("own %v, old %v", own, old)
	}
}

// The empty copies since the values stay, up to a number. Past it nobody can tell any more.
func TestTheCopiesThatNameWhatRanSinceStay(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3", "c4")
	two := []string{"c3", "c4"}
	for i := range keepEmpty - 1 {
		s.keep(two[i%2], two[1-i%2], kindStart)
	}
	last := two[(keepEmpty-1)%2]
	own := func() bool { c, _ := s.ownCopy("c1", reconcile.Kept{}); return c != nil }
	s.h.prune("u")
	if !own() {
		t.Fatalf("not with %d: %s", keepEmpty-1, s.kinds())
	}
	s.keep(last, two[keepEmpty%2], kindStart)
	s.h.prune("u")
	if own() || !s.hasCopy(stateA) || len(s.h.copies("u")) > keepEmpty+2 {
		t.Fatalf("with one more: %d copies", len(s.h.copies("u")))
	}
}

// Cuttle ended before c3's result said that the values were set aside. The next version's says it.
func TestTheNextResultSaysWhatWasSetAside(t *testing.T) {
	for next, kind := range map[string]string{"c5": contract.LostAside, "c4": contract.LostNoStore} {
		t.Run(next, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			s.bare("", "c3", "c4")
			s.dead("c3", "c1", "c3", "c4")
			ua := s.apply(next, "", nil)
			if !ua.OK || ua.Lost == nil || len(ua.Lost.Lines) != 2 || strings.Join(ua.Lost.Lines[0].Names, " ") != "Pulses SP" || ua.Lost.Lines[1].Kind != kind {
				t.Fatalf("%+v, lost %+v", ua, ua.Lost)
			}
			// The revert of c3 finds them in that list: it is from c1.
			s.wantsSinceBy(t, next)
			if ua := s.apply("c6", next, nil); !ua.OK || ua.Lost != nil {
				t.Errorf("said again: %+v", ua.Lost)
			}
		})
	}
}

func (s *savedHost) wantsSinceBy(t *testing.T, to string) {
	t.Helper()
	l, found, err := s.h.LostAt(s.h.Ctx, "u", func(all []contract.LostList) (int, error) {
		for i, l := range all {
			if l.From == "c1" && l.To == to {
				return i, nil
			}
		}
		return -1, nil
	})
	if err != nil || !found || len(l.Values) != 2 {
		t.Errorf("the revert finds %+v %v %v", l, found, err)
	}
}

// What a person had put back is not lost.
func TestWhatWasTickedIsNotSaidToBeSetAside(t *testing.T) {
	var s savedState
	if err := parseSaved([]byte(`{"tags":{"A":1,"B":2},"members":{"P":{"X":3,"Y":4}},"locals":{"main":{"V":5,"W":6}}}`), &s); err != nil {
		t.Fatal(err)
	}
	var put savedState
	parseSaved([]byte(`{"tags":{"A":9},"members":{"P":{"X":3}},"locals":{"main":{"V":5}}}`), &put)
	s.without(saved(put))
	if got := flat(s); len(got) != 3 || got["tag B"] == nil || got["member P.Y"] == nil || got["variable main.W"] == nil {
		t.Errorf("left: %v", got)
	}
}

// The same through a start: the revert of c3 has SP ticked, and c4 had set aside what c3 saved.
func TestTheNextResultLeavesOutWhatWasTicked(t *testing.T) {
	s := lostBoth(t)
	s.saves(`{"tags":{"SP":86420,"Mode":2}}`)
	s.bare("", "c4")
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.StartKeep(s.h.Ctx, "u", "c4", false); err != nil {
		t.Fatal(err)
	}
	s.setAsideNow()
	// Approved while c4 runs; Cuttle dies before c4's result.
	if err := s.h.writePut("u", "r-1", putFile{Approved: approvedAt, Values: []PutValue{tagPut("SP", "71.5", "")}}); err != nil {
		t.Fatal(err)
	}
	s.again()
	s.bare("", "c4")
	s.h.UsePutBack("u", "r-1", "c5", approvedAt)
	ua := s.apply("c5", "", nil)
	if !ua.OK || s.became() != contract.PutDone+" SP" || ua.Lost == nil || strings.Join(ua.Lost.Lines[0].Names, " ") != "Mode" {
		t.Errorf("%+v, lost %+v, became %s", ua, ua.Lost, s.became())
	}
}

// The set-aside failed at the start, and a crash of the unit's process brings the next one: the run is
// the same, and a card that was worked out before says what is no longer so.
func TestASetAsideIsAnotherStateOfWhatIsSaved(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3")
	s.leftover(stateB)
	run, _, _ := s.h.RunOf("u")
	was := s.h.SavedState("u")
	s.h.setAside("u", "c3", false)
	now := s.h.SavedState("u")
	if again, _, _ := s.h.RunOf("u"); again != run || s.saved() != "" || now == was {
		t.Errorf("%q, then %q, with %q saved", was, now, s.saved())
	}
	if s.h.setAside("u", "c3", false); s.h.SavedState("u") != now {
		t.Error("nothing was set aside, and it is another one")
	}
}

// A copy that isn't the same after all takes nothing away.
func TestACopyIsReadBackBeforeTheFileGoes(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3")
	s.leftover(stateB)
	onStep(t, "aside written", func() {
		cs := s.h.copies("u")
		os.WriteFile(filepath.Join(s.h.beforeDir("u"), cs[len(cs)-1].name), []byte(`{"tags":{}}`), 0o600)
	})
	s.h.setAside("u", "c3", false)
	if s.saved() != stateB {
		t.Fatalf("saved %q", s.saved())
	}
}

// A start of a version without a place is given neither the saved file nor a ticked value.
func TestAVersionWithoutAPlaceIsGivenNothing(t *testing.T) {
	for _, there := range []bool{true, false} {
		s := lostBoth(t)
		if err := s.chooses("SP"); err != nil {
			t.Fatal(err)
		}
		s.h.UsePutBack("u", "r-1", "c4", approvedAt)
		if err := s.h.Stop("u"); err != nil {
			t.Fatal(err)
		}
		if !there {
			os.Remove(s.h.retainPath("u"))
		}
		had, dir := s.saved(), rangeDir(t, "")
		_, on, err := s.h.carry("u", "c4", kindStart, false, dir)
		if err != nil || on.copy != nil || on.unread {
			t.Fatalf("%+v %v", on, err)
		}
		if _, err := os.Lstat(filepath.Join(dir, retainFile)); !errors.Is(err, os.ErrNotExist) || s.saved() != had || s.became() != contract.PutFailed+" SP" {
			t.Errorf("a file there: %v. %v, saved %s, became %s", there, err, s.saved(), s.became())
		}
	}
}

// The file that couldn't be set aside is no trouble of the run, which has none to copy.
func TestAFailedSetAsideIsSaidOnce(t *testing.T) {
	s := newSavedHost(t)
	s.runsBare("c3")
	s.h.mu.Lock()
	root := s.h.roots["u"]
	s.h.mu.Unlock()
	os.Remove(filepath.Join(root, retainFile))
	s.leftover(stateB)
	var b bytes.Buffer
	log.SetOutput(&b)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s.h.SaveRetain()
	s.h.SaveRetain()
	if b.Len() > 0 || s.saved() != stateB {
		t.Errorf("the log says %s, saved %s", b.String(), s.saved())
	}
}
