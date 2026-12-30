package store

import "testing"

// The whole state machine, written out: every allowed transition is
// listed here, and every pair not listed must be refused.
var allowed = map[[2]State]bool{
	{Queued, Working}: true, {Queued, Rejected}: true, {Queued, Failed}: true,
	{Working, Queued}: true, {Working, Questions}: true, {Working, Gating}: true, {Working, Failed}: true,
	{Questions, Queued}: true, {Questions, Rejected}: true,
	{Gating, Working}: true, {Gating, Queued}: true, {Gating, Review}: true, {Gating, Failed}: true, {Gating, Rejected}: true,
	{Review, Queued}: true, {Review, Approved}: true, {Review, Rejected}: true,
	{Approved, Applying}: true, {Approved, Queued}: true, {Approved, Review}: true, {Approved, Failed}: true, {Approved, Rejected}: true,
	{Applying, Applied}: true, {Applying, ApplyFailed}: true,
	{ApplyFailed, Applying}: true,
	{Questions, Planned}:    true,
}

func TestTransitions(t *testing.T) {
	for _, from := range States {
		for _, to := range States {
			want := allowed[[2]State{from, to}]
			if got := CanTransition(from, to); got != want {
				t.Errorf("%s → %s: got %v, want %v", from, to, got, want)
			}
			if err := Transition(from, to); (err == nil) != want {
				t.Errorf("Transition(%s, %s) = %v", from, to, err)
			}
		}
	}
}

func TestTerminal(t *testing.T) {
	want := map[State]bool{Applied: true, Rejected: true, ApplyFailed: true, Failed: true, Planned: true}
	for _, s := range States {
		if s.Terminal() != want[s] {
			t.Errorf("%s.Terminal() = %v", s, s.Terminal())
		}
	}
}

// The strings are wire format, shared with the overlay and the committed
// request files.
func TestWireStrings(t *testing.T) {
	want := []string{"queued", "working", "questions", "gating", "review", "approved", "applying",
		"applied", "rejected", "apply-failed", "failed", "planned"}
	if len(States) != len(want) {
		t.Fatalf("%d states, want %d", len(States), len(want))
	}
	for i, s := range States {
		if string(s) != want[i] {
			t.Errorf("state %d is %q, want %q", i, s, want[i])
		}
	}
}

func TestUnknownStates(t *testing.T) {
	for _, s := range []State{"", "done", "Review", "apply_failed"} {
		if s.Valid() || s.Terminal() {
			t.Errorf("%q valid", s)
		}
		if Transition(s, Working) == nil || Transition(Queued, s) == nil {
			t.Errorf("transition with %q allowed", s)
		}
	}
}
