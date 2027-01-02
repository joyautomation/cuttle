package builder

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/authz"
	"github.com/joyautomation/reef/internal/store"
)

// The round that puts the values that a person set into the change. It is Reef's own: no agent, no lease and no cost,
// and then the whole gate. A round that is cut, or that can't be made, leaves the change as it was: a request
// that failed for it would take the person's values with it.

const (
	whyValuesFailed = "Reef couldn't put the values that a person set into the change, and its log says why. This is the change without them"
	whyValuesCut    = "Reef ended several times while it put the values that a person set into the change. This is the change without them"
	whyNoValues     = "no value was left to put into the change, so it is as it was"
)

// valuesRound: r's latest round puts values in, and its commit isn't saved yet.
func valuesRound(r store.Request) bool {
	l := r.Latest()
	return l != nil && l.Kind == store.RoundValues && l.Agent == ReefAgent && l.Commit == ""
}

// ValuesRound implements api.Service.
func (s *Service) ValuesRound(ctx context.Context, c api.Caller, id string, b api.ValuesRoundBody) (api.Detail, error) {
	if err := only(c, authz.Front); err != nil {
		return api.Detail{}, err
	}
	if err := person(c); err != nil {
		return api.Detail{}, err
	}
	r, err := s.get(id)
	if err != nil {
		return api.Detail{}, err
	}
	seen := api.ValuesBody{Commit: b.Commit, Version: b.Version}
	takes := func(r *store.Request) error {
		if r.State != store.Review {
			return &store.WrongStateError{State: r.Shown(), Why: "values go into a change that is in review"}
		}
		return takesValues(c, r, seen)
	}
	if err := takes(&r); err != nil {
		return api.Detail{}, err
	}
	in, err := s.Builder.valuesIn(ctx, r)
	if err != nil {
		return api.Detail{}, err
	}
	if len(in.open) == 0 {
		return api.Detail{}, &store.WrongStateError{State: r.Shown(), Why: "the change has every value that a person set and that fits it"}
	}
	return s.act(ctx, c, []authz.Kind{authz.Front}, id, store.Queued, store.From(store.Review, func(x *store.Request) error {
		if err := takes(x); err != nil {
			return err
		}
		x.NextRound = store.RoundValues
		return nil
	}))
}

// startValues begins that round.
func (b *Builder) startValues(ctx context.Context, r store.Request) error {
	r, err := b.Store.Transition(r.ID, store.Working, store.From(store.Queued, func(x *store.Request) error {
		if x.NextRound != store.RoundValues {
			return &store.WrongStateError{State: x.Shown(), Why: "its next round is another one"}
		}
		x.NextRound, x.Lease = "", nil
		x.Rounds = append(x.Rounds, store.Round{N: x.NextN(), Kind: store.RoundValues, Agent: ReefAgent, StartedAt: b.Now().UTC()})
		return nil
	}))
	if err != nil {
		var wrong *store.WrongStateError
		if errors.As(err, &wrong) {
			return nil // it moved on meanwhile (withdrawn): nothing to do
		}
		return err
	}
	return b.putValues(ctx, r)
}

// valuesAgain makes a round that was cut from the beginning. It isn't queued for that: queued as a restart it would
// be an agent's.
func (b *Builder) valuesAgain(ctx context.Context, r store.Request, recovering bool) error {
	if recovering {
		if r.Interrupted+1 >= MaxInterruptions {
			return b.valuesOut(ctx, r.ID, whyValuesCut)
		}
		var err error
		if r, err = b.Store.Update(r.ID, func(x *store.Request) error {
			if x.State != store.Working || !valuesRound(*x) {
				return &store.WrongStateError{State: x.Shown(), Why: "not putting values in"}
			}
			x.Interrupted++
			return nil
		}); err != nil {
			return err
		}
	}
	return b.putValues(ctx, r)
}

// putValues commits the values of r that hold on top of its newest commit. What a person sets meanwhile is open by
// itself, as the files say something else.
func (b *Builder) putValues(ctx context.Context, r store.Request) error {
	parent := lastCommit(r)
	in, err := b.valuesIn(ctx, r)
	if err != nil {
		return err
	}
	files, wrote := map[string][]byte{}, map[string]map[string]string{}
	for _, u := range in.units {
		kept, _ := in.lists[u].judge(valuesOf(r, u))
		set, err := in.lists[u].list.Set(kept)
		if err != nil {
			return fmt.Errorf("the values of %s: %w", u, err)
		}
		for name, data := range set {
			files["units/"+u+"/"+name] = data
		}
		wrote[u] = kept
	}
	if len(files) == 0 {
		return b.valuesOut(ctx, r.ID, whyNoValues)
	}
	ing, err := b.WS.Replace(ctx, r.ID, parent, files)
	if err != nil {
		return err
	}
	now := r
	now.Rounds = slices.Clone(r.Rounds)
	now.Latest().Commit = ing.Commit
	then, err := b.valuesIn(ctx, now)
	if err != nil {
		return err
	}
	end := b.Now().UTC()
	return b.toGating(ctx, r.ID, ing, func(x *store.Round) {
		x.EndedAt = &end
		x.Final = &store.FinalMessage{Summary: "The values that a person set.", Assumptions: []string{}, Overrides: []string{}, UnitsChanged: Units(ing.Changed)}
	}, false, func(x *store.Request) {
		x.Interrupted = 0
		x.Values = landed(x.Values, then.lists, wrote)
	})
}

// valuesOut ends that round without a commit. The change before it goes through its checks once more, as a request
// gets back to review only from there, and no agent starts by itself after them.
func (b *Builder) valuesOut(ctx context.Context, id, why string) error {
	return b.toReviewOn(ctx, id, store.Flag{Kind: store.FlagValuesOut, Severity: store.Amber, Detail: why})
}

// stayFlags are those of the flags before a round for values that the round says nothing new of: they are of the
// agent's round, or ask for a look that nobody took yet.
func stayFlags(before []store.Flag) (out []store.Flag) {
	for _, f := range before {
		switch f.Kind {
		case store.FlagRefusedChange, store.FlagSkipped, store.FlagTimedOut, store.FlagOverBudget, store.FlagUnchecked, store.FlagRunnerFailed, store.FlagRebaseMoved:
			out = append(out, f)
		}
	}
	return out
}

// landed is vs once a commit, which lists were read from, has the texts in wrote, by unit and ID. What was taken
// back goes off the list. A limit is now as the commit has it, which the person saw to: else a start value would
// be set aside when they take the limit back.
func landed(vs []store.SetValue, lists map[string]*settable, wrote map[string]map[string]string) []store.SetValue {
	kept := map[string]map[string]string{}
	for u, s := range lists {
		kept[u], _ = s.judge(valuesOf(store.Request{Values: vs}, u))
	}
	var out []store.SetValue
	for _, v := range vs {
		text, ok := kept[v.Unit][v.ID]
		if !ok {
			out = append(out, v)
			continue
		}
		now, _ := lists[v.Unit].list.Find(v.ID)
		switch {
		case now.Now == text && v.Back:
			continue
		case now.Now == text:
			v.Over = ""
		case now.Now == wrote[v.Unit][v.ID]: // and they set another one since
			v.Over = now.Now
		}
		v.Was.Min, v.Was.Max = now.Min, now.Max
		out = append(out, v)
	}
	return out
}

// inChange is how the values that a person set stand to the files of a request's newest commit.
type inChange struct {
	units []string // those of the change that have such values
	lists map[string]*settable
	open  []store.SetValue // they hold, and the files say something else
	in    []keptValue      // the files have them
	aside []api.AsideName
	over  string // why a card can't show them all, or ""
}

func (b *Builder) valuesIn(ctx context.Context, r store.Request) (inChange, error) {
	out := inChange{lists: map[string]*settable{}}
	if len(r.Values) == 0 {
		return out, nil
	}
	commit := lastCommit(r)
	units, err := b.valueUnits(ctx, r, commit)
	if err != nil {
		return out, err
	}
	for _, u := range unitsOf(r, units) {
		vs := valuesOf(r, u)
		if len(vs) == 0 {
			continue
		}
		s, err := b.offered(ctx, units, commit, u)
		if err != nil {
			return out, err
		}
		out.units, out.lists[u] = append(out.units, u), s
		kept, aside := s.judge(vs)
		var hold []store.SetValue
		for _, v := range vs {
			text, ok := kept[v.ID]
			if !ok {
				out.aside = append(out.aside, api.AsideName{Unit: u, ID: v.ID, Why: aside[v.ID]})
				continue
			}
			hold = append(hold, v)
			if now, _ := s.list.Find(v.ID); now.Now != text {
				out.open = append(out.open, v)
			} else if !v.Back {
				out.in = append(out.in, keptValue{v, now})
			}
		}
		if n, most := tagsOf(hold), cardRows(len(units)); n > most && out.over == "" {
			out.over = fmt.Sprintf("a person set values of %d tags and alarms in the unit %s, and the card shows %d of a unit when a change touches %d units. Take some of them back", n, u, most, len(units))
		}
	}
	return out, nil
}

// cardRows is how many tags and alarms of a unit the card lists for a change of that many units. What is approved
// is what it shows.
func cardRows(units int) int { return min(maxStandsRows, maxStandsCard/max(1, units)) }

// openText names the values that an approval would leave out.
func openText(open []store.SetValue) string {
	const most = 5
	names := ""
	for i, v := range open[:min(most, len(open))] {
		if i > 0 {
			names += ", "
		}
		names += inQuotesTo(v.ID, maxStandsName) + " of " + v.Unit
	}
	if n := len(open) - most; n > 0 {
		names += fmt.Sprintf(" and %d more", n)
	}
	if len(open) == 1 {
		return "a value that a person set isn't in the change yet: " + names + ". Put it in, or take it back"
	}
	return fmt.Sprintf("%d values that a person set aren't in the change yet: %s. Put them in, or take them back", len(open), names)
}

// approvesValues says why the change that r's card shows can't be approved for the values that a person set, and which
// of them it has. It holds for r's commit and ValuesVersion alone.
func (b *Builder) approvesValues(ctx context.Context, r store.Request) ([]store.SetValue, error) {
	in, err := b.valuesIn(ctx, r)
	if err != nil {
		return nil, err
	}
	switch {
	case len(in.open) > 0:
		return nil, &store.WrongStateError{State: r.Shown(), Why: openText(in.open)}
	case in.over != "":
		return nil, &store.WrongStateError{State: r.Shown(), Why: in.over}
	}
	var has []store.SetValue
	for _, v := range in.in {
		has = append(has, v.SetValue)
	}
	return has, nil
}

// state is what the card says of them.
func (in inChange) state() *api.ValuesState {
	return &api.ValuesState{Open: len(in.open), Aside: in.aside}
}

// setSources says of each value in units that a person set that it is theirs, in place of what the agent said of its
// own number. names are the rows of units, by unit.
func (in inChange) setSources(units []api.StandsOn, names [][]standsName) []api.StandsOn {
	units = slices.Clone(units) // they are kept for the next card
	for i := range units {
		units[i].Values = slices.Clone(units[i].Values)
	}
	for _, v := range in.in {
		u := slices.IndexFunc(units, func(u api.StandsOn) bool { return u.Unit == v.Unit })
		if u < 0 {
			continue
		}
		for r, n := range names[u] {
			if n.kind != v.in.Kind || n.name != v.in.Name || !slices.Contains(n.keys, v.in.Key) {
				continue
			}
			row, key := &units[u].Values[r], shownName(v.in.Key)
			at := v.At
			sources := []api.StandsSource{{Keys: []string{key}, From: api.FromSet, By: v.By, At: &at, Was: v.Was.Value}}
			for _, s := range row.Sources {
				if s.Keys == nil { // for all
					for _, k := range n.keys {
						s.Keys = append(s.Keys, shownName(k))
					}
				}
				s.Keys = slices.DeleteFunc(slices.Clone(s.Keys), func(k string) bool { return k == key })
				if len(s.Keys) > 0 {
					sources = append(sources, s)
				}
			}
			row.Sources = sources
		}
	}
	return units
}
