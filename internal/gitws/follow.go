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

	"github.com/joyautomation/cuttle/internal/goahead"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// What an instance needs that follows another one's go-aheads. Its repo is filled by git
// fetch alone: no ref of the builder's is there, and main isn't either.

const (
	// Incoming is where a fetch puts the server's go-ahead, before anything of it is checked.
	Incoming = "refs/cuttle/follow/incoming"
	// obeyed is the go-ahead that this instance obeys. It keeps the commits here.
	obeyed = "refs/cuttle/follow/obeyed"
)

// IncomingObjects is where a fetch into the bare repo gitDir puts its objects: apart from the repo's own, which
// it only reads. A server can put anything below a go-ahead, as often as it likes, so that nothing of it may get
// into the repo before the go-ahead is obeyed. Then what isn't obeyed is removed as one folder, which needs no
// room on the disk and touches nothing that a unit runs.
func IncomingObjects(gitDir string) string { return filepath.Join(gitDir, "incoming") }

// OpenFollowing is Open for the repo of an instance that follows another one: what was fetched can be read
// before it is kept.
func OpenFollowing(ctx context.Context, dir, scratch string, logf func(format string, a ...any)) (*Repo, error) {
	r, err := Open(ctx, dir, scratch, logf)
	if err != nil {
		return nil, err
	}
	r.incoming = true
	return r, os.MkdirAll(IncomingObjects(r.dir), 0o700)
}

// SweepFetch removes all that was fetched and not kept, and what a fetch that was killed left behind: git never
// does, and a lock of a ref would stop every later fetch. No fetch may run on the repo meanwhile.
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
	in := IncomingObjects(r.dir)
	return errors.Join(append(errs, err, os.RemoveAll(in), os.MkdirAll(in, 0o700))...)
}

// Fetched is the commit at Incoming.
func (r *Repo) Fetched(ctx context.Context) (string, error) {
	out, err := r.runFew(ctx, 100, "rev-parse", "--verify", "--end-of-options", Incoming+"^{commit}")
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(string(out))
	return oid, checkOID("go-ahead", oid)
}

// keepPacks moves what was fetched to the repo's own objects. A fetch leaves nothing but packs (remote.Reader).
// Git looks for a pack by its index, so that comes last.
func (r *Repo) keepPacks() error {
	in, own := IncomingObjects(r.dir), filepath.Join(r.dir, "objects", "pack")
	ents, err := os.ReadDir(in)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if e.Name() != "pack" && e.Name() != "info" {
			return fmt.Errorf("gitws: a fetch left %s, which isn't a pack", filepath.Join(in, e.Name()))
		}
	}
	files, err := os.ReadDir(filepath.Join(in, "pack"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil // all of it was here
	}
	if err != nil {
		return err
	}
	if err := os.MkdirAll(own, 0o700); err != nil {
		return err
	}
	for _, index := range []bool{false, true} {
		for _, e := range files {
			if (path.Ext(e.Name()) == ".idx") != index || !strings.HasPrefix(e.Name(), "pack-") {
				continue
			}
			if err := os.Rename(filepath.Join(in, "pack", e.Name()), filepath.Join(own, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// KeepFetched puts the fetched go-ahead commit, and all that came with it, on the disk and among the repo's own
// objects, and then the ref on it. A fetch leaves packs, whose folder git doesn't sync: so all of the
// disk is synced, not object by object.
func (r *Repo) KeepFetched(ctx context.Context, commit string) error {
	if err := checkOID("go-ahead", commit); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := Sync(r.dir); err != nil { // the packs, before they get their place
		return err
	}
	if err := r.keepPacks(); err != nil {
		return err
	}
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

// Parents are the parents, in order, of a commit that a server gave. The builder's go-ahead has one for the go-ahead
// before it and one for each version that it names, which takes less room than naming them does.
func (r *Repo) Parents(ctx context.Context, commit string) ([]string, error) {
	if err := checkOID("commit", commit); err != nil {
		return nil, err
	}
	out, err := r.runFew(ctx, goahead.MaxRecord, "rev-list", "--parents", "-n", "1", "--end-of-options", commit)
	if err != nil {
		return nil, err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 || f[0] != commit {
		return nil, errors.New("gitws: rev-list answered something else")
	}
	return f[1:], nil
}

// Homes gives, by unit, the instances that any version of system.yaml had it on, up to
// commit. A unit is safe on a new instance only when no other one ever had it: one that was
// cut off may run it still. A version that can't be read never ran, and is left out.
func (r *Repo) Homes(ctx context.Context, commit string) (map[string]map[string]bool, error) {
	if err := checkOID("commit", commit); err != nil {
		return nil, err
	}
	out, err := r.run(ctx, nil, nil, "log", "--full-history", "-m", "--root", "--raw", "--no-abbrev", "--no-renames", "--no-show-signature", "--format=", commit, "--", "system.yaml")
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
		if yamlfile.Unmarshal(data, &v) != nil {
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
