package gate

import (
	"debug/buildinfo"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
)

// nautPath is the package that naut is built from.
const nautPath = "github.com/joyautomation/nautilus/cmd/naut"

// nautFile is the naut that a gate run starts, as it is at one moment.
type nautFile struct {
	commit string // what it was built from, "" if it doesn't say
	at     string
	info   os.FileInfo
}

// readNaut reads what Go wrote into the binary at path when it was built. Nothing is
// run. What naut prints as its version is no answer: whoever builds it can set that. A
// build from an edited tree, one that left the commit out, and a file that isn't a Go
// program (a script that starts naut, say) all give no commit; none is an error. Nor does
// another program of the same repository, or a build with tags or a replaced dependency.
//
// The commit is what Go wrote at the build. Somebody who puts other source in on purpose,
// with go build -overlay or in a .go file that git ignores, still gets it: whoever builds
// naut for this machine can do as they like on it anyway.
func readNaut(path string) (n nautFile) {
	var err error
	if n.at, err = filepath.EvalSymlinks(path); err != nil {
		return nautFile{}
	}
	if n.info, err = os.Stat(n.at); err != nil {
		return nautFile{}
	}
	bi, err := buildinfo.ReadFile(n.at)
	if err != nil {
		return n
	}
	if bi.Path != nautPath || slices.ContainsFunc(bi.Deps, func(d *debug.Module) bool { return d.Replace != nil }) {
		return n
	}
	commit, clean := "", false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			commit = s.Value
		case "vcs.modified":
			clean = s.Value == "false"
		case "-tags":
			return n
		}
	}
	if clean {
		n.commit = commit
	}
	return n
}

// during is the commit that naut was built from in all of a run: n as it was before it
// and later as it was after, "" when it isn't the same file any more.
func (n nautFile) during(later nautFile) string {
	if n.info == nil || later.info == nil || n.at != later.at || n.commit != later.commit ||
		!os.SameFile(n.info, later.info) || n.info.Size() != later.info.Size() || !n.info.ModTime().Equal(later.info.ModTime()) {
		return ""
	}
	return n.commit
}
