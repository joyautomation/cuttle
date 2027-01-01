package serve

// From 0.25.0 on naut saves what a block declares VAR RETAIN in every instance, as a mapping by name, and
// an array of blocks as one by subscript.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

const blocksLib = `FUNCTION_BLOCK Tot
VAR_INPUT On : BOOL; END_VAR
VAR RETAIN Sum : DINT; Lim : DINT := 10; END_VAR
VAR Plain : DINT; END_VAR
IF On THEN Sum := Sum + 1; Lim := 77; Plain := 9; END_IF
END_FUNCTION_BLOCK
FUNCTION_BLOCK Step
VAR_IN_OUT T : Tot; END_VAR
VAR_INPUT On : BOOL; END_VAR
T(On := On);
END_FUNCTION_BLOCK
TYPE Box : STRUCT T : Tot; N : DINT; END_STRUCT END_TYPE
VAR_GLOBAL RETAIN G : Tot; END_VAR
`

// Each Sum counts to 5 at the very first start only, as Counter is saved too.
const blocksOld = `PROGRAM P
VAR_EXTERNAL Counter : DINT; G : Tot; END_VAR
VAR First : BOOL; S : Step; I : DINT; One : Tot; Arr : ARRAY[1..3] OF Tot; B : Box; END_VAR
VAR RETAIN Whole : Tot; WArr : ARRAY[1..3] OF Tot; WB : Box; END_VAR
Counter := Counter + 1; First := Counter <= 5;
G(On := First); One(On := First); Whole(On := First); S(T := B.T, On := First); S(T := WB.T, On := First);
FOR I := 1 TO 3 DO Arr[I](On := First); WArr[I](On := First); END_FOR;
IF First THEN WB.N := 3; END_IF;
END_PROGRAM
`

// blocksRig runs blocksOld, and has it with the pairs replaced for the next version.
func blocksRig(t *testing.T, pairs ...string) *savedRig {
	t.Helper()
	tree := func(edit func(string) string) string {
		dir := probeTree(t, "", edit(blocksOld))
		lib := filepath.Join(dir, "units", "probe", "lib")
		if err := errors.Join(os.Mkdir(lib, 0o755), os.WriteFile(filepath.Join(lib, "blocks.st"), []byte(edit(blocksLib)), 0o644)); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	g := newSavedRig(t, map[string]string{"c1": tree(func(s string) string { return s }), "c2": tree(strings.NewReplacer(pairs...).Replace)})
	if ua := g.apply(contract.ApplyRequest{Commit: "c1"}); !ua.OK || ua.Lost != nil {
		b, _ := os.ReadFile(g.h.logPath("probe"))
		t.Fatalf("first apply: %+v\n%s", ua, b)
	}
	time.Sleep(3 * time.Second) // naut saves
	g.until("naut's first save, late on a busy machine", func() bool { return g.live() != "" })
	return g
}

// blocks is what the running controller has saved of them.
func (g *savedRig) blocks() (s savedState) {
	g.t.Helper()
	if err := json.Unmarshal([]byte(g.live()), &s); err != nil {
		g.t.Fatal(err)
	}
	delete(s.Tags, "Counter")
	return s
}

func TestARealNautNamesWhatOfABlockIsLost(t *testing.T) {
	g := blocksRig(t, "Sum : DINT; Lim : DINT := 10;", "Sum : BOOL;", "Sum := Sum + 1; Lim := 77; ", "", "ARRAY[1..3]", "ARRAY[1..2]", "1 TO 3", "1 TO 2")
	ua := g.change()
	want := map[string]string{
		contract.LostType: "G.Sum main.Arr[1].Sum main.Arr[2].Sum main.B.T.Sum main.One.Sum main.WArr[1].Sum main.WArr[2].Sum main.WB.T.Sum main.Whole.Sum",
		contract.LostGone: "G.Lim main.Arr[1].Lim main.Arr[2].Lim main.Arr[3] main.B.T.Lim main.One.Lim main.WArr[1].Lim main.WArr[2].Lim main.WArr[3] main.WB.T.Lim main.Whole.Lim",
	}
	if !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), want) {
		b, _ := os.ReadFile(g.h.logPath("probe"))
		t.Fatalf("%+v, lost\n%v, want\n%v\n%s", ua, kindsOf(ua.Lost), want, b)
	}
	vs, why := g.h.LostValues(g.ctx, "probe", "c2", *ua.Lost)
	for _, v := range vs {
		was, started := "5", "false"
		switch {
		case strings.HasSuffix(v.Name, ".Lim"):
			was, started = "77", ""
		case strings.HasSuffix(v.Name, "[3]"):
			was, started = `{"Lim":77,"Sum":5}`, ""
		}
		if string(compact(v.Was)) != was || string(v.Started) != started {
			t.Errorf("%s was %s, started with %s", v.Name, v.Was, v.Started)
		}
		if putValue(v, nil).Place != nil {
			t.Errorf("%s is a part, and can be put back", v.Name)
		}
	}
	if why != "" || len(vs) != 20 {
		t.Errorf("%q, %d values", why, len(vs))
	}
}

// The same blocks again lose nothing, at the apply and in the load that the card shows.
func TestARealNautLosesNoBlockThatStays(t *testing.T) {
	g := blocksRig(t)
	saved, before := g.live(), g.blocks()
	if len(before.Locals["main"]) == 0 {
		t.Fatalf("nothing of the blocks is saved: %s", saved)
	}
	if ua := g.change(); !ua.OK || ua.Lost != nil || ua.Stays != nil {
		t.Fatalf("%+v, lost %v, stays %+v", ua, kindsOf(ua.Lost), ua.Stays)
	}
	time.Sleep(3 * time.Second)
	a := DryAfter([]byte(saved), []byte(g.saved()), []byte("sim-only: started from the project's retain.json: 1 tag, 0 instances with retained members, 1 task with retained locals\n"))
	if a.Why != "" || len(a.Lines) > 0 || len(a.Values) > 0 {
		t.Errorf("%+v", a)
	}
	if now := g.blocks(); !reflect.DeepEqual(now, before) { // DryAfter looks for what is gone, not at what a value is now
		t.Errorf("saved\n%s, before\n%s", now.Locals["main"], before.Locals["main"])
	}
}

// A block and an array of blocks that went are put back whole, and naut takes them.
func TestARealNautTakesABlockThatIsPutBack(t *testing.T) {
	g := blocksRig(t, "One", "Uno", "; Arr :", "; Arx :", "DO Arr[", "DO Arx[", "Lim : DINT := 10", "Lim : DINT := 20")
	before := g.blocks()
	ua := g.change()
	if want := map[string]string{contract.LostGone: "main.Arr main.One"}; !ua.OK || !reflect.DeepEqual(kindsOf(ua.Lost), want) || ua.Stays != nil {
		t.Fatalf("%+v, lost %v, want %v, stays %+v", ua, kindsOf(ua.Lost), want, ua.Stays)
	}
	vs, _ := g.h.LostValues(g.ctx, "probe", "c2", *ua.Lost)
	var put []PutValue
	for _, v := range vs {
		put = append(put, putValue(v, nil))
	}
	time.Sleep(3 * time.Second)
	if err := g.h.Stop("probe"); err != nil {
		t.Fatal(err)
	}
	out, lines, notes, err := putBack([]byte(g.saved()), put, nil)
	if err != nil || len(notes) != 2 || len(lines) != 1 || lines[0].Kind != contract.PutDone {
		t.Fatalf("%+v %+v %v", lines, notes, err)
	}
	if err := writeSynced(g.h.retainPath("probe"), out); err != nil {
		t.Fatal(err)
	}
	if ua := g.apply(contract.ApplyRequest{Commit: "c1", Prev: "c2", Changed: map[string][]string{"probe": {"p.st"}}}); !ua.OK {
		t.Fatalf("%+v", ua)
	}
	time.Sleep(3 * time.Second)
	if now := g.blocks(); !reflect.DeepEqual(now, before) {
		t.Errorf("saved\n%s, before\n%s", now.Locals["main"], before.Locals["main"])
	}
}
