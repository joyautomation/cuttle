package gitws

import (
	"context"
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/joyautomation/cuttle/internal/builder"
)

// fold is what a Mac or Windows disk compares paths by, the two taken
// together: Unicode's canonical caseless match (APFS; NTFS ignores case only),
// without the dots and spaces Windows drops from the end of a name.
func fold(p string) string {
	parts := strings.Split(p, "/")
	for i, c := range parts {
		parts[i] = strings.TrimRight(c, ". ")
	}
	return norm.NFD.String(cases.Fold().String(norm.NFD.String(strings.Join(parts, "/"))))
}

// prefix is a path's first components: folded, and as it is spelled. A
// directory's spelling ends in /.
type prefix struct{ folded, spelled string }

// prefixes lists p's directories from the root down, then p itself.
func prefixes(p string) []prefix {
	f := fold(p)
	var out []prefix
	for i, j := 0, 0; ; i, j = i+1, j+1 {
		// Folding keeps every slash and makes none, so the two paths have
		// the same components.
		a, b := strings.IndexByte(p[i:], '/'), strings.IndexByte(f[j:], '/')
		if a < 0 || b < 0 {
			return append(out, prefix{f, p})
		}
		i, j = i+a, j+b
		out = append(out, prefix{f[:j], p[:i+1]})
	}
}

// CaseCollisions implements builder.Workspace. Two names clash if they are
// in the same directory of the same commit and fold to the same: files,
// directories, or one of each. A clash counts if the change adds, changes or
// deletes a file at or under one of its names, so a pair on main that the
// change leaves alone is not listed, and neither is a file renamed to another
// case. A pair that both commits hold, or only the first, counts too: a
// runner whose disk holds one of the two sends one, and ingest reads the
// other as deleted. Only what Export writes is compared.
func (r *Repo) CaseCollisions(ctx context.Context, from, to string) ([]builder.CaseCollision, error) {
	if err := checkOID("from", from); err != nil {
		return nil, err
	}
	if err := checkOID("to", to); err != nil {
		return nil, err
	}
	if from == to {
		return nil, nil
	}
	a, err := r.lsTree(ctx, from)
	if err != nil {
		return nil, err
	}
	b, err := r.lsTree(ctx, to)
	if err != nil {
		return nil, err
	}
	out, _ := collisions(a, b)
	return out, nil
}

// collisions is CaseCollisions on the two commits' entries. copied counts the
// names it put in clashes: at most each tree's names once, since the tree is a
// runner's and one clash can hold thousands of names and of changed files.
func collisions(a, b map[string]entry) (out []builder.CaseCollision, copied int) {
	type clash struct{ names, deleted map[string]bool }
	found := map[string]*clash{} // by folded name
	for _, tree := range []map[string]entry{a, b} {
		spelled := map[string]map[string]bool{} // folded name → its spellings in this tree
		var touched []string
		for p, e := range tree {
			if !exported(p, e) {
				continue
			}
			for _, x := range prefixes(p) {
				if spelled[x.folded] == nil {
					spelled[x.folded] = map[string]bool{}
				}
				spelled[x.folded][x.spelled] = true
			}
			if a[p] != b[p] {
				touched = append(touched, p)
			}
		}
		named := map[string]bool{} // the clashes that have this tree's names
		for _, p := range touched {
			for _, x := range prefixes(p) {
				if len(spelled[x.folded]) < 2 {
					continue
				}
				c := found[x.folded]
				if c == nil {
					c = &clash{map[string]bool{}, map[string]bool{}}
					found[x.folded] = c
				}
				if !named[x.folded] {
					named[x.folded] = true
					for n := range spelled[x.folded] {
						c.names[n] = true
						copied++
					}
				}
				if _, stays := b[p]; !stays {
					c.deleted[p] = true
				}
				break // what is under two directories that clash is one clash
			}
		}
	}
	for _, k := range sortedKeys(found) {
		out = append(out, builder.CaseCollision{Names: sortedKeys(found[k].names), Deleted: sortedKeys(found[k].deleted)})
	}
	return out, copied
}
