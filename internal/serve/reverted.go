package serve

// What a change made a unit lose of its saved values, for the card of a revert of that change.
// The revert doesn't bring the values back. Only the list that the start on the change left
// (lost.go) still has them. Nothing here writes anything, or asks the unit for more than whether
// it shows its values.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// WasLost is one value of such a list that the unit doesn't have now.
type WasLost struct {
	Kind, What, Name string
	Was              json.RawMessage
	Now              json.RawMessage // nil: nothing is saved under the name now
}

// LostSince is what a unit lost at one start and hasn't got back.
type LostSince struct {
	At     time.Time // when the old values were saved
	Values []WasLost // without Was and Now when Why is set
	Some   bool      // it lost more at that start, or may have, and nobody can say what
	Why    string    // why the values aren't given: LostSignIn, LostNoWord or LostUnread
}

// LostUnread: what the unit has saved now can't be read, so nothing can be held against it.
const LostUnread = "unread"

// LostAt is what unit lost at the first start that ran well and brought a change: the first
// for whose list brought is true. found is false when no list of such a start is kept: there was
// none, nothing was saved then, or the list is too old.
func (h *NautHost) LostAt(ctx context.Context, unit string, brought func(contract.LostList) (bool, error)) (out LostSince, found bool, err error) {
	all, _ := filepath.Glob(filepath.Join(escapeGlob(h.beforeDir(unit)), "*.lost"))
	slices.Sort(all)
	var f lostFile
	for _, p := range all {
		n, _ := strconv.Atoi(strings.TrimSuffix(filepath.Base(p), ".lost"))
		x, ok := h.readLost(unit, n)
		if !ok {
			continue
		}
		l := contract.LostList{N: n, To: x.Commit, From: x.From}
		if l.From == label("") {
			l.From = ""
		}
		if x.Lost != nil {
			l.At = x.Lost.At
		}
		if found, err = brought(l); err != nil {
			return out, false, err
		}
		if found {
			f = x
			break
		}
	}
	if !found || f.Lost == nil {
		return out, found, nil
	}
	out.At = f.Lost.At
	for _, l := range f.Lost.Lines {
		switch l.Kind {
		case contract.LostSome, contract.LostNotCompared, contract.LostAll:
			out.Some = true
		}
	}
	var now savedState
	b, err := h.readSaved(unit)
	if err != nil || len(b) > 0 && parseSaved(b, &now) != nil {
		out.Why = LostUnread
		return out, true, nil
	}
	has := flat(now)
	for _, v := range f.Values {
		is, _ := find(has, v.What+" "+v.Name) // a substitute has no value in either
		if !same(is, v.Was) {
			out.Values = append(out.Values, WasLost{Kind: v.Kind, What: v.What, Name: v.Name, Was: v.Was, Now: is})
		}
	}
	if len(out.Values) == 0 {
		return out, true, nil
	}
	// As with the list itself: nobody gets here what the unit wouldn't show them.
	if h.Port(unit) != 0 {
		out.Why = h.ShowsValues(ctx, unit)
	} else if !f.Open {
		out.Why = LostNoWord
	}
	if out.Why != "" {
		for i := range out.Values {
			out.Values[i].Was, out.Values[i].Now = nil, nil
		}
	}
	return out, true, nil
}
