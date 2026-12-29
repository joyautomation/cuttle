package builder

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/joyautomation/cuttle/internal/store"
)

// Others' words on their way to a person's agent. The
// order is the rule: clean, then hide key-shaped strings in the whole text,
// and only then cut. A character that shows nothing must not split a key
// from its pattern, and a cut must not leave half a key or the inside of a
// PEM block that no pattern knows. So Words never cuts: its caller does.

// Words is text others wrote, cleaned, its key-shaped strings hidden. It
// keeps every line, so a line number means the same before and after. diff
// is true for a unified diff.
func Words(s string, diff bool) string {
	s, _ = redactKeys(visible(s), diff)
	return redact(s)
}

// Name is a name others gave, as one line of at most 200 characters: a tag,
// a task, a file path, an alarm's id.
func Name(s string) string {
	s = Words(breaks.Replace(visible(s)), false)
	if r := []rune(s); len(r) > maxAgentName {
		s = string(r[:maxAgentName])
	}
	return s
}

const maxAgentName = 200

var breaks = strings.NewReplacer("\n", " ", "\t", " ")

// AgentTitle is a request's title for an agent.
func AgentTitle(r store.Request) string {
	t, _ := hiddenTitle(r)
	return t
}

// listTitle is a request's title for the lists a person reads: as it was
// typed, unless it holds a key-shaped string. Then it is what an agent gets,
// which says that something is hidden. The record keeps what was typed.
func listTitle(r store.Request) string {
	if t, hid := hiddenTitle(r); hid {
		return t
	}
	return r.Title
}

// hiddenTitle is a request's title, cleaned and its keys hidden, and whether
// one was. The stored title was cut before anything was hidden, so where it is
// the start of the text's first line it is made again from that line. It can be
// longer than maxTitle by the end of a KeyRedacted, which is never cut.
func hiddenTitle(r store.Request) (string, bool) {
	t := r.Title
	for _, l := range strings.Split(r.Text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if strings.HasPrefix(cleanText(l, maxRequestText, false), t) {
				t = l
			}
			break
		}
	}
	whole, mark := []rune(cleanText(Words(breaks.Replace(visible(t)), false), maxRequestText, false)), []rune(KeyRedacted)
	out := whole[:min(len(whole), maxTitle)]
	for i := range out {
		if slices.Equal(whole[i:min(len(whole), i+len(mark))], mark) {
			out = whole[:max(len(out), i+len(mark))]
		}
	}
	s := strings.TrimSpace(string(out))
	return s, strings.Contains(s, KeyRedacted) || tokenRedacted.MatchString(s)
}

// tokenRedacted is what redact leaves of a token too short for keyPatterns. What
// it hides after a word such as "authorization" doesn't count in a person's
// list: that is mostly the next word of a sentence.
var tokenRedacted = regexp.MustCompile(`(?:sk-ant-|cuttle_(?:rt|svc|pat|inst)_)\[redacted\]`)

// visible is s as valid UTF-8 without the characters that show nothing:
// controls but newline and tab, bidi and other format characters, variation
// selectors and fillers. It is stricter than cleanText, which keeps the
// joiner emoji need: a model reads what a person can't see.
func visible(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, "�"), "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r), unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp,
			unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point):
			return -1
		}
		return r
	}, s)
}
