package serve

import (
	"context"
	"errors"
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

// The unit was only relabelled to c3, and the way back from c2 ends before anything is copied: its
// file says c1, and the result c3. They are the same to it, so c2 isn't tried at each start. When
// they aren't, or nobody can compare them, it is.
func TestARelabelledUnitThatWasLeftDown(t *testing.T) {
	differ := func(unit string, files ...string) func(context.Context, string, string) (map[string][]string, error) {
		return func(_ context.Context, from, to string) (map[string][]string, error) {
			if from == "c1" && to == "c3" {
				return map[string][]string{unit: files}, nil
			}
			return map[string][]string{"u": {"nautilus.yaml"}}, nil
		}
	}
	for _, tc := range []struct {
		name    string
		changes func(context.Context, string, string) (map[string][]string, error)
		want    bool
	}{
		{"a file that no unit reads", differ("", "README.md"), true},
		{"another unit's", differ("v", "nautilus.yaml"), true},
		{"its own", differ("u", "programs/main.st"), false},
		{"one that each unit may read", differ("", "shared/limits.yaml"), false},
		{"can't be compared", func(context.Context, string, string) (map[string][]string, error) {
			return nil, errors.New("no such commit")
		}, false},
		{"nobody compares", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSavedHost(t)
			s.runsA()
			res, err := s.r.Apply(s.h.Ctx, contract.ApplyRequest{Commit: "c3", Prev: "c1", Changed: map[string][]string{"": {"README.md"}}})
			if err != nil || res.Units[0].Commit != "c3" || res.Units[0].Action != contract.ActionNone {
				t.Fatalf("not relabelled: %+v %v", res, err)
			}
			export := s.h.Export
			s.bare("c3")
			s.failedSaves()
			if ua := s.apply("c2", "c3", nil); ua.OK || ua.RolledBack || ua.Commit != "c3" || s.h.Running()["u"] != "" {
				t.Fatalf("not left down: %+v", ua)
			}
			for range 2 {
				s.again()
				s.h.Export, s.h.Changes = export, tc.changes
				if got := s.h.Wrote("u", "c3"); got != tc.want || s.h.Wrote("u", "c2") || !s.h.Wrote("u", "c1") {
					t.Fatalf("c3 wrote it: %v, want %v (%s)", got, tc.want, s.kinds())
				}
			}
			if !tc.want {
				return
			}
			res, err = s.r.Apply(s.h.Ctx, contract.ApplyRequest{Commit: "c2", Stay: map[string]string{"u": "c3"}})
			if err != nil || !res.Units[0].RolledBack || s.h.Running()["u"] != "c3" || s.has() != stateA {
				t.Errorf("%+v %v, it has %s", res, err, s.has())
			}
		})
	}
}
