package unitread

import (
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
)

// unit is a fake controller. Any method or path off the allowlist fails the
// test.
type unit struct {
	*Reader
	mu     sync.Mutex
	last   *http.Request
	calls  int
	answer http.HandlerFunc // nil: {}
}

// does sets what the unit answers, and forgets the calls so far.
func (u *unit) does(h http.HandlerFunc) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.answer, u.calls = h, 0
}

func (u *unit) asked() (*http.Request, int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.last, u.calls
}

func fakeUnit(t *testing.T) *unit {
	t.Helper()
	u := &unit{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !slices.Contains([]string{"/api/state", "/api/meta", "/api/program", "/api/alarms", "/api/alarms/journal"}, r.URL.Path) {
			t.Errorf("the unit was asked %s %s", r.Method, r.URL.Path)
		}
		for _, h := range []string{"Authorization", "Cookie", "X-Nautilus-Token"} {
			if r.Header.Get(h) != "" {
				t.Errorf("%s went to the unit", h)
			}
		}
		u.mu.Lock()
		u.last, u.calls = r, u.calls+1
		answer := u.answer
		u.mu.Unlock()
		if answer != nil {
			answer(w, r)
			return
		}
		w.Write([]byte("{}"))
	}))
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	u.Reader = &Reader{Port: func(name string) int {
		if name == "lift" {
			return port
		}
		return 0
	}}
	return u
}

// all calls every read.
func (u *unit) all(t *testing.T, unit string) map[string]error {
	ctx, out := t.Context(), map[string]error{}
	_, out["state"] = u.State(ctx, unit, []string{"P*"})
	_, out["meta"] = u.Meta(ctx, unit)
	_, out["program"] = u.Program(ctx, unit, "fast")
	_, out["alarms"] = u.Alarms(ctx, unit)
	_, out["journal"] = u.Journal(ctx, unit, time.UnixMilli(1000), time.UnixMilli(2000), 5)
	return out
}

func code(err error) string {
	var e *api.Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err != nil {
		return "other"
	}
	return ""
}

func TestQueries(t *testing.T) {
	u := fakeUnit(t)
	ctx := t.Context()
	for want, call := range map[string]func() error{
		"/api/state":   func() error { _, err := u.State(ctx, "lift", []string{"P*", "T1.Level"}); return err },
		"/api/meta":    func() error { _, err := u.Meta(ctx, "lift"); return err },
		"/api/program": func() error { _, err := u.Program(ctx, "lift", ""); return err },
		// A task is a value, whatever it holds.
		"/api/program?task=a&pou=b#c/../..": func() error { _, err := u.Program(ctx, "lift", "a&pou=b#c/../.."); return err },
		"/api/alarms":                       func() error { _, err := u.Alarms(ctx, "lift"); return err },
		"/api/alarms/journal?from=1000&limit=5&to=2000": func() error {
			_, err := u.Journal(ctx, "lift", time.UnixMilli(1000), time.UnixMilli(2000), 5)
			return err
		},
	} {
		if err := call(); err != nil {
			t.Errorf("%s: %v", want, err)
			continue
		}
		path, query, _ := strings.Cut(want, "?")
		wantQ := url.Values{}
		if strings.HasPrefix(query, "task=") {
			wantQ.Set("task", strings.TrimPrefix(query, "task="))
		} else if query != "" {
			wantQ, _ = url.ParseQuery(query)
		}
		if last, _ := u.asked(); last.URL.Path != path || last.URL.Query().Encode() != wantQ.Encode() {
			t.Errorf("asked %s, want %s", last.URL, want)
		}
	}
}

func TestRefusedBeforeTheUnit(t *testing.T) {
	u := fakeUnit(t)
	for name, p := range map[string][]string{
		"none": nil, "blank": {"P*", "  "}, "empty": {""}, "a comma": {","}, "two in one": {"P*,*"}, "a bad glob": {"P*", "x[a"}, "an escape of a trimmed blank": {`P*\ `}, "too many": slices.Repeat([]string{"P*"}, MaxPatterns+1),
	} {
		if _, err := u.State(t.Context(), "lift", p); code(err) != api.CodeValidation {
			t.Errorf("patterns, %s: %v", name, err)
		}
	}
	if _, err := u.Journal(t.Context(), "lift", time.UnixMilli(1), time.UnixMilli(2), 0); code(err) != api.CodeValidation {
		t.Errorf("limit 0: %v", err)
	}
	for name, err := range u.all(t, "gone") {
		if code(err) != api.CodeNotFound {
			t.Errorf("%s of a unit that isn't running: %v", name, err)
		}
	}
	if _, n := u.asked(); n != 0 {
		t.Errorf("%d calls reached the unit", n)
	}
	_, err := u.State(t.Context(), "lift", slices.Repeat([]string{"P*"}, MaxPatterns))
	if _, n := u.asked(); err != nil || n != 1 {
		t.Errorf("the control: %d calls, %v", n, err)
	}
}

// What the unit says with an error never comes through: it may quote names
// and words of others.
func TestUnitErrors(t *testing.T) {
	u := fakeUnit(t)
	for status, want := range map[int]map[string]string{
		400: {},
		401: {"state": api.CodeForbidden, "meta": api.CodeForbidden, "program": api.CodeForbidden, "alarms": api.CodeForbidden, "journal": api.CodeForbidden},
		403: {"state": api.CodeForbidden, "meta": api.CodeForbidden, "program": api.CodeForbidden, "alarms": api.CodeForbidden, "journal": api.CodeForbidden},
		404: {"program": api.CodeNotFound, "alarms": api.CodeNotFound, "journal": api.CodeNotFound},
		500: {},
	} {
		u.does(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "EVIL words", status) })
		for name, err := range u.all(t, "lift") {
			w := want[name]
			if w == "" {
				w = "other"
			}
			if code(err) != w || strings.Contains(err.Error(), "EVIL") {
				t.Errorf("%s, status %d: %v, want %s", name, status, err, w)
			}
		}
	}
}

func TestNoRedirect(t *testing.T) {
	var hit atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hit.Add(1); w.Write([]byte("{}")) }))
	defer other.Close()
	u := fakeUnit(t)
	for _, to := range []string{other.URL + "/api/state", "/api/meta"} {
		u.does(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, http.StatusFound) })
		for name, err := range u.all(t, "lift") {
			if err == nil {
				t.Errorf("%s followed a redirect to %s", name, to)
			}
		}
		if _, n := u.asked(); hit.Load() != 0 || n != 5 {
			t.Errorf("to %s: %d calls elsewhere, %d to the unit", to, hit.Load(), n)
		}
	}
}

func TestBodyCap(t *testing.T) {
	u := fakeUnit(t)
	body := func(n int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(`{"x":"` + strings.Repeat("a", n-8) + `"}`))
		}
	}
	u.does(body(MaxBody))
	for name, err := range u.all(t, "lift") {
		if err != nil {
			t.Errorf("%s at the cap: %v", name, err)
		}
	}
	u.does(body(MaxBody + 1))
	for name, err := range u.all(t, "lift") {
		if code(err) != api.CodeTooLarge {
			t.Errorf("%s over the cap: %v", name, err)
		}
	}
}

func TestTimeout(t *testing.T) {
	if Timeout != 3*time.Second {
		t.Errorf("Timeout is %s", Timeout)
	}
	u := fakeUnit(t)
	u.timeout = 50 * time.Millisecond
	done := make(chan struct{})
	defer close(done)
	for name, stall := range map[string]http.HandlerFunc{
		"no answer": func(w http.ResponseWriter, r *http.Request) { <-done },
		"half an answer": func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte(`{"tags":`))
			w.(http.Flusher).Flush()
			<-done
		},
	} {
		u.does(stall)
		for read, err := range u.all(t, "lift") {
			if code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "in time") {
				t.Errorf("%s, %s: %v", name, read, err)
			}
		}
	}
}

func TestNumbersStay(t *testing.T) {
	u := fakeUnit(t)
	u.does(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"tags":{"N":9007199254740993}}`)) })
	s, err := u.State(t.Context(), "lift", []string{"N"})
	if err != nil || s.Tags["N"].(interface{ String() string }).String() != "9007199254740993" {
		t.Errorf("%v %v", s.Tags, err)
	}
}

// An answer of another shape: the error is logged, so it quotes none of it.
func TestABadAnswerIsNotQuoted(t *testing.T) {
	for _, body := range []string{`{"alarms":[{"activeMs":4242.5}]}`, `{"alarms":["SECRET"]}`, `SECRET`, `{"alarms":[{"activeMs":"SECRET"}]}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) }))
		r := &Reader{Port: func(string) int { return srv.Listener.Addr().(*net.TCPAddr).Port }}
		_, err := r.Alarms(t.Context(), "lift")
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), "not the JSON expected, at byte") || strings.Contains(err.Error(), "4242") || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "'S'") {
			t.Errorf("%s: %v", body, err)
		}
	}
}

// The tags are matched here: * spans a "/" as it does a dot, a quality goes
// with the tag it is inside, and the forces stay whole.
func TestStateMatchesPatternsItself(t *testing.T) {
	u := fakeUnit(t)
	u.does(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"tags":{"Area/Level":1,"Area/Flow":2,"Pump":{"Speed":3},"Other":4},
			"quality":{"Area/Level":"bad","Pump.Speed":"stale","Other":"bad"},
			"forces":{"Other":4},"stuck":[{"task":"slow"}]}`))
	})
	for _, c := range []struct {
		patterns      []string
		tags, quality []string
	}{
		{[]string{"*"}, []string{"Area/Flow", "Area/Level", "Other", "Pump"}, []string{"Area/Level", "Other", "Pump.Speed"}},
		{[]string{"Area*"}, []string{"Area/Flow", "Area/Level"}, []string{"Area/Level"}},
		{[]string{" Area/L* ", "Pump"}, []string{"Area/Level", "Pump"}, []string{"Area/Level", "Pump.Speed"}},
		{[]string{"Area?Flow"}, []string{"Area/Flow"}, nil},
		{[]string{"Level"}, nil, nil},
	} {
		s, err := u.State(t.Context(), "lift", c.patterns)
		tags, quality := slices.Sorted(maps.Keys(s.Tags)), slices.Sorted(maps.Keys(s.Quality))
		if err != nil || !slices.Equal(tags, c.tags) || !slices.Equal(quality, c.quality) || len(s.Forces) != 1 || len(s.Stuck) != 1 {
			t.Errorf("%q: %v %v %+v, %v", c.patterns, tags, quality, s, err)
		}
	}
}

// A unit too big to read at once is asked to narrow it itself.
func TestStateOfABigUnitIsNarrowedByTheUnit(t *testing.T) {
	u := fakeUnit(t)
	u.does(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tags") == "" {
			w.Write([]byte(`{"tags":{"A":"` + strings.Repeat("a", MaxBody) + `"}}`))
			return
		}
		w.Write([]byte(`{"tags":{"P1":1}}`))
	})
	s, err := u.State(t.Context(), "lift", []string{"P*", "T1"})
	last, n := u.asked()
	if err != nil || len(s.Tags) != 1 || !s.Narrowed || n != 2 || last.URL.Query().Get("tags") != "P*,T1" {
		t.Errorf("%+v after %d calls, the last %s: %v", s, n, last.URL, err)
	}
	u.does(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tags") == "" {
			w.Write([]byte(`{"tags":{"A":"` + strings.Repeat("a", MaxBody) + `"}}`))
			return
		}
		http.Error(w, "EVIL words", http.StatusBadRequest)
	})
	if _, err := u.State(t.Context(), "lift", []string{"P*"}); code(err) != api.CodeValidation || strings.Contains(err.Error(), "EVIL") {
		t.Errorf("a pattern the unit refuses: %v", err)
	}
}

// A list of stuck tasks of another shape costs the list, not the read.
func TestAStuckListOfAnotherShape(t *testing.T) {
	u := fakeUnit(t)
	read := func(stuck string) map[string]State {
		u.does(func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(`{"tags":{"A":9007199254740993}` + stuck + `}`))
		})
		matched, err := u.State(t.Context(), "lift", []string{"A"})
		if err != nil {
			t.Fatalf("%s: %v", stuck, err)
		}
		whole, err := u.Whole(t.Context(), "lift")
		if err != nil {
			t.Fatalf("%s: %v", stuck, err)
		}
		return map[string]State{"State": matched, "Whole": whole}
	}
	for _, v := range []string{`"slow"`, `{"task":"slow"}`, `["slow"]`, `[{"task":"a"},{"task":"slow","sinceMs":1.5}]`, `[{"task":"slow","sinceMs":"1"}]`, `7`} {
		for name, s := range read(`,"stuck":` + v) {
			if !s.StuckUnread || len(s.Stuck) != 0 || len(s.Tags) != 1 || s.Tags["A"].(interface{ String() string }).String() != "9007199254740993" {
				t.Errorf("%s, %s: %+v", name, v, s)
			}
		}
	}
	for v, n := range map[string]int{``: 0, `,"stuck":null`: 0, `,"stuck":[]`: 0, `,"stuck":[{"task":"slow","sinceMs":5,"why":1}]`: 1} {
		for name, s := range read(v) {
			if s.StuckUnread || s.Narrowed || len(s.Stuck) != n {
				t.Errorf("%s, %s: %+v", name, v, s)
			}
		}
	}
}
