package gap

import (
	"errors"
	"io/fs"
	"strings"
)

// reason is err without the operation and the path, where the text beside it names the file.
func reason(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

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
