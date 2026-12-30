package gitws

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/joyautomation/cuttle/internal/reconcile"
)

// Gaps are the times that main was without unit after from and up to to, two versions of main, oldest
// first. It goes along main itself: what was deleted and came back within one merge was never gone there.
// An error: it can't be told, as when to doesn't come after from, or the history is cut off.
func (r *Repo) Gaps(ctx context.Context, from, to, unit string) ([]reconcile.Gap, error) {
	if err := checkOID("from", from); err != nil {
		return nil, err
	}
	if err := checkOID("to", to); err != nil {
		return nil, err
	}
	p := "units/" + unit + "/nautilus.yaml"
	if why := badPath(p); why != "" {
		return nil, fmt.Errorf("gitws: file %q: %s", p, why)
	}
	if from == to {
		return nil, nil
	}
	between := from + ".." + to
	out, err := r.run(ctx, nil, nil, "rev-list", "--first-parent", "--parents", "--end-of-options", between)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if f := strings.Fields(lines[len(lines)-1]); len(f) < 2 || f[1] != from { // the oldest one, and its parents
		return nil, errors.New("gitws: the one version of main doesn't lead to the other")
	}
	// Each commit that takes the manifest away or brings it: a line with it and its parents, one with D or A.
	out, err = r.run(ctx, nil, nil, "log", "--first-parent", "-m", "--reverse", "--diff-filter=AD", "--name-status", "--no-renames", "--no-ext-diff",
		"--no-textconv", "--no-show-signature", "--no-abbrev", "--format=%H %P", "--end-of-options", between, "--", p)
	if err != nil {
		return nil, err
	}
	var gaps []reconcile.Gap
	var c []string
	for line := range strings.Lines(string(out)) {
		what, _, named := strings.Cut(strings.TrimSpace(line), "\t")
		switch f := strings.Fields(what); {
		case len(f) == 0:
		case !named:
			c = f
		case len(c) < 2:
			return nil, fmt.Errorf("gitws: log: %q", line)
		case what == "D":
			gaps = append(gaps, reconcile.Gap{Before: c[1]})
		case what == "A" && len(gaps) > 0:
			gaps[len(gaps)-1].Back = c[0]
		}
	}
	return gaps, nil
}
