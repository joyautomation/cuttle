package runner

import (
	"fmt"
	"sort"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// checkPersonal is a subscription runner's own check of a lease, before
// any agent starts. It is a
// consistency check, not an independent one: every field comes from
// Cuttle, which refuses such a lease first.
//
//   - The lease must be a personal runner's: a subscription is never a
//     pool runner. An empty scope (a Cuttle that doesn't send it) is
//     refused too.
//   - The token must have an owner, and the request must be the owner's
//     own, or one the owner picked up.
func checkPersonal(l runnerapi.Lease) error {
	if l.Scope != runnerapi.ScopePersonal {
		return fmt.Errorf("a subscription runner is a personal runner, never a pool's: the lease says scope %q", l.Scope)
	}
	if l.Owner == "" {
		return fmt.Errorf("a subscription runner works only its owner's own requests: the lease names no owner")
	}
	if l.By != l.Owner && l.PickedBy != l.Owner {
		return fmt.Errorf("a subscription runner works only its owner's own requests: the request is %q's, picked up by %q, the token %q's", l.By, l.PickedBy, l.Owner)
	}
	return nil
}

// RoundKinds are the kinds of round a model table may name (until
// the request's own kinds exist).
var RoundKinds = []string{runnerapi.KindFirst, runnerapi.KindGate, runnerapi.KindAnswers, runnerapi.KindComment, runnerapi.KindRebase, runnerapi.KindRestart}

// CheckModels checks a model table before the runner takes anything:
// each key a round kind, each model a plain name that ok accepts (in
// API-key mode, a model with a price).
func CheckModels(m map[string]string, ok func(model string) error) error {
	known := map[string]bool{}
	for _, k := range RoundKinds {
		known[k] = true
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !known[k] {
			return fmt.Errorf("--model-for %s: no such kind of round (want one of %v)", k, RoundKinds)
		}
		if !runnerapi.ValidLabel(m[k]) {
			return fmt.Errorf("--model-for %s: %q isn't a plain name", k, m[k])
		}
		if err := ok(m[k]); err != nil {
			return fmt.Errorf("--model-for %s: %w", k, err)
		}
	}
	return nil
}

// modelFor is the model a round of kind runs on.
func (r *Runner) modelFor(kind string) string {
	if m, ok := r.Models[kind]; ok {
		return m
	}
	return r.Info.Model
}
