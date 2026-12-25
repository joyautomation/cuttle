package serve

// Saved values over the cap with a real naut (CUTTLE_TEST_NAUT), and the way out of it.

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// until copies as serve's timer does, until ok.
func (g *savedRig) until(what string, ok func() bool) {
	g.t.Helper()
	for end := time.Now().Add(time.Minute); ; time.Sleep(500 * time.Millisecond) {
		g.h.SaveRetain()
		if ok() {
			return
		}
		if time.Now().After(end) {
			g.t.Fatalf("waited a minute for: %s", what)
		}
	}
}

// Saved values past 4 MiB are the unit's own again after a restart of Cuttle.
func TestLargeSavedValuesSurviveARestart(t *testing.T) {
	const tags = "  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }\n  - { name: Recipe, role: setpoint, type: \"ARRAY[1..600000] OF DINT\" }\n"
	g := newSavedRig(t, map[string]string{"c1": probeTree(t, tags, countProgram)})
	g.r.HealthWait = time.Minute
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("c1: %+v", ua)
	}
	g.write("LevelSP", 71.5)
	g.until("71.5 copied", func() bool { return strings.Contains(g.saved(), `"LevelSP":71.5`) })
	if fi, err := os.Stat(g.h.retainPath("probe")); err != nil || fi.Size() <= 4<<20 {
		t.Fatalf("the save is not past 4 MiB: %v %v", fi, err)
	}
	g.h.StopAll()
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("again: %+v", ua)
	}
	var s struct {
		Tags map[string]any `json:"tags"`
	}
	if err := get(g.ctx, &http.Client{Timeout: 10 * time.Second}, fmt.Sprintf("http://127.0.0.1:%d/api/state?tags=LevelSP", g.h.Port("probe")), &s); err != nil {
		t.Fatal(err)
	}
	if s.Tags["LevelSP"] != 71.5 {
		t.Errorf("LevelSP=%v, typed 71.5", s.Tags["LevelSP"])
	}
}

func TestTheWayOutOfSavedValuesOverTheCap(t *testing.T) {
	const small = "  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }\n"
	const big = small + "  - { name: Recipe, role: setpoint, type: \"ARRAY[1..2000000] OF DINT\" }\n"
	g := newSavedRig(t, map[string]string{
		"c1": probeTree(t, small, countProgram),
		"c2": probeTree(t, big, countProgram),
		"c3": probeTree(t, small, countProgram+"(* c3 *)\n"),
	})
	g.r.HealthWait = time.Minute // no version is sick here, and a large one takes its time
	shrink := contract.ApplyRequest{Commit: "c3", Prev: "c2", Changed: map[string][]string{"probe": {"nautilus.yaml"}}}
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("c1: %+v", ua)
	}
	g.write("LevelSP", 65)
	g.until("65 copied", func() bool { return strings.Contains(g.saved(), `"LevelSP":65`) })
	if ua := g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"probe": {"nautilus.yaml"}}}); !ua.OK {
		t.Fatalf("c2: %+v", ua)
	}
	g.write("LevelSP", 71.5)
	g.until("the notice", func() bool { return g.h.NotCopied("probe") != nil })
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
	keptHas := func() {
		t.Helper()
		kept := g.h.Kept("probe")
		if len(kept) != 1 {
			t.Fatalf("kept: %+v", kept)
		}
		b, err := os.ReadFile(filepath.Join(g.h.StateDir, kept[0].File))
		if err != nil || !strings.Contains(strings.Join(strings.Fields(string(b)), ""), `"LevelSP":71.5`) {
			t.Fatalf("the kept file doesn't hold 71.5: %v", err)
		}
	}
	keptHas()
	g.write("LevelSP", 80)
	g.until("80 copied", func() bool { return strings.Contains(g.saved(), `"LevelSP":80`) })
	if n := g.h.NotCopied("probe"); n != nil {
		t.Errorf("after the change: %+v", n)
	}
	keptHas()

	// The values grow again and Cuttle restarts. A run went well in between, so a new period
	// begins: neither file gives way, and the first stays as it was.
	first, err := os.ReadFile(filepath.Join(g.h.StateDir, g.h.Kept("probe")[0].File))
	if err != nil {
		t.Fatal(err)
	}
	if ua := g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c3", Changed: map[string][]string{"probe": {"nautilus.yaml"}}}); !ua.OK {
		t.Fatalf("c2 again: %+v", ua)
	}
	g.write("LevelSP", 82)
	g.until("82 saved and not copied", func() bool {
		g.h.mu.Lock()
		root := g.h.roots["probe"]
		g.h.mu.Unlock()
		b, _ := os.ReadFile(filepath.Join(root, retainFile))
		return g.h.NotCopied("probe") != nil && strings.Contains(strings.Join(strings.Fields(string(b)), ""), `"LevelSP":82`)
	})
	g.h.StopAll()
	kept := g.h.Kept("probe")
	if len(kept) != 2 || kept[0].Replaceable || kept[1].Replaceable {
		t.Fatalf("after the second time: %+v", kept)
	}
	if b, err := os.ReadFile(filepath.Join(g.h.StateDir, kept[0].File)); err != nil || !bytes.Equal(b, first) {
		t.Fatalf("the first kept file is not what it was: %v", err)
	}
}

// What a person typed is still in the first kept file after two more restarts of Cuttle.
func TestTheFirstKeptFileOutlivesRestarts(t *testing.T) {
	const small = "  - { name: LevelSP, role: setpoint, type: REAL, init: 60.0 }\n"
	const big = small + "  - { name: Recipe, role: setpoint, type: \"ARRAY[1..2000000] OF DINT\" }\n"
	g := newSavedRig(t, map[string]string{"c1": probeTree(t, small, countProgram), "c2": probeTree(t, big, countProgram)})
	g.r.HealthWait = time.Minute
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK {
		t.Fatalf("c1: %+v", ua)
	}
	g.write("LevelSP", 65)
	g.until("65 copied", func() bool { return strings.Contains(g.saved(), `"LevelSP":65`) })
	if ua := g.apply(contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: map[string][]string{"probe": {"nautilus.yaml"}}}); !ua.OK {
		t.Fatalf("c2: %+v", ua)
	}
	g.write("LevelSP", 71.5)
	// saved is the run's own file, without spaces.
	saved := func() string {
		g.h.mu.Lock()
		root := g.h.roots["probe"]
		g.h.mu.Unlock()
		b, _ := os.ReadFile(filepath.Join(root, retainFile))
		return strings.Join(strings.Fields(string(b)), "")
	}
	g.until("71.5 saved and not copied", func() bool {
		return g.h.NotCopied("probe") != nil && strings.Contains(saved(), `"LevelSP":71.5`)
	})
	var first []byte
	for i := range 3 {
		g.h.StopAll()
		kept := g.h.Kept("probe")
		if len(kept) != min(i+1, 2) || i > 0 && kept[0].Copy == nil || kept[0].Replaceable || i > 0 && !kept[1].Replaceable {
			t.Fatalf("after stop %d: %+v", i+1, kept)
		}
		b, err := os.ReadFile(filepath.Join(g.h.StateDir, kept[0].File))
		if err != nil {
			t.Fatal(err)
		}
		if first == nil {
			first = b
		}
		if !bytes.Equal(b, first) || !strings.Contains(strings.Join(strings.Fields(string(b)), ""), `"LevelSP":71.5`) {
			t.Fatalf("after stop %d the first kept file is not what it was", i+1)
		}
		if i == 2 {
			break
		}
		if ua := g.apply(contract.ApplyRequest{Commit: "c2"}); !ua.OK {
			t.Fatalf("start %d: %+v", i+2, ua)
		}
		g.until("the new run's save", func() bool { return g.h.NotCopied("probe") != nil })
	}
}
