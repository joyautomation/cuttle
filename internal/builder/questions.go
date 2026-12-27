package builder

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	headingStart = regexp.MustCompile(`^ {0,3}#{1,6}([ \t\r]|$)`)
	blankRuns    = regexp.MustCompile(`\n{3,}`)
	headingLine  = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.*?)[ \t#]*$`)
	itemLine     = regexp.MustCompile(`^([ \t]*)(?:[-*+]|([0-9]{1,9})[.)])[ \t]+(.*)$`)
	// joinedFrom is the line joinQuestions (gitws) puts before a file in a folder.
	joinedFrom = regexp.MustCompile(`^# From (.+/QUESTIONS\.md)$`)
	// numbered is a heading that says it is a question: "Q2.", "Question 3:", "1)".
	numbered = regexp.MustCompile(`^(?:\*\*)?(?:[Qq][0-9]+|[Qq]uestion +[0-9]+|[0-9]+[.)])(?:[^\pL\pN]|$)`)
	// quoted is text somebody else said, or code: a "?" in it asks nothing here.
	quoted = regexp.MustCompile("`[^`]*`|\"[^\"]*\"|“[^”]*”")
)

// qline is a line of QUESTIONS.md; a line of a code block is only text.
type qline struct {
	s    string
	code bool
}

func qlines(text string) []qline {
	var out []qline
	fence := ""
	for _, s := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		s = strings.TrimRight(s, " \t\r")
		t := strings.TrimSpace(s)
		switch {
		case fence != "":
			out = append(out, qline{s, true})
			if strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]) == "" {
				fence = ""
			}
		case strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~"):
			fence = t[:len(t)-len(strings.TrimLeft(t, t[:1]))]
			out = append(out, qline{s, true})
		default:
			out = append(out, qline{s, false})
		}
	}
	return out
}

func hasQuestion(lines []qline) bool {
	var b strings.Builder
	for _, l := range lines {
		if !l.code {
			b.WriteString(l.s + "\n")
		}
	}
	return strings.Contains(quoted.ReplaceAllString(b.String(), ""), "?")
}

func textOf(lines []qline) string {
	s := make([]string, len(lines))
	for i, l := range lines {
		s[i] = l.s
	}
	return strings.Trim(strings.Join(s, "\n"), "\n")
}

type section struct {
	level       int // 0: what stands before the first heading
	title, head string
	body        []qline
}

func (s section) lines() []qline {
	if s.level == 0 {
		return s.body
	}
	return append([]qline{{s: s.head}}, s.body...)
}

func (s section) marked() bool {
	return s.level > 0 && (numbered.MatchString(s.title) || strings.Contains(quoted.ReplaceAllString(s.title, ""), "?"))
}

func sections(lines []qline) []section {
	out := []section{{}}
	for _, l := range lines {
		if m := headingLine.FindStringSubmatch(l.s); m != nil && !l.code {
			out = append(out, section{level: len(m[1]), title: m[2], head: l.s})
			continue
		}
		out[len(out)-1].body = append(out[len(out)-1].body, l)
	}
	return out
}

// SplitQuestions turns QUESTIONS.md into one entry per question, and the text
// around them that asks nothing. A heading that asks starts a question and owns
// what is under it; without such headings, numbered items (or bullets that all
// ask) are the questions. When it isn't clear what they are, the whole text is
// one question: a box too few loses less than text that is gone.
func SplitQuestions(text string) (questions []string, background string) {
	questions = []string{}
	var chunks [][]qline
	var from []string
	chunks, from = append(chunks, nil), append(from, "")
	for _, l := range qlines(text) {
		if m := joinedFrom.FindStringSubmatch(l.s); m != nil && !l.code {
			chunks, from = append(chunks, nil), append(from, m[1])
			continue
		}
		chunks[len(chunks)-1] = append(chunks[len(chunks)-1], l)
	}
	var rest []string
	for i, c := range chunks {
		q, bg := splitFile(c)
		questions = append(questions, q...)
		if bg != "" {
			if from[i] != "" {
				bg = "From " + from[i] + ":\n\n" + bg
			}
			rest = append(rest, bg)
		}
	}
	background = strings.Join(rest, "\n\n")
	// Too many to have a box each: one box, so that none is dropped.
	if len(questions) > maxQuestions {
		questions, background = []string{strings.TrimSpace(text)}, ""
	}
	limit := maxItem
	if len(questions) == 1 {
		limit = maxFinal
	}
	for i := range questions {
		questions[i] = cutAndSay(questions[i], limit)
	}
	return questions, cutAndSay(background, maxFinal)
}

// noHeadings keeps the agent's words from standing as a section of the
// request's record: a heading line shows its "#" and starts nothing. Lines of a
// code block stay. A question kept before this had no such line, so an old
// record is built again byte for byte.
func noHeadings(s string) string {
	lines := qlines(s)
	out := strings.Split(s, "\n")
	for i, l := range lines {
		if !l.code && headingStart.MatchString(out[i]) {
			out[i] = strings.Replace(out[i], "#", `\#`, 1)
		}
	}
	return strings.Join(out, "\n")
}

// cutAndSay caps the agent's text and, when it does, says so under it.
func cutAndSay(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + fmt.Sprintf("\n\n(Cuttle cut off the rest here: the text is over %d characters.)", n)
}

func splitFile(lines []qline) ([]string, string) {
	whole := textOf(lines)
	ss := sections(lines)
	words := false
	for _, s := range ss {
		words = words || textOf(s.body) != "" || s.marked()
	}
	if !words {
		return nil, "" // nothing but titles
	}
	one := []string{strings.TrimSpace(whole)}
	for _, s := range ss {
		if s.marked() {
			if q, bg, ok := byHeading(ss); ok {
				return q, bg
			}
			return one, ""
		}
	}
	if q, bg, found, ok := byItem(lines); found {
		if ok {
			return q, bg
		}
		return one, ""
	}
	// Headings that don't say they ask, over text that does.
	var q, bg []string
	for _, s := range ss {
		switch {
		case s.level > 0 && hasQuestion(s.body):
			q = append(q, titled(s.title, s.body))
		case s.level == 0 && hasQuestion(s.body):
			return one, ""
		default:
			if t := textOf(s.lines()); t != "" {
				bg = append(bg, t)
			}
		}
	}
	if len(q) == 0 {
		return one, ""
	}
	return q, strings.Join(bg, "\n\n")
}

// titled is a question under its heading, without "#": it is quoted into
// Markdown of Cuttle's own, where a heading would start a section.
func titled(title string, body []qline) string {
	t := "**" + strings.ReplaceAll(title, "**", "") + "**"
	if b := textOf(body); b != "" {
		t += "\n\n" + b
	}
	return t
}

// byHeading takes the headings that ask as the questions. Not ok: something
// else in the file asks too.
func byHeading(ss []section) (questions []string, background string, ok bool) {
	var bg []string
	var cur *section
	var body []qline
	flush := func() {
		if cur != nil {
			questions = append(questions, titled(cur.title, body))
			cur, body = nil, nil
		}
	}
	for i := range ss {
		s := ss[i]
		// A heading with nothing of its own over deeper questions is a title.
		title := textOf(s.body) == "" && i+1 < len(ss) && ss[i+1].level > s.level && ss[i+1].marked()
		switch {
		case s.marked() && !title:
			flush()
			cur, body = &ss[i], s.body
		case cur != nil && s.level > cur.level:
			body = append(body[:len(body):len(body)], s.lines()...)
		default:
			flush()
			if hasQuestion(s.body) {
				return nil, "", false
			}
			if t := textOf(s.lines()); t != "" {
				bg = append(bg, t)
			}
		}
	}
	flush()
	return questions, strings.Join(bg, "\n\n"), true
}

// byItem takes the top-level list items as the questions. found: there is a
// list. Not ok: it doesn't look like a list of questions.
func byItem(lines []qline) (questions []string, background string, found, ok bool) {
	top, hasNumbers := -1, false
	for _, l := range lines {
		if m := itemLine.FindStringSubmatch(l.s); m != nil && !l.code {
			if n := len(m[1]); top < 0 || n < top {
				top, hasNumbers = n, m[2] != ""
			} else if n == top {
				hasNumbers = hasNumbers || m[2] != ""
			}
		}
	}
	if top < 0 {
		return nil, "", false, false
	}
	type item struct {
		numbered bool
		lines    []qline
	}
	var items []item
	var other []qline
	in, blank := false, false
	for _, l := range lines {
		t := strings.TrimSpace(l.s)
		indent := len(l.s) - len(strings.TrimLeft(l.s, " \t"))
		m := itemLine.FindStringSubmatch(l.s)
		if l.code {
			m = nil
		}
		heading := !l.code && headingLine.MatchString(l.s)
		switch {
		case t == "" && !l.code:
			blank = true
			if !in {
				other = append(other, l)
			}
			continue
		case m != nil && len(m[1]) < top+2 && (m[2] != "" || !hasNumbers || strings.Contains(m[3], "?") || !in):
			items = append(items, item{m[2] != "", []qline{{s: strings.TrimSpace(m[3])}}})
			in = true
		case in && !heading && (indent >= top+2 || !blank || m != nil):
			it := &items[len(items)-1]
			if m != nil || l.code { // a list or code inside keeps its indent
				it.lines = append(it.lines, qline{l.s[min(indent, top):], l.code})
			} else {
				it.lines = append(it.lines, qline{t, false})
			}
		default:
			in = false
			other = append(other, l)
		}
		blank = false
	}
	all := true
	for _, it := range items {
		a := hasQuestion(it.lines)
		all = all && a
		if !a && !it.numbered {
			return nil, "", true, false
		}
		questions = append(questions, textOf(it.lines))
	}
	if !all && hasQuestion(other) {
		return nil, "", true, false
	}
	return questions, blankRuns.ReplaceAllString(textOf(other), "\n\n"), true, true
}
