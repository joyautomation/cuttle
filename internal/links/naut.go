package links

import (
	"debug/buildinfo"
	"time"

	"golang.org/x/mod/semver"
)

// What a link needs of naut, the only place that says it: an owner that starts before the broker
// publishes once the broker is there, and naut's tag API doesn't wait for a broker that takes the
// connection and answers nothing. An older naut answers only after 30 s then, which is as long as a
// unit has to become healthy: a sound one would be rolled back.
//
// Both are empty until naut has them: no naut is new enough, and all links are cut off. Before they
// are set, Cuttle has to cut a link whose owner, at the version that it runs, lacks a tag that is
// read or has it as another type: a revert can leave such a link (system.IDLinksCut), and naut reads
// it as zero, or as it last was, with __Online TRUE.
var (
	needsVersion = ""          // its release, as v0.0.0
	needsCommit  = time.Time{} // when the commit was made, for a naut that isn't a release
)

// NautNeeded says for a person which naut a link needs.
func NautNeeded() string {
	if needsVersion == "" {
		return "a naut newer than any that is released"
	}
	return "naut " + needsVersion + " or newer"
}

// NautFits says whether the naut at path, which says that it is version, has what a link needs. A
// release goes by its version, any other by the time of the commit that it was built from. One that
// says neither doesn't fit.
func NautFits(path, version string) bool {
	return fits(version, commitTime(path), needsVersion, needsCommit)
}

func fits(version string, commit time.Time, wantVersion string, wantCommit time.Time) bool {
	if v := "v" + version; semver.IsValid(v) {
		return wantVersion != "" && semver.Compare(v, wantVersion) >= 0
	}
	return !wantCommit.IsZero() && !commit.IsZero() && !commit.Before(wantCommit)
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
