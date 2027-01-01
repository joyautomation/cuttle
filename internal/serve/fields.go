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
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/joyautomation/reef/internal/links"
)

// A running naut says the names of a structure's fields with its value, and not their types. naut check says
// whether those fit, of the files that the owner runs. That takes a while, so it is asked when the owner starts,
// for all that is read of it at once, and the answer is kept on disk by what the owner's files and its naut are:
// after a power cut it is there already.

// keptVersions is how many versions of a unit have their answers kept.
const keptVersions = 4

type fieldAnswers struct {
	Version string `json:"version"` // of the files and the naut (about)
	// Wrong is, by the tag and the structure that is wanted of it, whether it has other fields.
	Wrong map[string]bool `json:"wrong"`
}

// fieldsKey names w in the answers.
func fieldsKey(w links.Wanted) string {
	b, _ := json.Marshal(w.Type) // strings only
	sum := sha256.Sum256(append([]byte(w.Tag+"\x00"), b...))
	return hex.EncodeToString(sum[:])
}

// ownerRun is what the answers are about: what a unit runs, and from which naut.
type ownerRun struct {
	commit, version string
	naut            nautRun
}

// nautRun is the file of naut that a run was started from, and its hash then, "" when that couldn't be had.
type nautRun struct{ path, sum string }

// fieldJob is one look at a unit's fields. said and of are for after done.
type fieldJob struct {
	done chan struct{}
	of   ownerRun
	said map[string]bool // by key: whether the fields are others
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
func (h *NautHost) fieldsToLearn(dir, unit string) (version string, want []links.Wanted) {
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
					if w := (links.Wanted{Tag: t.Tag, Type: *s}); !seen[fieldsKey(w)] {
						seen[fieldsKey(w)] = true
						want = append(want, w)
					}
				}
			}
		}
	}
	version, err := filesSum(filepath.Join(dir, "units", unit))
	if err != nil {
		log.Printf("reef: WARNING: the files of %s can't be told from other versions of it, so its structures are looked at anew each time: %v", unit, h.plain(err))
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
func (h *NautHost) learnFields(unit string, want []links.Wanted) {
	if len(want) > 0 {
		go h.fields(h.Ctx, unit, want)
	}
}

// fields says by fieldsKey, of each of want, whether that tag of a unit that runs is another structure. One that
// isn't there can't be told before ctx is over. The look goes on then: the next one who asks has its answer.
func (h *NautHost) fields(ctx context.Context, unit string, want []links.Wanted) map[string]bool {
	known := map[string]bool{}
	for {
		of := h.runOf(unit)
		if of.commit == "" {
			return known
		}
		if of.naut.path == "" { // it is being started
			select {
			case <-time.After(20 * time.Millisecond):
				continue
			case <-ctx.Done():
				return known
			}
		}
		h.answered(unit, h.about(of), known)
		missing := slices.DeleteFunc(slices.Clone(want), func(w links.Wanted) bool { _, ok := known[fieldsKey(w)]; return ok })
		if len(missing) == 0 {
			return known
		}
		h.mu.Lock()
		job := h.asking[unit] // one at a time: it may have the same questions
		mine := job == nil
		if mine {
			job = &fieldJob{done: make(chan struct{}), of: of}
			if h.asking == nil {
				h.asking = map[string]*fieldJob{}
			}
			h.asking[unit] = job
			go h.askFields(job, unit, missing)
		}
		h.mu.Unlock()
		select {
		case <-job.done:
		case <-ctx.Done():
			return known
		}
		if h.runOf(unit) == job.of { // else it is of another version than the one that runs
			for k, wrong := range job.said {
				known[k] = wrong
			}
		}
		if mine {
			return known
		}
	}
}

func (h *NautHost) runOf(unit string) ownerRun {
	h.mu.Lock()
	defer h.mu.Unlock()
	return ownerRun{h.units[unit], h.versions[unit], h.nauts[unit]}
}

// about names of in the answers that are kept, "" when it can't be told from others.
func (h *NautHost) about(of ownerRun) string {
	if of.version == "" || of.naut.sum == "" {
		return ""
	}
	return of.version + " " + of.naut.sum
}

// nautSum is a hash of the file at path, which is read once for as long as it is the same one.
func (h *NautHost) nautSum(path string) string {
	h.sumMu.Lock()
	defer h.sumMu.Unlock()
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	now, err := f.Stat()
	if err != nil {
		return ""
	}
	if s, ok := h.sums[path]; ok && os.SameFile(s.file, now) && s.file.Size() == now.Size() && s.file.ModTime().Equal(now.ModTime()) {
		return s.sum
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return ""
	}
	if h.sums == nil {
		h.sums = map[string]nautFile{}
	}
	h.sums[path] = nautFile{now, hex.EncodeToString(sum.Sum(nil))}
	return h.sums[path].sum
}

type nautFile struct {
	file os.FileInfo
	sum  string
}

// askFields is job: one look for all of want, and its answers kept. It ends with Reef, or after a while.
func (h *NautHost) askFields(job *fieldJob, unit string, want []links.Wanted) {
	ctx, cancel := context.WithTimeout(h.Ctx, 2*time.Minute)
	defer cancel()
	defer close(job.done)
	defer func() {
		h.mu.Lock()
		delete(h.asking, unit)
		h.mu.Unlock()
	}()
	fits, err := h.lookAtFields(ctx, unit, job.of, want)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("reef: WARNING: whether %s has the fields that are read of it can't be told: %v", unit, h.plain(err))
		}
		return
	}
	job.said = map[string]bool{}
	for i, f := range fits {
		switch {
		case f.Cant != "":
			log.Printf("reef: WARNING: whether %s of %s has the fields that are read can't be told: %s", want[i].Tag, unit, f.Cant)
			continue
		case f.Wrong != "":
			log.Printf("reef: %s of %s isn't what is read of it: %s", want[i].Tag, unit, f.Wrong)
		}
		job.said[fieldsKey(want[i])] = f.Wrong != ""
	}
	if about := h.about(job.of); about != "" && len(job.said) > 0 {
		if err := h.keepAnswers(unit, about, job.said); err != nil {
			log.Printf("reef: WARNING: %v", h.plain(err))
		}
	}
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

// answered puts what is kept about a version into known.
func (h *NautHost) answered(unit, about string, known map[string]bool) {
	for _, a := range h.answers(unit) {
		if about != "" && a.Version == about {
			maps.Copy(known, a.Wrong)
			return
		}
	}
}

// keepAnswers is called by one at a time for each unit.
func (h *NautHost) keepAnswers(unit, about string, said map[string]bool) error {
	all := h.answers(unit)
	i := slices.IndexFunc(all, func(a fieldAnswers) bool { return a.Version == about })
	now := fieldAnswers{Version: about, Wrong: map[string]bool{}}
	if i >= 0 {
		maps.Copy(now.Wrong, all[i].Wrong)
		all = slices.Delete(all, i, i+1)
	}
	maps.Copy(now.Wrong, said)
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

// SetCheckFields sets CheckFields while units run. A look that is under way ends as it began.
func (h *NautHost) SetCheckFields(check func(ctx context.Context, naut, unit, dir string) ([]byte, int, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.CheckFields = check
}

// lookAtFields runs naut check once for all of want, on a private export, apart from the state directory.
func (h *NautHost) lookAtFields(ctx context.Context, unit string, of ownerRun, want []links.Wanted) ([]links.Fit, error) {
	if of.naut.sum == "" || h.nautSum(of.naut.path) != of.naut.sum {
		return nil, fmt.Errorf("%s isn't the file any more that the unit was started from", of.naut.path)
	}
	tmp, err := os.MkdirTemp("", "reef-fields-")
	if err != nil {
		return nil, err
	}
	defer removeExport(tmp)
	tree := filepath.Join(tmp, "tree")
	if err := h.Export(ctx, of.commit, tree); err != nil {
		return nil, err
	}
	udir := filepath.Join(tree, "units", unit)
	if err := errors.Join(links.Bare(udir), links.PutFields(udir, want)); err != nil {
		return nil, err
	}
	h.mu.Lock()
	check := h.CheckFields
	h.mu.Unlock()
	if check == nil {
		check = h.checkPlainly
	}
	out, code, err := check(ctx, of.naut.path, unit, udir)
	if err != nil {
		return nil, err
	}
	return links.FieldsSay(unit, want, out, code), nil
}

// checkPlainly is CheckFields on a machine without a sandbox: an instance that follows. The file of naut that the
// unit's controller was started from looks at the version that it runs. It gets an empty home, and ends with all that it
// started when ctx is over.
func (h *NautHost) checkPlainly(ctx context.Context, naut, _, dir string) ([]byte, int, error) {
	home, err := os.MkdirTemp("", "reef-fields-home-")
	if err != nil {
		return nil, 0, err
	}
	defer os.RemoveAll(home)
	out := &capped{left: maxRegular}
	c := exec.CommandContext(ctx, naut, links.FieldsArgs...)
	c.Dir, c.Stdout = dir, out
	c.Env = Env([]string{"PATH"}, map[string]string{"HOME": home, "TMPDIR": home})
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var g procGroup
	c.Cancel = func() error { return g.signal(syscall.SIGKILL) }
	c.WaitDelay = time.Second
	if err = g.start(c); err != nil {
		return nil, 0, err
	}
	err = g.wait(c)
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
