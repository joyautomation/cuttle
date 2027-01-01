package gitws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// LinkCuts gives, by reader, the units that it can't be linked to at "to", by what Cuttle's own merges after
// from say (builder.CutsLink). One counts as long as no later commit touched one of the two units: that one
// said so again, or mended it. It is an error when the history in between isn't here.
func (r *Repo) LinkCuts(ctx context.Context, from, to string) (map[string][]string, error) {
	if err := errors.Join(checkOID("from", from), checkOID("to", to)); err != nil {
		return nil, err
	}
	out, err := r.run(ctx, nil, nil, "log", "--first-parent", "--no-show-signature", "-z", "--fixed-strings", "--grep="+builder.CutsLink+": ",
		"--format=%H%n%P%n%cn <%ce>%n%B", from+".."+to)
	if err != nil {
		return nil, err
	}
	cuts := map[string][]string{}
	for _, rec := range bytes.Split(out, []byte{0}) {
		f := strings.SplitN(string(rec), "\n", 4)
		if len(f) != 4 || f[2] != "Cuttle <cuttle@localhost>" || !oidPattern.MatchString(f[1]) { // one parent
			continue
		}
		id, pairs := cutsOf(f[3])
		if len(pairs) == 0 {
			continue
		}
		cs, err := r.changedPaths(ctx, f[1], f[0])
		if err != nil {
			return nil, err
		}
		record := changedPath{path: ".cuttle/requests/" + id + ".md", change: api.Added}
		if !slices.ContainsFunc(cs, func(c changedPath) bool { return c.path == record.path && c.change == record.change }) {
			continue
		}
		for _, p := range pairs {
			if slices.Contains(cuts[p.Reader], p.Owner) {
				continue
			}
			later, err := r.line(ctx, "log", "-1", "--first-parent", "--no-show-signature", "--format=%H", f[0]+".."+to, "--", "units/"+p.Reader, "units/"+p.Owner)
			if err != nil {
				return nil, fmt.Errorf("gitws: who touched %s and %s: %w", p.Reader, p.Owner, err)
			}
			if later == "" {
				cuts[p.Reader] = append(cuts[p.Reader], p.Owner)
			}
		}
	}
	return cuts, nil
}

// cutsOf reads a message that is just as message writes it: a subject, an empty line, and one block of
// trailers with the request first. Nothing of any other message counts.
func cutsOf(msg string) (id string, pairs []store.LinkPair) {
	lines := strings.Split(strings.TrimRight(msg, "\n"), "\n")
	if len(lines) < 4 || lines[0] == "" || lines[1] != "" {
		return "", nil
	}
	id, ok := strings.CutPrefix(lines[2], "Cuttle-Request: ")
	if !ok || !store.ValidID(id) {
		return "", nil
	}
	approved := false
	for _, l := range lines[3:] {
		k, v, ok := strings.Cut(l, ": ")
		if !ok || !trailerKey.MatchString(k) {
			return "", nil
		}
		switch k {
		case "Cuttle-Approved-By":
			approved = true
		case builder.CutsLink:
			reader, owner, _ := strings.Cut(v, " ")
			if p := (store.LinkPair{Reader: reader, Owner: owner}); system.UnitName(reader) && system.UnitName(owner) && !slices.Contains(pairs, p) {
				pairs = append(pairs, p)
			}
		}
	}
	if !approved {
		return "", nil
	}
	return id, pairs
}
