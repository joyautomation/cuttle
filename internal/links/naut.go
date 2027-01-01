package links

import (
	"debug/buildinfo"
	"strings"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// What a link needs of naut, the only place that says it: an owner that starts before the broker
// publishes once the broker is there, and naut's tag API doesn't wait for a broker that takes the
// connection and answers nothing. An older naut answers only after 30 s then, which is as long as a
// unit has to become healthy: a sound one would be rolled back. Both came with Nautilus a5527c0c.
//
// A link whose owner lacks a tag that is read, or has it as another type, is cut when the reader starts
// (serve.NautHost), as naut would read it as zero, or as it last was, with __Online TRUE.
var (
	needsVersion = "v0.25.0"                                        // its release
	needsCommit  = time.Date(2026, 12, 31, 23, 25, 12, 0, time.UTC) // when the commit was made, for a naut that isn't a release
)

// NautNeeded says for a person which naut a link needs.
func NautNeeded() string {
	return "naut " + strings.TrimPrefix(needsVersion, "v") + " or newer"
}

// NautFits says whether the naut at path, which says that it is version, has what a link needs. A
// release goes by its version, any other by the time of the commit that it was built from. One that
// says neither doesn't fit. Go gives a build between releases a version too, by the releases that the
// clone knows: 0.0.0-<time>-<commit> where it has none. That one is no release.
func NautFits(path, version string) bool {
	return fits(version, commitTime(path), needsVersion, needsCommit)
}

func fits(version string, commit time.Time, wantVersion string, wantCommit time.Time) bool {
	if v := "v" + version; semver.IsValid(v) && !module.IsPseudoVersion(v) {
		return semver.Compare(v, wantVersion) >= 0
	}
	return !commit.IsZero() && !commit.Before(wantCommit)
}

// commitTime is what Go wrote into the binary when it was built, zero when it says nothing.
func commitTime(path string) time.Time {
	bi, err := buildinfo.ReadFile(path)
	if err != nil {
		return time.Time{}
	}
	for _, s := range bi.Settings {
		if s.Key == "vcs.time" {
			t, _ := time.Parse(time.RFC3339, s.Value)
			return t
		}
	}
	return time.Time{}
}
