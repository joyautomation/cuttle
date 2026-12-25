package reconcile

import (
	"context"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
)

// An apply of a commit that a unit already runs keeps what the start of that run found it
// didn't take over, here and for /instance, as often as it comes.
func TestTheListStandsWhenACommitIsAppliedAgain(t *testing.T) {
	_, r := keepRig("a")
	ctx := context.Background()
	apply := func(commit, prev string) contract.UnitApply {
		t.Helper()
		res, err := r.Apply(ctx, contract.ApplyRequest{Commit: commit, Prev: prev, Changed: restartFiles})
		if err != nil || len(res.Units) != 1 {
			t.Fatalf("%+v %v", res, err)
		}
		return res.Units[0]
	}
	first := apply("b", "a")
	if first.Lost == nil {
		t.Fatalf("no list at the start: %+v", first)
	}
	for range 2 {
		again := apply("b", "a")
		if again.Lost == nil || again.Lost.N != first.Lost.N || again.Action != first.Action || !again.At.Equal(first.At) {
			t.Fatalf("again: %+v, at first %+v", again, first)
		}
		if again.Lost == first.Lost || &again.Lost.Lines[0] == &first.Lost.Lines[0] {
			t.Fatal("the same list, not one like it")
		}
		if last, ok := r.LastApply("u"); !ok || last.Lost == nil {
			t.Fatalf("/instance: %+v", last)
		}
	}
}

// The list goes with its run: not after another commit, nor after a roll-back.
func TestNoOldListForAnotherRun(t *testing.T) {
	ctx := context.Background()
	for _, between := range []string{"another commit", "a change that changes nothing here", "a commit that no apply brought", "a roll-back",
		"a result that says not OK", "a result that says rolled back"} {
		t.Run(between, func(t *testing.T) {
			h, r := keepRig("a")
			apply := func(commit, prev string, changed map[string][]string) contract.UnitApply {
				t.Helper()
				res, err := r.Apply(ctx, contract.ApplyRequest{Commit: commit, Prev: prev, Changed: changed})
				if err != nil || len(res.Units) != 1 {
					t.Fatalf("%+v %v", res, err)
				}
				return res.Units[0]
			}
			apply("b", "a", restartFiles)
			var now string
			switch between {
			case "another commit":
				h.lostNone = true
				apply("c", "b", restartFiles)
				apply("b", "c", restartFiles)
				now = "b"
			case "a change that changes nothing here":
				apply("c", "b", map[string][]string{})
				now = "c"
			case "a commit that no apply brought":
				h.run["u"] = "z"
				now = "z"
			case "a roll-back":
				if ua := apply("bad", "b", restartFiles); !ua.RolledBack {
					t.Fatalf("%+v", ua)
				}
				now = "b"
			// No start says either of these and has a list. An apply must not hand one back.
			case "a result that says not OK", "a result that says rolled back":
				last, _ := r.LastApply("u")
				if between == "a result that says not OK" {
					last.OK = false
				} else {
					last.RolledBack = true
				}
				r.remember(last, "")
				now = "b"
			}
			if ua := apply(now, "a", restartFiles); ua.Lost != nil || ua.Action != contract.ActionNone {
				t.Fatalf("%+v", ua)
			}
		})
	}
}
