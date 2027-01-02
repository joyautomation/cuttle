package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// idPattern is the only shape of a request id. An id comes from URLs and
// becomes a file name and a branch name (req/<id>), so it is checked
// before it touches either.
var idPattern = regexp.MustCompile(`^r-[0-9]{8}-[0-9]{4}$`)

// ValidID reports whether id has the shape r-YYYYMMDD-NNNN.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Errors of the file store.
var (
	ErrBadID          = errors.New("store: bad request id")
	ErrExists         = errors.New("store: request exists")
	ErrLocked         = errors.New("store: another reef holds this state directory")
	ErrDecisionChange = errors.New("store: Update may not change Decision; use Transition")
	ErrNoApproval     = errors.New("store: entering approved needs an approve decision")
	ErrNoAgain        = errors.New("store: only a person's Try again leaves apply-failed")
	ErrNotRegular     = errors.New("store: not a regular file")
)

// Change is one saved change to a request.
type Change struct {
	Old *Request // nil for a new request
	New Request
}

// File is the Store kept in a directory, <state>/requests: one <id>.json
// per request, written atomically (a temporary file, fsync, rename or link,
// fsync of the directory). The record on disk is the truth: every read
// decodes the file, so callers never share memory with the store. Files
// are opened with O_NOFOLLOW and must be regular.
type File struct {
	dir  string
	lock *os.File // flock held while open: one process per state dir

	// mu guards locks, and serializes CreateNew's choice of an id.
	mu sync.Mutex
	// locks holds one mutex per request id. It grows with the number of
	// requests seen by this process, which is small in phase 1.
	locks map[string]*sync.Mutex

	// OnChange, if set, is called after every save, still under the
	// request's lock, so one request's changes arrive in the order they
	// were saved: each Old is the previous New. It must only hand the
	// change on (enqueue it) and must never call the store, which would
	// deadlock.
	OnChange func(Change)

	// Now is the clock behind a new request's id and stamps, and behind
	// UpdatedAt. Default time.Now; set it before the store is used.
	Now func() time.Time

	// Logf reports what doesn't fail a call, such as a directory fsync
	// that failed after a save had already taken effect. Default log.Printf.
	Logf func(format string, a ...any)
}

var _ Store = (*File)(nil)

// OpenState opens the store of a reef state directory: <state>/requests.
func OpenState(state string) (*File, error) { return Open(filepath.Join(state, "requests")) }

// Open opens (creating if needed) the store in dir and takes its lock. It
// removes temporary files a crash left behind, and checks that the file
// system supports hard links (Create needs them).
func Open(dir string) (*File, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lf, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store: lock file: %w", err)
	}
	if st, err := lf.Stat(); err != nil || !st.Mode().IsRegular() {
		lf.Close()
		return nil, fmt.Errorf("store: lock file: %w", ErrNotRegular)
	}
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lf.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	f := &File{dir: dir, lock: lf, Now: time.Now, locks: map[string]*sync.Mutex{}, Logf: log.Printf}
	stale, _ := filepath.Glob(filepath.Join(dir, ".tmp-*"))
	for _, p := range stale {
		os.Remove(p)
	}
	if err := f.probeLink(); err != nil {
		lf.Close()
		return nil, err
	}
	return f, nil
}

func (f *File) probeLink() error {
	a := filepath.Join(f.dir, ".tmp-probe-a")
	b := filepath.Join(f.dir, ".tmp-probe-b")
	defer os.Remove(a)
	defer os.Remove(b)
	if err := os.WriteFile(a, nil, 0o600); err != nil {
		return err
	}
	if err := os.Link(a, b); err != nil {
		return fmt.Errorf("store: %s doesn't support hard links, which creating a request needs: %w", f.dir, err)
	}
	return nil
}

// Close releases the store's lock. It unlocks first: a child that this process is just starting has a copy of the open file
// until its exec, and closing ours alone would leave the lock held for as long.
func (f *File) Close() error {
	syscall.Flock(int(f.lock.Fd()), syscall.LOCK_UN)
	return f.lock.Close()
}

func (f *File) path(id string) string { return filepath.Join(f.dir, id+".json") }

func (f *File) lockFor(id string) *sync.Mutex {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lockForLocked(id)
}

func (f *File) lockForLocked(id string) *sync.Mutex {
	m, ok := f.locks[id]
	if !ok {
		m = &sync.Mutex{}
		f.locks[id] = m
	}
	return m
}

// NewID returns the next id for today that is free now: r-YYYYMMDD-NNNN.
// A concurrent Create can take it first; CreateNew allocates and creates
// in one step.
func (f *File) NewID() (string, error) {
	day := f.Now().UTC().Format("20060102")
	names, err := filepath.Glob(filepath.Join(f.dir, "r-"+day+"-*.json"))
	if err != nil {
		return "", err
	}
	n := 0
	for _, p := range names {
		id := strings.TrimSuffix(filepath.Base(p), ".json")
		if !ValidID(id) {
			continue
		}
		if k, err := strconv.Atoi(id[len(id)-4:]); err == nil && k > n {
			n = k
		}
	}
	if n >= 9999 {
		return "", fmt.Errorf("store: no ids left for %s", day)
	}
	return fmt.Sprintf("r-%s-%04d", day, n+1), nil
}

// CreateNew gives r a fresh id and creates it, as one step: f.mu
// serializes the choice of id within this process, and the flock keeps
// other processes out. It returns the request as saved.
func (f *File) CreateNew(r Request) (Request, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, err := f.NewID()
	if err != nil {
		return Request{}, err
	}
	r.ID = id
	return f.create(r, f.lockForLocked(id))
}

// Create saves a new request. Its State must be Queued; CreatedAt and
// UpdatedAt are set if zero. ErrExists if the id is taken.
func (f *File) Create(r Request) error {
	if !ValidID(r.ID) {
		return ErrBadID
	}
	_, err := f.create(r, f.lockFor(r.ID))
	return err
}

func (f *File) create(r Request, m *sync.Mutex) (Request, error) {
	if !ValidID(r.ID) {
		return Request{}, ErrBadID
	}
	if r.State != Queued {
		return Request{}, fmt.Errorf("store: a new request is %q, not queued", r.State)
	}
	if r.Decision != nil {
		return Request{}, errors.New("store: a new request has no decision")
	}
	m.Lock()
	defer m.Unlock()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = f.Now().UTC()
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = r.CreatedAt
	}
	r.Normalize()
	if err := f.write(r, true); err != nil {
		return Request{}, err
	}
	f.notify(Change{New: r})
	return clone(r)
}

// Get returns the request.
func (f *File) Get(id string) (Request, error) {
	if !ValidID(id) {
		return Request{}, ErrBadID
	}
	return f.read(id)
}

// List returns every request, newest first (by CreatedAt, then id).
func (f *File) List() ([]Request, error) {
	names, err := filepath.Glob(filepath.Join(f.dir, "r-*.json"))
	if err != nil {
		return nil, err
	}
	out := []Request{}
	for _, p := range names {
		id := strings.TrimSuffix(filepath.Base(p), ".json")
		if !ValidID(id) {
			continue
		}
		r, err := f.read(id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

// Update runs fn on the current record and saves it. It refuses a change
// of State, Decision or ID.
func (f *File) Update(id string, fn func(*Request) error) (Request, error) {
	return f.update(id, fn, func(d *Decision) *Decision { return d })
}

// UpdateApplyNow implements Store: a decision of another kind, or none, may not change at all.
func (f *File) UpdateApplyNow(id string, fn func(*Request) error) (Request, error) {
	return f.update(id, func(r *Request) error {
		if r.RevertOf == "" || r.State != Approved && r.State != Applying {
			return &WrongStateError{State: r.Shown(), Why: "only an approved revert, or one that is being applied, goes onto the plant first"}
		}
		return fn(r)
	}, func(d *Decision) *Decision {
		if d == nil || d.Kind != Approve {
			return d
		}
		rest := *d
		rest.ApplyNow = nil
		return &rest
	})
}

// update runs fn, and refuses a change of the state or of what fixed gives of the decision.
func (f *File) update(id string, fn func(*Request) error, fixed func(*Decision) *Decision) (Request, error) {
	return f.change(id, func(r *Request) error {
		state := r.State
		decision, err := json.Marshal(fixed(r.Decision))
		if err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
		if r.State != state {
			return ErrStateChange
		}
		after, err := json.Marshal(fixed(r.Decision))
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(decision, after) {
			return ErrDecisionChange
		}
		return nil
	})
}

// Transition is the compare-and-set of Store.Transition. Entering Approved
// also needs fn to have left an approve decision (store.Approval does),
// so no code path can approve without the checks.
func (f *File) Transition(id string, to State, fn func(*Request) error) (Request, error) {
	return f.change(id, func(r *Request) error {
		from := r.State
		if err := Transition(from, to); err != nil {
			return &WrongStateError{State: r.Shown(), Why: err.Error()}
		}
		if fn != nil {
			if err := fn(r); err != nil {
				return err
			}
		}
		if to == Approved && (r.Decision == nil || r.Decision.Kind != Approve) {
			return ErrNoApproval
		}
		if from == ApplyFailed && r.Again == nil && !r.pushedAgain() {
			return ErrNoAgain
		}
		if to != Working && to != Gating {
			// A runner's lease lasts until the request leaves working and
			// gating: every way out ends it.
			r.Lease = nil
		}
		if to == ApplyFailed {
			r.Rollout.failed(f.Now().UTC(), r.Remote != nil && r.Remote.MainPushed)
		}
		r.State = to
		return nil
	})
}

func (f *File) change(id string, fn func(*Request) error) (Request, error) {
	if !ValidID(id) {
		return Request{}, ErrBadID
	}
	m := f.lockFor(id)
	m.Lock()
	defer m.Unlock()
	old, err := f.read(id)
	if err != nil {
		return Request{}, err
	}
	cur, err := clone(old) // fn can't touch old
	if err != nil {
		return Request{}, err
	}
	if err := fn(&cur); err != nil {
		return Request{}, err
	}
	if cur.ID != id {
		return Request{}, errors.New("store: a change may not alter the id")
	}
	cur.UpdatedAt = f.Now().UTC()
	cur.Normalize()
	if err := f.write(cur, false); err != nil {
		return Request{}, err
	}
	f.notify(Change{Old: &old, New: cur})
	// What was written, as a copy that shares no memory with the record
	// handed to OnChange.
	return clone(cur)
}

func clone(r Request) (Request, error) {
	b, err := json.Marshal(r)
	if err != nil {
		return Request{}, err
	}
	var out Request
	if err := json.Unmarshal(b, &out); err != nil {
		return Request{}, err
	}
	out.Normalize()
	return out, nil
}

func (f *File) notify(c Change) {
	if f.OnChange != nil {
		f.OnChange(c)
	}
}

func (f *File) read(id string) (Request, error) {
	h, err := os.OpenFile(f.path(id), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) {
		return Request{}, ErrNotFound
	}
	if err != nil {
		return Request{}, fmt.Errorf("store: %s: %w", id, err) // ELOOP for a symlink
	}
	defer h.Close()
	st, err := h.Stat()
	if err != nil {
		return Request{}, err
	}
	if !st.Mode().IsRegular() {
		return Request{}, fmt.Errorf("store: %s: %w", id, ErrNotRegular)
	}
	b, err := io.ReadAll(io.LimitReader(h, 16<<20))
	if err != nil {
		return Request{}, err
	}
	var r Request
	if err := json.Unmarshal(b, &r); err != nil {
		return Request{}, fmt.Errorf("store: %s: %w", id, err)
	}
	if r.ID != id {
		return Request{}, fmt.Errorf("store: %s holds request %q", id, r.ID)
	}
	r.Normalize()
	return r, nil
}

// write saves r atomically. With create, it refuses to replace a file
// (ErrExists). Once the rename or link has happened the save stands: a
// failed fsync of the directory after it is logged, not returned, so the
// caller never thinks a change failed that took effect.
func (f *File) write(r Request, create bool) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(f.dir, ".tmp-"+r.ID+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if create {
		// Link fails if the name exists, so two creates can't both win.
		if err := os.Link(tmp.Name(), f.path(r.ID)); err != nil {
			if errors.Is(err, os.ErrExist) {
				return fmt.Errorf("%w: %s", ErrExists, r.ID)
			}
			return err
		}
	} else if err := os.Rename(tmp.Name(), f.path(r.ID)); err != nil {
		return err
	}
	if err := syncDir(f.dir); err != nil && f.Logf != nil {
		f.Logf("store: saved %s, but the directory fsync failed (durability unknown): %v", r.ID, err)
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Normalize replaces nil slices with empty ones, so the JSON carries []
// and never null, as the API fixtures promise.
func (r *Request) Normalize() {
	if r.Attachments == nil {
		r.Attachments = []Attachment{}
	}
	if r.Rounds == nil {
		r.Rounds = []Round{}
	}
	if r.Answers == nil {
		r.Answers = []Answer{}
	}
	if r.Comments == nil {
		r.Comments = []Comment{}
	}
	if r.Flags == nil {
		r.Flags = []Flag{}
	}
	if r.Refs == nil {
		r.Refs = []Ref{}
	}
	for i := range r.Rounds {
		x := &r.Rounds[i]
		if x.Questions == nil {
			x.Questions = []string{}
		}
		if x.Gate == nil {
			x.Gate = []GateStep{}
		}
		for j := range x.Gate {
			g := &x.Gate[j]
			if g.ReqIDs == nil {
				g.ReqIDs = []string{}
			}
			if g.Diagnostics == nil {
				g.Diagnostics = []Diagnostic{}
			}
		}
		if x.Final != nil {
			for _, p := range []*[]string{&x.Final.Assumptions, &x.Final.Overrides, &x.Final.UnitsChanged} {
				if *p == nil {
					*p = []string{}
				}
			}
		}
	}
}
