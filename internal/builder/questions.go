package builder

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	blankRuns   = regexp.MustCompile(`\n{3,}`)
	headingLine = regexp.MustCompile(`^ {0,3}(#{1,6})[ \t]+(.*?)(?:[ \t]+#+)?[ \t]*$`)
	itemLine    = regexp.MustCompile(`^([ \t]*)(?:[-*+]|([0-9]{1,9})[.)])[ \t]+(.*)$`)
	// emptyHeading is a heading with no words: it ends the item above all the same.
	emptyHeading = regexp.MustCompile(`^ {0,3}#{1,6}$`)
	// underline makes the line above it a heading; wholeBold and bracketed are
	// lines that are bold, or in brackets, from end to end.
	underline = regexp.MustCompile(`^ {0,3}(?:=+|-+)$`)
	wholeBold = regexp.MustCompile(`^(?:\*\*[^*]+\*\*|__[^_]+__)$`)
	bracketed = regexp.MustCompile(`^(?:\(.*\)|\[.*\])$`)
	// joinedFrom is the line joinQuestions (gitws) puts before a file in a folder.
	joinedFrom = regexp.MustCompile(`^# From (.+/QUESTIONS\.md)$`)
	// numbered is a heading that says it is a question: "Q2.", "Question 3:".
	// A number alone ("1. Context") says no such thing.
	numbered   = regexp.MustCompile(`^(?:\*\*)?(?:[Qq][0-9]+|[Qq]uestion +[0-9]+)(?:[^\pL\pN]|$)`)
	bareNumber = regexp.MustCompile(`^(?:\*\*)?[0-9]+[.)](?:[^\pL\pN]|$)`)
	// quoted is text somebody else said, or code: a "?" in it asks nothing here.
	quoted = regexp.MustCompile("`[^`]*`|\"[^\"]*\"|“[^”]*”")
	// breaks makes every line break of the agent's a "\n": Markdown takes a
	// lone "\r" for one too.
	lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n")
)

// qline is a line of QUESTIONS.md; a line of a code block is only text.
type qline struct {
	s    string
	code bool
}

func qlines(text string) []qline {
	var out []qline
	fence := ""
	for _, s := range strings.Split(lineBreaks.Replace(text), "\n") {
		// Every file of a folder may start with a byte order mark.
		s = untab(strings.TrimRight(strings.TrimPrefix(s, "\ufeff"), " \t"))
		t := strings.TrimSpace(s)
		switch {
		case fence != "":
			out = append(out, qline{s, true})
			if strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]) == "" {
				fence = ""
			}
		// Backticks with more backticks behind them are text, not a fence.
		case strings.HasPrefix(t, "~~~") || strings.HasPrefix(t, "```") && !strings.Contains(strings.TrimLeft(t, "`"), "`"):
			fence = t[:len(t)-len(strings.TrimLeft(t, t[:1]))]
			out = append(out, qline{s, true})
		default:
			out = append(out, qline{s, false})
		}
	}
	return out
}

// untab writes the tabs that indent a line as spaces, to columns of 4.
func untab(s string) string {
	n, i := 0, 0
	for ; i < len(s) && (s[i] == ' ' || s[i] == '\t'); i++ {
		if s[i] == '\t' {
			n += 4 - n%4
		} else {
			n++
		}
	}
	return strings.Repeat(" ", n) + s[i:]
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
	return s.level > 0 && (numbered.MatchString(s.title) || strings.Contains(quoted.ReplaceAllString(s.title, ""), "?") ||
		bareNumber.MatchString(s.title) && hasQuestion(s.body))
}

// plainText is whether the line is plain text: no code, list item or heading.
func plainText(l qline) bool {
	return !l.code && strings.TrimSpace(l.s) != "" && !itemLine.MatchString(l.s) &&
		!headingLine.MatchString(l.s) && !emptyHeading.MatchString(l.s)
}

// underlined is whether line i is a heading by the line under it.
func underlined(lines []qline, i int) bool {
	return plainText(lines[i]) && !underline.MatchString(lines[i].s) &&
		i+1 < len(lines) && !lines[i+1].code && underline.MatchString(lines[i+1].s)
}

// leadLines is how many lines from line i lead in what follows, as "Pump 2:"
// does; 0 where line i is no such line.
func leadLines(lines []qline, i int) int {
	if !plainText(lines[i]) || underlined(lines, i) {
		return 0
	}
	t := strings.TrimSpace(lines[i].s)
	if c := strings.TrimRight(t, "*_"); strings.HasSuffix(c, ":") || strings.HasSuffix(c, "：") {
		if i+1 < len(lines) && !lines[i+1].code && bracketed.MatchString(strings.TrimSpace(lines[i+1].s)) {
			return 2
		}
		return 1
	}
	if wholeBold.MatchString(t) {
		return 1
	}
	return 0
}

// endsInLead is whether the last text of lines leads in what follows.
func endsInLead(lines []qline) bool {
	last := len(lines) - 1
	for last >= 0 && !lines[last].code && lines[last].s == "" {
		last--
	}
	for i := max(last-1, 0); i <= last; i++ {
		if len(lines[i].s)-len(strings.TrimLeft(lines[i].s, " ")) < 2 &&
			(i+leadLines(lines, i) == last+1 || i == last-1 && underlined(lines, i)) {
			return true
		}
	}
	return false
}

// endsSentence is whether nothing of a sentence is left to come after s.
func endsSentence(s string) bool {
	s = strings.TrimRight(s, "*_")
	return s != "" && strings.ContainsRune("?.!)]}", rune(s[len(s)-1]))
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
	text = lineBreaks.Replace(text)
	var chunks [][]qline
	var from []string
	// The card writes a bare "QUESTIONS.md" in other words, so the top file goes without its name.
	chunks, from = append(chunks, nil), append(from, "the top folder")
	all := qlines(text)
	for _, l := range all {
		if m := joinedFrom.FindStringSubmatch(l.s); m != nil && !l.code {
			chunks, from = append(chunks, nil), append(from, m[1])
			continue
		}
		chunks[len(chunks)-1] = append(chunks[len(chunks)-1], l)
	}
	var rest []string
	var file []int   // the chunk of each question
	var alone []bool // it is one question, not a whole file in one box
	in := map[string]map[int]bool{}
	whole := textOf(all)
	parts, around := make([][]string, len(chunks)), make([]string, len(chunks))
	divided := make([]bool, len(chunks)) // a line between its questions leads some in
	asking := 0                          // files that ask something
	for i, c := range chunks {
		parts[i], around[i], divided[i] = splitFile(c)
		if len(parts[i]) > 0 {
			asking++
		}
	}
	// Its questions alone don't say what such a file's are about.
	unclear := func(i int) bool { return divided[i] || repeats(parts[i]) }
	for i, c := range chunks {
		q, bg := parts[i], around[i]
		// A file that asks the same words twice, or has lines such as "Pump 2:"
		// between its questions, doesn't say which is which by its questions
		// alone: it is one box, with every line in its place, if that box can
		// hold it, and its name where another file asks too.
		room := 0
		if asking > 1 {
			room = len("From " + from[i] + ":\n\n")
		}
		if t := strings.TrimSpace(textOf(c)); unclear(i) && (len(t)+room <= maxItem || len(t) <= maxFinal && (asking == 1 || len(whole) <= maxFinal)) {
			q, bg = []string{t}, ""
		}
		for _, x := range q {
			questions, file, alone = append(questions, x), append(file, i), append(alone, x != strings.TrimSpace(textOf(c)))
		}
		// A file's words are its questions', also where it is one box.
		for _, x := range append(slices.Clip(q), parts[i]...) {
			k := level(x)
			if in[k] == nil {
				in[k] = map[int]bool{}
			}
			in[k][i] = true
		}
		if bg != "" {
			if i > 0 {
				bg = "From " + from[i] + ":\n\n" + bg
			}
			rest = append(rest, bg)
		}
	}
	// The same words in two files are two questions, each about its own.
	shared := func(q string) bool { return len(in[level(q)]) > 1 }
	for i, x := range questions {
		if shared(x) || unclear(file[i]) && slices.ContainsFunc(parts[file[i]], shared) {
			questions[i] = "From " + from[file[i]] + ":\n\n" + x
		}
	}
	background = strings.Join(rest, "\n\n")
	// Too many to have a box each, or one too long for its box while the whole
	// text fits one: one box, so that nothing is dropped.
	long := slices.ContainsFunc(questions, func(q string) bool { return len(q) > maxItem })
	if len(questions) > maxQuestions || len(questions) > 1 && long && len(whole) <= maxFinal {
		questions, background = []string{whole}, ""
	}
	limit := maxItem
	if len(questions) == 1 {
		limit = maxFinal
	}
	for i := range questions {
		questions[i] = cutAndSay(questions[i], limit)
	}
	if len(alone) == len(questions) { // else all of it is in one box
		renumber(questions, alone)
	}
	number(questions)
	return questions, cutAndSay(background, maxFinal)
}

// level is a question's words as a reader compares them: an answer is kept by
// them, and two that differ only in case or space look like one.
func level(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// repeats is whether two of the questions are in the same words.
func repeats(questions []string) bool {
	seen := map[string]bool{}
	for _, q := range questions {
		if seen[level(q)] {
			return true
		}
		seen[level(q)] = true
	}
	return false
}

// ownNumber is the number that an agent put before a question: "Q3.", "**3) ".
var ownNumber = regexp.MustCompile(`^(From [^\n]+:\n\n)?(\*\*)?((?:[Qq]|[Qq]uestion +)([0-9]{1,9})|([0-9]{1,9}))(\*\*)?(?:[.:)]| ?[-–—])(\*\*)?[ \t]+`)

// renumber moves an agent's own number to the end of its question where it is
// not the question's place in the list: the card and the brief number questions
// by place, and "3: yes" must have one reading. The number is kept, as other
// text may refer to it. alone[i] is whether questions[i] is one question, and
// not a whole file in one box.
func renumber(questions []string, alone []bool) {
	out := slices.Clone(questions)
	for i, q := range questions {
		m := ownNumber.FindStringSubmatch(q)
		if m == nil || !alone[i] || m[4]+m[5] == fmt.Sprint(i+1) || m[4] == "" && !strings.ContainsAny(m[0][len(m[1]):], ".)") {
			continue
		}
		rest := q[len(m[0]):]
		if rest == "" {
			continue
		}
		if m[2] != "" && m[6] == "" && m[7] == "" {
			rest = "**" + rest // the bold goes on behind the number
		}
		out[i] = fmt.Sprintf("%s%s\n\n(The agent's own number for this: %s.)", m[1], rest, m[3])
	}
	if !repeats(out) || repeats(questions) {
		copy(questions, out)
	}
}

// number puts before each question that still reads like another its number
// among those.
func number(questions []string) {
	n, nth := map[string]int{}, map[string]int{}
	for _, q := range questions {
		n[level(q)]++
	}
	for i, q := range questions {
		if k := level(q); n[k] > 1 {
			nth[k]++
			questions[i] = fmt.Sprintf("Question %d of %d in these words:\n\n%s", nth[k], n[k], q)
		}
	}
}

// contain indents every line of s after its first by pad, so that in Markdown
// all of it stays in the list item it starts.
func contain(s, pad string) string {
	lines := strings.Split(lineBreaks.Replace(s), "\n")
	// The first line stands right after "- ". Spaces before it would move where
	// the item's text starts, and hyphens alone would make a rule of the line.
	if lines[0] = strings.TrimLeft(lines[0], " \t"); strings.HasPrefix(lines[0], "-") && strings.Trim(lines[0], "- \t") == "" {
		lines[0] = "\\" + lines[0]
	}
	for i := 1; i < len(lines); i++ {
		if lines[i] != "" {
			lines[i] = pad + lines[i]
		}
	}
	return strings.Join(lines, "\n")
}

// quoteAll quotes every line of s.
func quoteAll(s string) string {
	lines := strings.Split(lineBreaks.Replace(s), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight("> "+l, " ")
	}
	return strings.Join(lines, "\n")
}

// cutAndSay caps the agent's text and, when it does, says so under it.
func cutAndSay(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + fmt.Sprintf("\n\n(Cuttle cut off the rest here: the text is over %d bytes.)", n)
}

// splitFile is SplitQuestions for one file. divided: see byItem.
func splitFile(lines []qline) (questions []string, background string, divided bool) {
	whole := textOf(lines)
	ss := sections(lines)
	if strings.TrimSpace(whole) == "" {
		return nil, "", false
	}
	one := []string{strings.TrimSpace(whole)}
	words := false
	for _, s := range ss {
		words = words || textOf(s.body) != "" || s.marked()
	}
	if !words {
		return one, "", false // nothing but titles: they are still what was written
	}
	for _, s := range ss {
		if s.marked() {
			if q, bg, divided, ok := byHeading(ss); ok {
				return q, bg, divided
			}
			return one, "", false
		}
	}
	if q, bg, divided, found, ok := byItem(lines); found {
		if ok {
			return q, bg, divided
		}
		return one, "", false
	}
	// Headings that don't say they ask, over text that does.
	var q, bg []string
	for _, s := range ss {
		switch {
		case s.level > 0 && hasQuestion(s.body):
			q = append(q, titled(s.title, s.body))
		case s.level == 0 && hasQuestion(s.body):
			return one, "", false
		default:
			if t := textOf(s.lines()); t != "" {
				bg = append(bg, t)
			}
		}
	}
	if len(q) == 0 {
		return one, "", false
	}
	return q, strings.Join(bg, "\n\n"), false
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
// else in the file asks too. divided: the text above a question's heading ends
// in a line that leads it in, such as "Pump 2:".
func byHeading(ss []section) (questions []string, background string, divided, ok bool) {
	var bg []string
	var cur *section
	var body []qline
	asks := false // text after a heading without words asks, outside a box
	flush := func() {
		if cur != nil {
			// A heading without words ends the question too.
			if i := slices.IndexFunc(body, func(l qline) bool { return !l.code && emptyHeading.MatchString(l.s) }); i >= 0 {
				asks = asks || hasQuestion(body[i:])
				bg = append(bg, textOf(body[i:]))
				body = body[:i]
			}
			questions = append(questions, titled(cur.title, body))
			cur, body = nil, nil
		}
	}
	for i := range ss {
		s := ss[i]
		// A heading with nothing of its own over deeper questions is a title,
		// unless it is numbered as a question.
		title := !numbered.MatchString(s.title) && textOf(s.body) == "" && i+1 < len(ss) && ss[i+1].level > s.level && ss[i+1].marked()
		if (cur != nil || len(questions) > 0 || s.marked() && !title) && i+1 < len(ss) && ss[i+1].marked() {
			divided = divided || endsInLead(s.body)
		}
		switch {
		case s.marked() && !title:
			flush()
			cur, body = &ss[i], s.body
		case cur != nil && s.level > cur.level:
			body = append(body[:len(body):len(body)], s.lines()...)
		default:
			flush()
			if hasQuestion(s.body) {
				return nil, "", false, false
			}
			if t := textOf(s.lines()); t != "" {
				bg = append(bg, t)
			}
		}
	}
	flush()
	if asks {
		return nil, "", false, false
	}
	return questions, strings.Join(bg, "\n\n"), divided, true
}

// byItem takes the top-level list items as the questions. found: there is a
// list. Not ok: it doesn't look like a list of questions. divided: between two
// items stands a line that leads in what follows, such as "Pump 2:".
func byItem(lines []qline) (questions []string, background string, divided, found, ok bool) {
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
		return nil, "", false, false, false
	}
	type item struct {
		numbered bool
		lines    []qline
	}
	var items []item
	var other []qline
	// starts is whether the line begins a question of its own, also right under
	// another item (in).
	starts := func(m []string, in bool) bool {
		return m != nil && len(m[1]) < top+2 && (m[2] != "" || !hasNumbers || strings.Contains(m[3], "?") || !in)
	}
	// leadsIn is whether line i leads in a question that comes next.
	leadsIn := func(i int) bool {
		n := leadLines(lines, i)
		if n == 0 {
			return false
		}
		for _, l := range lines[i+n:] {
			if l.code || l.s != "" {
				return !l.code && starts(itemLine.FindStringSubmatch(l.s), true)
			}
		}
		return false
	}
	in, blank := false, false
	for i, l := range lines {
		t := strings.TrimSpace(l.s)
		indent := len(l.s) - len(strings.TrimLeft(l.s, " \t"))
		m := itemLine.FindStringSubmatch(l.s)
		if l.code {
			m = nil
		}
		heading := !l.code && (headingLine.MatchString(l.s) || emptyHeading.MatchString(l.s))
		lead := indent < top+2 && leadsIn(i)
		divided = divided || lead && len(items) > 0
		// Such a line, or an underlined heading, leaves the item above only
		// where that one's sentence has ended: a box must not lose the end of
		// a wrapped question.
		leaves := false
		if in && indent < top+2 && (lead || underlined(lines, i)) {
			above := items[len(items)-1].lines
			leaves = endsSentence(above[len(above)-1].s)
		}
		switch {
		case t == "" && !l.code:
			blank = true
			if !in {
				other = append(other, l)
			}
			continue
		case starts(m, in):
			items = append(items, item{m[2] != "", []qline{{s: strings.TrimSpace(m[3])}}})
			in = true
		case in && !heading && !leaves && (indent >= top+2 || !blank || m != nil):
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
			return nil, "", false, true, false
		}
		questions = append(questions, textOf(it.lines))
	}
	if !all && hasQuestion(other) {
		return nil, "", false, true, false
	}
	return questions, blankRuns.ReplaceAllString(textOf(other), "\n\n"), divided, true, true
}
