package serve

// Old values that a person chose to have back when they approved a revert (reverted.go has the
// list). They go into the unit's saved file before the revert starts from it, never into a unit
// that runs, and only where the unit still has the value that the person saw.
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

// PutValue is one value to put back.
type PutValue struct {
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
	// Done is what the start did with them, once it did. Nothing is put in twice into one file; after
	// a roll-back the unit has the file from before again, and the next try starts anew.
	Done []putLine `json:"done,omitempty"`
}

type putLine struct {
	Kind  string   `json:"kind"`
	Names []string `json:"names"`
}

// putUse ties a choice to the commit whose start is to follow it.
type putUse struct {
	request, commit string
	approved        time.Time
	in              bool      // this process put a value in at that start
	done            []putLine // also when the file couldn't take it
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
	return f, !slices.ContainsFunc(f.Values, func(v PutValue) bool { return !validPlace(v.Place) })
}

// KeepPutBack keeps those of unit's lost values whose Ticks are given, for the approval of request
// at approved. It is ErrPutChanged, and nothing is kept, if one of them isn't offered now.
func (h *NautHost) KeepPutBack(ctx context.Context, unit, request string, approved time.Time, pick func([]contract.LostList) (int, error), ticks []string) error {
	l, _, err := h.LostAt(ctx, unit, pick)
	if err != nil {
		return err
	}
	f := putFile{Approved: approved}
	for _, t := range ticks {
		i := slices.IndexFunc(l.Values, func(v WasLost) bool { return v.Tick != "" && v.Tick == t })
		if i < 0 {
			return ErrPutChanged
		}
		f.Values = append(f.Values, l.Values[i].put)
	}
	b, err := json.Marshal(f)
	if err == nil && len(b) > MaxSaved {
		err = errTooBig
	}
	if err == nil {
		err = writeSynced(h.putPath(unit, request), b)
	}
	return h.plain(err)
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
// what the load's answer then says of each, by its Fit: nil when it says nothing.
func DryPutBack(saved []byte, vs []PutValue) (b []byte, fits func(DryAnswer) map[string]bool, err error) {
	b, lines, err := putBack(saved, vs)
	return b, func(a DryAnswer) map[string]bool {
		if a.Why != "" || a.Quiet || slices.ContainsFunc(a.Lines, func(l contract.UndoneLine) bool { return l.Kind != contract.LostType && l.Kind != contract.LostGone }) {
			return nil // more was refused than has a name
		}
		what := map[string]string{"tags": "tag", "locals": "variable", "members": "member"}
		out := map[string]bool{}
		for _, v := range vs {
			in := slices.ContainsFunc(lines, func(l putLine) bool { return l.Kind == contract.PutDone && slices.Contains(l.Names, v.Name) })
			out[v.fit()] = in && !slices.ContainsFunc(a.Values, func(x LostValue) bool {
				rest, ok := strings.CutPrefix(x.Name, v.Name)
				return ok && x.What == what[v.Place[0]] && (rest == "" || rest[0] == '.' || rest[0] == '[') // or a part of it
			})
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
				x.Names = append(x.Names, v.Name)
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
	for _, end := range []string{".tmp", ""} { // the half-written one has values too
		if err := os.Remove(h.putPath(unit, request) + end); err != nil && !errors.Is(err, os.ErrNotExist) {
			return h.plain(err)
		}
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
		f.Done = u.done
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
// what an earlier start on it did still holds. Nothing here stops the start. The caller holds the
// unit's savedLock and has made the copy from before the start.
func (h *NautHost) putIn(unit, commit string, b []byte, own bool) []byte {
	u, f, ok := h.putFor(unit, commit)
	if !ok || own && len(f.Done) > 0 {
		return b
	}
	all := func(kind string) []putLine {
		l := putLine{Kind: kind}
		for _, v := range f.Values {
			l.Names = append(l.Names, v.Name)
		}
		return []putLine{l}
	}
	in := false
	switch cs := h.copies(unit); {
	case len(b) == 0:
		f.Done = all(contract.PutFailed)
	case len(cs) == 0 || cs[len(cs)-1].kind != kindStart || cs[len(cs)-1].size == 0 || cs[len(cs)-1].to != label(commit):
		// Without the copy a revert that fails couldn't give the unit back what it has now.
		f.Done = all(contract.PutNoCopy)
	default:
		out, lines, err := putBack(b, f.Values)
		if err == nil && len(out) > MaxSaved {
			err = errTooBig
		}
		if in = err == nil && !bytes.Equal(out, b); in {
			err = writeSynced(h.retainPath(unit), out)
		}
		if err != nil {
			log.Printf("cuttle: WARNING: %s: the values that were to be put back are not: %v", unit, h.plain(err))
			f.Done, in = all(contract.PutFailed), false
			break
		}
		b, f.Done = out, lines
	}
	testHookStep("put in")
	h.mu.Lock()
	if p := h.puts[unit]; p != nil && p.request == u.request && p.commit == commit {
		p.in, p.done = in, f.Done
	}
	h.mu.Unlock()
	fb, err := json.Marshal(f)
	if err == nil {
		err = writeSynced(h.putPath(unit, u.request), fb)
	}
	if err != nil {
		log.Printf("cuttle: %s: noting which values were put back: %v", unit, h.plain(err))
	}
	return b
}

// withPutBack is copied, from before unit's start on commit, as that start was given it.
func (h *NautHost) withPutBack(unit, commit string, copied []byte) []byte {
	_, f, ok := h.putFor(unit, commit)
	if !ok || !slices.ContainsFunc(f.Done, func(l putLine) bool { return l.Kind == contract.PutDone }) {
		return copied
	}
	if out, _, err := putBack(copied, f.Values); err == nil {
		return out
	}
	return copied
}

// PutBackDone is what became of the values that were chosen for unit at request's approval, by
// kind, with all names; false when there was no choice. Those that no start came to are PutNoStart.
func (h *NautHost) PutBackDone(unit, request string, approved time.Time) (map[string][]string, bool) {
	f, ok := h.readPut(unit, request)
	h.mu.Lock()
	if u := h.puts[unit]; u != nil && u.request == request && u.approved.Equal(approved) && len(u.done) > 0 {
		f.Done = u.done
	}
	h.mu.Unlock()
	if !ok || !f.Approved.Equal(approved) {
		return nil, false
	}
	out := map[string][]string{}
	told := map[string]bool{}
	for _, l := range f.Done {
		out[l.Kind] = append(out[l.Kind], l.Names...)
		for _, n := range l.Names {
			told[n] = true
		}
	}
	for _, v := range f.Values {
		if !told[v.Name] {
			out[contract.PutNoStart] = append(out[contract.PutNoStart], v.Name)
		}
	}
	return out, true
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

// putBack is the saved file b with vs in it, each if the file still has what was seen. All else
// keeps its bytes' meaning: no number goes through Go. With a value go naut's notes on the one
// before it: from which initial value it was set (paramBases), and by whom (paramEdits). What was
// last committed of it (paramCommitted) is about the repo, and stays.
func putBack(b []byte, vs []PutValue) (out []byte, done []putLine, err error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil || top == nil {
		return nil, nil, errors.New("the saved file can't be read")
	}
	flat, deep := map[string]map[string]json.RawMessage{}, map[string]map[string]map[string]json.RawMessage{}
	for _, k := range []string{"tags", "paramBases", "paramEdits"} {
		var m map[string]json.RawMessage
		if len(top[k]) > 0 && json.Unmarshal(top[k], &m) != nil {
			return nil, nil, fmt.Errorf("%s in the saved file can't be read", k)
		}
		flat[k] = m
	}
	for _, k := range []string{"locals", "members"} {
		var m map[string]map[string]json.RawMessage
		if len(top[k]) > 0 && json.Unmarshal(top[k], &m) != nil {
			return nil, nil, fmt.Errorf("%s in the saved file can't be read", k)
		}
		deep[k] = m
	}
	touched := map[string]bool{}
	var in, left []string
	for _, v := range vs {
		if !validPlace(v.Place) {
			return nil, nil, errors.New("a value has no place")
		}
		kind, name := v.Place[0], v.Place[len(v.Place)-1]
		var m map[string]json.RawMessage
		if kind == "tags" {
			m = flat[kind]
		} else {
			m = deep[kind][v.Place[1]]
		}
		is, put, typ := m[name], v.Was, v.Type
		if kind == "members" {
			typ, is = savedMember(is)
			if put, err = json.Marshal(map[string]any{"type": v.Type, "value": v.Was}); err != nil {
				return nil, nil, err
			}
		}
		if isNull(is) {
			is = nil
		}
		if isNull(v.Seen) {
			v.Seen = nil
		}
		switch {
		case same(is, v.Was) && typ == v.Type:
			in = append(in, v.Name) // there already
			continue
		case !same(is, v.Seen):
			left = append(left, v.Name)
			continue
		}
		in = append(in, v.Name)
		if m == nil {
			m = map[string]json.RawMessage{}
			if kind == "tags" {
				flat[kind] = m
			} else {
				if deep[kind] == nil {
					deep[kind] = map[string]map[string]json.RawMessage{}
				}
				deep[kind][v.Place[1]] = m
			}
		}
		m[name], touched[kind] = put, true
		if kind == "locals" {
			continue
		}
		note := name
		if kind == "members" {
			note = memberName(v.Place[1], name)
		}
		for _, k := range []string{"paramBases", "paramEdits"} {
			if _, ok := flat[k][note]; ok {
				delete(flat[k], note)
				touched[k] = true
			}
		}
	}
	for k := range touched {
		var x any = flat[k]
		if m, ok := deep[k]; ok {
			x = m
		}
		if top[k], err = json.Marshal(x); err != nil {
			return nil, nil, err
		}
	}
	if len(in) > 0 {
		done = append(done, putLine{Kind: contract.PutDone, Names: in})
	}
	if len(left) > 0 {
		done = append(done, putLine{Kind: contract.PutChanged, Names: left})
	}
	if len(touched) == 0 {
		return b, done, nil
	}
	out, err = json.Marshal(top)
	return out, done, err
}

func compact(v json.RawMessage) []byte {
	var b bytes.Buffer
	if json.Compact(&b, v) != nil {
		return nil
	}
	return b.Bytes()
}

func isNull(v json.RawMessage) bool { return string(compact(v)) == "null" }
