package builder

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// maxHollow bounds a file that is read to see whether it holds nothing. A larger one counts as a change.
const maxHollow = 16 << 10

// leaveOut is for a round that asks. When all that it changed are new files that hold nothing, it only asks: those
// files leave the commit, ing is as if they had never been there, and their names come back for the card. Any
// other change, and any doubt, leaves ing as it is.
func (b *Builder) leaveOut(ctx context.Context, id, parent string, ing *Ingested) ([]string, error) {
	if len(ing.Changed) == 0 {
		return nil, nil
	}
	diffs, err := b.WS.Diff(ctx, parent, ing.Commit)
	if err != nil {
		return nil, err
	}
	if len(diffs) != len(ing.Changed) {
		return nil, nil
	}
	var out []string
	for _, d := range diffs {
		if d.Change != api.Added {
			return nil, nil
		}
		data, err := b.WS.File(ctx, ing.Commit, d.Path, maxHollow)
		if errors.Is(err, ErrNotFile) || errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if !hollow(d.Path, data) {
			return nil, nil
		}
		out = append(out, d.Path)
	}
	if err := b.WS.Back(ctx, id, parent); err != nil {
		return nil, err
	}
	ing.Commit, ing.Tree, ing.Changed = parent, "", []string{} // a round without a change saves neither
	return out, nil
}

var plainName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// hollow says whether the file named p holds nothing: spaces, comments, or a PROGRAM with nothing in it.
func hollow(p string, data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	s := strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	// Other ends of a line, that not every reader takes for one: what follows a comment may be a part of it, or not.
	if strings.ContainsAny(s, "\r\u0085\u2028\u2029") {
		return false
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".st", ".ld", ".fbd", ".sfc":
		s, ok := withoutComments(s)
		if !ok {
			return false
		}
		w := strings.Fields(s)
		return len(w) == 0 || len(w) == 3 && strings.EqualFold(w[0], "PROGRAM") && plainName.MatchString(w[1]) && strings.EqualFold(w[2], "END_PROGRAM")
	case ".yaml", ".yml":
		for _, l := range strings.Split(s, "\n") {
			if l = strings.TrimSpace(l); l != "" && l[0] != '#' {
				return false
			}
		}
		return true
	}
	return strings.TrimSpace(s) == ""
}

// withoutComments is structured text without its comments, (* *) and // . ok is false when one has no end, or
// holds another: compilers differ on those.
func withoutComments(s string) (out string, ok bool) {
	var b strings.Builder
	for s != "" {
		block, line := strings.Index(s, "(*"), strings.Index(s, "//")
		switch {
		case block < 0 && line < 0:
			b.WriteString(s)
			return b.String(), true
		case block < 0 || line >= 0 && line < block:
			b.WriteString(s[:line] + " ")
			_, s, _ = strings.Cut(s[line:], "\n")
		default:
			b.WriteString(s[:block] + " ")
			in, rest, found := strings.Cut(s[block+2:], "*)")
			if !found || strings.Contains(in, "(*") {
				return "", false
			}
			s = rest
		}
	}
	return b.String(), true
}

// maxLeftOut is how many names of files that were left out a round keeps.
const maxLeftOut = 12

// addLeftOut has x say that these files were left out, and more that nobody names.
func addLeftOut(x *store.Round, names []string, more int) {
	x.LeftOutMore += more
	for _, f := range names {
		switch {
		case slices.Contains(x.LeftOut, f):
		case len(x.LeftOut) < maxLeftOut:
			x.LeftOut = append(x.LeftOut, f)
		default:
			x.LeftOutMore++
		}
	}
}

// leftOutNames are the names of x's files that were left out, for a line of Cuttle's.
func leftOutNames(x store.Round) string {
	var out []string
	for _, n := range x.LeftOut {
		out = append(out, fmt.Sprintf("%q", n))
	}
	if x.LeftOutMore > 0 {
		out = append(out, fmt.Sprintf("and %d more", x.LeftOutMore))
	}
	return strings.Join(out, ", ")
}
