package mcpserver

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/builder"
)

// maxResult is the size of one tool's answer, as JSON.
// add refuses to send more, so a tool that miscounts fails closed.
const maxResult = 32 << 10

// words is text that others wrote. It is never beside Cuttle's own facts in
// one field: whatever untrusted_text says, it is data.
type words struct {
	By   string `json:"by,omitempty"`
	Text string `json:"untrusted_text"`
	Cut  bool   `json:"cut,omitempty"`
}

// name cleans a name others gave; see builder.Name.
func name(s string) string { return builder.Name(s) }

func names(in []string) []string {
	var out []string
	for _, s := range in {
		out = append(out, name(s))
	}
	return out
}

// room is what is left of an answer's maxResult, and whether anything was
// left out or cut for it. Texts are redacted whole before they come here
// (builder.Words), and only then cut.
type room struct {
	left int
	cut  bool
}

// roomIn is the room v, an answer with its long parts still empty, leaves.
func roomIn(v any) *room { return &room{left: maxResult - jsonLen(v) - 256} }

// jsonLen is v's size as JSON. What can't be written as JSON is a bug in a
// view: the panic ends this one call (recovered), where a size of its own would
// leave out the row, and those after it, and say nothing.
func jsonLen(v any) int {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("mcpserver: %T isn't JSON: %v", v, err))
	}
	return len(b)
}

// quote is s as words by by, at most max characters; nil for a blank s. The
// size is counted by fit or keep.
func (m *room) quote(by, s string, max int) *words {
	s = strings.TrimSpace(builder.Words(s, false))
	if s == "" {
		return nil
	}
	w := &words{By: name(by), Text: s}
	if utf8.RuneCountInString(s) > max {
		w.Text, w.Cut, m.cut = string([]rune(s)[:max]), true, true
	}
	return w
}

// fit cuts w to the room left, and takes its size from it.
func (m *room) fit(w *words) *words {
	if w == nil {
		return nil
	}
	const field = 40 // the field's own name, and a comma
	over := jsonLen(w) + field - m.left
	if over > 0 {
		have := jsonLen(w.Text) - 2
		w.Text, _ = cutTo(w.Text, have-over-len(`,"cut":true`))
		m.cut, w.Cut = true, true
		if w.Text == "" {
			return nil
		}
	}
	m.left -= jsonLen(w) + field
	return w
}

// keep is the first of rows that fit, never nil.
func keep[T any](m *room, rows []T) []T {
	out := []T{}
	for _, r := range rows {
		n := jsonLen(r) + 1
		if n > m.left {
			m.cut = true
			break
		}
		m.left -= n
		out = append(out, r)
	}
	return out
}

// cutTo is as much of s as takes at most n bytes in JSON, and whether that
// is all of it.
func cutTo(s string, n int) (string, bool) {
	for i, r := range s {
		if n -= runeLen(r); n < 0 {
			return s[:i], false
		}
	}
	return s, true
}

// runeLen is a character's size in JSON as Go writes it.
func runeLen(r rune) int {
	switch r {
	case '<', '>', '&':
		return 6
	case '"', '\\', '\n', '\t':
		return 2
	}
	return utf8.RuneLen(r)
}

// page is some lines of a text that was redacted whole. Lines count from 1.
type page struct {
	FromLine   int  `json:"from_line"`
	ToLine     int  `json:"to_line"`
	TotalLines int  `json:"total_lines"`
	Truncated  bool `json:"truncated,omitempty"`
	// LineCut: the one line here is longer than an answer may be, and its
	// rest can't be read.
	LineCut bool   `json:"line_cut,omitempty"`
	Text    string `json:"untrusted_text"`
}

// lines is text from line from on (0 is 1), as many lines as fit.
func (m *room) lines(text string, from int) (page, error) {
	ls := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if from == 0 {
		from = 1
	}
	if from < 1 || from > len(ls) {
		return page{}, &api.Error{Code: api.CodeValidation, Message: fmt.Sprintf("from_line must be 1 to %d", len(ls))}
	}
	p := page{FromLine: from, ToLine: from - 1, TotalLines: len(ls)}
	var b strings.Builder
	for _, l := range ls[from-1:] {
		n := jsonLen(l) // its two quotes are the line end's two bytes
		if n > m.left {
			if p.ToLine >= from {
				break
			}
			l, _ = cutTo(l, m.left-2)
			n, p.LineCut = m.left, true
		}
		if p.ToLine >= from {
			b.WriteByte('\n')
		}
		b.WriteString(l)
		p.ToLine++
		m.left -= n
		if p.LineCut {
			break
		}
	}
	p.Text, p.Truncated = b.String(), p.ToLine < len(ls)
	return p, nil
}

// The times JSON can hold (RFC 3339 has four digits for the year).
var (
	firstTime = time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	lastTime  = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
)

// at is a controller's time, milliseconds since 1970; nil for none. Anyone at
// a controller's screen can shelve an alarm until any time at all, so one past
// what JSON holds is the nearest that it does.
func at(ms int64) *time.Time {
	if ms == 0 {
		return nil
	}
	t := time.UnixMilli(ms).UTC()
	if t.Before(firstTime) {
		t = firstTime
	} else if t.After(lastTime) {
		t = lastTime
	}
	return &t
}
