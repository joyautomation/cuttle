package remote

import (
	"strings"
	"testing"
)

// A server that refuses main and takes the go-ahead, --atomic or not: git's own does that
// when it hides main from a push. The change never counts as pushed, also after a restart
// and when it was tried often, and is through once main is allowed.
func TestTheGoAheadLandsWithoutMain(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	g.ok(g.r.CheckMain(ctx, g.main))
	was := g.main
	g.server("config", "receive.hideRefs", mainRef)
	c := g.merge("f", "one")
	for range 3 {
		if err := g.r.PushMain(ctx, c); err == nil || !strings.Contains(err.Error(), "took the go-ahead and not main") {
			t.Fatalf("PushMain: %v", err)
		}
		if g.at(mainRef) != was {
			t.Fatal("main moved: this isn't the case that it is for")
		}
		if r, _ := g.record(g.remote, g.at(goRef)); r.Instances[0].Commit != c {
			t.Fatal("the go-ahead didn't land: this isn't the case that it is for")
		}
		if held, err := g.r.MainHolds(ctx, c); held || err != nil {
			t.Errorf("the server's main has it: %v %v", held, err)
		}
		g.open()
	}
	g.server("config", "--unset", "receive.hideRefs")
	g.ok(g.r.PushMain(ctx, c))
	g.has(c)
}
