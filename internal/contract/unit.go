package contract

import "regexp"

var unitName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ValidUnit says whether s may name a unit.
func ValidUnit(s string) bool { return unitName.MatchString(s) }
