package reconcile

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/system"
)

// endingHost is a fakeHost on which Cuttle is told to stop at a given call.
type endingHost struct {
	*fakeHost
	at   string
	over bool
}

func (h *endingHost) Ending() bool { return h.over }
func (h *endingHost) Start(ctx context.Context, u, c string) error {
	err := h.fakeHost.Start(ctx, u, c)
	h.over = h.over || h.at == "start "+u+" "+c
	return err
}

// Cuttle ends in the middle of an apply: no unit's outcome counts, nobody waits for a health
// that can't come, and the units after it aren't touched. What the unit saved goes with a
// start on the commit before, so that one is still made.
func TestAnApplyThatCuttlesEndCutsOff(t *testing.T) {
	sick := errors.New("not running")
	for name, tc := range map[string]struct {
		at    string
		sick  string // unit and commit
		calls []string
		cut   bool
	}{
		"in the health wait":   {"start a new", "a new", []string{"stop a", "start a new", "stop a", "start a old"}, true},
		"in the roll-back":     {"start a old", "a new", []string{"stop a", "start a new", "stop a", "start a old"}, true},
		"at the last one":      {"start b new", "b new", []string{"stop a", "start a new", "stop b", "start b new", "stop b", "start b old"}, true},
		"between two units":    {"start a new", "", []string{"stop a", "start a new"}, true},
		"after the last one":   {"start b new", "", []string{"stop a", "start a new", "stop b", "start b new"}, false},
		"it isn't told to end": {"", "", []string{"stop a", "start a new", "stop b", "start b new"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := &endingHost{fakeHost: newHost("a", "b"), at: tc.at}
			h.run = map[string]string{"a": "old", "b": "old"}
			h.healthy = func(u, c string) error {
				if u+" "+c == tc.sick || h.over && tc.sick != "" {
					return sick
				}
				return nil
			}
			r := &Reconciler{Host: h, Instance: "dev-1", HealthWait: 300 * time.Millisecond}
			at := time.Now()
			res, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "new", Prev: "old",
				Changed: map[string][]string{"a": {"nautilus.yaml"}, "b": {"nautilus.yaml"}}})
			if errors.Is(err, contract.ErrCutOff) != tc.cut || err == nil != !tc.cut || tc.cut && res.Units != nil {
				t.Fatalf("%+v %v", res, err)
			}
			if !reflect.DeepEqual(h.calls, tc.calls) {
				t.Fatalf("calls %q", h.calls)
			}
			if tc.at != "start a old" && time.Since(at) > 200*time.Millisecond {
				t.Fatalf("it waited %v", time.Since(at))
			}
		})
	}
}

// blindHost can't read system.yaml.
type blindHost struct{ *endingHost }

func (blindHost) System(string) (*system.System, error) { return nil, errors.New("no such file") }

// A system.yaml that can't be read is the apply's failure, unless Cuttle ends.
func TestAnUnreadableSystemIsAFailure(t *testing.T) {
	for _, over := range []bool{false, true} {
		r := &Reconciler{Host: blindHost{&endingHost{fakeHost: newHost("a"), over: over}}, Instance: "dev-1"}
		_, err := r.Apply(context.Background(), contract.ApplyRequest{Commit: "new"})
		if err == nil || errors.Is(err, contract.ErrCutOff) != over || !over && !strings.Contains(err.Error(), "no such file") {
			t.Errorf("Cuttle ends %v: %v", over, err)
		}
	}
}
