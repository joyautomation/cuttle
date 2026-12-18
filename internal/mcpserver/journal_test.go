package mcpserver

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/joyautomation/cuttle/internal/unitread"
)

// journalOf puts n events at each of the given milliseconds after start, each
// with an id of its own.
func journalOf(start time.Time, at map[int]int) unitread.Journal {
	var j unitread.Journal
	for ms, n := range at {
		for i := range n {
			j.Events = append(j.Events, unitread.Event{TS: start.UnixMilli() + int64(ms), ID: fmt.Sprintf("E%d-%d", ms, i), Kind: "active"})
		}
	}
	return j
}

// walk reads a journal to its end as the tool's description says to, and
// returns how often each event came.
func walk(t *testing.T, e *env, cs *mcp.ClientSession, args map[string]any, each func(page int)) (map[string]int, int) {
	t.Helper()
	got := map[string]int{}
	last := time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	for page := 1; page <= 100; page++ {
		var v alarmView
		e.into(cs, "read_alarms", args, &v)
		for _, x := range v.Events {
			if got[x.ID]++; x.At.After(last) {
				t.Errorf("page %d: %s is newer than the one before it", page, x.ID)
			}
			last = *x.At
		}
		if v.Truncated != (v.NextCursor != "") {
			t.Fatalf("truncated %v with next_cursor %q", v.Truncated, v.NextCursor)
		}
		if !v.Truncated {
			return got, page
		}
		if len(v.Events) == 0 {
			t.Fatalf("page %d is empty and says there is more", page)
		}
		args["cursor"] = v.NextCursor
		if each != nil {
			each(page)
		}
	}
	t.Fatal("100 pages and no end")
	return nil, 0
}

// Paging always moves on, and every event comes once, however many share a
// millisecond and wherever a page ends in it.
func TestJournalPagesLoseAndRepeatNothing(t *testing.T) {
	start := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		at    map[int]int
		limit int
	}{
		"one at a time":                 {map[int]int{0: 1, 1: 1, 2: 1, 9: 1}, 1},
		"more than limit in one":        {map[int]int{500: 450}, 100},
		"that, between others":          {map[int]int{0: 3, 499: 1, 500: 450, 501: 30, 900: 7}, 100},
		"a page that ends with one":     {map[int]int{5: 10, 6: 10, 7: 10}, 10},
		"a page that ends in one":       {map[int]int{5: 10, 6: 10, 7: 10}, 7},
		"the first ms of the range":     {map[int]int{0: 25}, 10},
		"all in one page":               {map[int]int{0: 5, 7: 5}, 200},
		"none":                          {nil, 10},
		"as many as limit, and no more": {map[int]int{3: 10}, 10},
		"as many as are read in one go": {map[int]int{3: maxOneMs}, 200},
		"a thousand, two milliseconds":  {map[int]int{3: 500, 4: 500}, 200},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			e.s.now = func() time.Time { return start.Add(time.Hour) }
			e.u.journal = journalOf(start, c.at)
			e.s.limits = limits{} // a call a minute is another test's
			got, _ := walk(t, e, e.connect("laptop"), map[string]any{"unit": "lift", "from": start.Format(time.RFC3339), "limit": c.limit}, func(int) {
				e.s.limits.mu.Lock()
				e.s.limits.by = nil
				e.s.limits.mu.Unlock()
			})
			for _, x := range e.u.journal.Events {
				if got[x.ID] != 1 {
					t.Fatalf("%s came %d times", x.ID, got[x.ID])
				}
			}
			if len(got) != len(e.u.journal.Events) {
				t.Errorf("%d events of %d", len(got), len(e.u.journal.Events))
			}
		})
	}
}

// What ends a page is its size too, within a millisecond as well.
func TestJournalPagesCutBySize(t *testing.T) {
	e := setup(t)
	start := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	e.s.now = func() time.Time { return start.Add(time.Hour) }
	e.u.journal = journalOf(start, map[int]int{1: 120, 2: 60})
	for i := range e.u.journal.Events {
		e.u.journal.Events[i].Name = strings.Repeat("<", 200)
	}
	got, pages := walk(t, e, e.connect("laptop"), map[string]any{"unit": "lift", "from": start.Format(time.RFC3339), "limit": 200}, nil)
	if len(got) != 180 || pages < 5 {
		t.Errorf("%d events in %d pages", len(got), pages)
	}
}

// Where nothing can be promised, the answer says so and gives no page.
func TestJournalSaysWhatItCannotRead(t *testing.T) {
	e := setup(t)
	cs := e.connect("laptop")
	start := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	e.s.now = func() time.Time { return start.Add(time.Hour) }
	args := map[string]any{"unit": "lift", "from": start.Format(time.RFC3339), "limit": 10}
	e.u.journal = journalOf(start, map[int]int{1: 30})
	var v alarmView
	e.into(cs, "read_alarms", args, &v)
	args["cursor"] = v.NextCursor
	e.u.journal.Events = e.u.journal.Events[1:] // the controller forgot its oldest
	if s, bad := e.call(cs, "read_alarms", args); !bad || !strings.Contains(s, "journal has changed") {
		t.Errorf("a journal that changed: %s", s)
	}
	for _, c := range []string{"x", "1.0", "1.0.0", "1.2.1", "1.-1.0", v.NextCursor + " ", "99999999999999999.0.0", "01.0.0"} {
		args["cursor"] = c
		if s, bad := e.call(cs, "read_alarms", args); !bad || !strings.Contains(s, "cursor must be next_cursor") {
			t.Errorf("cursor %q: %s", c, s)
		}
	}
	args["cursor"], args["to"] = v.NextCursor, start.Add(time.Minute).Format(time.RFC3339)
	if s, bad := e.call(cs, "read_alarms", args); !bad || !strings.Contains(s, "without to") {
		t.Errorf("a cursor and to: %s", s)
	}
	delete(args, "cursor")
	delete(args, "to")
	e.u.journal = journalOf(start, map[int]int{1: maxOneMs + 1, 2: 1})
	if s, bad := e.call(cs, "read_alarms", args); !bad || !strings.Contains(s, "share the time 2026-12-15T08:00:00.001Z") {
		t.Errorf("too many in one millisecond: %s", s)
	}
	e.u.journal, e.u.wild = journalOf(start.Add(-time.Hour), map[int]int{1: 3}), true
	if s, bad := e.call(cs, "read_alarms", args); !bad || !strings.Contains(s, "another time than was asked for") {
		t.Errorf("events out of the range: %s", s)
	}
}
