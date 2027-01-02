package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func open(t *testing.T) *File {
	t.Helper()
	f, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func newReq(t *testing.T, f *File) Request {
	t.Helper()
	id, err := f.NewID()
	if err != nil {
		t.Fatal(err)
	}
	r := Request{ID: id, Title: "t", Text: "x", By: "admin", State: Queued}
	if err := f.Create(r); err != nil {
		t.Fatal(err)
	}
	got, err := f.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// The JSON a fresh request is saved and served as carries [] for every
// list, never null: the API fixtures promise arrays.
func TestNoNullArrays(t *testing.T) {
	f := open(t)
	r := newReq(t, f)
	r2, err := f.Update(r.ID, func(r *Request) error {
		r.Rounds = append(r.Rounds, Round{N: 1, Final: &FinalMessage{}, Gate: []GateStep{{Unit: "u"}}})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range [][]byte{mustRead(t, f.path(r.ID)), mustJSON(t, r2)} {
		if strings.Contains(string(src), "null") {
			t.Errorf("null in %s", src)
		}
	}
}

func mustRead(t *testing.T, p string) []byte {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustJSON(t *testing.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIDs(t *testing.T) {
	f := open(t)
	f.Now = func() time.Time { return time.Date(2026, 12, 9, 23, 0, 0, 0, time.UTC) }
	a := newReq(t, f)
	b := newReq(t, f)
	if a.ID != "r-20261209-0001" || b.ID != "r-20261209-0002" {
		t.Fatalf("ids %s %s", a.ID, b.ID)
	}
	if err := f.Create(Request{ID: a.ID, State: Queued}); err == nil {
		t.Error("created a request over an existing one")
	}
	for _, id := range []string{"", "../x", "r-20261209-0001/../../x", "r-2026120-0001", "r-20261209-00001",
		"r-20261209-0001.json", "R-20261209-0001", "r-20261209-0001\n"} {
		if ValidID(id) {
			t.Errorf("%q valid", id)
		}
		if _, err := f.Get(id); !errors.Is(err, ErrBadID) {
			t.Errorf("Get(%q): %v", id, err)
		}
		if _, err := f.Update(id, func(*Request) error { return nil }); !errors.Is(err, ErrBadID) {
			t.Errorf("Update(%q): %v", id, err)
		}
		if _, err := f.Transition(id, Working, nil); !errors.Is(err, ErrBadID) {
			t.Errorf("Transition(%q): %v", id, err)
		}
		if err := f.Create(Request{ID: id, State: Queued}); !errors.Is(err, ErrBadID) {
			t.Errorf("Create(%q): %v", id, err)
		}
	}
	if _, err := f.Get("r-20261209-0099"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: %v", err)
	}
}

func TestCreateOnlyQueued(t *testing.T) {
	f := open(t)
	id, _ := f.NewID()
	if err := f.Create(Request{ID: id, State: Review}); err == nil {
		t.Error("created a request in review")
	}
}

func TestUpdateCannotChangeState(t *testing.T) {
	f := open(t)
	r := newReq(t, f)
	_, err := f.Update(r.ID, func(r *Request) error { r.State = Approved; r.Title = "changed"; return nil })
	if !errors.Is(err, ErrStateChange) {
		t.Fatalf("got %v", err)
	}
	got, _ := f.Get(r.ID)
	if got.State != Queued || got.Title != "t" {
		t.Errorf("saved anyway: %+v", got)
	}
	if _, err := f.Update(r.ID, func(r *Request) error { r.ID = "r-20990101-0001"; return nil }); err == nil {
		t.Error("changed the id")
	}
}

func TestTransitionIsCompareAndSet(t *testing.T) {
	f := open(t)
	r := newReq(t, f)
	var wrong *WrongStateError
	if _, err := f.Transition(r.ID, Review, nil); !errors.As(err, &wrong) {
		t.Fatalf("queued → review: %v", err)
	}
	refuse := errors.New("no")
	if _, err := f.Transition(r.ID, Working, func(r *Request) error { r.Title = "x"; return refuse }); !errors.Is(err, refuse) {
		t.Fatalf("fn's refusal: %v", err)
	}
	if got, _ := f.Get(r.ID); got.State != Queued || got.Title != "t" {
		t.Fatalf("saved after a refusal: %+v", got)
	}
	got, err := f.Transition(r.ID, Working, nil)
	if err != nil || got.State != Working {
		t.Fatalf("%v %+v", err, got)
	}
}

// Two approvals of the same round race; and a comment races an approval.
// Exactly one change wins each race.
func TestApproveRaces(t *testing.T) {
	f := open(t)
	f.Logf = nil
	toReview := func() Request {
		r := newReq(t, f)
		for _, s := range []State{Working, Gating, Review} {
			if _, err := f.Transition(r.ID, s, func(r *Request) error {
				if s == Gating {
					r.Rounds = []Round{{N: 1, Commit: "c1", Tree: "t1", Gate: []GateStep{{Unit: "u", OK: true}}}}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		return r
	}

	for round := 0; round < 50; round++ {
		raceOnce(t, f, toReview)
	}
}

func raceOnce(t *testing.T, f *File, toReview func() Request) {
	r := toReview()
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = f.Transition(r.ID, Approved, Approval("admin", time.Now(), 1, "c1", "t1", ""))
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Errorf("%d approvals won, want 1 (%v)", ok, errs)
	}

	r = toReview()
	var approveErr, commentErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, approveErr = f.Transition(r.ID, Approved, Approval("admin", time.Now(), 1, "c1", "t1", ""))
	}()
	go func() {
		defer wg.Done()
		_, commentErr = f.Transition(r.ID, Queued, From(Review, func(r *Request) error {
			r.Comments = append(r.Comments, Comment{Round: 1, Text: "more"})
			return nil
		}))
	}()
	wg.Wait()
	if (approveErr == nil) == (commentErr == nil) {
		t.Fatalf("approve %v, comment %v: want exactly one", approveErr, commentErr)
	}
	got, _ := f.Get(r.ID)
	if approveErr == nil && (got.State != Approved || len(got.Comments) != 0 || got.Decision == nil) {
		t.Errorf("approve won but %+v", got)
	}
	if commentErr == nil && (got.State != Queued || got.Decision != nil) {
		t.Errorf("comment won but %+v", got)
	}
}

func TestOnChange(t *testing.T) {
	f := open(t)
	var got []Change
	f.OnChange = func(c Change) { got = append(got, c) }
	r := newReq(t, f)
	f.Transition(r.ID, Working, nil)
	f.Update(r.ID, func(r *Request) error { r.Title = "u"; return nil })
	f.Transition(r.ID, Review, nil) // refused: no change
	if len(got) != 3 || got[0].Old != nil || got[1].Old.State != Queued || got[1].New.State != Working || got[2].New.Title != "u" {
		t.Fatalf("changes %+v", got)
	}
}

// Under concurrent changes to one request, OnChange sees them in order:
// each change's Old is the previous change's New, and what each call
// returns is what it saved.
func TestOnChangeOrderUnderConcurrency(t *testing.T) {
	f := open(t)
	var mu sync.Mutex
	var got []Change
	f.OnChange = func(c Change) { mu.Lock(); got = append(got, c); mu.Unlock() }
	r := newReq(t, f)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			saved, err := f.Update(r.ID, func(r *Request) error {
				r.Comments = append(r.Comments, Comment{Round: i})
				return nil
			})
			if err != nil {
				t.Error(err)
				return
			}
			if last := saved.Comments[len(saved.Comments)-1]; last.Round != i {
				t.Errorf("update %d returned a record whose last comment is %d", i, last.Round)
			}
		}(i)
	}
	wg.Wait()
	if len(got) != 21 {
		t.Fatalf("%d changes", len(got))
	}
	for i := 2; i < len(got); i++ {
		if len(got[i].Old.Comments) != len(got[i-1].New.Comments) {
			t.Fatalf("change %d: Old has %d comments, the previous New %d", i, len(got[i].Old.Comments), len(got[i-1].New.Comments))
		}
	}
}

func TestListNewestFirst(t *testing.T) {
	f := open(t)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		f.Now = func() time.Time { return base.Add(time.Duration(i) * time.Minute) }
		newReq(t, f)
	}
	os.WriteFile(filepath.Join(f.dir, "notes.json"), []byte("{}"), 0o600) // not a request
	l, err := f.List()
	if err != nil || len(l) != 3 || l[0].ID != "r-20261209-0003" || l[2].ID != "r-20261209-0001" {
		t.Fatalf("%v %v", err, l)
	}
}

func TestOneProcessPerDir(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	// flock is per open file description, so a second Open in this
	// process models a second process.
	if _, err := Open(dir); !errors.Is(err, ErrLocked) {
		t.Errorf("second open: %v", err)
	}
	a.Close()
	b, err := Open(dir)
	if err != nil {
		t.Fatalf("open after close: %v", err)
	}
	b.Close()
}

// A child that is being started has a copy of the lock's open file until its exec.
func TestCloseUnlocksWithACopyOpen(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	c, err := syscall.Dup(int(a.lock.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(c)
	a.Close()
	b, err := Open(dir)
	if err != nil {
		t.Fatalf("open after close: %v", err)
	}
	b.Close()
}

func TestNoTempFilesLeft(t *testing.T) {
	f := open(t)
	r := newReq(t, f)
	f.Update(r.ID, func(r *Request) error { r.Title = "x"; return nil })
	f.Update(r.ID, func(r *Request) error { return errors.New("no") })
	names, _ := filepath.Glob(filepath.Join(f.dir, ".tmp-*"))
	if len(names) != 0 {
		t.Errorf("left %v", names)
	}
}

func TestFileHoldsAnotherID(t *testing.T) {
	f := open(t)
	r := newReq(t, f)
	b := mustRead(t, f.path(r.ID))
	other := "r-20261209-0042"
	os.WriteFile(f.path(other), b, 0o600) // a copy that names r's id
	if _, err := f.Get(other); err == nil {
		t.Error("a file holding another id was served")
	}
}

func TestFrom(t *testing.T) {
	f := open(t)
	r := newReq(t, f)
	var wrong *WrongStateError
	if _, err := f.Transition(r.ID, Working, From(Review, nil)); !errors.As(err, &wrong) {
		t.Errorf("From(review) on a queued request: %v", err)
	}
	if got, err := f.Transition(r.ID, Working, From(Queued, nil)); err != nil || got.State != Working {
		t.Errorf("From(queued): %v %+v", err, got)
	}
}

func TestApprovedNeedsADecision(t *testing.T) {
	f := open(t)
	r := newReq(t, f)
	for _, s := range []State{Working, Gating, Review} {
		if _, err := f.Transition(r.ID, s, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Transition(r.ID, Approved, nil); !errors.Is(err, ErrNoApproval) {
		t.Errorf("approved with no decision: %v", err)
	}
	reject := func(r *Request) error { r.Decision = &Decision{Kind: Reject}; return nil }
	if _, err := f.Transition(r.ID, Approved, reject); !errors.Is(err, ErrNoApproval) {
		t.Errorf("approved with a reject decision: %v", err)
	}
	if _, err := f.Update(r.ID, func(r *Request) error { r.Decision = &Decision{Kind: Approve}; return nil }); !errors.Is(err, ErrDecisionChange) {
		t.Errorf("Update set a decision: %v", err)
	}
	if got, _ := f.Get(r.ID); got.State != Review || got.Decision != nil {
		t.Errorf("saved anyway: %+v", got)
	}
}

func TestSymlinkedFilesRefused(t *testing.T) {
	f := open(t)
	outside := filepath.Join(t.TempDir(), "outside.json")
	id := "r-20261209-0001"
	os.WriteFile(outside, mustJSON(t, Request{ID: id, State: Queued}), 0o600)
	if err := os.Symlink(outside, f.path(id)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Get(id); err == nil {
		t.Error("a symlinked request file was read")
	}
	if _, err := f.Update(id, func(*Request) error { return nil }); err == nil {
		t.Error("a symlinked request file was updated")
	}
	if b := mustRead(t, outside); strings.Contains(string(b), "updated_at\":\"20") && !strings.Contains(string(b), "0001-01-01") {
		t.Errorf("the outside file changed: %s", b)
	}

	dir := t.TempDir()
	os.Symlink(outside, filepath.Join(dir, ".lock"))
	if _, err := Open(dir); err == nil {
		t.Error("opened with a symlinked lock file")
	}
}

func TestConcurrentCreateNew(t *testing.T) {
	f := open(t)
	var wg sync.WaitGroup
	ids := make([]string, 20)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r, err := f.CreateNew(Request{State: Queued, Title: "x"})
			if err != nil {
				t.Error(err)
			}
			ids[i] = r.ID
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, id := range ids {
		if !ValidID(id) || seen[id] {
			t.Errorf("id %q bad or repeated", id)
		}
		seen[id] = true
	}
	// Two Creates of one id: exactly one wins, the other gets ErrExists.
	id, _ := f.NewID()
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) { defer wg.Done(); errs[i] = f.Create(Request{ID: id, State: Queued}) }(i)
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !(errors.Is(errs[0], ErrExists) || errors.Is(errs[1], ErrExists)) {
		t.Errorf("two creates: %v", errs)
	}
}

func TestOpenSweepsTempFiles(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".tmp-r-20261209-0001-123"), []byte("x"), 0o600)
	f, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if names, _ := filepath.Glob(filepath.Join(dir, ".tmp-*")); len(names) != 0 {
		t.Errorf("left %v", names)
	}
}

func TestOpenState(t *testing.T) {
	state := t.TempDir()
	f, err := OpenState(state)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.dir != filepath.Join(state, "requests") {
		t.Errorf("dir %s", f.dir)
	}
}
