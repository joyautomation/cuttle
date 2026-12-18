package gitws

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
)

var unitName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// UnitTree is the git tree id of units/<unit> at commit: it changes only
// when the unit's own files do. ""
// with no error when the commit has no such directory.
func (r *Repo) UnitTree(ctx context.Context, commit, unit string) (string, error) {
	if err := checkOID("commit", commit); err != nil {
		return "", err
	}
	if !unitName.MatchString(unit) {
		return "", fmt.Errorf("gitws: unit %q", unit)
	}
	out, err := r.run(ctx, nil, nil, "ls-tree", "-z", "--end-of-options", commit, "--", "units/"+unit)
	if err != nil {
		return "", err
	}
	// "<mode> <type> <oid>\t<path>\x00", or nothing.
	rec, _, _ := bytes.Cut(out, []byte{0})
	meta, path, ok := bytes.Cut(rec, []byte{'\t'})
	f := bytes.Fields(meta)
	if !ok || string(path) != "units/"+unit || len(f) != 3 || string(f[1]) != "tree" {
		return "", nil
	}
	if err := checkOID("tree", string(f[2])); err != nil {
		return "", err
	}
	return string(f[2]), nil
}
