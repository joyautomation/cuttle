package remote

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/joyautomation/reef/internal/goahead"
)

// look is what the rules on moves ask of the system repo.
func (s *signing) look(ctx context.Context) goahead.Look {
	return goahead.Once(goahead.Look{
		At:    func(c string) (goahead.Places, error) { return s.store.UnitsAt(ctx, c) },
		Homes: func(c string) (goahead.Places, error) { return s.store.Homes(ctx, c) },
		Gave:  func(unit, instance string) (bool, error) { return s.gave(ctx, unit, instance) },
	})
}

// startsOver refuses rec, the first go-ahead here, when it gives a unit away from an instance that was told to let go of it and
// wasn't heard to have done so: by the go-aheads before a start over with new keys, which rec says nothing of.
func (s *signing) startsOver(ctx context.Context, rec goahead.Record) error {
	moves, err := s.ordered()
	if err != nil {
		return err
	}
	for _, m := range moves {
		for _, i := range rec.Instances {
			if i.Name == m.From {
				continue
			}
			p, err := s.store.UnitsAt(ctx, i.Commit)
			if err != nil {
				return err
			}
			if p[m.Unit][i.Name] {
				return stop("the first go-ahead with this key can't be signed: it gives the unit %[1]s to %[2]s, and by the go-aheads before it %[3]s was to let go of it and wasn't heard to have done so. "+
					"%[3]s may run it still. What to do: put %[1]s back on %[3]s in system.yaml. Or take it out, and when it has ended on %[3]s, put it on %[2]s with a new name. "+
					"After either, Reef's main has to be pushed to the git server by hand once: the log then has the line for it", m.Unit, i.Name, m.From)
			}
		}
	}
	return nil
}

// gave reports whether an instance may ever have been given unit: by a go-ahead of any builder, also by one that waits or
// was given up, since its push may have got through, or before the first of them, when nothing was signed. The go-aheads are
// read back to the first. When one is missing that isn't known, and that is an error.
func (s *signing) gave(ctx context.Context, unit, instance string) (bool, error) {
	refs, err := s.store.GoRefs(ctx)
	if err != nil {
		return false, err
	}
	seen := map[string]bool{}
	for _, oid := range slices.Sorted(maps.Values(refs)) {
		for !seen[oid] {
			seen[oid] = true
			data, sig, err := s.store.ReadGoAhead(ctx, oid)
			if err != nil {
				return false, err
			}
			r, err := s.keys.Open(data, sig)
			if err != nil {
				return false, err
			}
			for _, i := range r.Instances {
				at := s.store.UnitsAt
				if r.Prev == "" {
					at = s.store.Homes
				} else if i.Name != instance {
					continue
				}
				if p, err := at(ctx, i.Commit); err != nil || p[unit][instance] {
					return err == nil, err
				}
			}
			if r.Prev == "" {
				break
			}
			if oid, err = s.before(ctx, oid, r.Prev); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

// before is the commit of the go-ahead with the hash prev, which the one at oid follows.
func (s *signing) before(ctx context.Context, oid, prev string) (string, error) {
	ps, err := s.store.Parents(ctx, oid)
	if err != nil {
		return "", err
	}
	for _, p := range ps {
		// A version is no go-ahead, and isn't read as one.
		if data, _, err := s.store.ReadGoAhead(ctx, p); err == nil && goahead.Hash(data) == prev {
			return p, nil
		} else if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	return "", fmt.Errorf("remote: the go-ahead before %s isn't here, so nobody can say what the instances were given", oid)
}
