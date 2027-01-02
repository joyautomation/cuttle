package gap

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// MaxIDLen is the longest finding ID (cuttle's ref rule).
const MaxIDLen = 200

// EscapeSegment makes one ID segment fit [a-z0-9._-]. Upper-case letters are lowered; every
// other byte outside the set (including "/", "_" and bytes of multi-byte characters) becomes
// "_" plus two lower-case hex digits; the second dot of ".." is escaped; an empty segment
// becomes "_".
func EscapeSegment(s string) string {
	var b strings.Builder
	prevDot := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + 'a' - 'A')
			prevDot = false
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
			b.WriteByte(c)
			prevDot = false
		case c == '.' && !prevDot:
			b.WriteByte(c)
			prevDot = true
		default:
			fmt.Fprintf(&b, "_%02x", c)
			prevDot = false
		}
	}
	out := b.String()
	if out == "" {
		return "_"
	}
	return out
}

// ValidID reports whether id obeys the ref rule: only [a-z0-9._/-], at most 200 characters,
// no "..".
func ValidID(id string) bool {
	if id == "" || len(id) > MaxIDLen || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '/' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// BuildID joins layer/entity/check[/key], escaping each part.
func BuildID(layer, entity, check, key string) string {
	segs := []string{EscapeSegment(layer), EscapeSegment(entity), EscapeSegment(check)}
	if key != "" {
		segs = append(segs, EscapeSegment(key))
	}
	if len(strings.Join(segs, "/")) > MaxIDLen {
		// An entity so long that the last segment cannot fit is folded first.
		if len(segs[1]) > 60 {
			segs[1] = fold(segs[1], 60)
		}
		last := len(segs) - 1
		prefix := len(strings.Join(segs[:last], "/")) + 1
		if prefix+len(segs[last]) > MaxIDLen {
			segs[last] = fold(segs[last], MaxIDLen-prefix)
		}
	}
	return strings.Join(segs, "/")
}

// fold cuts seg to max bytes, ending in "-" and the first 12 hex digits of the SHA-256 of the
// full segment, so the result stays unique and stable. Never splits an escape.
func fold(seg string, max int) string {
	h := sha256.Sum256([]byte(seg))
	cut := seg[:max-13]
	if i := strings.LastIndexByte(cut, '_'); i >= len(cut)-2 {
		cut = cut[:i]
	}
	return cut + "-" + hex.EncodeToString(h[:6])
}
