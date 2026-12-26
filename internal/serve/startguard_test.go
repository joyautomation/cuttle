package serve

import (
	"os"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
)

// The start goes by which version wrote a unit's saved file. After a change that failed that is
// the version which the result names, also when the unit had only been relabelled to it. A unit
// that wasn't stopped is the exception: the start tries the change on it anyhow.
func TestWhoWroteTheSavedFile(t *testing.T) {
	for _, tc := range []struct {
		name               string
		full, bare, untold bool
	}{{name: "put back"}, {name: "not stopped", full: true, untold: true}, {name: "put back, no copies before", bare: true},
		{name: "not stopped, no copies", full: true, bare: true, untold: true}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSavedHost(t)
			if s.h.Wrote("u", "") || s.h.Wrote("u", "c1") {
				t.Error("nothing ran yet")
			}
			s.runsA()
			if !s.h.Wrote("u", "c1") || s.h.Wrote("u", "c2") {
				t.Error("c1 runs")
			}
			res, err := s.r.Apply(s.h.Ctx, contract.ApplyRequest{Commit: "c3", Prev: "c1", Changed: map[string][]string{"": {"README.md"}}})
			if err != nil || res.Units[0].Commit != "c3" || res.Units[0].Action != contract.ActionNone {
				t.Fatalf("not relabelled: %+v %v", res, err)
			}
			if tc.bare {
				if err := os.RemoveAll(s.h.beforeDir("u")); err != nil {
					t.Fatal(err)
				}
			}
			on := tc.full
			full(t, &on)
			ua := s.apply("c2", "c3", nil)
			if on = false; ua.OK || !ua.RolledBack || ua.Commit != "c3" || ua.Untouched != tc.full {
				t.Fatalf("%+v", ua)
			}
			if got := s.h.Wrote("u", "c3"); got == tc.untold || s.h.Wrote("u", "c2") {
				t.Errorf("c3 wrote it: %v (%s)", got, s.kinds())
			}
		})
	}
}

// Start after start on the old version: it has its values each time, no copy is made, and no
// other version has run.
func TestStartsOnTheOldVersionKeepItsValues(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.failedSaves()
	if ua := s.apply("c2", "c1", nil); !ua.RolledBack || s.has() != stateA {
		t.Fatalf("%+v", ua)
	}
	kinds := s.kinds()
	for range 2 {
		s.h.SaveRetain()
		s.again()
		if !s.h.Wrote("u", "c1") {
			t.Fatal("who wrote it isn't known")
		}
		res, err := s.r.Apply(s.h.Ctx, contract.ApplyRequest{Commit: "c2", Stay: map[string]string{"u": "c1"}})
		if err != nil || res.OK || !res.Units[0].NotTried || !res.Units[0].RolledBack || res.Units[0].Undone != nil || s.h.Running()["u"] != "c1" {
			t.Fatalf("%+v %v", res, err)
		}
		if s.has() != stateA || s.kinds() != kinds {
			t.Errorf("it has %s; copies %s, before %s", s.has(), s.kinds(), kinds)
		}
	}
}

// No room for a copy at a start: the change isn't tried, and with room the next start does.
func TestAStartWithoutRoomForACopyTriesNothing(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.h.SaveRetain()
	s.again()
	on := true
	full(t, &on)
	if ua := s.apply("c3", "", map[string]string{"u": "c1"}); ua.OK || !ua.NotTried || !ua.RolledBack || s.h.Running()["u"] != "c1" {
		t.Fatalf("%+v", ua)
	}
	on = false
	s.again()
	if ua := s.apply("c3", "", map[string]string{"u": "c1"}); !ua.OK || ua.NotTried {
		t.Errorf("with room: %+v", ua)
	}
}
