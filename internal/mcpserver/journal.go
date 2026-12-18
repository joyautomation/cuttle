package mcpserver

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/unitread"
)

// Paging a unit's alarm journal. The controller answers the newest events of
// a range, whole milliseconds at both ends, and many events share one: when it
// starts, every alarm that stands is journaled in the same one. So "go on from
// the oldest you got" would repeat events, or the same page for ever. Cuttle
// reads the millisecond a page ends in whole and puts it in an order of its
// own, since not every journal of the controller's has one, and the cursor
// says how far into it the page came.

// maxOneMs is the most events of one millisecond read; the controller keeps
// 5000 in memory.
const maxOneMs = 5000

// cursor is where the next page starts: at ms, after the first skip of its
// total events. skip 0 is the start of ms.
type cursor struct {
	ms          int64
	skip, total int
}

func (c cursor) String() string { return fmt.Sprintf("%d.%d.%d", c.ms, c.skip, c.total) }

func parseCursor(s string) (cursor, bool) {
	var c cursor
	_, err := fmt.Sscanf(s, "%d.%d.%d", &c.ms, &c.skip, &c.total)
	return c, err == nil && c.String() == s && c.skip >= 0 && c.total >= c.skip
}

// events are at least limit events of a unit from from to to, or after c,
// newest first, or all there are, and whether there may be older ones. Every
// millisecond among them is whole, but for what c skips.
func (s *Server) events(ctx context.Context, unit string, from, to int64, c cursor, limit int) ([]unitread.Event, bool, error) {
	var out []unitread.Event
	if c.skip > 0 {
		same, err := s.oneMs(ctx, unit, c.ms)
		if err != nil {
			return nil, false, err
		}
		if len(same) != c.total {
			return nil, false, &api.Error{Code: api.CodeWrongState, Message: "the journal has changed at next_cursor: read it again without it"}
		}
		out, to = same[c.skip:], c.ms-1
	}
	if to < from {
		return out, false, nil
	}
	if len(out) >= limit {
		return out, true, nil
	}
	j, err := s.journal(ctx, unit, from, to, limit-len(out))
	if err != nil {
		return nil, false, err
	}
	if !j.Truncated {
		return append(out, j.Events...), false, nil
	}
	if len(j.Events) == 0 {
		return nil, false, &api.Error{Code: api.CodeWrongState, Message: "the unit says there are more events and gives none"}
	}
	// The page may end within a millisecond: read that one whole. If nothing
	// older is left, that alone is more than the page holds.
	last := j.Events[len(j.Events)-1].TS
	same, err := s.oneMs(ctx, unit, last)
	if err != nil {
		return nil, false, err
	}
	newer := slices.IndexFunc(j.Events, func(e unitread.Event) bool { return e.TS == last })
	return slices.Concat(out, j.Events[:newer], same), true, nil
}

// oneMs is every event of one millisecond. It says so if there are more than
// it can read, rather than leave any out.
func (s *Server) oneMs(ctx context.Context, unit string, ms int64) ([]unitread.Event, error) {
	j, err := s.journal(ctx, unit, ms, ms, maxOneMs)
	if err != nil {
		return nil, err
	}
	if j.Truncated {
		return nil, &api.Error{Code: api.CodeTooLarge, Message: fmt.Sprintf("over %d events share the time %s, more than can be read: ask for the time after it, and the time before it, on their own",
			maxOneMs, time.UnixMilli(ms).UTC().Format(time.RFC3339Nano))}
	}
	return j.Events, nil
}

// journal is the unit's answer, newest first, and within a millisecond in an
// order that is the same each time.
func (s *Server) journal(ctx context.Context, unit string, from, to int64, limit int) (unitread.Journal, error) {
	j, err := s.units.Journal(ctx, unit, time.UnixMilli(from), time.UnixMilli(to), limit)
	if err != nil {
		return j, err
	}
	for _, e := range j.Events {
		if e.TS < from || e.TS > to {
			return j, &api.Error{Code: api.CodeWrongState, Message: "the unit answered events of another time than was asked for"}
		}
	}
	slices.SortFunc(j.Events, func(a, b unitread.Event) int {
		return cmp.Or(cmp.Compare(b.TS, a.TS), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.State, b.State),
			cmp.Compare(a.By, b.By), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.Site, b.Site))
	})
	return j, nil
}

// after is the cursor for what follows the first n of evs, which are all that
// a page after c shows; more is whether older events than evs may be there.
// nil at the end.
func after(evs []unitread.Event, n int, more bool, c cursor) *cursor {
	if n == len(evs) {
		if !more || n == 0 {
			return nil
		}
		return &cursor{ms: evs[n-1].TS - 1}
	}
	next := cursor{ms: evs[n].TS}
	for i, e := range evs {
		if e.TS == next.ms {
			next.total++
			if i < n {
				next.skip++
			}
		}
	}
	if next.ms == c.ms {
		next.skip, next.total = next.skip+c.skip, next.total+c.skip
	}
	if next.skip == 0 {
		next.total = 0
	}
	return &next
}
