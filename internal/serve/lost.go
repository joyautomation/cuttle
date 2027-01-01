package serve

// What of a unit's saved values a new version didn't take over.
//
// naut says part of it, in its log only: a line for each value that doesn't fit any more, at the
// load, before the first scan. A name that the version doesn't have any more it drops without a
// word: that is found by holding the copy from before the start against the version's own first
// save. The result of the apply gets the names. The values stay on this machine, in a file
// beside the copies.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/yamlfile"

	"gopkg.in/yaml.v3"
)

const (
	// lostWait is how long an apply waits for all of this. naut saves 2 s after its start.
	lostWait = 5 * time.Second
	// keepLost is how many lists of values stay for a unit.
	keepLost = 20
	// maxLoadLog is how much of a log is read for the load's lines: they come first.
	maxLoadLog = 4 << 20
	// maxLog is where a log is begun anew; what it held stays as <unit>.log.1.
	maxLog = 10 << 20
	// cutLine is the first line of a log that was cut: the load's lines aren't in it any more.
	cutLine = "cuttle: this log was cut here; the newest part of what came before is in the file .log.1 beside it, if there was room"
)

// LostValue is one saved value that a version didn't take over.
type LostValue struct {
	Kind string          `json:"kind"`
	What string          `json:"what,omitempty"` // "tag", "variable" or "member": two of them can have one name
	Name string          `json:"name"`
	Was  json.RawMessage `json:"was"`
	// Started is what the version started with instead, as naut said it at the load; absent
	// when naut didn't, or cut it.
	Started json.RawMessage `json:"started,omitempty"`
	// Place is where the value is in a saved file: tags, name; locals, task, name; members,
	// instance, name. Absent for a part of a struct. Type is a member's, as the file has it.
	Place []string `json:"place,omitempty"`
	Type  string   `json:"type,omitempty"`
	// Tick stands for a new initial value over the saved one, as StaysNow gives it, and is for the
	// approval that has the unit start with it. It is made from the values, so it goes only where
	// those go.
	Tick string   `json:"-"`
	put  PutValue // for that
}

// lostFile is <n>.lost beside the copies; n is that of the copy.
type lostFile struct {
	Commit string         `json:"commit"`
	From   string         `json:"from,omitempty"` // the commit whose controller had saved the values
	Lost   *contract.Lost `json:"lost,omitempty"` // nil: all was taken over
	Values []LostValue    `json:"values,omitempty"`
	// Stays are the saved values that the version goes on with although its initial value is a
	// new one, and StayValues what is behind the names.
	Stays      *contract.Lost `json:"stays,omitempty"`
	StayValues []LostValue    `json:"stay_values,omitempty"`
	// Open: the unit showed its live values without a sign-in of its own.
	Open bool `json:"open"`
}

func (h *NautHost) lostPath(unit string, n int) string {
	return filepath.Join(h.beforeDir(unit), fmt.Sprintf("%06d.lost", n))
}

// logPath is what the unit's controller writes to stderr. It is a file and never a pipe: a
// controller lives on when Cuttle is killed, and would end at its next line.
func (h *NautHost) logPath(unit string) string {
	return filepath.Join(h.StateDir, "units", unit+".log")
}

// newLog begins the unit's log anew and keeps the one before as <unit>.log.1.
func (h *NautHost) newLog(unit string) {
	if err := os.Rename(h.logPath(unit), h.logPath(unit)+".1"); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("cuttle: %s: its log: %v", unit, err)
	}
}

// openLog opens a log to append to; nil when that can't be done, which stops no controller.
func openLog(path string) *os.File {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600)
	if err != nil {
		log.Printf("cuttle: a controller runs without a log: %v", err)
		return nil
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		log.Printf("cuttle: a controller runs without a log: %s is not a regular file", path)
		return nil
	}
	return f
}

// TrimLogs cuts the logs that are too long. A controller has its log open, so what is in it is
// copied and the file emptied; a line written in between is lost.
func (h *NautHost) TrimLogs() {
	for unit := range h.Running() {
		h.mu.Lock()
		most := int64(maxLog)
		if !h.read[unit] {
			most *= 4 // the load's lines are at its head, and nobody has read them yet
		}
		h.mu.Unlock()
		if err := trimLog(h.logPath(unit), most); err != nil {
			log.Printf("cuttle: %s: cutting its log: %v", unit, err)
		}
	}
}

func trimLog(path string, most int64) error {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= most {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// The newest part. Without room for it the log is emptied all the same.
	_, err = f.Seek(-most, io.SeekEnd)
	if err == nil {
		os.Remove(path + ".1")
		var old *os.File
		if old, err = os.OpenFile(path+".1", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
			_, err = io.CopyN(old, f, most)
			if cerr := old.Close(); err == nil {
				err = cerr
			}
		}
	}
	terr := f.Truncate(0)
	_, werr := f.WriteString(cutLine + "\n")
	return errors.Join(err, terr, werr)
}

// Lost implements reconcile.Keeper. What can't be found out is said, and the unit runs on. It is
// contract.ErrCutOff only when Cuttle ends before the answer is there.
func (h *NautHost) Lost(ctx context.Context, unit, commit string, k reconcile.Kept) (out, stays *contract.Lost, err error) {
	notCompared := &contract.Lost{Lines: []contract.UndoneLine{{Kind: contract.LostNotCompared}}}
	defer func() {
		if r := recover(); r != nil {
			log.Printf("cuttle: %s: what it didn't take over of its saved values: %v", unit, r)
			out, stays, err = notCompared, nil, nil
		}
	}()
	defer h.logRead(unit)
	if k.NotBack != "" {
		defer func() { // beside whatever else there is, and not kept in the list
			if err != nil {
				return
			}
			with := contract.Lost{}
			if c := h.newest(unit); out == nil {
				with.N, with.At = c.n, c.at
			} else {
				with = *out
			}
			with.Lines = append(slices.Clone(with.Lines), contract.UndoneLine{Kind: contract.LostNotBack})
			out = &with
		}()
	}
	if k.Unread {
		return &contract.Lost{Lines: []contract.UndoneLine{{Kind: contract.LostAll}}}, nil, nil
	}
	cs, c := h.copies(unit), h.newest(unit)
	if _, done := h.repeated.LoadOrStore(unit, true); h.Repeat && !done {
		if before := h.saidBefore(unit, c); before != nil {
			defer func() {
				if err != nil {
					return
				}
				with := contract.Lost{N: c.n, At: c.at}
				if out != nil {
					with = *out
				}
				with.Lines = append(slices.Clone(with.Lines), *before)
				out = &with
			}()
		}
	}
	note := h.noteOf(unit, c)
	if k.Untold || k.Own && note.Untold {
		defer func() { // said beside whatever else there is, and not kept in the list, which a revert goes by
			if err != nil {
				return
			}
			with := contract.Lost{N: c.n, At: c.at}
			if out != nil {
				with = *out
			}
			with.Lines = append(slices.Clone(with.Lines), contract.UndoneLine{Kind: contract.LostUntold})
			out = &with
		}()
	}
	if len(cs) == 0 {
		return nil, nil, nil
	}
	// Without a copy there is a list only when nothing that was saved was there to be copied.
	bare := c.kind == kindNoCopy && k.None && !h.startedWith(unit)
	if c.to != label(commit) || !bare && (c.kind != kindStart || !(k.Own || k.Copy == c.name)) {
		return nil, nil, nil // no copy
	}
	if f, ok := h.readLost(unit, c.n); ok && f.Commit == c.to {
		return f.Lost, f.Stays, nil // found at an earlier start
	}
	notCompared.N, notCompared.At = c.n, c.at
	copied, err := readSavedFile(filepath.Join(h.beforeDir(unit), c.name))
	if err != nil {
		return notCompared, nil, nil
	}
	none := h.savesNothing(unit)
	from := c.from
	// With k.Own, Cuttle ended before the result of its first start.
	remade := k.Remade || k.Own && !none && c.values() && note.Remade
	if remade {
		copied = nil // it was given none of it
	}
	// The list is of what the version started with, so with what was put back.
	had := copied
	copied = h.withPutBack(unit, commit, copied)
	var before savedState
	unparsed := parseSaved(copied, &before) != nil
	aside := h.untold(ctx, unit, cs)
	if remade {
		aside = &c
	}
	if aside != nil {
		put := saved(before) // what a person chose is there
		b, rerr := readSavedFile(filepath.Join(h.beforeDir(unit), aside.name))
		before = savedState{}
		if unparsed = rerr != nil || parseSaved(b, &before) != nil; !unparsed {
			if c.size > 0 && !remade {
				// What it started with is what a version in between saved: no word of a person that these are
				// to be put back, unless they were put in at this start.
				var was savedState
				parseSaved(had, &was)
				for name, v := range saved(was) {
					if same(v, put[name]) && !same(v, saved(before)[name]) {
						delete(put, name)
					}
				}
			}
			before.without(put)
		}
		from, notCompared.At = aside.from, aside.at
	}
	if !unparsed && len(flat(before)) == 0 && len(before.Subst.Entries) == 0 {
		return nil, nil, nil
	}
	wait, cancel := context.WithTimeout(ctx, lostWait)
	defer cancel()
	noStore := contract.LostNoStore
	if none && aside == nil {
		switch h.placeOf(wait, unit, c.from) {
		case savesNot:
			return nil, nil, nil // the version before took nothing over either, and its revert brings nothing back
		case savesUnknown:
			noStore = contract.LostNoStoreUnsure
		}
	}
	lastErr, state := h.retainError(wait, unit)
	known := state == stateOpen && !k.Own // after a kill this process isn't the one that loaded the copy
	var after *savedState
	if !unparsed && !none && aside == nil {
		after = h.firstSave(wait, unit)
	}
	if (after == nil || state == stateNone) && h.Ending() {
		return nil, nil, contract.ErrCutOff // the next start looks again
	}
	if after == nil && aside == nil && (!none || noStore == contract.LostNoStoreUnsure) && ctx.Err() != nil {
		return notCompared, nil, nil // not kept: a later start looks again
	}
	said := readLoad(h.logPath(unit))
	f := lostFile{Commit: c.to, From: from, Open: state == stateOpen}
	if aside != nil {
		kind := contract.LostAside
		if none {
			kind = contract.LostNoStore
		} else if remade {
			kind = contract.LostRemade
		}
		if unparsed {
			f.Lost = &contract.Lost{Lines: []contract.UndoneLine{{Kind: contract.LostSome}, {Kind: kind}}}
		} else {
			f.Lost, f.Values = allGone(before, kind)
		}
	} else if none {
		f.Lost, f.Values = allGone(before, noStore)
	} else if unparsed {
		// naut may read what Cuttle can't.
		f.Lost = notCompared
		if said.unread != "" && (!known || lastErr == said.unread) {
			f.Lost = &contract.Lost{Lines: []contract.UndoneLine{{Kind: contract.LostAll}}}
		}
	} else {
		f.Lost, f.Values = lost(before, after, said, lastErr, known, time.Now())
		if after != nil {
			f.StayValues = h.staysAfter(ctx, unit, commit, c.from, staying{before: notPutBack(had, before), after: *after, gone: f.Values})
		}
	}
	if len(f.StayValues) > 0 {
		f.Stays = &contract.Lost{N: c.n, At: c.at, Lines: stayLines(f.StayValues)}
	}
	if f.Lost != nil {
		f.Lost.N, f.Lost.At = c.n, notCompared.At
	}
	h.writeLost(unit, c, f)
	return f.Lost, f.Stays, nil
}

// writeLost writes down what the start that made c had for a result.
func (h *NautHost) writeLost(unit string, c savedCopy, f lostFile) {
	b, err := json.Marshal(f)
	if err == nil {
		err = writeSynced(h.lostPath(unit, c.n), b)
	}
	if err != nil {
		log.Printf("cuttle: %s: the old values that it didn't take over could not be kept apart: %v. They are in the copy %s", unit, err, c.name)
	}
	h.pruneLost(unit)
}

// startedWith says whether unit's run was given a file with saved values.
func (h *NautHost) startedWith(unit string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.carried[unit] != nil
}

// saidBefore is a line with what the result of the version before the start that made c said, nil for
// nothing: when the newest list is that one's. A start whose own list is there has said it already.
func (h *NautHost) saidBefore(unit string, c savedCopy) *contract.UndoneLine {
	all, _ := filepath.Glob(filepath.Join(escapeGlob(h.beforeDir(unit)), "*.lost"))
	if len(all) == 0 {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(slices.Max(all)), ".lost"))
	f, ok := h.readLost(unit, n)
	if err != nil || !ok || n >= c.n || f.Commit != c.from || f.Lost == nil {
		return nil
	}
	l := contract.UndoneLine{Kind: contract.LostBefore}
	for _, x := range f.Lost.Lines {
		switch x.Kind {
		case contract.LostType, contract.LostGone, contract.LostSubstitute:
			l.Names, l.More = append(l.Names, x.Names...), l.More+x.More
		}
	}
	return &l
}

// saidByBack: c is of a roll-back whose result said what was set aside. One to a version without a place says
// nothing of that.
func (h *NautHost) saidByBack(ctx context.Context, unit string, c savedCopy) bool {
	return (c.kind == kindFailed || h.noteOf(unit, c).Back) && h.placeOf(ctx, unit, c.to) == savesSome
}

// untold is the copy with the values that were set aside before unit's last start, cs being its copies,
// when no result says so: Cuttle ended before the one of the version that had them set aside. Nil
// else, and when the start had saved values, but for those of a version that never got a result.
func (h *NautHost) untold(ctx context.Context, unit string, cs []savedCopy) *savedCopy {
	last := cs[len(cs)-1]
	for last.size > 0 {
		// The one before can have started on nothing, and Cuttle ended before its result: its own values say
		// nothing of those from before.
		cs = cs[:len(cs)-1]
		if len(cs) == 0 || cs[len(cs)-1].to != last.from || cs[len(cs)-1].kind != kindStart {
			return nil
		}
		last = cs[len(cs)-1]
		if h.saidByBack(ctx, unit, last) {
			return nil
		}
		if _, err := os.Lstat(h.lostPath(unit, last.n)); err == nil {
			return nil
		}
	}
	for i, c := range slices.Backward(cs[:len(cs)-1]) {
		if _, err := os.Lstat(h.lostPath(unit, c.n)); err == nil {
			return nil // also a later one: that start's result had it
		}
		if h.saidByBack(ctx, unit, c) {
			return nil
		}
		if c.values() {
			return &cs[i]
		}
	}
	return nil
}

// without takes out of s what is in put, by the names of saved.
func (s *savedState) without(put map[string]json.RawMessage) {
	for n := range s.Tags {
		if put["tag "+n] != nil {
			delete(s.Tags, n)
		}
	}
	for inst, m := range s.Members {
		for n := range m {
			if put["member "+memberName(inst, n)] != nil {
				delete(m, n)
			}
		}
	}
	for task, m := range s.Locals {
		for n := range m {
			if put["variable "+task+"."+n] != nil {
				delete(m, n)
			}
		}
	}
}

// notPutBack is now, what a version started with, without the values that a person had put back
// into had: that these aren't the new initial values is their word.
func notPutBack(had []byte, now savedState) savedState {
	var was savedState
	if parseSaved(had, &was) != nil {
		return savedState{}
	}
	old := saved(was)
	out := savedState{Tags: map[string]json.RawMessage{}, Members: map[string]map[string]json.RawMessage{}, ParamBases: now.ParamBases}
	for n, v := range now.Tags {
		if same(old["tag "+n], v) {
			out.Tags[n] = v
		}
	}
	for inst, m := range now.Members {
		out.Members[inst] = map[string]json.RawMessage{}
		for n, v := range m {
			if _, value := savedMember(v); same(old["member "+memberName(inst, n)], value) {
				out.Members[inst][n] = v
			}
		}
	}
	return out
}

// allGone is the list for a version that saves nothing, and so loads nothing: every value is
// gone, and no log says so. noStore is the kind of its last line.
func allGone(before savedState, noStore string) (*contract.Lost, []LostValue) {
	var said loadSaid
	for _, s := range before.Subst.Entries {
		said.subs = append(said.subs, fmt.Sprintf("%d %s", s.ID, s.Name))
	}
	l, vs := lost(before, &savedState{}, said, "", true, time.Now())
	if l == nil {
		l = &contract.Lost{}
	}
	l.Lines = append(l.Lines, contract.UndoneLine{Kind: noStore})
	return l, vs
}

// savesNothing: the version that runs doesn't load what Cuttle keeps, nor save there. False when
// its manifest can't be read.
func (h *NautHost) savesNothing(unit string) bool {
	return h.runSaves(unit) == savesNot
}

// runSaves is saves of the version that unit runs, as it was before the start: what the unit does to its
// manifest since then changes nothing. Unknown when it doesn't run.
func (h *NautHost) runSaves(unit string) savesAnswer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.places[unit]
}

// Whether a version of a unit loads its saved values from the file that Cuttle takes from one run to
// the next, and saves them there.
type savesAnswer int

const (
	savesUnknown savesAnswer = iota // its manifest can't be read
	savesNot                        // it has no retain:, or one that names another file
	savesSome
)

// saves reads the manifest in dir, a unit's folder. Of a unit that runs, runSaves has the answer.
func saves(dir string) savesAnswer {
	b, err := readRun(dir, "nautilus.yaml", maxRegular)
	if err != nil {
		return savesUnknown
	}
	var m map[string]yaml.Node
	if yamlfile.Unmarshal(b, &m) != nil || len(m) == 0 {
		return savesUnknown
	}
	r, ok := m["retain"]
	if !ok || r.Tag == "!!null" || r.Alias != nil && r.Alias.Tag == "!!null" {
		return savesNot
	}
	var at struct {
		File string `yaml:"file"`
	}
	if r.Decode(&at) != nil {
		return savesUnknown
	}
	if at.File != "" && path.Clean(at.File) != retainFile {
		return savesNot
	}
	return savesSome
}

// savedBefore is whether the version that ran before saved; from is its commit, as the copy's
// name has it. The repo says it: the lists of earlier starts are pruned, and an older Cuttle
// made none.
func (h *NautHost) savedBefore(ctx context.Context, unit, from string) savesAnswer {
	if from == label("") {
		return savesUnknown
	}
	dir, err := h.export(ctx, from)
	if err != nil {
		log.Printf("cuttle: %s: whether the version before saved its values: %v", unit, err)
		return savesUnknown
	}
	defer os.RemoveAll(dir)
	return saves(filepath.Join(dir, "units", unit))
}

// logRead notes that the lines of unit's load aren't needed any more.
func (h *NautHost) logRead(unit string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.init()
	h.read[unit] = true
}

func (h *NautHost) readLost(unit string, n int) (f lostFile, ok bool) {
	b, err := readSavedFile(h.lostPath(unit, n))
	return f, err == nil && json.Unmarshal(b, &f) == nil
}

func (h *NautHost) pruneLost(unit string) {
	all, _ := filepath.Glob(filepath.Join(escapeGlob(h.beforeDir(unit)), "*.lost"))
	slices.Sort(all)
	for _, p := range all[:max(0, len(all)-keepLost)] {
		os.Remove(p)
	}
}

func escapeGlob(s string) string {
	return regexp.MustCompile(`[*?\[\\]`).ReplaceAllString(s, `\$0`)
}

// Why LostValues gives none.
const (
	LostSignIn = "sign-in" // the unit asks for a sign-in of its own before it shows values
	LostNoWord = "no-word" // it can't be asked whether it does
)

// LostValues are the values behind the names in l, which unit's start on commit gave, and behind
// those that stayed at the same start: none
// when they aren't kept any more. Nobody gets here what the unit itself wouldn't show them:
// why says so then.
func (h *NautHost) LostValues(ctx context.Context, unit, commit string, l contract.Lost) (vs []LostValue, why string) {
	f, found := h.readLost(unit, l.N)
	of := f.Lost
	if of == nil {
		of = f.Stays
	}
	if !found || f.Commit != label(commit) || of == nil || !of.At.Equal(l.At) {
		return nil, ""
	}
	for _, v := range f.StayValues {
		if v.Kind == contract.StaysOther {
			v.Was, v.Started = nil, nil // only the name is known; the file has a null for it
		}
		f.Values = append(f.Values, v)
	}
	if h.Port(unit) == 0 {
		if !f.Open {
			return nil, LostNoWord
		}
		return f.Values, ""
	}
	switch _, state := h.retainError(ctx, unit); state {
	case stateOpen:
		return f.Values, ""
	case stateSignIn:
		return nil, LostSignIn
	}
	return nil, LostNoWord
}

// How a unit answers someone who asks for its live values without a sign-in.
type stateAnswer int

const (
	stateNone stateAnswer = iota // not at all, or with trouble
	stateOpen
	stateSignIn
)

// retainError is the last trouble that naut had with the saved values, "" for none, and how the
// unit answered.
func (h *NautHost) retainError(ctx context.Context, unit string) (string, stateAnswer) {
	h.mu.Lock()
	h.init()
	client := h.Client
	h.mu.Unlock()
	port := h.Port(unit)
	if port == 0 {
		return "", stateNone
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/state?tags=__none", port), nil)
	if err != nil {
		return "", stateNone
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", stateNone
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", stateSignIn
	default:
		return "", stateNone
	}
	var s struct {
		Scan struct {
			LastRetainError string `json:"lastRetainError"`
		} `json:"scan"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&s) != nil {
		return "", stateNone
	}
	return s.Scan.LastRetainError, stateOpen
}

// firstSave is what the unit's run saved first, nil when it hasn't by ctx's end.
func (h *NautHost) firstSave(ctx context.Context, unit string) *savedState {
	h.mu.Lock()
	root, carried := h.roots[unit], h.carried[unit]
	h.mu.Unlock()
	path := filepath.Join(root, retainFile)
	for root != "" && !h.Ending() {
		if fi, err := os.Lstat(path); err == nil && (carried == nil || !os.SameFile(fi, carried) || !fi.ModTime().Equal(carried.ModTime())) {
			var s savedState
			if b, err := readRun(root, retainFile, MaxSaved); err == nil && len(b) > 0 && parseSaved(b, &s) == nil {
				return &s
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

// loadLine is one value that naut's log says it didn't restore.
type loadLine struct {
	what, task, name string // what: "tag", "variable" or "member"
	saved, keeps     string // JSON, cut by naut at 80 characters; "" for a member
	why              string // of a member
}

type loadSaid struct {
	lines  []loadLine
	short  bool     // naut counted more than it named
	unread string   // why naut couldn't read the saved file, "" when it could
	subs   []string // the substitutes that naut ended, as "<id> <name>"
	loaded bool     // a sim-only naut said that it started from the file given to it
	blind  bool     // there is no log, or it was cut, so the load's lines may be missing
}

// naut's own lines, whole: the standard logger's date, the message, and the attributes in
// their order. A test holds them against the pinned naut.
const (
	refusedMsg    = "runtime: a retained value does not fit its declared type and was not restored: it keeps the value it has, its initial value at a start; the values that fit were restored"
	memberMsg     = "runtime: a retained member was discarded; it starts at its initial value"
	substituteMsg = "runtime: retained substitute not restored; it ends here and the live value is back"
	unreadMsg     = "runtime: retained values could not be loaded; the tags start from their initial values"
)

// loadedLine is the whole line of a sim-only naut that took the project's saved file.
var loadedLine = regexp.MustCompile(`^sim-only: started from the project's retain\.json: \d+ tags?, \d+ instances? with retained members, \d+ tasks? with retained locals$`)

var logLine = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d (WARN|ERROR) (.*)$`)

func readLoad(path string) loadSaid {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return loadSaid{blind: true}
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return loadSaid{blind: true}
	}
	return scanLoad(f)
}

func scanLoad(r io.Reader) (s loadSaid) {
	count := map[string]int{} // by what and task: how many naut says there are
	sc := bufio.NewScanner(io.LimitReader(r, maxLoadLog))
	sc.Buffer(nil, maxLoadLog)
	for sc.Scan() {
		if sc.Text() == cutLine {
			s.blind = true
		}
		s.loaded = s.loaded || loadedLine.MatchString(sc.Text())
		m := logLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		var l loadLine
		switch {
		case m[1] == "ERROR" && strings.HasPrefix(m[2], unreadMsg+" store="):
			if a, ok := attrs(m[2][len(unreadMsg):], "store", "error"); ok {
				s.unread = a["error"]
			}
			continue
		case m[1] == "WARN" && strings.HasPrefix(m[2], substituteMsg+" "):
			if a, ok := attrs(m[2][len(substituteMsg):], "substitute", "id", "error"); ok {
				s.subs = append(s.subs, a["id"]+" "+a["substitute"])
			}
			continue
		case m[1] == "WARN" && strings.HasPrefix(m[2], memberMsg+" "):
			a, ok := attrs(m[2][len(memberMsg):], "member", "why")
			if !ok {
				continue
			}
			l = loadLine{what: "member", name: a["member"], why: a["why"]}
		case m[1] == "WARN" && strings.HasPrefix(m[2], refusedMsg+" "):
			rest := m[2][len(refusedMsg):]
			a, ok := attrs(rest, "tag", "type", "saved", "keeps", "refused", "error")
			l.what = "tag"
			if !ok {
				a, ok = attrs(rest, "variable", "task", "type", "saved", "keeps", "refused", "error")
				l.what, l.task = "variable", a["task"]
			}
			n, err := strconv.Atoi(a["refused"])
			if !ok || err != nil {
				continue
			}
			l.name, l.saved, l.keeps = a[l.what], a["saved"], a["keeps"]
			count[l.what+" "+l.task] = max(count[l.what+" "+l.task], n)
		default:
			continue
		}
		if !slices.Contains(s.lines, l) { // a controller that ended early loads the same again
			s.lines = append(s.lines, l)
		}
	}
	for _, l := range s.lines {
		if l.what != "member" {
			count[l.what+" "+l.task]--
		}
	}
	for _, n := range count {
		s.short = s.short || n > 0
	}
	return s
}

// attrs reads " k=v k=v" with exactly these keys in this order. A value with a space, a quote
// or an equals sign is quoted, so no value can pass for a key.
func attrs(s string, keys ...string) (map[string]string, bool) {
	out := map[string]string{}
	for _, k := range keys {
		rest, ok := strings.CutPrefix(s, " "+k+"=")
		if !ok {
			return out, false
		}
		if strings.HasPrefix(rest, `"`) {
			q, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return out, false
			}
			out[k], _ = strconv.Unquote(q)
			s = rest[len(q):]
			continue
		}
		i := strings.IndexByte(rest, ' ')
		if i < 0 {
			i = len(rest)
		}
		out[k], s = rest[:i], rest[i:]
	}
	return out, s == ""
}

// lost holds the copy from before a start against what naut said at the load and against the
// version's first save, nil when there was none in time. Others write to the same log, so a name
// counts only if the copy has it, a line of naut's only if it gives the value that the copy has,
// and a loss without a name only if naut's own state (lastErr) has trouble with saved values.
// known is false when that state isn't to be had: then the log is all there is.
func lost(before savedState, after *savedState, said loadSaid, lastErr string, known bool, now time.Time) (*contract.Lost, []LostValue) {
	had := flat(before)
	places := savedPlaces(before)
	var has map[string]json.RawMessage
	if after != nil {
		has = saved(*after)
	}
	if known && said.unread != "" && lastErr == said.unread {
		return &contract.Lost{Lines: []contract.UndoneLine{{Kind: contract.LostAll}}}, nil
	}
	var vs []LostValue
	some := said.short || said.unread != ""
	seen := map[string]bool{}
	for _, l := range said.lines {
		key := l.what + " " + l.name
		if l.what == "variable" {
			key = l.what + " " + l.task + "." + l.name
		}
		was, ok := find(had, key)
		if !ok || l.what != "member" && clipped(was) != l.saved {
			some = some || l.saved != "null"
			continue
		}
		v := lostValue(contract.LostType, key, was)
		is, still := find(has, key)
		if still && same(is, was) {
			continue
		}
		switch {
		case has != nil && !still, has == nil && l.what == "member" && !strings.HasPrefix(l.why, "its type changed"):
			v.Kind = contract.LostGone
		case has != nil && json.Valid([]byte(l.keeps)) && same(is, json.RawMessage(l.keeps)):
			// Two witnesses: a program that changed it since may also have written the line.
			v.Started = json.RawMessage(l.keeps)
		}
		if !seen[key] {
			seen[key] = true
			vs = append(vs, v)
		}
	}
	if has != nil {
		for key, was := range had {
			if seen[key] {
				continue
			}
			is, still := has[key]
			if !still {
				vs = append(vs, lostValue(contract.LostGone, key, was))
				continue
			}
			// naut says nothing of a part that went: a variable of a block, or a block of an array.
			for name, part := range goneParts(key, was, is) {
				if !seen[name] {
					vs = append(vs, lostValue(contract.LostGone, name, part))
				}
			}
		}
		for _, s := range before.Subst.Entries {
			if !s.over(now.UnixMilli()) && slices.Contains(said.subs, fmt.Sprintf("%d %s", s.ID, s.Name)) && !slices.ContainsFunc(after.Subst.Entries, func(o savedSubstitute) bool { return o.ID == s.ID && o.Name == s.Name }) {
				vs = append(vs, LostValue{Kind: contract.LostSubstitute, Name: s.Name})
			}
		}
	}
	for i, v := range vs {
		p := places[v.What+" "+v.Name]
		vs[i].Place, vs[i].Type = p.path, p.typ
	}
	slices.SortFunc(vs, func(a, b LostValue) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	l := &contract.Lost{}
	for _, kind := range []string{contract.LostType, contract.LostGone, contract.LostSubstitute} {
		var names []string
		for _, v := range vs {
			if v.Kind == kind {
				names = append(names, v.Name)
			}
		}
		if len(names) > 0 {
			l.Lines = append(l.Lines, nameLine(kind, names))
		}
	}
	// A save that fails is noted in the same place, and says something else.
	trouble := strings.HasPrefix(lastErr, "retained ") && !strings.HasPrefix(lastErr, "retained program ")
	if trouble && len(said.lines) == 0 || some && (trouble || !known || said.unread != "" && lastErr != "") {
		l.Lines = append(l.Lines, contract.UndoneLine{Kind: contract.LostSome})
	}
	// Without the log and without anybody to ask, a value that differs may be a refused one.
	unsure := !known && said.blind && slices.ContainsFunc(slices.Collect(maps.Keys(had)), func(key string) bool {
		is, still := has[key]
		return still && !seen[key] && !same(is, had[key])
	})
	if unsure || has == nil && (len(had) > 0 || len(before.Subst.Entries) > 0) {
		l.Lines = append(l.Lines, contract.UndoneLine{Kind: contract.LostNotCompared})
	}
	if len(l.Lines) == 0 {
		return nil, nil
	}
	return l, vs
}

func lostValue(kind, key string, was json.RawMessage) LostValue {
	what, name, _ := strings.Cut(key, " ")
	return LostValue{Kind: kind, What: what, Name: name, Was: was}
}

// flat is saved without the nulls. A null is no value to lose: a REAL that was no number.
func flat(s savedState) map[string]json.RawMessage {
	out := saved(s)
	maps.DeleteFunc(out, func(_ string, v json.RawMessage) bool {
		t := bytes.TrimSpace(v)
		return len(t) == 0 || bytes.Equal(t, []byte("null"))
	})
	return out
}

// saved is everything that s saves, by what it is and its name, as naut's log says them.
func saved(s savedState) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, p := range savedPlaces(s) {
		out[k] = p.value
	}
	return out
}

// savedPlace is one saved value and where the file has it.
type savedPlace struct {
	path  []string // as LostValue.Place
	typ   string   // a member's
	value json.RawMessage
}

func savedPlaces(s savedState) map[string]savedPlace {
	out := map[string]savedPlace{}
	for n, v := range s.Tags {
		out["tag "+n] = savedPlace{path: []string{"tags", n}, value: v}
	}
	for task, m := range s.Locals {
		for n, v := range m {
			out["variable "+task+"."+n] = savedPlace{path: []string{"locals", task, n}, value: v}
		}
	}
	for inst, m := range s.Members {
		for n, v := range m {
			typ, value := savedMember(v)
			out["member "+memberName(inst, n)] = savedPlace{path: []string{"members", inst, n}, typ: typ, value: value}
		}
	}
	return out
}

func memberName(inst, n string) string {
	if strings.HasPrefix(n, "[") {
		return inst + n
	}
	return inst + "." + n
}

// savedMember takes a member's entry apart: {"type": ..., "value": ...}.
func savedMember(v json.RawMessage) (typ string, value json.RawMessage) {
	var e struct {
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	}
	if json.Unmarshal(v, &e) == nil && e.Value != nil {
		return e.Type, e.Value
	}
	return "", v
}

// find is all[key], or the part of a saved struct, block or array of blocks that key names below one.
func find(all map[string]json.RawMessage, key string) (json.RawMessage, bool) {
	if v, ok := all[key]; ok {
		return v, true
	}
	i := strings.LastIndexAny(key, ".[")
	if i < 0 {
		return nil, false
	}
	up, ok := find(all, key[:i])
	if !ok {
		return nil, false
	}
	return partOf(parts(up), strings.TrimSuffix(key[i+1:], "]"))
}

// parts are those of a saved struct or block by name, and the blocks of a saved array by subscript; nil
// for any other value.
func parts(v json.RawMessage) (m map[string]json.RawMessage) {
	if json.Unmarshal(v, &m) != nil {
		return nil
	}
	return m
}

// partOf is m[name]. For naut a part with another case in its name is the same one.
func partOf(m map[string]json.RawMessage, name string) (json.RawMessage, bool) {
	if v, ok := m[name]; ok {
		return v, true
	}
	for n, v := range m {
		if strings.EqualFold(n, name) {
			return v, true
		}
	}
	return nil, false
}

// goneParts are the parts of was, the value saved under key, that is doesn't have any more, by their names.
func goneParts(key string, was, is json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	now := parts(is)
	if now == nil {
		return out
	}
	for n, v := range parts(was) {
		name := key + "." + n
		if n != "" && n[0] >= '0' && n[0] <= '9' || strings.HasPrefix(n, "-") { // a subscript: no name begins so
			name = key + "[" + n + "]"
		}
		if x, still := partOf(now, n); still {
			maps.Copy(out, goneParts(name, v, x))
		} else if !isNull(v) {
			out[name] = v
		}
	}
	return out
}

// clipped is v as naut's log gives a saved value.
func clipped(v json.RawMessage) string {
	var x any
	if json.Unmarshal(v, &x) != nil {
		return ""
	}
	b, err := json.Marshal(x)
	if err != nil {
		return ""
	}
	if r := []rune(string(b)); len(r) > 80 {
		return string(r[:80]) + "..."
	}
	return string(b)
}
