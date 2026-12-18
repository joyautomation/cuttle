package builder

import "testing"

// A cost event carries integer micro-dollars; people see dollars.
func TestCostText(t *testing.T) {
	for in, want := range map[string]string{"14000": "$0.0140", "1950000": "$1.9500", "0": "$0.0000", "x": "x"} {
		if got := costText(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
