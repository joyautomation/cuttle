package store

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// RefKind names what a Ref points at.
type RefKind string

// RefReefGap is a gap in a reef gap report: the one kind for now.
const RefReefGap RefKind = "reef-gap"

// Ref is a pointer from a request to an outside record.
// It is a structured field, never text in the request, and it goes into a
// commit trailer, so its id is checked to a strict alphabet.
type Ref struct {
	Kind RefKind `json:"kind"`
	ID   string  `json:"id"`
}

// MaxRefs is the most refs one request carries.
const MaxRefs = 10

// MaxRefID is the longest ref id.
const MaxRefID = 200

var refIDRe = regexp.MustCompile(`^[a-z0-9._/-]+$`)

// String is the ref as the Cuttle-Ref trailer carries it: "<kind>:<id>".
func (r Ref) String() string { return string(r.Kind) + ":" + r.ID }

// Valid checks one ref: the kind is reef-gap, and the id is 1 to 200
// characters of [a-z0-9._/-] with no "..". So it holds no newline, space
// or colon, and can't break or forge a trailer.
func (r Ref) Valid() error {
	if r.Kind != RefReefGap {
		return fmt.Errorf("ref kind must be %q", RefReefGap)
	}
	if r.ID == "" || len(r.ID) > MaxRefID {
		return fmt.Errorf("ref id must be 1 to %d characters", MaxRefID)
	}
	if !refIDRe.MatchString(r.ID) {
		return errors.New("ref id may hold only a-z, 0-9, '.', '_', '/' and '-'")
	}
	if strings.Contains(r.ID, "..") {
		return errors.New(`ref id must not contain ".."`)
	}
	return nil
}

// ValidRefs checks a request's refs: each valid, at most MaxRefs, no
// duplicates.
func ValidRefs(rs []Ref) error {
	if len(rs) > MaxRefs {
		return fmt.Errorf("at most %d refs", MaxRefs)
	}
	seen := map[Ref]bool{}
	for _, r := range rs {
		if err := r.Valid(); err != nil {
			return err
		}
		if seen[r] {
			return fmt.Errorf("ref %s twice", r)
		}
		seen[r] = true
	}
	return nil
}
