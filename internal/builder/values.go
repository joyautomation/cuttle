package builder

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/unitvalue"
)

// The values that a person sets on a change. The request keeps each with what it meant then. Whether it
// still holds is worked out anew from the files of the newest commit, each time: so a rebase, or a round that is taken
// back, needs no step of its own here.

const (
	maxValuesCall = 100  // values of one call
	maxValueText  = 200  // characters of a unit of measurement, or of an alarm's tag: one that is longer isn't offered
	maxValueTags  = 300  // tags and alarms of a unit, listed or with values of a person: as many as the card has (maxStandsRows)
	maxValueAll   = 1200 // the same of all units (maxStandsCard)
)

// settable is what a person may set of one unit at one commit.
type settable struct {
	list *unitvalue.List
	tag  map[string]string // what an alarm watches, by the value's ID
	not  []api.ValueNot
}

// settable reads the unit. A value that isn't on the card's own list isn't there: what a person sets is approved
// on the card. The error is for a read that another try can mend.
func (b *Builder) settable(ctx context.Context, commit, unit string) (*settable, error) {
	b.valuesMu.Lock()
	defer b.valuesMu.Unlock()
	var failed error
	file := b.unitFile(ctx, commit, unit)
	get := func(name string, most int64) ([]byte, error) {
		data, err := file(name, most)
		if err != nil && !ofTheFile(err) {
			failed = err
		}
		return data, err
	}
	s := newSettable(get)
	if err := errors.Join(ctx.Err(), failed); err != nil {
		return nil, err
	}
	return s, nil
}

func newSettable(get unitvalue.Get) *settable {
	card := map[string]declared{}
	key := func(kind, name, file string) string { return kind + "\x00" + name + "\x00" + file }
	for _, d := range readValues(get).rows {
		card[key(d.kind, d.name, d.file)] = d // unitvalue offers none of two with one name
	}
	s := &settable{list: unitvalue.Read(get), tag: map[string]string{}}
	off := map[string]bool{}
	s.list.Keep(func(v unitvalue.Value) bool {
		d, ok := card[key(v.Kind, v.Name, v.File)]
		tag := ""
		if v.Kind == "alarm" {
			tag = d.sets["tag"]
		}
		why := ""
		switch {
		case !ok || d.sets[v.Key] != v.Now:
			why = "the list of what the change stands on doesn't have it as it is in the file"
		case len(v.Unit) > maxValueText || len(tag) > maxValueText:
			why = "its unit or tag is too long"
		}
		if why == "" {
			s.tag[v.ID] = tag
			return true
		}
		if of := tagOf(v.ID); !off[of] && len(s.not) < maxStandsNotes {
			off[of] = true
			s.not = append(s.not, api.ValueNot{File: v.File, Name: v.Name, Why: why})
		}
		return false
	})
	return s
}

// was is what the files say of v now.
func (s *settable) was(v unitvalue.Value) store.ValueWas {
	return store.ValueWas{Value: v.Now, Type: string(v.Type), Unit: v.Unit, Min: v.Min, Max: v.Max, Tag: s.tag[v.ID]}
}

// judge parts the values that a person set in this unit: those that hold, by ID, and why the others don't.
func (s *settable) judge(vs []store.SetValue) (kept map[string]string, aside map[string]string) {
	theirs, to := map[string][]string{}, map[string]string{}
	for _, v := range vs {
		theirs[v.ID] = []string{v.Value, v.Over}
	}
	aside = map[string]string{}
	for _, v := range vs {
		cur, ok := s.list.Find(v.ID)
		if !ok {
			aside[v.ID] = "the change doesn't have it any more, or not in a way that it can be set"
			continue
		}
		of, now := tagOf(v.ID), s.was(cur)
		switch {
		case now.Type != v.Was.Type:
			aside[v.ID] = fmt.Sprintf("it is of another type now: %s, and it was %s", now.Type, v.Was.Type)
		case now.Unit != v.Was.Unit:
			aside[v.ID] = fmt.Sprintf("its unit is %s now, and it was %s", orNoUnit(now.Unit), orNoUnit(v.Was.Unit))
		case now.Tag != v.Was.Tag:
			aside[v.ID] = fmt.Sprintf("the alarm watches %s now, and it was %s", inQuotes(now.Tag), inQuotes(v.Was.Tag))
		case !sameLimit(now.Min, v.Was.Min, theirs[of+"/min"]...):
			aside[v.ID] = "its min is another one now"
		case !sameLimit(now.Max, v.Was.Max, theirs[of+"/max"]...):
			aside[v.ID] = "its max is another one now"
		default:
			to[v.ID] = v.Value
		}
	}
	kept, no := s.list.Check(to)
	for id, err := range no {
		aside[id] = err.Error()
	}
	return kept, aside
}

func orNoUnit(s string) string {
	if s == "" {
		return "none"
	}
	return inQuotes(s)
}

// sameLimit: a limit is as it was, or is one that the person set themselves.
func sameLimit(now, was *float64, theirs ...string) bool {
	if now == nil || was == nil {
		return now == was
	}
	return *now == *was || slices.ContainsFunc(theirs, func(t string) bool { return t != "" && *now == limit(t) })
}

// isOf says whether now, which the files have, is v's: the person's own value, or the one that v took the place of.
func isOf(v store.SetValue, now string) bool { return now == v.Value || v.Over != "" && now == v.Over }

// limit is a limit's text as a number: Check saw to it that it is one.
func limit(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// valuesOn checks that r takes values, and gives the commit that they are set on: the newest, which is the one
// that its twin runs, also while an agent works.
func valuesOn(r store.Request) (commit string, err error) {
	wrong := func(why string) (string, error) { return "", &store.WrongStateError{State: r.Shown(), Why: why} }
	if r.RevertOf != "" {
		return wrong("a revert takes no values")
	}
	switch r.State {
	case store.Queued, store.Working, store.Questions, store.Gating, store.Review:
	default:
		return wrong("values can be set until the change is approved or ends")
	}
	if commit = lastCommit(r); commit == "" {
		return wrong("there is no change yet to set values on")
	}
	return commit, nil
}

// valueUnits are the units that the change up to commit touches and leaves with a manifest. A folder whose name no unit
// can have isn't one: the name would stand in the brief.
func (b *Builder) valueUnits(ctx context.Context, r store.Request, commit string) ([]string, error) {
	base := r.Base
	if r.ConflictBase != "" {
		base = r.ConflictBase // a rebase round moved Base, and commit isn't on it
	}
	files, err := b.diffSince(ctx, base, commit)
	if err != nil {
		return nil, err
	}
	gone := map[string]bool{}
	for _, f := range files {
		if u := UnitOf(f.Path); f.Path == "units/"+u+"/"+manifestName && f.Change == api.Deleted {
			gone[u] = true
		}
	}
	return slices.DeleteFunc(Units(pathsOf(files)), func(u string) bool { return gone[u] || !contract.ValidUnit(u) }), nil
}

// offered is what a person may set of unit at commit, whoever asks: the list, a set and the brief. units are the
// change's (valueUnits). The card has no list of another unit, so one offers nothing, and what a person set there is aside.
func (b *Builder) offered(ctx context.Context, units []string, commit, unit string) (*settable, error) {
	if !slices.Contains(units, unit) {
		return &settable{list: unitvalue.Empty()}, nil
	}
	return b.settable(ctx, commit, unit)
}

// unitsOf are units and those others that have values of a person.
func unitsOf(r store.Request, units []string) []string {
	units = slices.Clone(units)
	for _, v := range r.Values {
		if !slices.Contains(units, v.Unit) {
			units = append(units, v.Unit)
		}
	}
	return units
}

// keptValue is a person's value that holds, and what the files call it.
type keptValue struct {
	store.SetValue
	in unitvalue.Value
}

// keptValues are the values of r that hold for its newest commit, for the agent's brief.
func (b *Builder) keptValues(ctx context.Context, r store.Request) ([]keptValue, error) {
	if len(r.Values) == 0 {
		return nil, nil
	}
	commit := lastCommit(r)
	units, err := b.valueUnits(ctx, r, commit)
	if err != nil {
		return nil, err
	}
	return b.keptAt(ctx, r, commit, units)
}

// keptAt are those that hold at commit, of which units are the change's.
func (b *Builder) keptAt(ctx context.Context, r store.Request, commit string, units []string) ([]keptValue, error) {
	var out []keptValue
	for _, u := range unitsOf(r, units) {
		vs := valuesOf(r, u)
		if len(vs) == 0 {
			continue
		}
		s, err := b.offered(ctx, units, commit, u)
		if err != nil {
			return nil, err
		}
		kept, _ := s.judge(vs)
		for _, v := range vs {
			if _, ok := kept[v.ID]; ok {
				in, _ := s.list.Find(v.ID)
				if v.Back && in.Now == v.Value {
					continue // it was taken back, and is
				}
				out = append(out, keptValue{v, in})
			}
		}
	}
	return out, nil
}

func valuesOf(r store.Request, unit string) []store.SetValue {
	return slices.DeleteFunc(slices.Clone(r.Values), func(v store.SetValue) bool { return v.Unit != unit })
}

const noValueUnit = "the change has no such unit with values"

// ValueList implements api.Service.
func (s *Service) ValueList(ctx context.Context, c api.Caller, id, unit string) (api.ValuesResponse, error) {
	if err := only(c, authz.Front); err != nil {
		return api.ValuesResponse{}, err
	}
	r, err := s.get(id)
	if err != nil {
		return api.ValuesResponse{}, err
	}
	commit, err := valuesOn(r)
	if err != nil {
		return api.ValuesResponse{}, err
	}
	units, err := s.Builder.valueUnits(ctx, r, commit)
	if err != nil {
		return api.ValuesResponse{}, err
	}
	shown := unitsOf(r, units)
	if unit == "" && len(shown) > 0 {
		unit = shown[0]
	}
	if unit != "" && !slices.Contains(shown, unit) {
		return api.ValuesResponse{}, &api.Error{Code: api.CodeNotFound, Message: noValueUnit}
	}
	l, err := s.Builder.offered(ctx, units, commit, unit)
	if err != nil {
		return api.ValuesResponse{}, err
	}
	return s.view(r, shown, unit, commit, l), nil
}

// SetValues implements api.Service. What it decides on is read before the record's lock is taken, so the save
// holds only for the same commit and the same values.
func (s *Service) SetValues(ctx context.Context, c api.Caller, id string, b api.ValuesBody) (api.ValuesResponse, error) {
	if err := only(c, authz.Front); err != nil {
		return api.ValuesResponse{}, err
	}
	if err := person(c); err != nil {
		return api.ValuesResponse{}, err
	}
	if len(b.Set) == 0 || len(b.Set) > maxValuesCall {
		return api.ValuesResponse{}, verr(fmt.Sprintf("set from 1 to %d values at once", maxValuesCall))
	}
	r, err := s.get(id)
	if err != nil {
		return api.ValuesResponse{}, err
	}
	if err := takesValues(c, &r, b); err != nil {
		return api.ValuesResponse{}, err
	}
	units, err := s.Builder.valueUnits(ctx, r, b.Commit)
	if err != nil {
		return api.ValuesResponse{}, err
	}
	shown := unitsOf(r, units) // also one whose last value goes now
	if !slices.Contains(shown, b.Unit) {
		return api.ValuesResponse{}, verr(noValueUnit)
	}
	l, err := s.Builder.offered(ctx, units, b.Commit, b.Unit)
	if err != nil {
		return api.ValuesResponse{}, err
	}
	next, err := l.set(r.Values, c.User, b, s, len(units))
	if err != nil {
		return api.ValuesResponse{}, err
	}
	if reflect.DeepEqual(next, r.Values) { // no save: each makes the lists that others have open stale
		return s.view(r, shown, b.Unit, b.Commit, l), nil
	}
	r, err = s.Store.Update(id, func(x *store.Request) error {
		if err := takesValues(c, x, b); err != nil {
			return err
		}
		x.Values = next
		x.ValuesVersion++
		return nil
	})
	if err != nil {
		return api.ValuesResponse{}, err
	}
	// They are saved: whatever becomes of the call or of the twin, that holds.
	s.Builder.tellTwin(context.WithoutCancel(ctx), id)
	return s.view(r, shown, b.Unit, b.Commit, l), nil
}

func (s *Service) view(r store.Request, units []string, unit, commit string, l *settable) api.ValuesResponse {
	out := valuesView(r, units, unit, commit, l)
	s.Builder.twinView(r.ID, &out)
	return out
}

// takesValues checks that r takes b from c, and that b is for its newest commit and the values that it has.
func takesValues(c api.Caller, r *store.Request, b api.ValuesBody) error {
	commit, err := valuesOn(*r)
	if err != nil {
		return err
	}
	if err := ownerOnly(c, r, "sets its values", "set its values"); err != nil {
		return err
	}
	if b.Commit != commit {
		for _, x := range r.Rounds {
			if x.Commit == commit {
				return &store.StaleError{Round: x.N, Commit: x.Commit, Tree: x.Tree}
			}
		}
	}
	if b.Version != r.ValuesVersion {
		return &api.Error{Code: api.CodeStaleValues, Message: "the values of this request were set elsewhere since: nothing was taken, read them again"}
	}
	return nil
}

// set gives all values of the request with those of b. Each of b's has to hold, and each of the unit's that held
// before still has to: nobody's value goes aside by a click on another. One that a commit has isn't just forgotten when
// it is taken back: what the files said before it becomes the value, and that has to fit too. units are how many the
// change touches.
func (s *settable) set(all []store.SetValue, by string, b api.ValuesBody, svc *Service, units int) ([]store.SetValue, error) {
	in := func(all []store.SetValue) []store.SetValue { return valuesOf(store.Request{Values: all}, b.Unit) }
	before, _ := s.judge(in(all))
	next := slices.Clone(all)
	for _, id := range slices.Sorted(maps.Keys(b.Set)) {
		at := slices.IndexFunc(next, func(v store.SetValue) bool { return v.Unit == b.Unit && v.ID == id })
		to := b.Set[id]
		cur, ok := s.list.Find(id)
		if to == nil {
			if at < 0 {
				continue
			}
			old := next[at]
			_, held := before[id]
			delete(before, id)
			switch {
			case old.Back && held: // it is on its way back
			case !old.Back && ok && isOf(old, cur.Now) && cur.Now != old.Was.Value:
				old.Value, old.Over, old.Back, old.By, old.At = old.Was.Value, cur.Now, true, by, svc.Now().UTC()
				next[at] = old
			default:
				next = slices.Delete(next, at, at+1)
			}
			continue
		}
		if !ok {
			return nil, verr(fmt.Sprintf("the change has no value %s that can be set", inQuotes(id)))
		}
		v := store.SetValue{Unit: b.Unit, ID: id, Value: *to, By: by, At: svc.Now().UTC(), Was: s.was(cur)}
		if at >= 0 {
			if old := next[at]; isOf(old, cur.Now) && cur.Now != old.Was.Value {
				v.Was.Value, v.Over = old.Was.Value, cur.Now
			}
			next[at] = v
		} else {
			next = append(next, v)
		}
	}
	mine := in(next)
	kept, aside := s.judge(mine)
	for _, v := range mine {
		_, held := before[v.ID]
		_, called := b.Set[v.ID]
		if why := aside[v.ID]; why != "" && called && v.Back {
			return nil, verr(fmt.Sprintf("the change has the value of %s that a person set, and it can't go back to %s: %s", inQuotesTo(v.ID, maxValueText), v.Value, why))
		} else if why != "" && called {
			return nil, verr(why)
		} else if why != "" && held {
			return nil, verr(fmt.Sprintf("then the value of %s that a person set wouldn't hold: %s. Both can be set, or taken back, together", inQuotesTo(v.ID, maxValueText), why))
		}
	}
	// What is taken here can be written later, as it is the same code that writes it.
	if _, err := s.list.Set(kept); err != nil {
		return nil, verr(err.Error())
	}
	for i := range next {
		if t, ok := kept[next[i].ID]; ok && next[i].Unit == b.Unit {
			next[i].Value = t // 65 as 65.0, where the file has decimals
			if next[i].Over == t {
				next[i].Over = ""
			}
		}
	}
	// One that is set again to what it is stays as it was, with who set it and when.
	for i, v := range next {
		at := slices.IndexFunc(all, func(x store.SetValue) bool { return x.Unit == v.Unit && x.ID == v.ID })
		if at >= 0 && all[at].Value == v.Value && all[at].Back == v.Back && reflect.DeepEqual(all[at].Was, v.Was) {
			next[i] = all[at]
		}
	}
	if slices.ContainsFunc(mine, func(v store.SetValue) bool { return b.Set[v.ID] != nil }) {
		if n, most := tagsOf(mine), cardRows(units); n > most {
			return nil, verr(fmt.Sprintf("this would be values of %d tags and alarms of the unit, and at most %d can have one, as the card shows no more of a unit when the change touches %d", n, most, units))
		}
		if n := tagsOf(next); n > maxValueAll {
			return nil, verr(fmt.Sprintf("this would be values of %d tags and alarms, and at most %d can have one in a request", n, maxValueAll))
		}
	}
	return next, nil
}

// tagOf is the part of a value's ID that all of one tag or alarm have. A name can have a slash in it.
func tagOf(id string) string { return id[:max(0, strings.LastIndexByte(id, '/'))] }

// tagsOf counts the tags and alarms that have a value.
func tagsOf(vs []store.SetValue) int {
	of := map[string]bool{}
	for _, v := range vs {
		of[v.Unit+"/"+tagOf(v.ID)] = true
	}
	return len(of)
}

func valuesView(r store.Request, units []string, unit, commit string, s *settable) api.ValuesResponse {
	out := api.ValuesResponse{Units: units, Unit: unit, Commit: commit, Version: r.ValuesVersion,
		Values: []api.SettableValue{}, Aside: []api.AsideValue{}, Not: slices.Concat([]api.ValueNot{}, s.not), NotMore: s.list.More}
	for _, x := range s.list.Skips {
		out.Not = append(out.Not, api.ValueNot{File: cutShown(x.File), Name: cutShown(x.Name), Why: cutShown(x.Why)})
	}
	theirs := map[string]store.SetValue{}
	vs := valuesOf(r, unit)
	kept, aside := s.judge(vs)
	for _, v := range vs {
		theirs[v.ID] = v
		if why := aside[v.ID]; why != "" {
			out.Aside = append(out.Aside, api.AsideValue{ID: v.ID, PersonValue: personValue(v), Why: why})
		} else if cur, _ := s.list.Find(v.ID); v.Back && cur.Now == v.Value {
			delete(kept, v.ID) // it was taken back, and is
		}
	}
	// First those that have a person's value, so that none of these is left out.
	has, tags, left := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for id := range kept {
		has[tagOf(id)], tags[tagOf(id)] = true, true
	}
	for _, v := range s.list.Values {
		of := tagOf(v.ID)
		if !tags[of] {
			if len(tags) >= maxValueTags {
				left[of] = true
				continue
			}
			tags[of] = true
		}
		x := api.SettableValue{ID: v.ID, Kind: v.Kind, Name: v.Name, Key: v.Key, Type: string(v.Type), Desc: cutShown(v.Desc),
			File: v.File, Unit: v.Unit, Now: v.Now, Min: v.Min, Max: v.Max}
		if v.Key == "init" && has[of] {
			x.Min, x.Max = limitOf(kept, of+"/min", v.Min), limitOf(kept, of+"/max", v.Max)
		}
		if _, ok := kept[v.ID]; ok {
			p := personValue(theirs[v.ID])
			p.Open = v.Now != p.Value
			x.Set, x.Proposed = &p, v.Now != p.Was && !isOf(theirs[v.ID], v.Now)
		}
		out.Values = append(out.Values, x)
	}
	out.More = len(left)
	return out
}

func limitOf(kept map[string]string, id string, now *float64) *float64 {
	if t, ok := kept[id]; ok {
		f := limit(t)
		return &f
	}
	return now
}

func personValue(v store.SetValue) api.PersonValue {
	return api.PersonValue{Value: v.Value, By: v.By, At: v.At, Was: v.Was.Value, Back: v.Back}
}

func cutShown(s string) string {
	t, cut := cutText(s, maxStandsText)
	return strings.TrimSpace(t) + cut
}
