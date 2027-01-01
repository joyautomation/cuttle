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
		// what Go calls a build of a clone without releases, and one of a commit after 0.29.9 and after 0.30.0
		{"0.0.0-20270102000000-8f104cc144cb", at, true},
		{"0.0.0-20270102000000-8f104cc144cb+dirty", at, true},
		{"0.0.0-20270101235959-8f104cc144cb", at.Add(-time.Second), false},
		{"0.29.10-0.20270102000000-8f104cc144cb", at, true},
		{"0.30.1-0.20270101000000-8f104cc144cb", at.Add(-time.Hour), false},
		{"0.0.0-20270102000000-8f104cc144cb", time.Time{}, false},
		{"0.30.0+dirty", time.Time{}, true},
		{"dev", at, true},
		{"dev", at.Add(-time.Second), false},
		{"dev", time.Time{}, false},
		{"", time.Time{}, false},
	} {
		if got := fits(c.version, c.commit, "v0.30.0", at); got != c.want {
			t.Errorf("%q of %v: %v", c.version, c.commit, got)
		}
	}
	if NautFits(t.TempDir()+"/none", "dev") {
		t.Error("a naut that isn't there fits")
	}
}
