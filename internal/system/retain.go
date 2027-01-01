package system

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Values that a unit marks to be kept over a restart while its manifest gives naut no place
// for them: naut says nothing, saves nothing, and each starts from its first value again. A
// change that brings one is refused; in a unit that had it before it is a warning, so that
// it holds up nothing else.
//
// What counts is what naut keeps once there is a place (TestWhatARealNautKeepsOverAStopAndAPowerCut
// in cmd/cuttle tries each with the real one): a tag with retain: true in the manifest or in a
// tag file, a library's VAR_GLOBAL RETAIN, and the VAR RETAIN of a task's program. RETAIN in a
// function block is kept too, from naut 0.25.0 on, in every instance. It isn't named here: naut check warns
// of it itself (retain/unkept). The retained members
// of a wired instance are not here: naut check warns of those itself (wiring/retained-memory-unkept).

// RetainLines are what a manifest needs so that its unit's values are kept.
const RetainLines = "retain: {}"

// keptFile is the only file of saved values that Cuttle takes from one run to the next.
const keptFile = "retain.json"

const (
	maxSource     = 32 << 20 // of a unit's programs and libraries
	maxMarks      = 1000     // of a unit: past it they are not told apart
	maxNamedMarks = 8        // names in one finding
	maxFinding    = 400      // characters of its text
)

// Marks is what of one unit nothing keeps: what it marks to be kept, and its setpoints.
type Marks struct {
	Names []string `json:"names,omitempty"`
	// Unknown: there may be more than Names, since something of the unit couldn't be read or
	// the marks are too many. Then no mark is known to be new.
	Unknown bool `json:"unknown,omitempty"`
	// Setpoints are those without a mark. naut keeps each of them too, once there is a place.
	Setpoints []string `json:"setpoints,omitempty"`
	// SetpointsUnknown is Unknown for Setpoints. Programs and libraries declare none.
	SetpointsUnknown bool `json:"setpoints_unknown,omitempty"`
}

// Unkept says, by unit, what of the units of the repo at dir nothing keeps, as in Marks.
// A unit without any isn't in it.
func Unkept(dir string) (map[string]Marks, error) {
	c, err := open(dir)
	if err != nil {
		return nil, err
	}
	defer c.root.Close()
	out := map[string]Marks{}
	for _, u := range c.unitDirs() {
		if !nameRe.MatchString(u) {
			continue
		}
		if _, err := c.root.Lstat("units/" + u + "/nautilus.yaml"); errors.Is(err, fs.ErrNotExist) {
			continue // it is no unit yet
		}
		info := c.loadUnit(u)
		m := Marks{Names: info.marked, Setpoints: info.setpoints, Unknown: !info.ok || info.place != "" && (info.tooMany || info.tagsUnread || len(info.unread) > 0)}
		m.SetpointsUnknown = !info.ok || info.place != "" && (info.manySet || info.tagsUnread)
		if m.Unknown || m.SetpointsUnknown || info.place != "" && len(m.Names)+len(m.Setpoints) > 0 {
			out[u] = m
		}
	}
	return out, nil
}

// noPlace says why nothing that the manifest m marks is kept, "" when it is.
func noPlace(m *yaml.Node) string {
	r := get(m, "retain")
	if r == nil {
		return "naut saves nothing without it"
	}
	if r.ShortTag() == "!!null" {
		return "in place of the empty retain:, which naut takes as none"
	}
	f := get(r, "file")
	if f == nil || f.ShortTag() == "!!null" || scalar(f) == "" || path.Clean(scalar(f)) == keptFile {
		return ""
	}
	return "in place of its retain:, since Cuttle takes only " + keptFile + " from one run to the next, not the file that is named there"
}

// marks notes a tag that is marked to be kept. naut refuses the mark on an input or an output.
func (info *unitInfo) marks(t *yaml.Node) {
	var on bool
	if n := get(t, "retain"); n == nil || n.Decode(&on) != nil || !on {
		if strings.EqualFold(scalar(get(t, "role")), "setpoint") {
			info.setpoint(scalar(get(t, "name")))
		}
		return
	}
	if r := scalar(get(t, "role")); !strings.EqualFold(r, "input") && !strings.EqualFold(r, "output") {
		info.mark(scalar(get(t, "name")))
	}
}

func (info *unitInfo) setpoint(name string) {
	switch {
	case name == "" || info.isSet[name]:
		return
	case len(info.setpoints) == maxMarks:
		info.manySet = true
		return
	case info.isSet == nil:
		info.isSet = map[string]bool{}
	}
	info.isSet[name] = true
	info.setpoints = append(info.setpoints, name)
}

func (info *unitInfo) mark(name string) {
	if name == "" || info.isMarked[name] {
		return
	}
	if len(info.marked) == maxMarks {
		info.tooMany = true
		return
	}
	if info.isMarked == nil {
		info.isMarked = map[string]bool{}
	}
	info.isMarked[name] = true
	info.marked = append(info.marked, name)
}

// sources notes what the programs and libraries of a unit mark: those that naut loads, which
// are the files of the tasks, and in the unit's root and under lib/ each file without a program.
func (c *checker) sources(u, dir string, m *yaml.Node, info *unitInfo) {
	programs := map[string]bool{}
	if ts := get(m, "tasks"); ts != nil && ts.Kind == yaml.SequenceNode {
		for _, t := range ts.Content {
			if p := scalar(get(t, "program")); p != "" && !badPath(p) {
				programs[path.Join(dir, p)] = true
			}
		}
	}
	files := sortedKeys(programs)
	add := func(p string) {
		switch strings.ToLower(path.Ext(p)) {
		case ".st", ".ld", ".fbd":
			if !programs[p] {
				files = append(files, p)
			}
		}
	}
	ents, _ := fs.ReadDir(c.root.FS(), dir)
	for _, e := range ents {
		if !e.IsDir() {
			add(dir + "/" + e.Name())
		}
	}
	fs.WalkDir(c.root.FS(), dir+"/lib", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case !d.IsDir():
			add(p)
		case strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules":
			return fs.SkipDir
		}
		return nil
	})
	size := 0
	for _, p := range files {
		if info.tooMany {
			return // no more is told from more of them
		}
		b, err := c.read(p)
		if size += len(b); size > maxSource {
			info.tooMany = true
			return
		}
		if err != nil {
			info.unread = append(info.unread, err.Error())
			continue
		}
		globals, locals, hasProgram := retained(string(b))
		if programs[p] {
			for _, n := range locals {
				info.mark(n + " (" + strings.TrimPrefix(p, dir+"/") + ")")
			}
		} else if !hasProgram {
			for _, n := range globals {
				info.mark(n)
			}
		}
	}
}

// retained lists the variables of the VAR_GLOBAL RETAIN blocks of an IEC source, and of the VAR
// RETAIN blocks that are in no function block and no function. It takes text apart as naut's
// lexer does, and any text gives an answer.
func retained(src string) (globals, locals []string, hasProgram bool) {
	l := &words{s: src}
	block := 0 // inside a function or a function block
	for w := l.next(); w != ""; w = l.next() {
		switch strings.ToUpper(w) {
		case "PROGRAM":
			hasProgram = true
		case "FUNCTION", "FUNCTION_BLOCK":
			block++
		case "END_FUNCTION", "END_FUNCTION_BLOCK":
			block = max(0, block-1)
		case "VAR", "VAR_GLOBAL":
			keep, constant := false, false
			at := l.i
			for q := l.next(); strings.EqualFold(q, "RETAIN") || strings.EqualFold(q, "CONSTANT"); q = l.next() {
				keep, constant = keep || strings.EqualFold(q, "RETAIN"), constant || strings.EqualFold(q, "CONSTANT")
				at = l.i
			}
			l.i = at
			names := l.declared()
			switch {
			case !keep || constant:
			case strings.EqualFold(w, "VAR_GLOBAL"):
				globals = append(globals, names...)
			case block == 0:
				locals = append(locals, names...)
			}
		}
	}
	return globals, locals, hasProgram
}

// declared reads up to END_VAR and lists what is declared until there: the words before each
// colon, with a comma between them. The semicolon after a declaration can be left out in naut,
// so it doesn't count here. The members of a struct are no variables of their own.
func (l *words) declared() (names []string) {
	var list []string // the words with commas between them that were read last
	comma, inner := false, 0
	for w := l.next(); w != "" && !strings.EqualFold(w, "END_VAR"); w = l.next() {
		switch up := strings.ToUpper(w); {
		case up == "STRUCT":
			inner++
		case up == "END_STRUCT":
			inner = max(0, inner-1)
		case inner > 0:
		case w == ",":
			comma = true
			continue
		case w == ":":
			names, list = append(names, list...), nil
		case isWord(w[0]) && (w[0] < '0' || w[0] > '9'): // not the 12 of TOD#12:30:00
			if !comma {
				list = nil
			}
			list = append(list, w)
		default:
			list = nil
		}
		comma = false
	}
	return names
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// words gives the words and the other signs of an IEC source, without comments and strings.
type words struct {
	s string
	i int
}

func (l *words) next() string {
	for l.i < len(l.s) {
		c, two := l.s[l.i], l.s[l.i:min(l.i+2, len(l.s))]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			l.i++
		case two == "//":
			if n := strings.IndexByte(l.s[l.i:], '\n'); n >= 0 {
				l.i += n
			} else {
				l.i = len(l.s)
			}
		case two == "/*":
			if n := strings.Index(l.s[l.i+2:], "*/"); n >= 0 {
				l.i += n + 4
			} else {
				l.i = len(l.s)
			}
		case two == "(*": // these nest
			depth := 1
			for l.i += 2; l.i < len(l.s) && depth > 0; {
				switch l.s[l.i:min(l.i+2, len(l.s))] {
				case "(*":
					depth++
					l.i += 2
				case "*)":
					depth--
					l.i += 2
				default:
					l.i++
				}
			}
		case c == '\'' || c == '"': // a string ends on its line; $ takes the next sign with it
			for l.i++; l.i < len(l.s) && l.s[l.i] != c && l.s[l.i] != '\n'; l.i++ {
				if l.s[l.i] == '$' && l.i+1 < len(l.s) && l.s[l.i+1] != '\n' {
					l.i++
				}
			}
			l.i = min(l.i+1, len(l.s))
		case isWord(c):
			from := l.i
			for l.i < len(l.s) && isWord(l.s[l.i]) {
				l.i++
			}
			return l.s[from:l.i]
		case two == ":=":
			l.i += 2
			return two
		default:
			l.i++
			return l.s[l.i-1 : l.i]
		}
	}
	return ""
}

// unkept reports what unit u marks and nothing keeps: an error for what the change brings,
// a warning for what was so before it, and for all of it when what was before isn't known.
func (c *checker) unkept(u string, info *unitInfo, before map[string]Marks, warnings bool) {
	mf := "units/" + u + "/nautilus.yaml"
	if warnings {
		for _, why := range info.unread {
			c.warn(u, mf, IDRetain, "whether everything here that is marked to be kept is kept isn't known: %s", clipText(why, 200))
		}
	}
	if info.place == "" {
		return
	}
	if warnings {
		marked := map[string]bool{} // by a library's VAR_GLOBAL RETAIN too, in any case: IDRetain names those
		if !info.tooMany {
			for _, n := range info.marked {
				marked[strings.ToLower(n)] = true
			}
		}
		var names []string
		for _, n := range broughtSetpoints(u, info, before) {
			if !marked[strings.ToLower(n)] {
				names = append(names, n)
			}
		}
		// It says that this can be meant, so that an agent doesn't add the line unasked: with it
		// a unit can start with values that were saved long ago. Short, so that the names have room.
		if len(names) > 0 {
			c.warn(u, mf, IDSetpoints, "%s", withNames(fmt.Sprintf("with this change these setpoints go back to their initial values at every restart. That can be meant. To keep what is entered, nautilus.yaml has at its top level: %s (%s). They are: ",
				RetainLines, info.place), names, info.manySet))
		}
	}
	say := c.add
	if warnings {
		say = c.warn
	}
	was := before[u]
	known := before != nil && !was.Unknown
	if info.tooMany {
		if known != warnings {
			say(u, mf, IDRetain, "nautilus.yaml needs this line at its top level: %s (%s). Which values are marked to be kept over a restart can't be checked: there are more than %d, or more than %d MiB of programs and libraries", RetainLines, info.place, maxMarks, maxSource>>20)
		}
		return
	}
	had := map[string]bool{}
	for _, n := range was.Names {
		had[n] = true
	}
	var names []string
	for _, n := range info.marked {
		if brought := known && !had[n]; brought != warnings {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return
	}
	// The line to add comes first: a long message is cut at its end.
	say(u, mf, IDRetain, "%s", withNames(fmt.Sprintf("nautilus.yaml needs this line at its top level: %s (%s). These are marked to be kept over a restart, and now start from their first value each time: ",
		RetainLines, info.place), names, false))
}

// broughtSetpoints are the setpoints of unit u that nothing keeps and that were kept before the
// change, or weren't there. None when what was before isn't known.
func broughtSetpoints(u string, info *unitInfo, before map[string]Marks) (out []string) {
	was := before[u]
	if info.place == "" || before == nil || was.SetpointsUnknown {
		return nil
	}
	had := map[string]bool{}
	for _, n := range slices.Concat(was.Setpoints, was.Names) { // one that lost its mark wasn't kept either
		had[n] = true
	}
	for _, n := range info.setpoints {
		if !had[n] {
			out = append(out, n)
		}
	}
	return out
}

// oldSetpoints notes in one line how many setpoints nothing keeps that aren't known to come with
// the change. A warning that is always there is one that nobody reads.
func (c *checker) oldSetpoints(names []string, units map[string]*unitInfo, before map[string]Marks) {
	n, many := 0, ""
	var in []string
	for _, u := range names {
		info := units[u]
		if info == nil || info.place == "" {
			continue
		}
		if k := len(info.setpoints) - len(broughtSetpoints(u, info, before)); k > 0 {
			n += k
			in = append(in, u)
			if info.manySet {
				many = "more than "
			}
		}
	}
	if n == 0 {
		return
	}
	more := ""
	if n := len(in) - maxNamedMarks; n > 0 {
		in, more = in[:maxNamedMarks], fmt.Sprintf(" and %d more", n)
	}
	c.put(Finding{Warning: true, Note: true, File: "units", ID: IDSetpoints, Message: clipText(fmt.Sprintf(
		"setpoints that nothing keeps over a restart, and that aren't known to come with this change: %s%d, in %s%s", many, n, strings.Join(in, ", "), more), maxFinding)})
}

// withNames is a finding's text with names at its end, as many as it has room for, and how many more there are. Each is in
// quotes: whoever writes the unit gives a name, and it must not read as Cuttle's own words. many: there are more than names.
func withNames(text string, names []string, many bool) string {
	out := text
	for i, n := range names {
		next := strconv.Quote(clipText(n, 40))
		if i > 0 {
			next = ", " + next
		}
		rest := ""
		if k := len(names) - i - 1; many && k > 0 {
			rest = fmt.Sprintf(" and more than %d more", k)
		} else if many {
			rest = " and more"
		} else if k > 0 {
			rest = fmt.Sprintf(" and %d more", k)
		}
		if i > 0 && (i == maxNamedMarks || utf8.RuneCountInString(out+next+rest) > maxFinding) {
			break
		}
		out += next
		text = out + rest
	}
	return text
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
