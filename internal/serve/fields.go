package serve

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/joyautomation/cuttle/internal/links"
)

// A running naut says the name of a structure's type and not its fields. naut check says whether the fields
// fit, of the files that the owner runs. That takes a while, so it is asked when the owner starts, and the
// answer is kept on disk by what the owner's files are: after a power cut it is there already.

// keptVersions is how many versions of a unit have their answers kept.
const keptVersions = 4

type fieldAnswers struct {
	Version string `json:"version"`
	// Wrong is, by the tag and the structure that is wanted of it, whether it has other fields.
	Wrong map[string]bool `json:"wrong"`
}

type wantedFields struct {
	tag  string
	want links.Type
}

func (w wantedFields) key() string {
	b, _ := json.Marshal(w.want) // strings only
	sum := sha256.Sum256(append([]byte(w.tag+"\x00"), b...))
	return hex.EncodeToString(sum[:])
}

// boundIn is what the units of the tree at dir read, by unit, without those of which that can't be told.
func boundIn(dir string) map[string]*links.File {
	out := map[string]*links.File{}
	found, _ := filepath.Glob(filepath.Join(dir, "units", "*", links.ManifestFile))
	for _, p := range found {
		if b, err := readRegular(p); err == nil {
			if f, err := links.ReadBound(b); err == nil {
				out[filepath.Base(filepath.Dir(p))] = f
			}
		}
	}
	return out
}

// fieldsToLearn is a hash of unit's files in the fresh export at dir, and the structures of it that units
// read, by that tree and as they run. Nothing when nothing is linked here.
func (h *NautHost) fieldsToLearn(dir, unit string) (version string, want []wantedFields) {
	if h.LinkBroker == "" {
		return "", nil
	}
	files := boundIn(dir)
	all := []*links.File{}
	for _, f := range files {
		all = append(all, f)
	}
	h.mu.Lock()
	for _, run := range h.linked {
		if run.reads != nil {
			all = append(all, run.reads)
		}
	}
	h.mu.Unlock()
	seen := map[string]bool{}
	for _, f := range all {
		for _, r := range f.Reads {
			for _, t := range r.Tags {
				if s := f.Type(t.Type); r.From == unit && s != nil {
					if w := (wantedFields{t.Tag, *s}); !seen[w.key()] {
						seen[w.key()] = true
						want = append(want, w)
					}
				}
			}
		}
	}
	version, err := filesSum(filepath.Join(dir, "units", unit))
	if err != nil {
		log.Printf("cuttle: WARNING: the files of %s can't be told from other versions of it, so its structures are looked at anew each time: %v", unit, h.plain(err))
		return "", want
	}
	return version, want
}

// filesSum is a hash of the regular files below dir that are part of the version: not the saved values,
// nor the two that a start makes from it (links.Source).
func filesSum(dir string) (string, error) {
	sum := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == retainFile {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		one := sha256.New()
		if _, err := io.Copy(one, f); err != nil {
			return err
		}
		fmt.Fprintf(sum, "%q %x\n", rel, one.Sum(nil))
		return nil
	})
	return hex.EncodeToString(sum.Sum(nil)), err
}

// learnFields has the answers worked out for a unit that just started. Nobody waits for it.
func (h *NautHost) learnFields(unit string, want []wantedFields) {
	if len(want) == 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(h.Ctx, 2*time.Minute)
		defer cancel()
		for _, w := range want {
			h.fields(ctx, unit, w.tag, w.want)
		}
	}()
}

// fields is whether the tag of a unit that runs is another structure than want. known is false when that
// can't be told before ctx is over.
func (h *NautHost) fields(ctx context.Context, unit, tag string, want links.Type) (wrong, known bool) {
	h.mu.Lock()
	commit, version := h.units[unit], h.versions[unit]
	if h.asking == nil {
		h.asking = map[string]chan struct{}{}
	}
	turn := h.asking[unit]
	if turn == nil {
		turn = make(chan struct{}, 1)
		h.asking[unit] = turn
	}
	h.mu.Unlock()
	if commit == "" {
		return false, false
	}
	key := wantedFields{tag, want}.key()
	if wrong, known = h.answered(unit, version, key); known {
		return wrong, true
	}
	select { // one at a time: the one before may have the same question
	case turn <- struct{}{}:
		defer func() { <-turn }()
	case <-ctx.Done():
		return false, false
	}
	if wrong, known = h.answered(unit, version, key); known {
		return wrong, true
	}
	why, err := h.askFields(ctx, unit, commit, tag, want)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("cuttle: WARNING: whether %s of %s has the fields that are read can't be told: %v", tag, unit, h.plain(err))
		}
		return false, false
	}
	h.mu.Lock()
	same := h.versions[unit] == version
	h.mu.Unlock()
	if !same {
		return false, false // of another version than the one that was asked about
	}
	if why != "" {
		log.Printf("cuttle: %s of %s isn't what is read of it: %s", tag, unit, why)
	}
	if version != "" {
		if err := h.keepAnswer(unit, version, key, why != ""); err != nil {
			log.Printf("cuttle: WARNING: %v", h.plain(err))
		}
	}
	return why != "", true
}

func (h *NautHost) answersPath(unit string) string {
	return filepath.Join(h.StateDir, "links", unit+".json")
}

func (h *NautHost) answers(unit string) (all []fieldAnswers) {
	b, err := readRegular(h.answersPath(unit))
	if err != nil || json.Unmarshal(b, &all) != nil {
		return nil // it is asked again
	}
	return all
}

func (h *NautHost) answered(unit, version, key string) (wrong, known bool) {
	for _, a := range h.answers(unit) {
		if version != "" && a.Version == version {
			wrong, known = a.Wrong[key]
			return wrong, known
		}
	}
	return false, false
}

// keepAnswer is called by one at a time for each unit.
func (h *NautHost) keepAnswer(unit, version, key string, wrong bool) error {
	all := h.answers(unit)
	i := slices.IndexFunc(all, func(a fieldAnswers) bool { return a.Version == version })
	now := fieldAnswers{Version: version, Wrong: map[string]bool{}}
	if i >= 0 {
		if all[i].Wrong != nil {
			now = all[i]
		}
		all = slices.Delete(all, i, i+1)
	}
	now.Wrong[key] = wrong
	all = append([]fieldAnswers{now}, all...)
	b, err := json.Marshal(all[:min(len(all), keptVersions)])
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(h.answersPath(unit)), 0o700); err != nil {
		return err
	}
	return writeSynced(h.answersPath(unit), b)
}

// askFields runs naut check on a private export of commit, apart from the state directory. wrong is how the
// fields are others, "" when they fit.
func (h *NautHost) askFields(ctx context.Context, unit, commit, tag string, want links.Type) (wrong string, err error) {
	tmp, err := os.MkdirTemp("", "cuttle-fields-")
	if err != nil {
		return "", err
	}
	defer removeExport(tmp)
	tree := filepath.Join(tmp, "tree")
	if err := h.Export(ctx, commit, tree); err != nil {
		return "", err
	}
	udir := filepath.Join(tree, "units", unit)
	if err := errors.Join(links.Bare(udir), links.PutFields(udir, tag, want)); err != nil {
		return "", err
	}
	check := h.CheckFields
	if check == nil {
		check = h.checkPlainly
	}
	out, code, err := check(ctx, unit, udir)
	if err != nil {
		return "", err
	}
	wrong, cant := links.FieldsSay(unit, want, out, code)
	if cant != "" {
		return "", errors.New(cant)
	}
	return wrong, nil
}

// checkPlainly is CheckFields on a machine without a sandbox: an instance that follows. The same naut runs
// the same version there as the unit's controller. It gets an empty home, and ends with all that it
// started when ctx is over.
func (h *NautHost) checkPlainly(ctx context.Context, _, dir string) ([]byte, int, error) {
	home, err := os.MkdirTemp("", "cuttle-fields-home-")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(home)
	out := &capped{left: maxRegular}
	c := exec.CommandContext(ctx, h.Naut, links.FieldsArgs...)
	c.Dir, c.Stdout = dir, out
	c.Env = Env([]string{"PATH"}, map[string]string{"HOME": home, "TMPDIR": home})
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = time.Second
	if err = c.Start(); err != nil {
		return nil, 0, err
	}
	err = c.Wait()
	syscall.Kill(-c.Process.Pid, syscall.SIGKILL) // nothing it started outlives it
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, 0, ctx.Err()
	case out.over:
		return nil, 0, errTooBig
	case errors.As(err, &exit):
		return out.Bytes(), exit.ExitCode(), nil
	}
	return out.Bytes(), 0, err
}

// capped keeps the first bytes that are written to it, and takes the rest.
type capped struct {
	bytes.Buffer
	left int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := min(len(p), c.left)
	c.over = c.over || n < len(p)
	c.left -= n
	c.Buffer.Write(p[:n])
	return len(p), nil
}

// removeExport removes a tree, whatever the modes of its folders are.
func removeExport(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
		os.RemoveAll(dir)
	}
}
