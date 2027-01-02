package goahead

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A unit may run on one instance only, and an instance that was cut off runs its units still. So one that gets a unit
// starts it only when the go-ahead says, for each other instance that ever had it, why that one doesn't run it: that is a
// Move. Moves stay in every go-ahead that follows, until the unit goes back to the instance that the Move is from.
//
// Follow is the one way to make a record with them, and an instance that follows holds each record to the same rules
// (Steps, Fits, Unfinished).

// The states of a Move. Another one is refused.
const (
	// Ordered: From is to stop the unit, and nobody may start it.
	Ordered = "ordered"
	// Released: From said that it has stopped the unit, and obeyed the go-ahead with the hash Order as it said so.
	Released = "released"
	// Never: no go-ahead ever gave From a version that has the unit there.
	Never = "never"
	// Off: the person By said that From is switched off.
	Off = "off"
)

// NoValues is a Move's Values when the unit starts without saved ones.
const NoValues = "none"

// maxBy is the longest name in a Move, in bytes.
const maxBy = 200

// Move says why From doesn't run Unit, which went on to To.
type Move struct {
	Unit  string `json:"unit"`
	From  string `json:"from"`
	To    string `json:"to"`
	State string `json:"state"`
	Order string `json:"order"` // with Released: the hash of the last go-ahead that has it as Ordered
	By    string `json:"by"`    // with Off: who said so
	// Values is the hash of the saved values that the unit starts with on To, or NoValues; "" while it is Ordered.
	Values string `json:"values"`
}

// done: From doesn't run the unit.
func (m Move) done() bool { return m.State == Released || m.State == Never || m.State == Off }

func (m Move) key() [2]string { return [2]string{m.Unit, m.From} }

func compareMoves(a, b Move) int {
	if c := strings.Compare(a.Unit, b.Unit); c != 0 {
		return c
	}
	return strings.Compare(a.From, b.From)
}

// check is every rule on the move by itself.
func (m Move) check() error {
	if !nameRe.MatchString(m.Unit) || !nameRe.MatchString(m.From) || !nameRe.MatchString(m.To) || m.From == m.To {
		return errors.New("a name in one of its moves is not valid")
	}
	bad := func(what string) error {
		return fmt.Errorf("the %s in its move of %s from %s is not valid", what, m.Unit, m.From)
	}
	switch {
	case m.State != Ordered && !m.done():
		return bad("state")
	case m.State == Released && !hexRe.MatchString(m.Order), m.State != Released && m.Order != "":
		return bad("order")
	case m.State == Off && !isName(m.By), m.State != Off && m.By != "":
		return bad("person")
	case m.State == Ordered && m.Values != "", m.State != Ordered && m.Values != NoValues && !hexRe.MatchString(m.Values):
		return bad("hash of the values")
	}
	return nil
}

func isName(s string) bool {
	return s != "" && len(s) <= maxBy && utf8.ValidString(s) && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
}

func checkMoves(ms []Move) error {
	for i, m := range ms {
		if err := m.check(); err != nil {
			return err
		}
		if i > 0 && compareMoves(ms[i-1], m) >= 0 {
			return errors.New("its moves are not in order, or a unit's move from one instance is there twice")
		}
	}
	return nil
}

// Places are, by unit, the instances that have it.
type Places = map[string]map[string]bool

// Look is what the rules on moves ask of the system repo.
type Look struct {
	// At is who has which unit by system.yaml at commit.
	At func(commit string) (Places, error)
	// Homes is who had it by any version up to commit.
	Homes func(commit string) (Places, error)
	// Gave reports whether a go-ahead, landed or not, ever gave the instance a version that has the unit there. What can't
	// be told is an error. Nil: nobody here can tell, and the one who signed had to.
	Gave func(unit, instance string) (bool, error)
}

// Once is l that reads each version once. It is for one go-ahead: what it read stays as it was.
func Once(l Look) Look {
	once := func(read func(string) (Places, error)) func(string) (Places, error) {
		had := map[string]Places{}
		return func(commit string) (Places, error) {
			if p, ok := had[commit]; ok {
				return p, nil
			}
			p, err := read(commit)
			if err == nil {
				had[commit] = p
			}
			return p, err
		}
	}
	l.At, l.Homes = once(l.At), once(l.Homes)
	return l
}

// given is who runs which unit by r: each instance the ones that its own version has on it.
func (r Record) given(at func(string) (Places, error)) (Places, error) {
	out := Places{}
	for _, i := range r.Instances {
		p, err := at(i.Commit)
		if err != nil {
			return nil, err
		}
		for u, on := range p {
			if on[i.Name] {
				if out[u] == nil {
					out[u] = map[string]bool{}
				}
				out[u][i.Name] = true
			}
		}
	}
	return out, nil
}

// Fits refuses r when its versions have a unit on two instances, or on one that r says doesn't run it, or anywhere before
// each instance that had it has let go of it.
func (r Record) Fits(look Look) error {
	given, err := r.given(look.At)
	if err != nil {
		return err
	}
	for _, u := range slices.Sorted(maps.Keys(given)) {
		if on := slices.Sorted(maps.Keys(given[u])); len(on) > 1 {
			return refuse("it has the unit %s run on %s", u, strings.Join(on, " and "))
		}
	}
	for _, m := range r.Moves {
		if given[m.Unit][m.From] {
			return refuse("it has the unit %s run on %s, and moves it away from there", m.Unit, m.From)
		}
		if on := slices.Sorted(maps.Keys(given[m.Unit])); m.State == Ordered && len(on) > 0 {
			return refuse("it has the unit %s run on %s before %s has let go of it", m.Unit, on[0], m.From)
		}
	}
	return nil
}

// Steps refuses r when a move in it can't come after last, the record before it, which has the hash hash.
func (r Record) Steps(last Record, hash string, look Look) error {
	if len(last.Moves) == 0 && len(r.Moves) == 0 {
		return nil
	}
	was, now := map[[2]string]Move{}, map[[2]string]Move{}
	for _, m := range last.Moves {
		was[m.key()] = m
	}
	for _, m := range r.Moves {
		now[m.key()] = m
	}
	given, err := r.given(look.At)
	if err != nil {
		return err
	}
	before, err := last.given(look.At)
	if err != nil {
		return err
	}
	for _, m := range last.Moves {
		if _, ok := now[m.key()]; !ok && !given[m.Unit][m.From] {
			return refuse("it no longer says why %s doesn't run the unit %s", m.From, m.Unit)
		}
	}
	for _, m := range r.Moves {
		old, had := was[m.key()]
		switch {
		case had && m == old:
		case had && old.State == Ordered && old.To == m.To && (m.State == Off || m.State == Released && m.Order == hash):
		case had:
			return refuse("its move of the unit %s from %s can't follow the one in the go-ahead before it", m.Unit, m.From)
		case m.State == Released:
			return refuse("it says that %s let go of the unit %s, and the go-ahead before it didn't order that", m.From, m.Unit)
		case m.State == Ordered && !before[m.Unit][m.From]:
			return refuse("it orders %s to let go of the unit %s, which it doesn't have", m.From, m.Unit)
		case m.State == Never:
			gave := before[m.Unit][m.From]
			if !gave && look.Gave != nil {
				if gave, err = look.Gave(m.Unit, m.From); err != nil {
					return err
				}
			}
			if gave {
				return refuse("it says that %s never had the unit %s, and a go-ahead gave it there", m.From, m.Unit)
			}
		}
	}
	return nil
}

// moved reports whether r has a move of unit, from any instance.
func (r Record) moved(unit string) bool {
	return slices.ContainsFunc(r.Moves, func(m Move) bool { return m.Unit == unit })
}

// Unfinished are the instances, of homes, that may run unit still although on gets it by r, sorted.
func (r Record) Unfinished(unit, on string, homes map[string]bool) []string {
	var left, others []string
	here := false // one of the moves is to on
	done := map[string]bool{}
	for _, m := range r.Moves {
		if m.Unit == unit && m.done() {
			done[m.From] = true
			here = here || m.To == on
		}
	}
	for _, h := range slices.Sorted(maps.Keys(homes)) {
		if h == on || !homes[h] {
			continue
		}
		if others = append(others, h); !done[h] {
			left = append(left, h)
		}
	}
	if !here {
		return others
	}
	return left
}

// Follow gives r as it may follow last, which has the hash hash: with the moves of last, but for those of a unit that goes
// back to the instance it came from, and with those in change, which a person approved. last is nil for the first record.
// A record that an instance would refuse is refused here.
func (r Record) Follow(last *Record, hash string, change []Move, look Look) (Record, error) {
	given, err := r.given(look.At)
	if err != nil {
		return Record{}, err
	}
	moves := map[[2]string]Move{}
	if last != nil {
		for _, m := range last.Moves {
			if !given[m.Unit][m.From] {
				moves[m.key()] = m
			}
		}
	}
	for _, m := range change {
		moves[m.key()] = m
	}
	r.Moves = slices.SortedFunc(maps.Values(moves), compareMoves)
	if err := checkMoves(r.Moves); err != nil {
		return Record{}, refuse("%v", err)
	}
	if err := r.Fits(look); err != nil {
		return Record{}, err
	}
	if last == nil {
		// Nobody was given anything before. What an instance other than the signer gets, it looks at itself.
		if len(r.Moves) > 0 {
			return Record{}, refuse("the first go-ahead can't move a unit")
		}
		return r, nil
	}
	if err := r.Steps(*last, hash, look); err != nil {
		return Record{}, err
	}
	before, err := last.given(look.At)
	if err != nil {
		return Record{}, err
	}
	for _, i := range r.Instances {
		var homes Places
		for _, u := range slices.Sorted(maps.Keys(given)) {
			if !given[u][i.Name] || before[u][i.Name] && !r.moved(u) {
				continue
			}
			if homes == nil { // it reads the whole history, so only when a unit is new there, or ever moved
				if homes, err = look.Homes(i.Commit); err != nil {
					return Record{}, err
				}
			}
			if left := r.Unfinished(u, i.Name, homes[u]); len(left) > 0 {
				return Record{}, refuse("it gives the unit %s to %s, and %s may run it still", u, i.Name, strings.Join(left, " and "))
			}
		}
	}
	return r, nil
}
