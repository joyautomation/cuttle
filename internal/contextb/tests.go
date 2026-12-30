package contextb

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The tests of a unit, read for one thing: which tags each of them sets or
// checks. It reads the forms that naut takes (acceptance/spec.go and
// expect.go there). Whether a file is right is for `naut test` to say, so a
// form that isn't read here costs only the step it is in.

type testReader struct {
	exprs  map[string][]string // the tags of an expression, for one that aliases repeat
	set    map[string]bool     // the tags of the test being read
	unread []string            // where a form isn't known, in the test being read
}

func (x *rd) readTests(name, p string) (tests []test, unread []string, ok bool) {
	b, err := x.readFile(p)
	if err != nil {
		return nil, nil, false
	}
	var d struct {
		Tests []any `yaml:"tests"`
	}
	if x.unmarshal(name, b, &d) != nil {
		return nil, nil, false
	}
	r := &testReader{exprs: map[string][]string{}}
	for i, v := range d.Tests {
		m, isMap := v.(map[string]any)
		if !isMap {
			unread = append(unread, fmt.Sprintf("test %d", i+1))
			continue
		}
		title, _ := m["name"].(string)
		r.set, r.unread = map[string]bool{}, nil
		r.step(m, "")
		var tags []string
		for k := range r.set {
			tags = append(tags, clean(k, 100))
		}
		sort.Strings(tags)
		tests = append(tests, test{clean(title, maxField), tags})
		if len(r.unread) > 0 {
			which := fmt.Sprintf("test %d", i+1)
			if title != "" {
				which = "test " + clean(title, 80)
			}
			unread = append(unread, which+": "+clean(strings.Join(r.unread, ", "), 120))
		}
	}
	return tests, unread, true
}

// step reads a test, or a step of one, which have the keys that name tags in
// common. A step can hold a group of steps. at is the step's number, "" for
// the test itself.
func (r *testReader) step(m map[string]any, at string) {
	bad := func(key string) {
		if at != "" {
			key = "step " + at + " " + key
		}
		r.unread = append(r.unread, key)
	}
	for _, k := range []string{"given", "force", "plant"} { // tag: value
		switch v := m[k].(type) {
		case nil:
		case map[string]any:
			for tag := range v {
				r.set[tag] = true
			}
		default:
			bad(k)
		}
	}
	for _, k := range []string{"expect", "always"} {
		if !r.expect(m[k]) {
			bad(k)
		}
	}
	for _, k := range []string{"unforce", "restore", "ack-substitutes"} { // tags, or all
		switch v := m[k].(type) {
		case nil:
		case string:
			if v != "all" {
				bad(k)
			}
		case []any:
			for _, e := range v {
				if tag, ok := e.(string); ok {
					r.set[tag] = true
				} else {
					bad(k)
				}
			}
		default:
			bad(k)
		}
	}
	switch v := m["substitute"].(type) {
	case nil:
	case map[string]any:
		if tag, ok := v["tag"].(string); ok {
			r.set[tag] = true
		} else {
			bad("substitute")
		}
	default:
		bad("substitute")
	}
	switch v := m["steps"].(type) {
	case nil:
	case []any:
		for i, e := range v {
			n := fmt.Sprint(i + 1)
			if at != "" {
				n = at + "." + n
			}
			if s, ok := e.(map[string]any); ok {
				r.step(s, n)
			} else {
				r.unread = append(r.unread, "step "+n)
			}
		}
	default:
		bad("steps")
	}
}

// expect takes the tags of an `expect` or `always`: a map of tag to matcher,
// an expression, or a list of both. It is false for anything else.
func (r *testReader) expect(v any) bool {
	items, isList := v.([]any)
	if !isList {
		items = []any{v}
	}
	ok := true
	for _, e := range items {
		switch e := e.(type) {
		case map[string]any:
			for tag := range e {
				r.set[tag] = true
			}
		case string:
			tags, seen := r.exprs[e]
			if !seen {
				tags = exprTags(e)
				r.exprs[e] = tags
			}
			for _, t := range tags {
				r.set[t] = true
			}
		case nil, bool, int, float64: // no tag in it
		default:
			ok = false
		}
	}
	return ok
}

// maxExprTags bounds what one expression adds: a test line has a few tags.
const maxExprTags = 100

// exprTags is the tags that a Structured Text expression names, each once, a
// member with its path (P1.Run). Not function or parameter names, keywords or
// literals, as far as naut's lexer tells them apart. An enumeration member written
// without its type looks like a tag, and is listed.
func exprTags(s string) []string {
	var out []string
	seen := map[string]bool{}
	i := 0
	for i < len(s) && len(out) < maxExprTags {
		c := s[i]
		first, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case commentAt(s, i):
			i = skipSpace(s, i)
		case c == '\'' || c == '"':
			i = skipString(s, i)
		case c == '%': // a part of a word: .%X3
			i = identEnd(s, i+1)
		case c == '.': // a member of what an index or a call gave
			i = identEnd(s, skipSpace(s, i+1))
		case c >= '0' && c <= '9': // 12.5, 16#FF, 1e-3
			for i++; i < len(s); i++ {
				d := s[i]
				exp := (d == '+' || d == '-') && (s[i-1] == 'e' || s[i-1] == 'E')
				if !exp && d != '#' && d != '.' && d != '_' && !isAlnum(d) {
					break
				}
			}
		case first == '_' || unicode.IsLetter(first):
			end := identEnd(s, i)
			name := s[i:end]
			if end < len(s) && s[end] == '#' { // T#1s, INT#5, Mode#Run
				i = typedEnd(s, name, end+1)
				continue
			}
			for {
				dot := skipSpace(s, end)
				if dot >= len(s) || s[dot] != '.' {
					break
				}
				from := skipSpace(s, dot+1)
				to := identEnd(s, from)
				if to == from || s[from] >= '0' && s[from] <= '9' {
					break
				}
				if len(name) <= maxField { // cut there later; a long path would be copied at each part
					name += "." + s[from:to]
				}
				end = to
			}
			i = end
			rest := s[skipSpace(s, end):]
			if strings.HasPrefix(rest, "(") || strings.HasPrefix(rest, ":=") || strings.HasPrefix(rest, "=>") {
				continue // a function, or a parameter's name
			}
			switch strings.ToUpper(name) {
			case "AND", "OR", "XOR", "NOT", "MOD", "TRUE", "FALSE":
				continue
			}
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		default:
			i += size
		}
	}
	return out
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// identEnd is where the name that starts at i ends.
func identEnd(s string, i int) int {
	for i < len(s) {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			break
		}
		i += size
	}
	return i
}

// typedEnd is where the literal ends whose value starts at i, after prefix#.
func typedEnd(s, prefix string, i int) int {
	signed := true
	switch strings.ToUpper(prefix) {
	case "T", "TIME", "LT", "LTIME":
		signed = false
	case "STRING", "WSTRING":
		if i < len(s) && (s[i] == '\'' || s[i] == '"') {
			return skipString(s, i)
		}
	}
	for ; i < len(s); i++ {
		c := s[i]
		if isAlnum(c) || c == '_' || c == '.' && !strings.HasPrefix(s[i:], "..") {
			continue
		}
		if signed && (c == '+' || c == '-' || c == '#') {
			continue
		}
		break
	}
	return i
}

// skipString is past the string that opens at i; $ takes the next character
// with it.
func skipString(s string, i int) int {
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case s[i]:
			return j + 1
		case '$':
			j++
		}
	}
	return len(s)
}

func commentAt(s string, i int) bool {
	rest := s[i:]
	return strings.HasPrefix(rest, "(*") || strings.HasPrefix(rest, "/*") || strings.HasPrefix(rest, "//")
}

// skipSpace is past the spaces and comments at i. (* *) nests.
func skipSpace(s string, i int) int {
	for i < len(s) {
		switch {
		case s[i] == ' ' || s[i] == '\t' || s[i] == '\r' || s[i] == '\n':
			i++
		case strings.HasPrefix(s[i:], "//"):
			n := strings.IndexByte(s[i:], '\n')
			if n < 0 {
				return len(s)
			}
			i += n
		case strings.HasPrefix(s[i:], "/*"):
			n := strings.Index(s[i+2:], "*/")
			if n < 0 {
				return len(s)
			}
			i += n + 4
		case strings.HasPrefix(s[i:], "(*"):
			depth := 0
			for i < len(s) {
				if strings.HasPrefix(s[i:], "(*") {
					depth++
					i += 2
				} else if strings.HasPrefix(s[i:], "*)") {
					depth--
					i += 2
					if depth == 0 {
						break
					}
				} else {
					i++
				}
			}
		default:
			return i
		}
	}
	return len(s)
}
