package serve

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// savedState is naut's saved file as far as a list of differences needs it. What it holds
// is compared as it stands in the file and never written again: a number read into Go and
// written back can come out as another one.
type savedState struct {
	Tags       map[string]json.RawMessage            `json:"tags"`
	Members    map[string]map[string]json.RawMessage `json:"members"`
	Locals     map[string]map[string]json.RawMessage `json:"locals"`
	Programs   map[string]json.RawMessage            `json:"programs"`
	IO         json.RawMessage                       `json:"io"`
	ParamEdits map[string]struct {
		AtMs int64 `json:"atMs"`
	} `json:"paramEdits"`
	// ParamBases are the initial values that the parameters' values were saved over.
	ParamBases map[string]json.RawMessage `json:"paramBases"`
	Alarms     map[string]savedAlarm      `json:"alarms"`
	Subst      struct {
		Entries []savedSubstitute `json:"entries"`
	} `json:"substitutes"`
	Push struct {
		Rows []struct {
			ID string `json:"id"`
		} `json:"rows"`
	} `json:"push"`
}

type savedAlarm struct {
	Acked        bool   `json:"acked"`
	Occurrence   string `json:"occurrence"`
	ShelfUntilMs int64  `json:"shelfUntilMs"`
	OOSUntilMs   int64  `json:"oosUntilMs"`
}

type savedSubstitute struct {
	ID         uint64 `json:"id"`
	Name       string `json:"name"`
	UntilMs    int64  `json:"untilMs"`
	DeadlineMs int64  `json:"deadlineMs"`
}

func (s savedSubstitute) over(now int64) bool {
	return s.UntilMs <= now || s.DeadlineMs != 0 && s.DeadlineMs <= now
}

// A line names at most maxUndone things, each cut at maxUndoneName characters.
const (
	maxUndone     = 40
	maxUndoneName = 120
)

// undone lists what differs between the copy from before a version that failed and what
// that version left: nil for nothing. Names only.
func undone(before, after []byte, now time.Time) *contract.Undone {
	var a, b savedState
	if parseSaved(before, &a) != nil || parseSaved(after, &b) != nil {
		return &contract.Undone{Lines: []contract.UndoneLine{{Kind: contract.UndoneUnknown}}}
	}
	at := now.UnixMilli()
	u := &contract.Undone{}
	add := func(kind string, names []string) {
		if len(names) > 0 {
			u.Lines = append(u.Lines, nameLine(kind, names))
		}
	}
	count := func(kind string, n int) {
		if n > 0 {
			u.Lines = append(u.Lines, contract.UndoneLine{Kind: kind, More: n})
		}
	}

	// What x has and y doesn't. One whose time is up anyway doesn't come back.
	subst := func(x, y []savedSubstitute) (out []string) {
		for _, s := range x {
			if !s.over(at) && !slices.ContainsFunc(y, func(o savedSubstitute) bool { return o.ID == s.ID && o.Name == s.Name }) {
				out = append(out, s.Name)
			}
		}
		return out
	}
	add(contract.UndoneSubstituteEnded, subst(a.Subst.Entries, b.Subst.Entries))
	add(contract.UndoneSubstituteStarted, subst(b.Subst.Entries, a.Subst.Entries))
	alarms := func(x, y map[string]savedAlarm, only func(x, y savedAlarm) bool) (out []string) {
		for id, al := range x {
			if only(al, y[id]) {
				out = append(out, id)
			}
		}
		return out
	}
	shelf := func(x, y savedAlarm) bool { return x.ShelfUntilMs > at && y.ShelfUntilMs <= at }
	oos := func(x, y savedAlarm) bool { return x.OOSUntilMs > at && y.OOSUntilMs <= at }
	add(contract.UndoneUnshelved, alarms(a.Alarms, b.Alarms, shelf))
	add(contract.UndoneShelved, alarms(b.Alarms, a.Alarms, shelf))
	add(contract.UndoneInService, alarms(a.Alarms, b.Alarms, oos))
	add(contract.UndoneOutOfService, alarms(b.Alarms, a.Alarms, oos))
	add(contract.UndoneAcked, alarms(b.Alarms, a.Alarms, func(x, y savedAlarm) bool {
		return x.Acked && (!y.Acked || x.Occurrence != y.Occurrence)
	}))
	phones := func(x, y savedState) (n int) {
		for _, r := range x.Push.Rows {
			if !slices.Contains(y.Push.Rows, r) {
				n++
			}
		}
		return n
	}
	count(contract.UndonePhoneRemoved, phones(a, b))
	count(contract.UndonePhoneAdded, phones(b, a))

	var typed, either, rest []string
	for n, e := range b.ParamEdits {
		if e.AtMs != a.ParamEdits[n].AtMs {
			typed = append(typed, n)
		}
	}
	add(contract.UndoneTyped, typed)
	if !same(a.IO, b.IO) {
		for _, x := range []struct {
			io   json.RawMessage
			kind string
		}{{a.IO, contract.UndoneIOBack}, {b.IO, contract.UndoneIO}} {
			if len(x.io) > 0 && string(x.io) != "null" {
				u.Lines = append(u.Lines, contract.UndoneLine{Kind: x.kind})
			}
		}
	}
	add(contract.UndoneProgramBack, differ(a.Programs, b.Programs))
	add(contract.UndoneProgram, differ(b.Programs, a.Programs))

	// A tag that only the failed version has isn't listed: the old one doesn't know it.
	for _, n := range differ(a.Tags, b.Tags) {
		switch {
		case slices.Contains(typed, n):
		case whole(a.Tags[n]) || whole(b.Tags[n]):
			either = append(either, n) // naut notes who wrote a single setpoint only
		default:
			rest = append(rest, n)
		}
	}
	for inst, m := range a.Members {
		for _, n := range differ(m, b.Members[inst]) {
			either = append(either, inst+"."+n)
		}
	}
	for task, m := range a.Locals {
		for _, n := range differ(m, b.Locals[task]) {
			rest = append(rest, task+"."+n) // a person can't write these
		}
	}
	add(contract.UndoneEither, either)
	add(contract.UndoneRest, rest)
	if len(u.Lines) == 0 {
		if same(before, after) {
			return nil
		}
		u.Lines = []contract.UndoneLine{{Kind: contract.UndoneOther}}
	}
	return u
}

// addUndone is u with what only x names.
func addUndone(u, x *contract.Undone) *contract.Undone {
	if u == nil || x == nil {
		return cmp.Or(u, x)
	}
	for _, l := range x.Lines {
		i := slices.IndexFunc(u.Lines, func(o contract.UndoneLine) bool { return o.Kind == l.Kind })
		if i < 0 {
			u.Lines = append(u.Lines, l)
			continue
		}
		o := &u.Lines[i]
		o.Names, o.More = slices.Compact(slices.Sorted(slices.Values(slices.Concat(o.Names, l.Names)))), max(o.More, l.More)
	}
	return u
}

// nameLine is a line that gives names, in order.
func nameLine(kind string, names []string) contract.UndoneLine {
	slices.Sort(names)
	names = slices.Compact(names)
	l := contract.UndoneLine{Kind: kind}
	if len(names) > maxUndone {
		names, l.More = names[:maxUndone], len(names)-maxUndone
	}
	for _, n := range names {
		if r := []rune(n); len(r) > maxUndoneName {
			n = string(r[:maxUndoneName]) + "…"
		}
		l.Names = append(l.Names, n)
	}
	return l
}

func parseSaved(b []byte, into *savedState) error {
	if len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, into)
}

// differ are the names in x whose entry in y is another one or missing.
func differ(x, y map[string]json.RawMessage) (out []string) {
	for n, v := range x {
		if !same(v, y[n]) {
			out = append(out, n)
		}
	}
	return out
}

func same(x, y json.RawMessage) bool {
	var a, b bytes.Buffer
	if len(x) == 0 || len(y) == 0 {
		return len(x) == len(y)
	}
	return json.Compact(&a, x) == nil && json.Compact(&b, y) == nil && bytes.Equal(a.Bytes(), b.Bytes())
}

// whole: v is a struct or an array.
func whole(v json.RawMessage) bool {
	s := strings.TrimSpace(string(v))
	return strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")
}
