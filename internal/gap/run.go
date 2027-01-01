package gap

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"time"
)

// Option adds an input that is not a folder.
type Option func(*Input)

// WithUnitTrees gives the design-side tree id of each cuttle unit, by unit name. The caller
// computes them from the committed design, never from the working folder.
func WithUnitTrees(t map[string]UnitTree) Option { return func(in *Input) { in.UnitTrees = t } }

// Run loads the inputs and runs every registered check. at must be set by the caller.
// Errors from the design are *DesignError (exit 2); a captures or results folder that
// cannot be read at all is returned as a plain error (also exit 2).
func Run(design, captures, results fs.FS, at time.Time, ages MaxAges, opts ...Option) (*Report, error) {
	at = at.UTC().Truncate(time.Second)
	d, err := LoadDesign(design)
	if err != nil {
		return nil, err
	}
	caps, err := LoadCaptures(captures, at)
	if err != nil {
		return nil, errors.New("captures: " + Printable(err.Error()))
	}
	res, err := LoadResults(results, at)
	if err != nil {
		return nil, errors.New("results: " + Printable(err.Error()))
	}
	in := &Input{Design: d, Captures: caps, Results: res, At: at, MaxAge: ages.overlay(d.MaxAge)}
	for _, o := range opts {
		o(in)
	}
	var all []Finding
	for _, c := range Registry {
		all = append(all, c.Run(in)...)
	}
	seenID := map[string]bool{}
	for _, f := range all {
		if !ValidID(f.ID) || seenID[f.ID] {
			// Names are checked at load time and IDs are folded to fit, so this is a bug.
			return nil, fmt.Errorf("internal error: bad or duplicate finding ID %q", f.ID)
		}
		seenID[f.ID] = true
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].ID < all[j].ID })
	sum := Summary{Total: len(all), Status: map[string]int{}, Freshness: map[string]int{}}
	for _, s := range Statuses {
		sum.Status[s] = 0
	}
	for _, f := range Freshnesses {
		sum.Freshness[f] = 0
	}
	for _, f := range all {
		sum.Status[f.Status]++
		sum.Freshness[f.Freshness]++
		if f.Open {
			sum.Open++
		}
	}
	return &Report{Schema: Schema, At: ts(at), Design: d.Hash, Summary: sum, Findings: all}, nil
}
