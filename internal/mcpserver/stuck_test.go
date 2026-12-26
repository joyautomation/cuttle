package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/unitread"
)

type stateOnly struct {
	Units
	st unitread.State
}

func (u stateOnly) State(context.Context, string, []string) (unitread.State, error) { return u.st, nil }
func (u stateOnly) Meta(context.Context, string) (unitread.Meta, error) {
	return unitread.Meta{}, nil
}

func stalledJSON(t *testing.T, tasks []unitread.StuckTask) string {
	t.Helper()
	s := &Server{units: stateOnly{st: unitread.State{Stuck: tasks}}}
	v, err := s.readTags(t.Context(), api.Caller{}, tagArgs{Unit: "lift", Tags: []string{"*"}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadTagsSaysWhatIsNotScanning(t *testing.T) {
	got := stalledJSON(t, []unitread.StuckTask{{Task: "slow", SinceMs: 1798237594840}, {Task: "x\nsk-ant-api03-AAAABBBBCCCCDDDDEEEEFFFF"}, {Task: "main"}})
	if !strings.Contains(got, `"not_scanning":[{"task":"main"},{"task":"slow","since":"2026-12-25T22:26:34.84Z"},`) ||
		strings.Contains(got, "AAAABBBB") || strings.Contains(got, `\n`) || strings.Contains(got, "more_not_scanning") {
		t.Errorf("%s", got)
	}
	if got := stalledJSON(t, nil); strings.Contains(got, "scanning") {
		t.Errorf("no task is stuck: %s", got)
	}
	var many []unitread.StuckTask
	for i := range unitread.MaxStuck + 2 {
		many = append(many, unitread.StuckTask{Task: fmt.Sprintf("a%d", i)})
	}
	if got := stalledJSON(t, many); strings.Count(got, `"task":`) != unitread.MaxStuck || !strings.Contains(got, `"more_not_scanning":2`) {
		t.Errorf("%s", got)
	}
}
