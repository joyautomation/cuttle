package gitws

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// What an instance needs that follows another one's go-aheads. Its repo is filled by git
// fetch alone: no ref of the builder's is there, and main isn't either.

const (
	// Incoming is where a fetch puts the server's go-ahead, before anything of it is checked.
	Incoming = "refs/cuttle/follow/incoming"
	// obeyed is the go-ahead that this instance obeys. It keeps the commits here.
	obeyed = "refs/cuttle/follow/obeyed"
)

// SweepFetch removes what a fetch that was killed left behind: git never does, and a lock
// of a ref would stop every later fetch. No git may run on the repo meanwhile.
func (r *Repo) SweepFetch(ctx context.Context) error {
	var errs []error
	for _, ref := range []string{Incoming, obeyed} {
		if err := os.Remove(filepath.Join(r.dir, ref+".lock")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	packs := filepath.Join(r.dir, "objects", "pack")
	ents, err := os.ReadDir(packs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), "tmp_") || strings.HasPrefix(e.Name(), ".tmp-") {
			errs = append(errs, os.Remove(filepath.Join(packs, e.Name())))
		}
	}
	_, err = r.run(ctx, nil, nil, "update-ref", "--no-deref", "-d", Incoming)
	return errors.Join(append(errs, err)...)
}

// Fetched is the commit at Incoming.
func (r *Repo) Fetched(ctx context.Context) (string, error) {
	oid, err := r.line(ctx, "rev-parse", "--verify", "--end-of-options", Incoming+"^{commit}")
	if err != nil {
		return "", err
	}
	return oid, checkOID("go-ahead", oid)
}

// KeepFetched puts the fetched go-ahead commit, and all that came with it, on the disk, and
// then the ref on it. A fetch leaves packs, whose folder git doesn't sync: so all of the
// disk is synced, not object by object.
func (r *Repo) KeepFetched(ctx context.Context, commit string) error {
	if err := checkOID("go-ahead", commit); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := Sync(r.dir); err != nil {
		return err
	}
	if _, err := r.run(ctx, nil, nil, "update-ref", "--no-deref", obeyed, commit); err != nil {
		return err
	}
	for d := path.Dir(obeyed); d != "."; d = path.Dir(d) {
		if _, err := r.sync(filepath.Join(r.dir, d)); err != nil {
			return fmt.Errorf("gitws: syncing %s: %w", d, err)
		}
	}
	return nil
}

// Parents are commit's parents, in order.
func (r *Repo) Parents(ctx context.Context, commit string) ([]string, error) {
	if err := checkOID("commit", commit); err != nil {
		return nil, err
	}
	l, err := r.line(ctx, "rev-list", "--parents", "-n", "1", "--end-of-options", commit)
	if err != nil {
		return nil, err
	}
	f := strings.Fields(l)
	if len(f) == 0 || f[0] != commit {
		return nil, fmt.Errorf("gitws: rev-list answered %q", l)
	}
	return f[1:], nil
}

// Homes gives, by unit, the instances that any version of system.yaml had it on, up to
// commit and without those that since holds ("": all). A unit is safe on a new instance
// only when no other one ever had it: one that was cut off may run it still. A version
// that can't be read never ran, and is left out.
func (r *Repo) Homes(ctx context.Context, commit, since string) (map[string]map[string]bool, error) {
	if err := checkOID("commit", commit); err != nil {
		return nil, err
	}
	args := []string{"log", "--full-history", "-m", "--root", "--raw", "--no-abbrev", "--no-renames", "--no-show-signature", "--format=", commit}
	if since != "" {
		if err := checkOID("commit", since); err != nil {
			return nil, err
		}
		args = append(args, "^"+since)
	}
	out, err := r.run(ctx, nil, nil, append(args, "--", "system.yaml")...)
	if err != nil {
		return nil, err
	}
	ents := map[string]entry{}
	var keys []string
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l) // :old-mode new-mode old new status path
		if len(f) != 6 || f[1] != modeFile && f[1] != modeExec {
			continue
		}
		if err := checkOID("blob", f[3]); err != nil {
			return nil, err
		}
		if _, ok := ents[f[3]]; !ok {
			ents[f[3]] = entry{mode: f[1], oid: f[3]}
			keys = append(keys, f[3])
		}
	}
	homes := map[string]map[string]bool{}
	err = r.catBlobs(ctx, keys, ents, func(_ string, _ entry, data []byte) error {
		// Not system.Parse: an older version can break a rule that came later.
		var v struct {
			Assign []struct{ Unit, On string }
		}
		if yaml.Unmarshal(data, &v) != nil {
			return nil
		}
		for _, a := range v.Assign {
			if homes[a.Unit] == nil {
				homes[a.Unit] = map[string]bool{}
			}
			homes[a.Unit][a.On] = true
		}
		return nil
	})
	return homes, err
}
