package remote

import (
	"testing"
)

func TestLeader(t *testing.T) {
	t.Parallel()
	g := newGoFixture(t, twoInstances)
	is := func(want string) {
		t.Helper()
		if who, err := Leader(ctx, g.r.sign.store); who != want || err != nil {
			t.Errorf("%q, %v, want %q", who, err, want)
		}
	}
	is("") // whatever system.yaml says
	g.ok(g.r.CheckMain(ctx, g.main))
	is("plc-1")
	g.ok(g.r.sign.store.SetGoRef(ctx, "go", g.main)) // no go-ahead at all
	if who, err := Leader(ctx, g.r.sign.store); who != "" || err == nil {
		t.Errorf("one that can't be read: %q, %v", who, err)
	}
}
