// Package unitread reads a running unit's own controller for a person's
// agent: its tags, alarms and running program. It calls
// the unit's loopback port itself, never the unit's listener.
//
// It is not a proxy. The paths below are all it can ask for, each is a GET,
// and a query is built here from typed arguments. A call ends after Timeout,
// at most MaxBody of an answer is read, and no redirect is followed.
//
// What it returns is the controller's, unchanged: names, texts and source
// that others wrote. The caller cleans them. An error is Cuttle's own
// sentence: the controller's is never passed on.
package unitread

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
)

// The allowlist.
const (
	pathState   = "/api/state"
	pathMeta    = "/api/meta"
	pathProgram = "/api/program"
	pathAlarms  = "/api/alarms"
	pathJournal = "/api/alarms/journal"
)

const (
	Timeout = 3 * time.Second
	MaxBody = 4 << 20
	// MaxPatterns is the controller's own limit on tag patterns.
	MaxPatterns = 40
)

// Reader reads units. Port is the loopback port of a running unit, 0 for
// one that isn't running or doesn't exist.
type Reader struct {
	Port func(unit string) int

	timeout time.Duration // tests only; 0 is Timeout
}

// State is GET /api/state?tags=. Forces is the whole force table: the
// controller doesn't narrow it by the patterns.
type State struct {
	TS      int64             `json:"ts"`
	Tags    map[string]any    `json:"tags"`
	Quality map[string]string `json:"quality"`
	Forces  map[string]any    `json:"forces"`
	// Stuck is the tasks that aren't scanning. A controller too old to say
	// gives none.
	Stuck []StuckTask `json:"-"`
	// StuckUnread: the list was of another shape, so Stuck says nothing.
	StuckUnread bool `json:"-"`
	// Narrowed: the controller matched the patterns, not Cuttle.
	Narrowed bool `json:"-"`
}

// UnmarshalJSON takes the stuck tasks apart from the rest, so that a list of
// another shape costs no value.
func (s *State) UnmarshalJSON(b []byte) error {
	type plain State
	in := struct {
		*plain
		Stuck json.RawMessage `json:"stuck"`
	}{plain: (*plain)(s)}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber() // as get does: this decoder is a new one
	if err := d.Decode(&in); err != nil {
		return err
	}
	if len(in.Stuck) > 0 && json.Unmarshal(in.Stuck, &s.Stuck) != nil {
		s.Stuck, s.StuckUnread = nil, true
	}
	return nil
}

// Meta is GET /api/meta: each tag's type and description. Quality is true
// when the controller can say a value isn't to be trusted.
type Meta struct {
	Tags    map[string]TagMeta `json:"tags"`
	Quality bool               `json:"quality"`
}

type TagMeta struct {
	Desc string `json:"desc"`
	Unit string `json:"unit"`
	TypeInfo
}

// TypeInfo is a declared type: of a struct its members, of an array its
// elements.
type TypeInfo struct {
	Type    string               `json:"type"`
	Members map[string]*TypeInfo `json:"members"`
	Elem    *TypeInfo            `json:"elem"`
}

// Program is GET /api/program?task=. Dirty is true when the running source
// was edited online: it is then not what the unit started with.
type Program struct {
	Task     string    `json:"task"`
	POU      string    `json:"pou"`
	Source   string    `json:"source"`
	Language string    `json:"language"`
	Dirty    bool      `json:"dirty"`
	Programs []TaskPOU `json:"programs"`
}

type TaskPOU struct {
	Task string `json:"task"`
	POU  string `json:"pou"`
}

// Alarms is GET /api/alarms: every alarm that is active, waits for an
// acknowledgement or is shelved.
type Alarms struct {
	Summary struct {
		Active     int `json:"active"`
		Unacked    int `json:"unacked"`
		Shelved    int `json:"shelved"`
		Suppressed int `json:"suppressed"`
	} `json:"summary"`
	Alarms []Alarm `json:"alarms"`
}

type Alarm struct {
	ID           string `json:"id"`
	Tag          string `json:"tag"`
	Name         string `json:"name"`
	Priority     string `json:"priority"`
	Site         string `json:"site"`
	Area         string `json:"area"`
	Equipment    string `json:"equipment"`
	Notes        string `json:"notes"`
	State        string `json:"state"`
	Cond         bool   `json:"cond"`
	ActiveMs     int64  `json:"activeMs"`
	RTNMs        int64  `json:"rtnMs"`
	AckMs        int64  `json:"ackMs"`
	ShelfUntilMs int64  `json:"shelfUntilMs"`
	AckBy        string `json:"ackBy"`
	ShelfBy      string `json:"shelfBy"`
	Count        int    `json:"count"`
}

// Journal is GET /api/alarms/journal: the newest events of a time range.
// Truncated says the range holds more.
type Journal struct {
	Events    []Event `json:"events"`
	Truncated bool    `json:"truncated"`
}

type Event struct {
	TS       int64  `json:"ts"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	Priority string `json:"priority"`
	Site     string `json:"site"`
	State    string `json:"state"`
	By       string `json:"by"`
}

func invalid(format string, a ...any) error {
	return &api.Error{Code: api.CodeValidation, Message: fmt.Sprintf(format, a...)}
}

func notFound(msg string) error { return &api.Error{Code: api.CodeNotFound, Message: msg} }

// State reads the tags that match patterns: globs, where * also spans dots and
// slashes.
// With none, or only blank ones, the controller would answer every tag, so
// that is refused, and so is a comma, which would make two of one.
func (r *Reader) State(ctx context.Context, unit string, patterns []string) (State, error) {
	if len(patterns) == 0 || len(patterns) > MaxPatterns {
		return State{}, invalid("give 1 to %d tag patterns", MaxPatterns)
	}
	for _, p := range patterns {
		if strings.TrimSpace(p) == "" || strings.Contains(p, ",") {
			return State{}, invalid("a tag pattern can't be blank or hold a comma")
		}
	}
	for _, p := range patterns {
		if _, err := path.Match(flat(strings.TrimSpace(p)), ""); err != nil {
			return State{}, invalid("the unit refused a tag pattern")
		}
	}
	// The controller's * and ? don't span a "/", so the tags are read whole
	// and matched here.
	out, err := r.Whole(ctx, unit)
	if e := (*api.Error)(nil); errors.As(err, &e) && e.Code == api.CodeTooLarge {
		// Too much to take at once: the controller narrows it, and a name
		// with a "/" is then matched only as the controller does.
		out = State{Narrowed: true}
		err = r.get(ctx, unit, pathState, url.Values{"tags": {strings.Join(patterns, ",")}}, &out, map[int]error{
			http.StatusBadRequest: invalid("the unit refused a tag pattern"),
		})
		return out, err
	}
	if err != nil {
		return State{}, err
	}
	for n := range out.Tags {
		if !matchAny(patterns, n) {
			delete(out.Tags, n)
		}
	}
	// What is wrong inside a tag goes with it. The forces stay whole, as the
	// controller sends them.
	for n := range out.Quality {
		if !Matches(patterns, n) {
			delete(out.Quality, n)
		}
	}
	return out, nil
}

// Matches reports whether a pattern matches name or the tag it is part of.
func Matches(patterns []string, name string) bool {
	return matchAny(patterns, name) || matchAny(patterns, Root(name))
}

func matchAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(flat(strings.TrimSpace(p)), flat(name)); ok {
			return true
		}
	}
	return false
}

// flat takes from a "/" what path.Match makes of it: a * then spans it.
func flat(s string) string { return strings.ReplaceAll(s, "/", "\x00") }

// Whole reads every tag. It asks without patterns: the controller's * and ?
// leave out a name that holds a "/".
func (r *Reader) Whole(ctx context.Context, unit string) (State, error) {
	var out State
	err := r.get(ctx, unit, pathState, nil, &out, nil)
	return out, err
}

// Meta reads what the unit's tags are.
func (r *Reader) Meta(ctx context.Context, unit string) (Meta, error) {
	var out Meta
	err := r.get(ctx, unit, pathMeta, nil, &out, nil)
	return out, err
}

// Program reads the source a task runs now; "" is the main task.
func (r *Reader) Program(ctx context.Context, unit, task string) (Program, error) {
	q := url.Values{}
	if task != "" {
		q.Set("task", task)
	}
	var out Program
	err := r.get(ctx, unit, pathProgram, q, &out, map[int]error{
		http.StatusNotFound: notFound("the unit has no such task"),
	})
	return out, err
}

var noAlarms = map[int]error{http.StatusNotFound: notFound("the unit has no alarms set up")}

// Alarms reads the alarms that stand now.
func (r *Reader) Alarms(ctx context.Context, unit string) (Alarms, error) {
	var out Alarms
	err := r.get(ctx, unit, pathAlarms, nil, &out, noAlarms)
	return out, err
}

// Journal reads the newest limit alarm events from from to to.
func (r *Reader) Journal(ctx context.Context, unit string, from, to time.Time, limit int) (Journal, error) {
	if limit < 1 {
		return Journal{}, invalid("limit must be positive") // 0 is the controller's 1000
	}
	var out Journal
	err := r.get(ctx, unit, pathJournal, url.Values{
		"from":  {strconv.FormatInt(from.UnixMilli(), 10)},
		"to":    {strconv.FormatInt(to.UnixMilli(), 10)},
		"limit": {strconv.Itoa(limit)},
	}, &out, noAlarms)
	return out, err
}

// client follows no redirect and uses no proxy.
var client = &http.Client{
	Transport:     &http.Transport{Proxy: nil, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// get asks unit for one of the paths above. refused is what a status means
// on that path, where it means anything.
func (r *Reader) get(ctx context.Context, unit, path string, q url.Values, out any, refused map[int]error) error {
	port := r.Port(unit)
	if port == 0 {
		return notFound("no such unit is running")
	}
	timeout := r.timeout
	if timeout == 0 {
		timeout = Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	u := url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port), Path: path, RawQuery: q.Encode()}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return unread(ctx, err)
	}
	defer resp.Body.Close()
	switch e := refused[resp.StatusCode]; {
	case resp.StatusCode == http.StatusOK:
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return &api.Error{Code: api.CodeForbidden, Message: "the unit asks for a sign-in, and Cuttle has none for it yet"}
	case e != nil:
		return e
	default:
		return fmt.Errorf("unitread: %s %s: status %d", unit, path, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return unread(ctx, err)
	}
	if len(b) > MaxBody {
		return &api.Error{Code: api.CodeTooLarge, Message: "the unit's answer is over 4 MiB: ask for less"}
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber() // a 64-bit integer stays what it is
	if err := d.Decode(out); err != nil {
		// Not err itself: it can quote the answer, and this is logged.
		at := d.InputOffset()
		if x := (*json.UnmarshalTypeError)(nil); errors.As(err, &x) {
			at = x.Offset
		}
		return fmt.Errorf("unitread: %s %s: not the JSON expected, at byte %d", unit, path, at)
	}
	return nil
}

// unread is a call that got no whole answer.
func unread(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &api.Error{Code: api.CodeWrongState, Message: "the unit didn't answer in time"}
	}
	return &api.Error{Code: api.CodeWrongState, Message: "the unit can't be reached"}
}
