package system

import (
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"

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
// function block keeps nothing with a place either, so it isn't named here. The retained members
// of a wired instance are not here: naut check warns of those itself (wiring/retained-memory-unkept).

// RetainLines are what a manifest needs so that its unit's values are kept.
const RetainLines = "retain: {}"

// keptFile is the only file of saved values that Cuttle takes from one run to the next.
const keptFile = "retain.json"

const (
	maxSource     = 32 << 20 // of all programs and libraries that one check reads
	maxNamedMarks = 8        // names in one finding
)

// Unkept lists, by unit, what the units of the repo at dir mark to be kept and nothing keeps.
// What can't be read has none: CheckChange says what is wrong with it.
func Unkept(dir string) (map[string][]string, error) {
	c, err := open(dir)
	if err != nil {
		return nil, err
	}
	defer c.root.Close()
	out := map[string][]string{}
	for _, u := range c.unitDirs() {
		if nameRe.MatchString(u) {
			if info := c.loadUnit(u); info.place != "" {
				out[u] = info.marked
			}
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
		return
	}
	if r := scalar(get(t, "role")); !strings.EqualFold(r, "input") && !strings.EqualFold(r, "output") {
		info.mark(scalar(get(t, "name")))
	}
}

func (info *unitInfo) mark(name string) {
	if name != "" && !slices.Contains(info.marked, name) {
		info.marked = append(info.marked, name)
	}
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
	for _, p := range files {
		b, err := c.read(p)
		if err == nil {
			if c.sourceRead += len(b); c.sourceRead > maxSource {
				err = errors.New("the programs and libraries are too many to read them all")
			}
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
			global := strings.EqualFold(w, "VAR_GLOBAL")
			keep, constant := false, false
			w = l.next()
			for ; strings.EqualFold(w, "RETAIN") || strings.EqualFold(w, "CONSTANT"); w = l.next() {
				keep, constant = keep || strings.EqualFold(w, "RETAIN"), constant || strings.EqualFold(w, "CONSTANT")
			}
			names := true // up to the colon of a declaration
			for ; w != "" && !strings.EqualFold(w, "END_VAR"); w = l.next() {
				switch {
				case w == ":":
					names = false
				case w == ";":
					names = true
				case names && w != "," && keep && !constant && global:
					globals = append(globals, w)
				case names && w != "," && keep && !constant && block == 0:
					locals = append(locals, w)
				}
			}
		}
	}
	return globals, locals, hasProgram
}

// words gives the words and the other signs of an IEC source, without comments and strings.
type words struct {
	s string
	i int
}

func (l *words) next() string {
	letter := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
	}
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
		case letter(c):
			from := l.i
			for l.i < len(l.s) && letter(l.s[l.i]) {
				l.i++
			}
			return l.s[from:l.i]
		default:
			l.i++
			return l.s[l.i-1 : l.i]
		}
	}
	return ""
}

// unkept reports what unit u marks and nothing keeps: an error for what the change brings,
// a warning for what was so before it, and for all of it when there is no change to go by.
func (c *checker) unkept(u string, info *unitInfo, was map[string][]string, warnings bool) {
	mf := "units/" + u + "/nautilus.yaml"
	if warnings {
		for _, why := range info.unread {
			c.warn(u, mf, IDRetain, "whether everything here that is marked to be kept is kept isn't known: %s", clipText(why, 200))
		}
	}
	if info.place == "" {
		return
	}
	var names []string
	for _, n := range info.marked {
		if brought := was != nil && !slices.Contains(was[u], n); brought != warnings {
			names = append(names, clipText(n, 40))
		}
	}
	if len(names) == 0 {
		return
	}
	more := ""
	if n := len(names) - maxNamedMarks; n > 0 {
		names, more = names[:maxNamedMarks], " and more"
	}
	// The line to add comes first: a long message is cut at its end.
	const text = "nautilus.yaml needs this line at its top level: %s (%s). These are marked to be kept over a restart, and now start from their first value each time: %s%s"
	if warnings {
		c.warn(u, mf, IDRetain, text, RetainLines, info.place, strings.Join(names, ", "), more)
	} else {
		c.add(u, mf, IDRetain, text, RetainLines, info.place, strings.Join(names, ", "), more)
	}
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
