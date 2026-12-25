package serve

// Saved values over the cap with a real naut (CUTTLE_TEST_NAUT), and the way out of it.

import (
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

func TestTheWayOutOfSavedValuesOverTheCap(t *testing.T) {
	const small = "  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }\n"
	const big = small + "  - { name: Recipe, role: setpoint, type: \"ARRAY[1..2000000] OF DINT\" }\n"
	g := newSavedRig(t, map[string]string{
		"c1": probeTree(t, small, countProgram),
		"c2": probeTree(t, big, countProgram),
		"c3": probeTree(t, small, countProgram+"(* c3 *)\n"),
	})
	// copied waits for naut's next save and then a copy of it, as serve's timer makes.
	copied := func() {
		time.Sleep(3 * time.Second)
		g.h.SaveRetain()
	}
	shrink := contract.ApplyRequest{Commit: "c3", Prev: "c2", Changed: map[string][]string{"probe": {"nautilus.yaml"}}}
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("c1: %+v", ua)
	}
	g.write("LevelSP", 65)
	copied()
	if ua := g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"probe": {"nautilus.yaml"}}}); !ua.OK {
		t.Fatalf("c2: %+v", ua)
	}
	g.write("LevelSP", 71.5)
	copied()
	if n := g.h.NotCopied("probe"); n == nil || n.Why != contract.NotCopiedTooBig || n.Copy == nil {
		t.Fatalf("over the cap: %+v", n)
	}
	if ua := g.apply(shrink); ua.OK || !ua.Untouched || !strings.Contains(ua.Error, "Restarting Cuttle applies the change") {
		t.Fatalf("the change that shrinks them, while the unit runs: %+v", ua)
	}
	g.h.StopAll() // cuttle serve ends
	if ua := g.apply(contract.ApplyRequest{Commit: "c3", Back: map[string]string{"probe": "c2"}}); !ua.OK {
		t.Fatalf("and starts: %+v", ua)
	}
	if got := g.tags(); got["LevelSP"] != 65.0 {
		t.Errorf("LevelSP=%v, the last copy held 65", got["LevelSP"])
	}
	g.write("LevelSP", 80)
	copied()
	if n := g.h.NotCopied("probe"); n != nil || !strings.Contains(g.saved(), "80") {
		t.Errorf("after the change: %+v, copy %s", n, g.saved())
	}
}
