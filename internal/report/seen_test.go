package report

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/rollout"
)

func TestWhatAReportSaysToARollout(t *testing.T) {
	d := newDesk(t)
	if s := d.Seen("b"); !s.CanReport || s.Heard || s.OK || s.Twice || len(s.Units) != 0 {
		t.Errorf("never heard: %+v", s)
	}
	if d.token = false; d.Seen("b").CanReport {
		t.Error("it has no token")
	}
	d.token = true

	p := good(1)
	p.Units[1] = Unit{Unit: "well", Commit: old, Healthy: true, Refused: cur}
	d.send("b", p)
	want := rollout.Seen{CanReport: true, Heard: true, OK: true, Boot: boot, Term: 1, Number: 42, Hash: hash,
		Units: map[string]rollout.Unit{"pump": {Commit: cur, Healthy: true}, "well": {Commit: old, Healthy: true, Refused: cur}}}
	s := d.Seen("b")
	if s.At.IsZero() {
		t.Error("when it was heard isn't said")
	}
	if s.At = want.At; !reflect.DeepEqual(s, want) {
		t.Errorf("%+v, want %+v", s, want)
	}

	seq := uint64(1)
	for state, ok := range map[string]bool{OK: true, Trouble: true, Refused: false, Waiting: false} {
		seq++
		p := good(seq)
		p.State = state
		d.send("b", p)
		if s := d.Seen("b"); s.OK != ok || !s.Heard {
			t.Errorf("%s: %+v", state, s)
		}
	}

	at := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	for _, h := range []*rollout.Hold{{By: "ann", At: at, Left: old}, nil} {
		seq++
		p := good(seq)
		if p.HoldUnread = h == nil; h != nil {
			p.Held = &Held{By: h.By, At: h.At, Left: h.Left}
		}
		d.send("b", p)
		if s := d.Seen("b"); s.HoldUnread != (h == nil) || !reflect.DeepEqual(s.Held, h) {
			t.Errorf("held by %+v: %+v, unread: %v", h, s.Held, s.HoldUnread)
		}
	}

	d.at = d.at.Add(silentAfter - time.Second)
	if !d.Seen("b").Heard {
		t.Error("silent too early")
	}
	d.at = d.at.Add(time.Second)
	if d.Seen("b").Heard {
		t.Error("it is silent")
	}

	// A report of before this start of the builder's Cuttle is no word of now.
	d.send("b", good(seq+1))
	if !d.Seen("b").Heard {
		t.Error("it is heard again")
	}
	d.open()
	if s := d.Seen("b"); s.Heard || s.Number != 42 {
		t.Errorf("from before the start: %+v", s)
	}

	// Two programs with its token.
	p = good(1)
	p.Boot = strings.Repeat("c", 32)
	d.send("b", p)
	d.send("b", good(seq+2))
	if !d.Seen("b").Twice {
		t.Error("two report as it")
	}

	// A form that can't be read says nothing of its units, and it isn't silent either.
	d.send("b", `{"v": 2}`)
	if s := d.Seen("b"); !s.Heard || s.OK || s.Hash != "" || len(s.Units) != 0 {
		t.Errorf("in a newer form: %+v", s)
	}
}
