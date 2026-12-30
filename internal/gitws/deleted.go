package gitws

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Deleted says whether main had a version without unit after from and up to to, two versions of main.
// It goes along main itself: what was deleted and came back within one merge was never gone there.
// An error: it can't be told, as when to doesn't come after from, or the history is cut off.
func (r *Repo) Deleted(ctx context.Context, from, to, unit string) (bool, error) {
	if err := checkOID("from", from); err != nil {
		return false, err
	}
	if err := checkOID("to", to); err != nil {
		return false, err
	}
	p := "units/" + unit + "/nautilus.yaml"
	if why := badPath(p); why != "" {
		return false, fmt.Errorf("gitws: file %q: %s", p, why)
	}
	if from == to {
		return false, nil
	}
	between := from + ".." + to
	out, err := r.run(ctx, nil, nil, "rev-list", "--first-parent", "--parents", "--end-of-options", between)
	if err != nil {
		return false, err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if f := strings.Fields(lines[len(lines)-1]); len(f) < 2 || f[1] != from { // the oldest one, and its parents
		return false, errors.New("gitws: the one version of main doesn't lead to the other")
	}
	gone, err := r.line(ctx, "log", "--first-parent", "-m", "--diff-filter=D", "--no-renames", "--no-ext-diff", "--no-textconv",
		"--no-show-signature", "--no-patch", "--format=%H", "--end-of-options", between, "--", p)
	return gone != "", err
}
