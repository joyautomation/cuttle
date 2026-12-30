package serve

// Old values that a person chose to have back when they approved a revert (reverted.go has the
// list). They go into the unit's saved file before the revert starts from it, never into a unit
// that runs, and only where the unit still has the value that the person saw.
//
// A new initial value that a person chose over the saved one (stays.go) goes the same way, with one
// rule more: only into the version of the unit that they saw.
//
// The choice is in retain/<unit>.before/<request>.back, with the values, and nowhere else. It holds
// for one approval, by its time: a file that is left over can't pass for another one's.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// PutValue is one value to put back, or with Set a new initial value to start with: Was is that then.
type PutValue struct {
	Set   bool            `json:"set,omitempty"`
	Name  string          `json:"name"`
	Place []string        `json:"place"` // as LostValue.Place
	Type  string          `json:"type,omitempty"`
	Was   json.RawMessage `json:"was"`
	Seen  json.RawMessage `json:"seen,omitempty"` // what the person saw saved, absent for nothing
}

// putFile is <request>.back.
type putFile struct {
	Approved time.Time  `json:"approved"`
	Values   []PutValue `json:"values"`
	// Folder is the folderKey of the version that the values with Set are the initial ones of.
	Folder string `json:"folder,omitempty"`
	// Done is what the start did with them, once it did. Nothing is put in twice into one file; after
	// a roll-back the unit has the file from before again, and the next try starts anew.
	Done []putLine `json:"done,omitempty"`
	// In is the commit for whose start they went in, and Notes what they replaced: written before
	// the unit's file, so that no value of Cuttle's is ever in that without its note.
	In    string    `json:"in,omitempty"`
	Notes []putNote `json:"notes,omitempty"`
	// Undone: Cuttle took them out again (undoPut). Done is only for the result then: the next
	// start for the choice puts them in anew.
	Undone bool `json:"undone,omitempty"`
}

// putNote is what the unit had at Place before a value was put back there.
type putNote struct {
	Place []string                   `json:"place"`
	Had   json.RawMessage            `json:"had,omitempty"`   // the whole entry, absent for none
	About map[string]json.RawMessage `json:"about,omitempty"` // naut's notes on it, by their key in the file
}

type putLine struct {
	Kind  string   `json:"kind"`
	Set   bool     `json:"set,omitempty"` // as PutValue.Set
	Names []string `json:"names"`
}

// putUse ties a choice to the commit whose start is to follow it.
type putUse struct {
	request, commit string
	approved        time.Time
	in              bool      // this process put a value in at that start
	done            []putLine // also when the file couldn't take it
	undone          bool      // as putFile.Undone, with done
}

// ErrPutChanged: a value isn't any more what the person chose by.
var ErrPutChanged = errors.New("a value that was to be put back has changed since")

// putValue is v for a put-back, the zero value when it can't be put back: its place isn't known, or
// it is only a part of a struct. seen is what is saved now.
func putValue(v LostValue, seen json.RawMessage) PutValue {
	place := v.Place
	if len(place) == 0 && v.What == "tag" && !strings.ContainsAny(v.Name, ".[") {
		place = []string{"tags", v.Name} // a list from before Place was in it
	}
	if !validPlace(place) || place[0] == "members" && v.Type == "" || len(v.Was) == 0 {
		return PutValue{}
	}
	return PutValue{Name: v.Name, Place: place, Type: v.Type, Was: v.Was, Seen: seen}
}

func validPlace(p []string) bool {
	return len(p) == 2 && p[0] == "tags" || len(p) == 3 && (p[0] == "locals" || p[0] == "members")
}

// offer sets v's Tick and Fit.
func (v *WasLost) offer(unit string) {
	if v.put.Place == nil || v.NowWhy != "" {
		return
	}
	v.Fit = v.put.fit()
	v.Tick = digest(unit, v.Fit, string(compact(v.put.Seen)))
}

func (v PutValue) fit() string {
	return digest(append([]string{v.Type, string(compact(v.Was))}, v.Place...)...)
}

func digest(parts ...string) string {
	b, _ := json.Marshal(parts) // so that no two lists give the same bytes
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:16])
}

func (h *NautHost) putPath(unit, request string) string {
	return filepath.Join(h.beforeDir(unit), request+".back")
}

func (h *NautHost) readPut(unit, request string) (f putFile, ok bool) {
	b, err := readSavedFile(h.putPath(unit, request))
	if err != nil || json.Unmarshal(b, &f) != nil {
		return putFile{}, false
	}
	return f, !slices.ContainsFunc(f.Values, func(v PutValue) bool { return !validPlace(v.Place) }) &&
		!slices.ContainsFunc(f.Notes, func(n putNote) bool { return !validPlace(n.Place) })
}

func (h *NautHost) writePut(unit, request string, f putFile) error {
	b, err := json.Marshal(f)
	if err == nil && len(b) > MaxSaved {
		err = errTooBig // it couldn't be read again
	}
	if err == nil {
		err = writeSynced(h.putPath(unit, request), b)
	}
	return err
}

// KeepPutBack keeps those of unit's lost values whose Ticks are given, for the approval of request
// at approved, from the lists that the picks choose, and those new initial values of stays. It is
// ErrPutChanged, and nothing is kept, if one of them isn't offered now, or two are for one place.
func (h *NautHost) KeepPutBack(ctx context.Context, unit, request string, approved time.Time, picks []func([]contract.LostList) (int, error), stays Stays, ticks []string) error {
	var lost []WasLost
	for _, pick := range picks {
		l, _, err := h.LostAt(ctx, unit, pick)
		if err != nil {
			return err
		}
		lost = append(lost, l.Values...)
	}
	for _, v := range h.StaysNow(unit, stays).Values {
		lost = append(lost, WasLost{Tick: v.Tick, put: v.put})
	}
	f := putFile{Approved: approved}
	for _, t := range ticks {
		i := slices.IndexFunc(lost, func(v WasLost) bool { return v.Tick != "" && v.Tick == t })
		if i < 0 || slices.ContainsFunc(f.Values, func(v PutValue) bool { return slices.Equal(v.Place, lost[i].put.Place) }) {
			return ErrPutChanged
		}
		f.Values = append(f.Values, lost[i].put)
		if lost[i].put.Set {
			f.Folder = stays.Folder
		}
	}
	return h.plain(h.writePut(unit, request, f))
}

// LostToPut are those of unit's lost values that could be put back, as far as their form goes. One
// that is saved again as it was is among them: it can be another one when the card is opened.
func (h *NautHost) LostToPut(ctx context.Context, unit string, pick func([]contract.LostList) (int, error)) ([]PutValue, error) {
	l, _, err := h.lostAt(ctx, unit, pick, true)
	var out []PutValue
	for _, v := range l.Values {
		if v.Tick != "" {
			out = append(out, v.put)
		}
	}
	return out, err
}

// DryPutBack is saved with vs in it, for a load that says which of them the version takes, and
// what the load's answer then says of each, by its Fit: nil when it says nothing. dir is the
// version's folder of the unit: naut doesn't say which value is outside its range.
func DryPutBack(saved []byte, vs []PutValue, dir string) (b []byte, fits func(DryAnswer) map[string]contract.PutFit, err error) {
	rs, err := readRanges(dir)
	if err != nil {
		return nil, nil, err
	}
	b, lines, _, err := putBack(saved, vs, nil)
	return b, func(a DryAnswer) map[string]contract.PutFit {
		if a.Why != "" || a.Quiet || slices.ContainsFunc(a.Lines, func(l contract.UndoneLine) bool { return l.Kind != contract.LostType && l.Kind != contract.LostGone }) {
			return nil // more was refused than has a name
		}
		what := map[string]string{"tags": "tag", "locals": "variable", "members": "member"}
		out := map[string]contract.PutFit{}
		for _, v := range vs {
			in := slices.ContainsFunc(lines, func(l putLine) bool { return l.Kind == contract.PutDone && slices.Contains(l.Names, v.Name) })
			takes := in && !slices.ContainsFunc(a.Values, func(x LostValue) bool {
				rest, ok := strings.CutPrefix(x.Name, v.Name)
				return ok && x.What == what[v.Place[0]] && (rest == "" || rest[0] == '.' || rest[0] == '[') // or a part of it
			})
			fit := contract.PutFit{Takes: takes}
			if r := rs.outside(v); takes && r != nil {
				fit = contract.PutFit{Range: r}
			}
			out[v.fit()] = fit
		}
		return out
	}, err
}

// PutBacks are the choices that are kept: the request, the approval's time, and the units with
// the names. A file that can't be read has the zero time.
type PutBacks struct {
	Request  string
	Approved time.Time
	Unit     string
	Names    []string
	Inits    []string // those with Set
}

func (h *NautHost) PutBacks() (out []PutBacks) {
	in := filepath.Join(escapeGlob(filepath.Join(h.StateDir, "retain")), "*.before")
	all, _ := filepath.Glob(filepath.Join(in, "*.back"))
	half, _ := filepath.Glob(filepath.Join(in, "*.back.tmp")) // Cuttle died while it wrote one
	for _, p := range half {
		if p = strings.TrimSuffix(p, ".tmp"); !slices.Contains(all, p) {
			all = append(all, p)
		}
	}
	for _, p := range all {
		x := PutBacks{Request: strings.TrimSuffix(filepath.Base(p), ".back"), Unit: strings.TrimSuffix(filepath.Base(filepath.Dir(p)), ".before")}
		if f, ok := h.readPut(x.Unit, x.Request); ok {
			x.Approved = f.Approved
			for _, v := range f.Values {
				if v.Set {
					x.Inits = append(x.Inits, v.Name)
				} else {
					x.Names = append(x.Names, v.Name)
				}
			}
		}
		out = append(out, x)
	}
	return out
}

// DropPutBack forgets the choice for unit that request's approval came with.
func (h *NautHost) DropPutBack(unit, request string) error {
	h.mu.Lock()
	if u := h.puts[unit]; u != nil && u.request == request {
		delete(h.puts, unit)
	}
	h.mu.Unlock()
	gone := false
	for _, end := range []string{".tmp", ""} { // the half-written one has values too
		err := os.Remove(h.putPath(unit, request) + end)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return h.plain(err)
		}
		gone = gone || err == nil
	}
	if gone { // or a power cut could bring it back, with its notes
		return h.plain(syncDir(h.beforeDir(unit)))
	}
	return nil
}

// UsePutBack has the next start of unit on commit follow what was chosen at request's approval.
func (h *NautHost) UsePutBack(unit, request, commit string, approved time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if u := h.puts[unit]; u != nil && u.request == request && u.commit == commit && u.approved.Equal(approved) {
		return // it may have been followed already
	}
	if h.puts == nil {
		h.puts = map[string]*putUse{}
	}
	h.puts[unit] = &putUse{request: request, commit: commit, approved: approved}
}

// putFor is the choice that a start of unit on commit follows, if there is one.
func (h *NautHost) putFor(unit, commit string) (u putUse, f putFile, ok bool) {
	h.mu.Lock()
	p := h.puts[unit]
	if p != nil {
		u = *p
	}
	h.mu.Unlock()
	if p == nil || u.commit != commit {
		return u, f, false
	}
	f, ok = h.readPut(unit, u.request)
	if len(u.done) > 0 {
		f.Done, f.Undone = u.done, u.undone
	}
	return u, f, ok && f.Approved.Equal(u.approved)
}

// hasPutIn: this process put a value into the saved file that unit's start on commit was given.
func (h *NautHost) hasPutIn(unit, commit string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	u := h.puts[unit]
	return u != nil && u.commit == commit && u.in
}

// putIn is b, what unit has saved, with the chosen values in it, for the start on commit. The
// file is written first: whoever reads it next finds them there. own: commit wrote that file, so
// what an earlier start on it did still holds, as it does if the version wrote it that they went
// in for. udir is the version's folder of the unit: what is outside a range of its own stays out, as
// main can have moved since the card was made. barred: what is saved can't be read, or the version
// doesn't load it, so nothing goes in; else an empty b is a unit that has nothing saved. Nothing here
// stops the start. The caller holds the unit's savedLock and has made the copy from before the start.
func (h *NautHost) putIn(unit, commit, udir string, b []byte, own, barred bool) []byte {
	u, f, ok := h.putFor(unit, commit)
	if !ok {
		return b
	}
	cs := h.copies(unit)
	if from := len(cs) > 0 && cs[len(cs)-1].to == label(commit) && cs[len(cs)-1].from == label(f.In); len(f.Done) > 0 && !f.Undone && (own || from) {
		if f.In != commit && len(f.Notes) > 0 { // they are this commit's now
			f.In = commit
			if err := h.writePut(unit, u.request, f); err != nil {
				log.Printf("cuttle: %s: noting which version has the values that were chosen for it: %v", unit, h.plain(err))
			}
		}
		return b
	}
	all := func(kind string) []putLine { return linesOf(kind, f.Values) }
	in := false
	again := own && f.Undone // the version before didn't start either, so there is no new copy; the notes can undo it
	switch {
	case barred:
		f.Done = all(contract.PutFailed)
	case !again && (len(cs) == 0 || cs[len(cs)-1].kind != kindStart || cs[len(cs)-1].size == 0 && len(b) > 0 || cs[len(cs)-1].to != label(commit)):
		// Without the copy a revert that fails couldn't give the unit back what it has now.
		f.Done = all(contract.PutNoCopy)
	default:
		rs, err := readRanges(udir)
		if err != nil { // main can have brought that since the card was made: no number goes in unseen
			log.Printf("cuttle: WARNING: %s: the ranges of its tags can't be read, so no value of a tag that is a number is put in: %v", unit, h.plain(err))
			rs = &ranges{unread: true}
		}
		vs, moved := f.values(udir)
		out, lines, notes, err := putBack(b, vs, rs)
		lines = append(lines, linesOf(contract.PutMoved, moved)...)
		if err == nil && len(out) > MaxSaved {
			err = errTooBig
		}
		if in = err == nil && !bytes.Equal(out, b); in {
			g := f
			// Another value can be there from a start that Cuttle's end cut off. Its note stays. Of two
			// for one place the first counts.
			g.In, g.Notes, g.Done, g.Undone = commit, append(notes, f.Notes...), nil, false
			if err = h.writePut(unit, u.request, g); err == nil {
				f = g
				testHookStep("put noted")
				err = writeSynced(h.retainPath(unit), out)
			}
		}
		if err != nil {
			log.Printf("cuttle: WARNING: %s: the values that it was to start with are not in what it has saved: %v", unit, h.plain(err))
			f.Done, in = all(contract.PutFailed), false
			break
		}
		b, f.Done, f.In = out, lines, commit
	}
	f.Undone = false
	testHookStep("put in")
	h.mu.Lock()
	if p := h.puts[unit]; p != nil && p.request == u.request && p.commit == commit {
		p.in, p.done, p.undone = in, f.Done, false
	}
	h.mu.Unlock()
	if err := h.writePut(unit, u.request, f); err != nil {
		log.Printf("cuttle: %s: noting which of the chosen values are in what it has saved: %v", unit, h.plain(err))
	}
	return b
}

// values are f's for a start on the version in udir, the unit's folder before its saved file is in
// it. moved are the new initial values of another version: main has other files of the unit than the
// ones that were approved, or that can't be told, as when the file doesn't say which those were.
func (f putFile) values(udir string) (vs, moved []PutValue) {
	if f.Folder != "" {
		if key, err := folderKey(udir); err == nil && key == f.Folder {
			return f.Values, nil
		}
	}
	for _, v := range f.Values {
		if v.Set {
			moved = append(moved, v)
		} else {
			vs = append(vs, v)
		}
	}
	return vs, moved
}

// linesOf are the lines of kind that name vs.
func linesOf(kind string, vs []PutValue) (out []putLine) {
	for _, set := range []bool{false, true} {
		l := putLine{Kind: kind, Set: set}
		for _, v := range vs {
			if v.Set == set {
				l.Names = append(l.Names, v.Name)
			}
		}
		if len(l.Names) > 0 {
			out = append(out, l)
		}
	}
	return out
}

// undoPut is b, what unit has saved, without the values that Cuttle put in for another version than
// commit's, which starts now: each is swapped for what it replaced, if it is still exactly what
// was put in and naut has no entry of a person's on it. A roll-back that starts on the copy from
// before finds none, one that comes too late for that does. The choice that this start follows, if
// any, is followed's. As with putIn, nothing here stops the start, and the caller holds the unit's
// savedLock and has made the copy.
func (h *NautHost) undoPut(unit, commit, followed string, b []byte) []byte {
	for _, request := range h.putRequests(unit) {
		f, ok := h.readPut(unit, request)
		if !ok || request == followed || len(f.Notes) == 0 || f.In == commit {
			continue
		}
		out, gone, theirs, err := takeOut(b, f)
		if err != nil {
			log.Printf("cuttle: WARNING: %s: the values that were chosen for a version that doesn't run now stay: %v", unit, h.plain(err))
			continue
		}
		h.mu.Lock()
		p := h.puts[unit]
		if p != nil && (p.request != request || !p.approved.Equal(f.Approved)) {
			p = nil
		}
		if p != nil && len(p.done) > 0 {
			f.Done, f.Undone = p.done, p.undone
		}
		h.mu.Unlock()
		says := func(done []putLine) {
			f.Done, f.Undone = done, true
			h.mu.Lock()
			if p != nil {
				p.in, p.done, p.undone = false, done, true
			}
			h.mu.Unlock()
		}
		left := f.undoneAs(nil, slices.Concat(gone, theirs)) // if it can't be written
		if len(gone)+len(theirs) > 0 {
			says(f.undoneAs(gone, theirs))
		}
		if len(gone) > 0 {
			// Noted first: once the values are out, the next try of their version has to put them in again.
			if err = h.writePut(unit, request, f); err == nil {
				testHookStep("undo noted")
				if err = writeSynced(h.retainPath(unit), out); err != nil {
					says(left)
					if err := h.writePut(unit, request, f); err != nil {
						log.Printf("cuttle: %s: noting that values which were chosen for that version stay: %v", unit, h.plain(err))
					}
				}
			} else {
				says(left)
			}
			if err != nil {
				log.Printf("cuttle: WARNING: %s: the values that were chosen for a version that doesn't run now stay: %v", unit, h.plain(err))
				continue
			}
			b = out
			testHookStep("taken out")
		}
		h.endNotes(unit, request, f)
	}
	return b
}

// endNotes forgets what the values of request's choice replaced: from here on, one that is the same
// is somebody else's.
func (h *NautHost) endNotes(unit, request string, f putFile) {
	f.Notes = nil
	if err := h.writePut(unit, request, f); err != nil {
		log.Printf("cuttle: %s: ending the notes on values that were chosen for a version: %v", unit, h.plain(err))
	}
}

// keepPuts: the version that runs is well, so what was put in for it stays, whatever starts next.
// The caller holds the unit's savedLock.
func (h *NautHost) keepPuts(unit string) {
	for _, request := range h.putRequests(unit) {
		if f, ok := h.readPut(unit, request); ok && len(f.Notes) > 0 {
			h.endNotes(unit, request, f)
		}
	}
}

// putRequests are the requests with a choice for unit.
func (h *NautHost) putRequests(unit string) (out []string) {
	ps, _ := filepath.Glob(filepath.Join(escapeGlob(h.beforeDir(unit)), "*.back"))
	for _, p := range ps {
		out = append(out, strings.TrimSuffix(filepath.Base(p), ".back"))
	}
	return out
}

// withoutPuts is b, what unit has saved, as undoPut makes it for a start on commit.
func (h *NautHost) withoutPuts(unit, commit string, b []byte) []byte {
	for _, request := range h.putRequests(unit) {
		if f, ok := h.readPut(unit, request); ok && len(f.Notes) > 0 && f.In != commit {
			if out, _, _, err := takeOut(b, f); err == nil {
				b = out
			}
		}
	}
	return b
}

// undoneAs is f.Done with the values that have a note as undone, if their places are among gone, or
// else as left. One that is neither among gone nor among stay isn't there any more: if an undo has
// said already what became of it, that holds. What was there already, or was never put in, keeps its line.
func (f putFile) undoneAs(gone, stay [][]string) (out []putLine) {
	for _, l := range f.Done {
		out = append(out, putLine{Kind: l.Kind, Set: l.Set, Names: slices.Clone(l.Names)})
	}
	// Two values can have one name, so each takes only one out of the lines, and first out of the one
	// that it goes to, then of those that a value with a note is in.
	drop := func(v PutValue, to string) {
		for _, kind := range []string{to, contract.PutUndone, contract.PutLeft, contract.PutDone, ""} {
			for i, l := range out {
				if at := slices.Index(l.Names, v.Name); at >= 0 && l.Set == v.Set && (kind == "" || l.Kind == kind) {
					out[i].Names = slices.Delete(l.Names, at, at+1)
					return
				}
			}
		}
	}
	var undone, left []PutValue
	for _, v := range f.Values {
		at := func(p []string) bool { return slices.Equal(p, v.Place) }
		if !slices.ContainsFunc(f.Notes, func(n putNote) bool { return at(n.Place) }) {
			continue
		}
		switch {
		case slices.ContainsFunc(gone, at):
			drop(v, contract.PutUndone)
			undone = append(undone, v)
		case !f.Undone || slices.ContainsFunc(stay, at):
			drop(v, contract.PutLeft)
			left = append(left, v)
		}
	}
	out = slices.DeleteFunc(out, func(l putLine) bool { return len(l.Names) == 0 })
	return slices.Concat(out, linesOf(contract.PutUndone, undone), linesOf(contract.PutLeft, left))
}

// withPutBack is copied, from before unit's start on commit, as that start was given it.
func (h *NautHost) withPutBack(unit, commit string, copied []byte) []byte {
	_, f, ok := h.putFor(unit, commit)
	if !ok || !slices.ContainsFunc(f.Done, func(l putLine) bool { return l.Kind == contract.PutDone }) {
		return copied
	}
	vs := slices.DeleteFunc(slices.Clone(f.Values), func(v PutValue) bool {
		return slices.ContainsFunc(f.Done, func(l putLine) bool {
			barred := l.Kind == contract.PutRange || l.Kind == contract.PutUnread // about tags alone
			return l.Set == v.Set && slices.Contains(l.Names, v.Name) && (barred && v.Place[0] == "tags" || l.Kind == contract.PutMoved)
		})
	})
	if out, _, _, err := putBack(copied, vs, nil); err == nil {
		return out
	}
	return copied
}

// PutBackDone is what became of the values that were chosen for unit at request's approval, by
// kind, with all names, those with Set apart; false when there was no choice. Those that no start
// came to are PutNoStart.
func (h *NautHost) PutBackDone(unit, request string, approved time.Time) (back, inits map[string][]string, ok bool) {
	f, ok := h.readPut(unit, request)
	h.mu.Lock()
	if u := h.puts[unit]; u != nil && u.request == request && u.approved.Equal(approved) && len(u.done) > 0 {
		f.Done = u.done
	}
	h.mu.Unlock()
	if !ok || !f.Approved.Equal(approved) {
		return nil, nil, false
	}
	of := func(set bool) map[string][]string {
		out := map[string][]string{}
		told := map[string]bool{}
		for _, l := range f.Done {
			if l.Set != set {
				continue
			}
			out[l.Kind] = append(out[l.Kind], l.Names...)
			for _, n := range l.Names {
				told[n] = true
			}
		}
		for _, v := range f.Values {
			if v.Set == set && !told[v.Name] {
				out[contract.PutNoStart] = append(out[contract.PutNoStart], v.Name)
			}
		}
		return out
	}
	return of(false), of(true), true
}

// PutBackLines are names by kind, as an apply's result has them.
func PutBackLines(by map[string][]string) (out []contract.UndoneLine) {
	for _, k := range slices.Sorted(maps.Keys(by)) {
		if len(by[k]) > 0 {
			out = append(out, nameLine(k, slices.Clone(by[k])))
		}
	}
	return out
}

// savedParts is a saved file with those parts open that a put-back changes. All else keeps its
// bytes' meaning: no number goes through Go.
type savedParts struct {
	top     map[string]json.RawMessage
	flat    map[string]map[string]json.RawMessage            // tags and naut's notes, by name
	deep    map[string]map[string]map[string]json.RawMessage // locals and members, by task or instance
	touched map[string]bool
}

// aboutValue are naut's notes on a value: from which initial value it was set, and by whom. What was
// last committed of it (paramCommitted) is about the repo, and is no business of a put-back.
var aboutValue = []string{"paramBases", "paramEdits"}

func openSaved(b []byte) (*savedParts, error) {
	if len(b) == 0 { // nothing is saved
		b = []byte("{}")
	}
	s := &savedParts{flat: map[string]map[string]json.RawMessage{}, deep: map[string]map[string]map[string]json.RawMessage{}, touched: map[string]bool{}}
	if err := json.Unmarshal(b, &s.top); err != nil || s.top == nil {
		return nil, errors.New("the saved file can't be read")
	}
	for _, k := range append([]string{"tags"}, aboutValue...) {
		m := map[string]json.RawMessage{}
		if len(s.top[k]) > 0 && json.Unmarshal(s.top[k], &m) != nil {
			return nil, fmt.Errorf("%s in the saved file can't be read", k)
		}
		s.flat[k] = m
	}
	for _, k := range []string{"locals", "members"} {
		m := map[string]map[string]json.RawMessage{}
		if len(s.top[k]) > 0 && json.Unmarshal(s.top[k], &m) != nil {
			return nil, fmt.Errorf("%s in the saved file can't be read", k)
		}
		s.deep[k] = m
	}
	return s, nil
}

func (s *savedParts) at(place []string) json.RawMessage {
	if len(place) == 2 {
		return s.flat[place[0]][place[1]]
	}
	return s.deep[place[0]][place[1]][place[2]]
}

// set puts v at place, or nothing for a nil v.
func (s *savedParts) set(place []string, v json.RawMessage) {
	kind, name := place[0], place[len(place)-1]
	m := s.flat[kind]
	if len(place) == 3 {
		m = s.deep[kind][place[1]]
	}
	if _, ok := m[name]; !ok && v == nil {
		return
	}
	s.touched[kind] = true
	if v == nil {
		delete(m, name)
		return
	}
	if m == nil {
		m = map[string]json.RawMessage{}
		if len(place) == 2 {
			s.flat[kind] = m // the file had null there
		} else {
			if s.deep[kind] == nil {
				s.deep[kind] = map[string]map[string]json.RawMessage{}
			}
			s.deep[kind][place[1]] = m
		}
	}
	m[name] = v
}

// about is the name that naut's notes have the value at place under, empty for a program's variable.
func about(place []string) string {
	switch place[0] {
	case "locals":
		return ""
	case "members":
		return memberName(place[1], place[2])
	}
	return place[1]
}

func (s *savedParts) bytes() ([]byte, error) {
	for k := range s.touched {
		var x any = s.flat[k]
		if m, ok := s.deep[k]; ok {
			x = m
		}
		var err error
		if s.top[k], err = json.Marshal(x); err != nil {
			return nil, err
		}
	}
	return json.Marshal(s.top)
}

// has: what is at v's place is v's old value, for a member with its type.
func (s *savedParts) has(v PutValue) (is json.RawMessage, ok bool) {
	is, typ := s.at(v.Place), v.Type
	if v.Place[0] == "members" {
		typ, is = savedMember(is)
	}
	if isNull(is) {
		is = nil
	}
	return is, same(is, v.Was) && typ == v.Type
}

// putBack is the saved file b with vs in it, each if the file still has what was seen, and the notes
// on what those replaced. One that rs bars stays out. With a value go naut's
// notes on the one before it.
func putBack(b []byte, vs []PutValue, rs *ranges) (out []byte, done []putLine, notes []putNote, err error) {
	s, err := openSaved(b)
	if err != nil {
		return nil, nil, nil, err
	}
	var in, left, beyond, unknown []PutValue
	for _, v := range vs {
		if !validPlace(v.Place) {
			return nil, nil, nil, errors.New("a value has no place")
		}
		is, there := s.has(v)
		if isNull(v.Seen) {
			v.Seen = nil
		}
		switch {
		case there:
			in = append(in, v) // there already
			continue
		case !same(is, v.Seen):
			left = append(left, v)
			continue
		case rs.bars(v) == contract.PutRange:
			beyond = append(beyond, v)
			continue
		case rs.bars(v) != "":
			unknown = append(unknown, v)
			continue
		}
		in = append(in, v)
		put := v.Was
		if v.Place[0] == "members" {
			if put, err = json.Marshal(map[string]any{"type": v.Type, "value": v.Was}); err != nil {
				return nil, nil, nil, err
			}
		}
		n := putNote{Place: v.Place, Had: s.at(v.Place)}
		s.set(v.Place, put)
		if name := about(v.Place); name != "" {
			for _, k := range aboutValue {
				if x, ok := s.flat[k][name]; ok {
					if n.About == nil {
						n.About = map[string]json.RawMessage{}
					}
					n.About[k] = x
					s.set([]string{k, name}, nil)
				}
			}
		}
		notes = append(notes, n)
	}
	done = slices.Concat(linesOf(contract.PutDone, in), linesOf(contract.PutChanged, left), linesOf(contract.PutRange, beyond), linesOf(contract.PutUnread, unknown))
	if len(notes) == 0 {
		return b, done, nil, nil
	}
	out, err = s.bytes()
	return out, done, notes, err
}

// takeOut is the saved file b with what f's notes hold in the place of f's values, for those that are
// still there as they were put in: gone, by place. One that naut has an entry on isn't: a put-in leaves
// none, so somebody wrote that value since, even if it is the same. theirs are those.
func takeOut(b []byte, f putFile) (out []byte, gone, theirs [][]string, err error) {
	s, err := openSaved(b)
	if err != nil {
		return nil, nil, nil, err
	}
	// All are looked at before any is swapped: naut's notes go by name, and two values can have one.
	var swap []putNote
	for _, n := range f.Notes {
		i := slices.IndexFunc(f.Values, func(v PutValue) bool { return slices.Equal(v.Place, n.Place) })
		if i < 0 || slices.ContainsFunc(gone, func(p []string) bool { return slices.Equal(p, n.Place) }) {
			continue // of two notes for one place the first counts
		}
		if _, there := s.has(f.Values[i]); !there {
			continue
		}
		name := about(n.Place)
		if _, entered := s.flat["paramEdits"][name]; entered && name != "" {
			theirs = append(theirs, n.Place)
			continue
		}
		gone, swap = append(gone, n.Place), append(swap, n)
	}
	for _, n := range swap {
		if name := about(n.Place); name != "" {
			for _, k := range aboutValue {
				s.set([]string{k, name}, nil)
			}
		}
	}
	for _, n := range swap {
		s.set(n.Place, n.Had)
		for _, k := range aboutValue { // and no other key that the note may have
			if x, ok := n.About[k]; ok {
				s.set([]string{k, about(n.Place)}, x)
			}
		}
	}
	if len(gone) == 0 {
		return b, nil, theirs, nil
	}
	out, err = s.bytes()
	if err == nil && len(out) > MaxSaved {
		err = errTooBig
	}
	return out, gone, theirs, err
}

func compact(v json.RawMessage) []byte {
	var b bytes.Buffer
	if json.Compact(&b, v) != nil {
		return nil
	}
	return b.Bytes()
}

func isNull(v json.RawMessage) bool { return string(compact(v)) == "null" }
