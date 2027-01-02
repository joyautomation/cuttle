package follow

import (
	"slices"

	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/unitmoves"
)

// box is who an order to let go of a unit is for. It is asked before the state has that order: a unit that was released is off
// it (forget).
func (f *Follower) box() unitmoves.Box {
	return unitmoves.Box{Name: f.id.instance, Had: f.st.had}
}

// had reports whether the unit ever ran well here, and wasn't stopped for good since.
func (s state) had(unit string) bool { return s.Units[unit].Good != "" }

// Had is that by the files of an instance that isn't following now. joined: one has joined here, and it is for d to say.
func (d *Dir) Had(unit string) (had, joined bool) {
	_, joined, _ = d.Follows()
	if !joined {
		return false, false
	}
	_, s, err := d.both()
	return err == nil && s.had(unit), true
}

// Leaving are the units that this instance is to let go of, as of the last go-ahead by which it has tried that.
type Leaving struct {
	By    string // its hash
	Units []Leave
}

// Leave is one of them.
type Leave struct {
	Unit, To string
	NoCopy   bool // it runs on, as its saved values can't be copied
}

// Leaving gives none before the units had their turn here, and while the newest go-ahead's hasn't come.
func (f *Follower) Leaving() Leaving {
	f.fmu.Lock()
	defer f.fmu.Unlock()
	if f.asked.By != f.st.Seen.Hash {
		return Leaving{}
	}
	return Leaving{f.asked.By, slices.Clone(f.asked.Units)}
}

// turned has Leaving say that each unit in moves had its turn by the go-ahead with this hash.
func (f *Follower) turned(hash string, moves []goahead.Move) {
	l := Leaving{By: hash}
	for _, m := range moves {
		x := f.leaves[m.Unit]
		l.Units = append(l.Units, Leave{m.Unit, m.To, !x.done && x.runs})
	}
	f.fmu.Lock()
	defer f.fmu.Unlock()
	f.asked = l
}
