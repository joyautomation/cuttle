package follow

import (
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
)

// The builder was put back from a copy, and its git server is gone for good: it signs on from an older go-ahead than the one
// that this instance obeyed last. Whatever its numbers come to, the instance takes no version of that line, and a new join
// file helps only once the builder's number is higher than its own.
func TestABuilderFromACopySignsOn(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	lastC, prev, last, main := b.lastC, b.prev, b.last, b.main // the copy
	b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# 2\n"})
	b.sign(nil)
	newest := b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# 3\n"})
	b.sign(nil)
	f := b.start()
	b.turn(f)
	b.runs("tank=" + newest)
	own := b.saved().Seen.Number

	b.lastC, b.prev, b.last, b.main = lastC, prev, last, main
	older := b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# another\n"})
	join := func() (Joined, error) {
		j := b.join()
		j.First = false
		return OpenDir(b.state).Join(j, JoinOpts{Now: time.Now()})
	}
	for b.last.Number < own+3 {
		r := b.sign(func(r *goahead.Record) {})
		f.due = time.Time{}
		b.turn(f)
		b.runs("tank=" + newest)
		if f.News().Refused == "" {
			t.Errorf("number %d isn't refused", r.Number)
		}
		t.Logf("number %d of the copy, own %d: %s", r.Number, own, f.News().Refused)
		if r.Number < own {
			if got, err := join(); err != nil || !got.Kept {
				t.Errorf("a join at number %d: %+v %v", r.Number, got, err)
			}
		}
	}
	if got, err := join(); err != nil || got.Kept {
		t.Fatalf("a join with a higher number: %+v %v", got, err)
	}
	b.sign(nil)
	f = b.start()
	b.turn(f)
	b.runs("tank=" + older)
}
