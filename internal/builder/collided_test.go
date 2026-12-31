package builder

import (
	"fmt"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/store"
)

func TestCollided(t *testing.T) {
	if f := Collided(nil); f != nil {
		t.Errorf("no clash: %+v", f)
	}
	f := Collided([]CaseCollision{{Names: []string{"Main.st", "main.st"}}})
	if f == nil || f.Kind != store.FlagCaseCollision || f.Severity != store.Red || strings.Join(f.Paths, " ") != "Main.st main.st" || strings.Contains(f.Detail, "DELETES") {
		t.Errorf("a pair: %+v", f)
	}
	f = Collided([]CaseCollision{{Names: []string{"Main.st", "main.st"}, Deleted: []string{"main.st"}}})
	if f == nil || !strings.Contains(f.Detail, "This change DELETES main.st:") {
		t.Errorf("one deleted: %+v", f)
	}
	// One clash of thousands doesn't hide the next.
	var huge CaseCollision
	for i := range 5000 {
		huge.Names = append(huge.Names, fmt.Sprintf("a%d", i))
	}
	f = Collided([]CaseCollision{huge, {Names: []string{"Main.st", "main.st"}}})
	if strings.Join(f.Paths, " ") != "a0 a1 a2 a3 Main.st main.st" || !strings.Contains(f.Detail, "6 names, and 4996 more clash") {
		t.Errorf("a huge one: %q, %s", f.Paths, f.Detail)
	}
	var many []CaseCollision
	for i := range 40 {
		many = append(many, CaseCollision{Names: []string{fmt.Sprintf("A%d", i), fmt.Sprintf("a%d", i)}, Deleted: []string{fmt.Sprintf("a%d", i)}})
	}
	f = Collided(many)
	if len(f.Paths) != 20 || !strings.Contains(f.Detail, "a9 and 30 more:") || !strings.Contains(f.Detail, "20 names, and 60 more clash") {
		t.Errorf("many: %d paths, %s", len(f.Paths), f.Detail)
	}
	// A clash past the list still reads as moved after a rebase.
	x := store.Request{Flags: []store.Flag{*f}}
	round := store.Round{Kind: store.RoundRebase}
	if fl := rebaseFlags(x, nil, nil, nil, nil, many, "", nil, round, nil); flagged(fl, store.FlagRebaseMoved) {
		t.Errorf("the same clashes read as moved: %+v", fl)
	}
	more := append(many, CaseCollision{Names: []string{"Z", "z"}})
	if fl := rebaseFlags(x, nil, nil, nil, nil, more, "", nil, round, nil); !flagged(fl, store.FlagRebaseMoved) {
		t.Errorf("one more clash, not moved: %+v", fl)
	}
}

// The flag is on the card after a round, and a clean rebase onto a main that
// holds the other name sends the request back to review.
func TestCaseCollisionWired(t *testing.T) {
	pair := []CaseCollision{{Names: []string{"units/lift/programs/Main.st", "units/lift/programs/main.st"}}}

	e := setup(t, editLift)
	e.ws.clashes = func(string) []CaseCollision { return pair }
	id := e.create("x", "lift")
	e.step()
	if r := e.want(id, store.Review); !hasFlag(r, store.FlagCaseCollision) {
		t.Errorf("after the round: %+v", r.Flags)
	}

	e = setup(t, editLift)
	id = e.create("x", "lift")
	e.step()
	r := e.want(id, store.Review)
	if hasFlag(r, store.FlagCaseCollision) {
		t.Fatalf("before main moved: %+v", r.Flags)
	}
	round1 := r.Latest().Commit
	e.ws.commitOnMain(map[string]string{"units/lift/programs/Main.st": "PROGRAM other END_PROGRAM"})
	e.ws.clashes = func(to string) []CaseCollision {
		if to == round1 {
			return nil
		}
		return pair
	}
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	r = e.want(id, store.Review)
	if r.Latest().Kind != store.RoundRebase || !hasFlag(r, store.FlagCaseCollision) || !hasFlag(r, store.FlagRebaseMoved) {
		t.Errorf("after the rebase: %+v", r.Flags)
	}
	// Approved as it stands, it merges: the flag warns, it doesn't block.
	if err := e.approve(id); err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(id, store.Applied)
}
