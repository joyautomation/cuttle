package builder

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// The agent may run `cuttle check`, Cuttle's own rules, before it hands in. The program is the
// runner's, so the brief names the command only where that is the same cuttle as this one.
// The runner says itself which it is: that decides what the brief offers and nothing else. The
// gate runs all its checks on what comes back, whatever the agent ran.

// offersCheck says whether the brief of a round on lease l names `cuttle check`. Why not is
// logged once for each runner and version.
func (b *Builder) offersCheck(l *store.Lease) bool {
	if l == nil || b.Version == "" {
		return false
	}
	about, why := "", ""
	switch {
	case !exactVersion(b.Version):
		why = fmt.Sprintf("this Cuttle was built without a version of its own (%s), so nobody can tell whether a runner has the same one", b.Version)
	case l.Cuttle != b.Version:
		about = l.Runner + " " + l.Cuttle
		why = fmt.Sprintf("runner %s has cuttle %s and this is %s; update the one that is older", l.Runner, l.Cuttle, b.Version)
	default:
		return true
	}
	b.l.mu.Lock()
	told := b.l.noCheck[about]
	if b.l.noCheck == nil {
		b.l.noCheck = map[string]bool{}
	}
	b.l.noCheck[about] = true
	b.l.mu.Unlock()
	if !told {
		b.Logf("builder: agents aren't told of `%s`: %s. Their work is checked as always", CheckCommand, why)
	}
	return false
}

// exactVersion says whether two cuttles that both say v are the same code: not for a build
// from changed files, or from no commit that is known.
func exactVersion(v string) bool {
	return v != "" && v != "dev" && !strings.Contains(v, "dirty")
}

// writeGiven writes what `cuttle check` has to know of base, the commit that the gate compares
// with, to the file at p. export is the export of parent.
func (b *Builder) writeGiven(ctx context.Context, base, parent, export, p string) error {
	if base != parent {
		tmp := filepath.Join(filepath.Dir(export), "base")
		defer os.RemoveAll(tmp)
		if err := os.MkdirAll(tmp, 0o700); err != nil {
			return err
		}
		if err := b.WS.Export(ctx, base, tmp); err != nil {
			return err
		}
		export = tmp
	}
	g, err := system.GivenOf(export, b.Version)
	if err != nil {
		return err
	}
	j, err := json.Marshal(g)
	if err != nil {
		return err
	}
	return os.WriteFile(p, j, 0o600)
}
