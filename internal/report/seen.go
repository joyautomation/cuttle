package report

import (
	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/rollout"
)

// Seen is what the last report of an instance says to a change that goes from one instance to
// the next (package rollout, which says what that word can do).
func (b *Book) Seen(instance string) rollout.Seen {
	can := b.Known(instance)
	b.mu.Lock()
	now, e := b.now(), b.last[instance]
	b.mu.Unlock()
	s := rollout.Seen{CanReport: can, Twice: e.isTwice(now)}
	if e.newer { // it reports, in a form that says nothing here: that is no silence
		s.Heard = true
		return s
	}
	how, at := e.heard(now)
	if at != nil {
		s.At = *at
	}
	p := e.Report
	// Trouble is only that nothing newer comes: it says nothing against what runs.
	s.Heard, s.OK = how == api.HeardNow, p.State == OK || p.State == Trouble
	s.Boot, s.Term, s.Number, s.Hash = p.Boot, p.Obeys.Term, p.Obeys.Number, p.Obeys.Hash
	if h := p.Held; h != nil {
		s.Held = &rollout.Hold{By: h.By, At: h.At, Left: h.Left}
	}
	s.HoldUnread = p.HoldUnread
	s.Units = map[string]rollout.Unit{}
	for _, u := range p.Units {
		s.Units[u.Unit] = rollout.Unit{Commit: u.Commit, Healthy: u.Healthy, Refused: u.Refused}
	}
	return s
}
