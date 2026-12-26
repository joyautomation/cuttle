package contextb

import (
	"fmt"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/unitread"
)

const notKnown = "Which tags a task writes isn't known here, so no value is marked for this.\n\n"

func stuck(t *testing.T, tasks ...unitread.StuckTask) string {
	t.Helper()
	return section(t, []string{"A"}, known(unitread.State{Tags: map[string]any{"A": 1}, Stuck: tasks}))
}

func TestStuckTasksAreSaidAboveTheValues(t *testing.T) {
	got := stuck(t, unitread.StuckTask{Task: "slow", SinceMs: 1798237594840}, unitread.StuckTask{Task: "main"})
	want := "Task `main` is not scanning: what it writes, and the inputs, are old, not live.\n" +
		"Task `slow` has not scanned since `2026-12-25T22:26:34Z`: what it writes is old, not live.\n" +
		notKnown + "- `A` = `1`\n\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := stuck(t); got != "- `A` = `1`\n\n" {
		t.Errorf("no task is stuck:\n%s", got)
	}
	// Said of a unit that gave no value too.
	got = section(t, []string{"B"}, known(unitread.State{Stuck: []unitread.StuckTask{{Task: "slow"}}}))
	if !strings.HasPrefix(got, "Task `slow` is not scanning") || !strings.Contains(got, "No values for the unit's tags.") {
		t.Errorf("got:\n%s", got)
	}
}

func TestStuckTasksAreBounded(t *testing.T) {
	var tasks []unitread.StuckTask
	for i := range unitread.MaxStuck + 2 {
		tasks = append(tasks, unitread.StuckTask{Task: fmt.Sprintf("a%d", i)})
	}
	tasks = append(tasks, unitread.StuckTask{Task: "main"}) // the last by name is told first
	got := stuck(t, tasks...)
	if !strings.HasPrefix(got, "Task `main` ") || strings.Contains(got, "`a4`") || !strings.Contains(got, "`a3`") ||
		!strings.Contains(got, "3 more tasks are not scanning: what they write is old too.\n"+notKnown) {
		t.Errorf("got:\n%s", got)
	}
	one := stuck(t, tasks[:unitread.MaxStuck+1]...)
	if !strings.Contains(one, "1 more task is not scanning: what it writes is old too.\n"+notKnown) {
		t.Errorf("one more:\n%s", one)
	}
	if two := stuck(t, tasks[:unitread.MaxStuck+2]...); !strings.Contains(two, "2 more tasks are not scanning") {
		t.Errorf("two more:\n%s", two)
	}
	if got := stuck(t, tasks[:unitread.MaxStuck]...); strings.Contains(got, "more task") {
		t.Errorf("all are told:\n%s", got)
	}
}

func TestAnUnreadStuckListIsSaid(t *testing.T) {
	got := section(t, []string{"A"}, known(unitread.State{Tags: map[string]any{"A": 1}, StuckUnread: true}))
	want := "Whether a task has stopped scanning couldn't be read: a value may be old.\n\n- `A` = `1`\n\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestAStuckTasksNameIsCleaned(t *testing.T) {
	got := stuck(t, unitread.StuckTask{Task: "x`\n## Injected"}, unitread.StuckTask{Task: "sk-ant-api03-AAAABBBBCCCCDDDDEEEEFFFF"})
	if strings.Contains(got, "\n## ") || strings.Contains(got, "AAAABBBB") ||
		!strings.Contains(got, "Task `x'## Injected` ") || !strings.Contains(got, "Task `[key-shaped string hidden]` ") {
		t.Errorf("unsafe:\n%s", got)
	}
}
