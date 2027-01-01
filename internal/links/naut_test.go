package links

import (
	"testing"
	"time"
)

func TestFits(t *testing.T) {
	at := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		version string
		commit  time.Time
		want    bool
	}{
		{"0.30.0", time.Time{}, true},
		{"0.30.1", time.Time{}, true},
		{"0.100.0", time.Time{}, true},
		{"0.29.9", at.Add(time.Hour), false}, // the version goes first
		{"0.30.0-rc1", at, false},
		{"dev", at, true},
		{"dev", at.Add(-time.Second), false},
		{"dev", time.Time{}, false},
		{"", time.Time{}, false},
	} {
		if got := fits(c.version, c.commit, "v0.30.0", at); got != c.want {
			t.Errorf("%q of %v: %v", c.version, c.commit, got)
		}
		if fits(c.version, c.commit, "", time.Time{}) {
			t.Errorf("%q of %v fits before naut has what a link needs", c.version, c.commit)
		}
	}
	if NautFits(t.TempDir()+"/none", "dev") {
		t.Error("a naut that isn't there fits")
	}
}
