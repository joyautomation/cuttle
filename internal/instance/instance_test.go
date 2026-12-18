package instance

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
)

// A unit's tree is read once per (commit, unit), "" with no commit, and
// "" (not cached) when git can't say.
func TestTreeCache(t *testing.T) {
	calls := 0
	fail := false
	i := &Instance{UnitTree: func(_ context.Context, commit, unit string) (string, error) {
		calls++
		if fail {
			return "", errors.New("git broke")
		}
		return "tree-" + commit + "-" + unit, nil
	}}
	ctx := context.Background()
	if got := i.tree(ctx, "c1", "a"); got != "tree-c1-a" {
		t.Errorf("%q", got)
	}
	i.tree(ctx, "c1", "a")
	if calls != 1 {
		t.Errorf("%d calls, want 1", calls)
	}
	if got := i.tree(ctx, "", "a"); got != "" || calls != 1 {
		t.Errorf("no commit: %q, %d calls", got, calls)
	}
	fail = true
	if got := i.tree(ctx, "c2", "a"); got != "" {
		t.Errorf("error: %q", got)
	}
	fail = false
	if got := i.tree(ctx, "c2", "a"); got != "tree-c2-a" {
		t.Errorf("an error was cached: %q", got)
	}
	if got := (&Instance{}).tree(ctx, "c1", "a"); got != "" {
		t.Errorf("no UnitTree: %q", got)
	}
}

// A unit that isn't running is listed only when its last apply failed: a
// unit no longer assigned (stopped, ok) is gone, not "stopped".
func TestFailedDown(t *testing.T) {
	last := map[string]contract.UnitApply{
		"up":      {OK: true, Action: contract.ActionNone},
		"failed":  {OK: false, Action: contract.ActionStart},
		"removed": {OK: true, Action: contract.ActionStop},
		"never":   {OK: true, Action: contract.ActionNone},
		"badstop": {OK: false, Action: contract.ActionStop},
	}
	get := func(u string) (contract.UnitApply, bool) { ua, ok := last[u]; return ua, ok }
	got := failedDown(map[string]string{"up": "c"}, []string{"badstop", "failed", "never", "removed", "unknown", "up"}, get)
	if strings.Join(got, ",") != "badstop,failed" {
		t.Errorf("%v", got)
	}
}
