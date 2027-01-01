package gap

import "strings"

const maxFieldLen = 400

// clean keeps printable text on one line, at most maxFieldLen bytes.
func clean(s string) string {
	if len(s) > maxFieldLen {
		s = strings.ToValidUTF8(s[:maxFieldLen], "") + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
}
