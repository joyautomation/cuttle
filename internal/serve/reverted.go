package serve

// What a change made a unit lose of its saved values, for the card of a revert of that change.
// The revert doesn't bring the values back. Only the list that the start on the change left
// (lost.go) still has them. Nothing here writes anything, or asks the unit for more than whether
// it shows its values.

import (
	"context"
	"encoding/json"
	"fmt"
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
	Now              json.RawMessage // nil: nothing is saved under the name now, or there is a NowWhy
	NowWhy           string          // why Now isn't given: LostOldList or LostNoWord
	// Tick stands for this value as it is here, old and present: a person who wants it put back
	// sends it (KeepPutBack). Fit stands for the old one alone. Both are "" for a value that can't
	// be put back. They are made from the values, so they go only where those go.
	Tick, Fit string
	put       PutValue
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

// LostOldList: an older Cuttle made the list. It doesn't say whether a name is a tag's, a
// variable's or a member's, so what is saved under it now can't be told.
const LostOldList = "old-list"

// LostAt is what unit lost at the start whose list pick chooses, of all that are kept, oldest
// first. found is false when pick chooses none (-1).
func (h *NautHost) LostAt(ctx context.Context, unit string, pick func([]contract.LostList) (int, error)) (out LostSince, found bool, err error) {
	return h.lostAt(ctx, unit, pick, false)
}

// lostAt with all has also the values that are saved again as they were: they can change.
func (h *NautHost) lostAt(ctx context.Context, unit string, pick func([]contract.LostList) (int, error), all bool) (out LostSince, found bool, err error) {
	files, _ := filepath.Glob(filepath.Join(escapeGlob(h.beforeDir(unit)), "*.lost"))
	slices.Sort(files)
	known := func(commit string) string {
		if commit == label("") {
			return ""
		}
		return commit
	}
	copies := h.copies(unit)
	var lists []contract.LostList
	for _, p := range files {
		n, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(p), ".lost"))
		if err != nil {
			continue
		}
		l := contract.LostList{N: n}
		if x, ok := h.readLost(unit, n); ok {
			l.To, l.From = known(x.Commit), known(x.From)
			if x.Lost != nil {
				l.At = x.Lost.At
			}
		} else {
			l.Unread = true
			if i := slices.IndexFunc(copies, func(c savedCopy) bool { return c.n == n }); i >= 0 {
				l.To, l.From, l.At = known(copies[i].to), known(copies[i].from), copies[i].at
			}
		}
		lists = append(lists, l)
	}
	i, err := pick(lists)
	if err != nil || i < 0 {
		return out, false, err
	}
	f, ok := h.readLost(unit, lists[i].N)
	if !ok {
		return out, false, fmt.Errorf("the list %d of %s can't be read", lists[i].N, unit)
	}
	if f.Lost == nil {
		return out, true, nil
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
	// A version that saved nothing can have left the file as it was: under an older Cuttle, or when it
	// couldn't be set aside. What is still in it isn't lost.
	kept := slices.ContainsFunc(f.Lost.Lines, func(l contract.UndoneLine) bool {
		return l.Kind == contract.LostNoStore || l.Kind == contract.LostNoStoreUnsure
	})
	for _, v := range f.Values {
		if v.Kind == contract.LostSubstitute {
			continue
		}
		if v.What == "" {
			if !kept || !slices.ContainsFunc([]string{"tag ", "variable ", "member "}, func(what string) bool {
				is, _ := find(has, what+v.Name)
				return same(is, v.Was)
			}) {
				out.Values = append(out.Values, WasLost{Kind: v.Kind, Name: v.Name, Was: v.Was, NowWhy: LostOldList})
			}
			continue
		}
		is, _ := find(has, v.What+" "+v.Name)
		if all || !same(is, v.Was) {
			out.Values = append(out.Values, WasLost{Kind: v.Kind, What: v.What, Name: v.Name, Was: v.Was, Now: is, put: putValue(v, is)})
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
	} else if wrote(h.copies(unit)) != f.Commit {
		// The version that saved the present values can ask for a sign-in that this one didn't.
		for i := range out.Values {
			if v := &out.Values[i]; v.NowWhy == "" {
				v.Now, v.NowWhy = nil, LostNoWord
			}
		}
	}
	if out.Why != "" {
		for i := range out.Values {
			out.Values[i].Was, out.Values[i].Now = nil, nil
		}
		return out, true, nil
	}
	for i := range out.Values {
		out.Values[i].offer(unit)
	}
	return out, true, nil
}
