package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/contextb"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/unitread"
)

// The unit tools and a round's context read one State alike: what one calls
// forced or not good, the other does too.
func TestToolsAndContextAgreeOnForcesAndQuality(t *testing.T) {
	st := unitread.State{
		Tags:    map[string]any{"Bank": []any{0, 7}, "Level": 4.5, "Pump": map[string]any{"Speed": 1}},
		Quality: map[string]string{"level": "stale", "Pump.Speed": "bad", "Gone": "notConnected"},
		Forces:  map[string]any{"BANK[2]": 7, "Level": 4.5},
	}
	rows, err := flatten(st, unitread.Meta{}, []string{"*"})
	if err != nil {
		t.Fatal(err)
	}
	root, dir := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "units", "lift"), 0o755); err != nil {
		t.Fatal(err)
	}
	man := "tags:\n  - { name: Bank }\n  - { name: Gone }\n  - { name: Level }\n  - { name: Pump }\n"
	if err := os.WriteFile(filepath.Join(root, "units", "lift", "nautilus.yaml"), []byte(man), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &contextb.Builder{Live: func(context.Context, string) (contextb.Live, error) {
		return contextb.Live{State: st, QualityKnown: true}, nil
	}}
	if err := b.Build(t.Context(), store.Request{ID: "r-20261225-0001", Where: store.Where{Unit: "lift"}}, root, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "context.md"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(got)
	for _, want := range []string{
		"`Bank` = `[0,7]` (`BANK[2]` forced)", "`Gone`: no value (quality `notConnected`)",
		"`Level` = `4.5` (forced, quality `stale`)", "`Pump.Speed` quality `bad`",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("context: no %q in:\n%s", want, s)
		}
	}
	// The same names, marked the same, in the tools' rows.
	marked := map[string]string{}
	for _, r := range rows {
		if r.forced || r.quality != "" {
			m := r.quality
			if r.forced {
				m = "forced " + m
			}
			marked[unitread.Key(r.name)] = m
		}
	}
	// Bank[2] has a row of its own: the tools count an array's elements by #.
	want := map[string]string{"BANK[2]": "forced ", "GONE": "notConnected", "LEVEL": "forced stale", "PUMP.SPEED": "bad"}
	if len(marked) != len(want) {
		t.Errorf("tools: %v, want %v", marked, want)
	}
	for k, v := range want {
		if marked[k] != v {
			t.Errorf("tools: %s is %q, want %q", k, marked[k], v)
		}
	}
}

// A member with only a force keeps what its tag says of the quality.
func TestAForcedMemberKeepsItsTagsQuality(t *testing.T) {
	rows, err := flatten(unitread.State{
		Tags:    map[string]any{"Pump": map[string]any{"Speed": 1}},
		Quality: map[string]string{"Pump": "bad"},
		Forces:  map[string]any{"Pump.Speed": 1},
	}, unitread.Meta{}, []string{"*"})
	if err != nil || len(rows) != 1 || !rows[0].forced || rows[0].quality != "bad" {
		t.Errorf("%+v, %v", rows, err)
	}
}

// A tag forced whole stays forced on a member with a quality of its own.
func TestAMemberOfAForcedTagStaysForced(t *testing.T) {
	rows, err := flatten(unitread.State{
		Tags:    map[string]any{"Pump": map[string]any{"Speed": 1}},
		Quality: map[string]string{"Pump.Speed": "bad"},
		Forces:  map[string]any{"Pump": 1},
	}, unitread.Meta{}, []string{"*"})
	if err != nil || len(rows) != 1 || !rows[0].forced || rows[0].quality != "bad" {
		t.Errorf("%+v, %v", rows, err)
	}
}
