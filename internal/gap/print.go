package gap

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// What is printed holds names and texts from the folders, which may be a stranger's. A control character in
// them could move the cursor, hide a line or write one, so none is printed as it is.

// loud says that a character does something other than show itself: a control character, one of those that
// turn or join text, or a line or paragraph separator.
func loud(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// Printable is s with each such character, and each byte that is not UTF-8, written out as in a Go string.
func Printable(s string) string {
	if utf8.ValidString(s) && strings.IndexFunc(s, loud) < 0 {
		return s
	}
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, `\x%02x`, s[0])
		case !loud(r):
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x80:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r <= 0xffff:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
		s = s[n:]
	}
	return b.String()
}

func printables(ss []string) []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = Printable(s)
	}
	return out
}

// said is the text of an error of reading a design file. yaml.v3 puts each of its problems on a line, and
// those line ends stay; one that a name in the file holds doesn't.
func said(err error) string {
	text := err.Error()
	var te *yaml.TypeError
	if errors.As(err, &te) {
		if before, after, ok := strings.Cut(text, te.Error()); ok {
			return Printable(before) + "yaml: unmarshal errors:\n  " + strings.Join(printables(te.Errors), "\n  ") + Printable(after)
		}
	}
	return Printable(text)
}

// reason is err without the operation and the path, where the text beside it names the file.
func reason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// escapeJSON writes the characters that encoding/json leaves as they are and a terminal doesn't as \u escapes,
// so that the JSON still says the same.
func escapeJSON(b []byte) []byte {
	if strings.IndexFunc(string(b), func(r rune) bool { return r != '\n' && loud(r) }) < 0 {
		return b
	}
	out := make([]byte, 0, len(b)+64)
	for _, r := range string(b) {
		switch {
		case r == '\n' || !loud(r): // a line end is the JSON's own: one in a text is escaped already
			out = utf8.AppendRune(out, r)
		case r <= 0xffff:
			out = fmt.Appendf(out, `\u%04x`, r)
		default:
			r -= 0x10000
			out = fmt.Appendf(out, `\u%04x\u%04x`, 0xd800+r>>10, 0xdc00+r&0x3ff)
		}
	}
	return out
}

const maxFieldLen = 400

// clean keeps printable text on one line, at most maxFieldLen bytes.
func clean(s string) string {
	if len(s) > maxFieldLen {
		s = strings.ToValidUTF8(s[:maxFieldLen], "") + "..."
	}
	return strings.Map(func(r rune) rune {
		if loud(r) {
			return ' '
		}
		return r
	}, s)
}
