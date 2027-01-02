package gitws

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/yamlfile"
)

// What an instance needs that follows another one's go-aheads. Its repo is filled by git
// fetch alone: no ref of the builder's is there, and main isn't either.

const (
	// Incoming is where a fetch puts the server's go-ahead, before anything of it is checked.
	Incoming = "refs/reef/follow/incoming"
	// obeyed is the version that this instance obeys, with all of its history here. A fetch leaves out what it leads
	// to. It isn't the commit of the go-ahead: that leads to whatever the server has put beside it.
	obeyed = "refs/reef/follow/obeyed"
)

// IncomingObjects is where a fetch into the bare repo gitDir puts its objects: apart from the repo's own, which
// it only reads. A server can put anything below a go-ahead, as often as it likes, so that nothing of it may get
// into the repo, but for the version that is obeyed (KeepFetched). The rest is removed as one folder, which needs no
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
	for _, f := range []string{Incoming, obeyed, "packed-refs"} {
		if err := os.Remove(filepath.Join(r.dir, f+".lock")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	packs := filepath.Join(r.dir, "objects", "pack")
	ents, err := os.ReadDir(packs)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	names := map[string]bool{}
	for _, e := range ents {
		names[e.Name()] = true
	}
	for _, e := range ents {
		// A pack without its index is one whose move was cut short (movePacks): git doesn't see it.
		ext := path.Ext(e.Name())
		cut := (ext == ".pack" || ext == ".rev") && strings.HasPrefix(e.Name(), "pack-") && !names[strings.TrimSuffix(e.Name(), ext)+".idx"]
		if cut || strings.HasPrefix(e.Name(), "tmp_") || strings.HasPrefix(e.Name(), ".tmp-") {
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

// packKept makes one pack, in a folder of its own among the fetched objects, of commit and all that it leads to, but
// for what the version obeyed before leads to: that is here. The server's own packs are never kept, since only
// the version is signed, by its id, and a server can put anything beside it.
func (r *Repo) packKept(ctx context.Context, commit string) (dir string, err error) {
	before, err := r.line(ctx, "for-each-ref", "--format=%(objectname)", obeyed)
	if err != nil {
		return "", err
	}
	revs := commit + "\n"
	if before != "" {
		revs += "^" + before + "\n"
	}
	dir = filepath.Join(IncomingObjects(r.dir), "keep")
	if err := os.RemoveAll(dir); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name, args, err := Limits(r.git, r.keepMemory, 0)
	if err != nil {
		return "", fmt.Errorf("gitws: %w", err)
	}
	// One that is all here gives no pack. The server chooses how its packs hold an object, and so how much room that
	// takes, whatever is signed: git packs each anew, and none of the server's bytes are taken over. It looks for its
	// own deltas too: without them each version of a file would be stored whole. A file over bigFileThreshold goes
	// through in pieces, without one: a version can have an old one of any size, and what a fetch takes must fit here.
	_, err = r.runAs(ctx, name, args, 4<<10, nil, strings.NewReader(revs), "-c", "pack.threads=1", "-c", "pack.deltaCacheSize=32m",
		"-c", "core.bigFileThreshold=16m",
		"pack-objects", "--quiet", "--revs", "--non-empty", "--no-reuse-object", "--window=10", "--window-memory=64m", filepath.Join(dir, "pack"))
	return dir, err
}

// keepMemory is the most memory, in KB, of the git that packs a version: what a fetch of it may take.
const keepMemory = 512 << 10

// keepTime is how long that may take: as long as a fetch.
const keepTime = 10 * time.Minute

// movePacks moves the packs in from to the repo's own. Git looks for a pack by its index, so that comes last.
func (r *Repo) movePacks(from string) error {
	own := filepath.Join(r.dir, "objects", "pack")
	files, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(own, 0o700); err != nil {
		return err
	}
	for _, index := range []bool{false, true} {
		for _, e := range files {
			if (path.Ext(e.Name()) == ".idx") != index {
				continue
			}
			if err := os.Rename(filepath.Join(from, e.Name()), filepath.Join(own, e.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// KeepFetched puts the version commit, which a signed go-ahead names, and all that it leads to on the disk and among
// the repo's own objects, and then the ref on it. Nothing else of what was fetched is kept. Git doesn't
// sync the folder of a pack: so all of the disk is synced, not object by object.
func (r *Repo) KeepFetched(ctx context.Context, commit string) error {
	if err := checkOID("version", commit); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.keep(ctx, commit); err != nil {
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

// KeepGoAhead is KeepFetched for a go-ahead with all that it leads to: the ones before it, and every version that they
// name. An instance that becomes the builder needs them, to follow the last one and to push. No ref is put on it.
// Who made the commits around the signed files isn't known, so this can keep more than the builder made, within
// the limits of a fetch.
func (r *Repo) KeepGoAhead(ctx context.Context, commit string) error {
	if err := checkOID("go-ahead", commit); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keep(ctx, commit)
}

// keep puts what commit leads to among the repo's own objects, and on the disk.
func (r *Repo) keep(ctx context.Context, commit string) error {
	short, cancel := context.WithTimeout(ctx, r.keepTime)
	dir, err := r.packKept(short, commit)
	late := short.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil && late {
		return fmt.Errorf("gitws: packing the version %s took longer than %v: %w", commit, r.keepTime, context.DeadlineExceeded)
	}
	if err != nil {
		return err
	}
	if err := Sync(r.dir); err != nil { // the pack, before it gets its place
		return err
	}
	if err := r.movePacks(dir); err != nil {
		return err
	}
	return Sync(r.dir)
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
	homes := map[string]map[string]bool{}
	err := r.everySystem(ctx, commit, func(v anySystem) {
		for _, a := range v.Assign {
			if homes[a.Unit] == nil {
				homes[a.Unit] = map[string]bool{}
			}
			homes[a.Unit][a.On] = true
		}
	})
	return homes, err
}

// UnitsAt gives, by unit, the instances that system.yaml at commit has it on. Like Homes it takes any version, also one
// that breaks a rule. One that isn't YAML is an error.
func (r *Repo) UnitsAt(ctx context.Context, commit string) (map[string]map[string]bool, error) {
	data, err := r.File(ctx, commit, "system.yaml", 1<<20)
	if err != nil {
		return nil, err
	}
	on, ok := UnitsIn(data)
	if !ok {
		return nil, fmt.Errorf("gitws: system.yaml of the version %s can't be read", commit)
	}
	return on, nil
}

// UnitsIn is UnitsAt for the text of a system.yaml. ok is false when it isn't YAML.
func UnitsIn(data []byte) (units map[string]map[string]bool, ok bool) {
	v, ok := readSystem(data)
	if !ok {
		return nil, false
	}
	on := map[string]map[string]bool{}
	for _, a := range v.Assign {
		if on[a.Unit] == nil {
			on[a.Unit] = map[string]bool{}
		}
		on[a.Unit][a.On] = true
	}
	return on, true
}

// EverNamed are the instances that any version of system.yaml named, up to commit, in order.
func (r *Repo) EverNamed(ctx context.Context, commit string) ([]string, error) {
	names := map[string]bool{}
	err := r.everySystem(ctx, commit, func(v anySystem) {
		for _, i := range v.Instances {
			names[i.Name] = true
		}
	})
	return slices.Sorted(maps.Keys(names)), err
}

// OthersMayRun reports whether another instance may run units of this system, by what is saved here: a go-ahead, or
// one version of system.yaml, up to commit, that names two instances. One instance that got another name is still one.
func (r *Repo) OthersMayRun(ctx context.Context, commit string) (bool, error) {
	refs, err := r.GoRefs(ctx)
	if err != nil || len(refs) > 0 {
		return true, err
	}
	two := false
	err = r.everySystem(ctx, commit, func(v anySystem) {
		two = two || v.oddInstances // it may have named two
		for _, i := range v.Instances {
			two = two || i.Name != v.Instances[0].Name
		}
	})
	return two || err != nil, err
}

// anySystem is what is read of a version of system.yaml whatever rules it breaks: an older one can break a rule that
// came later. Each key counts when it can be read, whatever the other is.
type anySystem struct {
	Instances    []struct{ Name string }
	Assign       []struct{ Unit, On string }
	oddInstances bool // there are instances, and they can't be read
}

// readSystem reads data. ok: it is YAML, with a mapping at the top.
func readSystem(data []byte) (v anySystem, ok bool) {
	var top map[string]any
	if yamlfile.Unmarshal(data, &top) != nil {
		return v, false
	}
	var i struct{ Instances []struct{ Name string } }
	if yamlfile.Unmarshal(data, &i) != nil {
		v.oddInstances = true
	} else {
		v.Instances = i.Instances
	}
	var a struct{ Assign []struct{ Unit, On string } }
	if yamlfile.Unmarshal(data, &a) == nil {
		v.Assign = a.Assign
	}
	return v, true
}

// everySystem calls look with each version of system.yaml up to commit, once. One that isn't YAML never ran, and is
// left out.
func (r *Repo) everySystem(ctx context.Context, commit string, look func(anySystem)) error {
	if err := checkOID("commit", commit); err != nil {
		return err
	}
	out, err := r.run(ctx, nil, nil, "log", "--full-history", "-m", "--root", "--raw", "--no-abbrev", "--no-renames", "--no-show-signature", "--format=", commit, "--", "system.yaml")
	if err != nil {
		return err
	}
	ents := map[string]entry{}
	var keys []string
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l) // :old-mode new-mode old new status path
		if len(f) != 6 || f[1] != modeFile && f[1] != modeExec {
			continue
		}
		if err := checkOID("blob", f[3]); err != nil {
			return err
		}
		if _, ok := ents[f[3]]; !ok {
			ents[f[3]] = entry{mode: f[1], oid: f[3]}
			keys = append(keys, f[3])
		}
	}
	return r.catBlobs(ctx, keys, ents, func(_ string, _ entry, data []byte) error {
		if v, ok := readSystem(data); ok {
			look(v)
		}
		return nil
	})
}

// Titles are the subjects of the changes to a unit's files that to has and from hasn't, the newest first and at most
// most. One that came in by a merge has the title of the merge.
func (r *Repo) Titles(ctx context.Context, from, to, unit string, most int) ([]string, error) {
	if err := errors.Join(checkOID("from", from), checkOID("to", to)); err != nil {
		return nil, err
	}
	out, err := r.run(ctx, nil, nil, "log", "--first-parent", "-m", "--no-show-signature", "--no-patch", "--format=%s", fmt.Sprintf("--max-count=%d", most),
		from+".."+to, "--", "units/"+unit)
	if err != nil {
		return nil, err
	}
	var ts []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			ts = append(ts, l)
		}
	}
	return ts, nil
}

// BringMain has main be at commit, or after it: the repo of an instance that follows has none, and the one that becomes
// the builder goes on from there. A main that has commit in it stays. One beside it is an error, and nothing moves.
func (r *Repo) BringMain(ctx context.Context, commit string) error {
	if err := checkOID("version", commit); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	old, err := r.line(ctx, "for-each-ref", "--format=%(objectname)", "refs/heads/main")
	if err != nil {
		return err
	}
	was := strings.Repeat("0", len(commit)) // git's word for: there must be none
	if old != "" {
		if in, err := r.After(ctx, old, commit); in || err != nil {
			return err
		}
		if in, err := r.After(ctx, commit, old); err != nil {
			return err
		} else if !in {
			return fmt.Errorf("gitws: main is at %s here, which isn't on the way to %s or after it", old, commit)
		}
		was = old
	}
	return r.setRef(ctx, "main", commit, old, was)
}
