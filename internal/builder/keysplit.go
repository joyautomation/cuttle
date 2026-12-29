package builder

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// A key split over two lines, or with a space in it, has no shape on either
// side of the break, but whoever reads the record can put it together. Only an
// agent's text is checked for that (said). In a diff it would be wrong: there
// the next line is another line of program.

// splitPatterns are the keyPatterns that are looked for across breaks, with a
// body of one length: how far a key goes on can't be told from the words after
// it. A bearer isn't one of them, since "bearer" is a word of its own.
var splitPatterns = []*regexp.Regexp{
	regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{20}`),
	regexp.MustCompile(`cuttle_(?:rt|svc|pat|inst)_[A-Za-z0-9_-]{16}`),
	regexp.MustCompile(`(?:AKIA|ASIA)[A-Z2-7]{16}`),
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{36}`),
	regexp.MustCompile(`github_pat_[A-Za-z0-9_]{36}`),
	regexp.MustCompile(`(?:xox[a-z]|xapp)-[0-9][A-Za-z0-9-]{19}`),
	regexp.MustCompile(`sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{20}`),
	regexp.MustCompile(`sk-[A-Za-z0-9]{20}T3BlbkFJ[A-Za-z0-9]{20}`),
	regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}?\.eyJ[A-Za-z0-9_-]{10,}?\.[A-Za-z0-9_-]{20}`),
	regexp.MustCompile(openings + `[A-Za-z0-9+/]{20}`),
}

// word is a piece of text that reads as a word and not as part of a key:
// "high", "Trip", "set-point". A run of more than 20 letters is none, nor is one
// letter but "a" and "I". One in capitals, such as "PLANT", is a word (bigWord)
// only where all is in capitals, as after "ASIA": in another key they are
// rather a piece of it.
var (
	word    = regexp.MustCompile(`^(?:[aAI]|[A-Za-z][a-z]{1,19}(?:[-_][a-z]{1,19})*)$`)
	bigWord = regexp.MustCompile(`^[A-Z]{2,19}$`)
)

// holdsKey says whether a text holds a key-shaped string or a private key's
// END line, whole or split by spaces, tabs or line breaks.
func holdsKey(text string) bool {
	pieces := strings.FieldsFunc(text, unicode.IsSpace)
	for _, s := range []string{text, strings.Join(pieces, " ")} {
		if KeyShapedString(s) || pemEnd.MatchString(s) {
			return true
		}
	}
	return splitKey(pieces)
}

// maxTries bounds the starts splitKey looks at for one pattern: a JWT's has no
// length of its own, so a text full of starts would cost a pass each.
const maxTries = 50

// splitKey says whether pieces put together hold a key that no piece holds
// alone. Any text put together is one long run of letters, so after "sk-ant-"
// the next words of a sentence would do for a body. What tells a key is that
// most of the pieces it goes on in are no words.
func splitKey(pieces []string) bool {
	all := strings.Join(pieces, "")
	at := make([]int, len(pieces)+1) // where each piece starts
	// How many of the pieces before each are words, and how many are in capitals.
	words, bigWords := make([]int, len(pieces)+1), make([]int, len(pieces)+1)
	for i, s := range pieces {
		at[i+1], words[i+1], bigWords[i+1] = at[i]+len(s), words[i], bigWords[i]
		if n := strings.IndexFunc(s, func(r rune) bool { return r > 'z' || r != '-' && !alnum(byte(r)) }); n >= 0 {
			s = s[:n] // what follows a word, such as a full stop or a quote
		}
		if word.MatchString(s) {
			words[i+1]++
		} else if bigWord.MatchString(s) {
			bigWords[i+1]++
		}
	}
	for _, re := range splitPatterns {
		from, p := 0, 0
		for range maxTries {
			m := re.FindStringIndex(all[from:])
			if m == nil {
				break
			}
			start, end := from+m[0], from+m[1]
			from = start + 1
			for at[p+1] <= start {
				p++ // the piece it starts in
			}
			if start > at[p] && alnum(all[start-1]) {
				continue // "task-proj-": no prefix starts inside a word
			}
			last, _ := slices.BinarySearch(at, end) // the piece after the one it ends in
			n := words[last] - words[p+1]
			if strings.ToUpper(all[start:end]) == all[start:end] {
				n += bigWords[last] - bigWords[p+1]
			}
			if others := last - (p + 1) - n; others > n {
				return true
			}
		}
	}
	return false
}

func alnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_'
}
