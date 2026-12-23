package gate

import (
	"debug/buildinfo"
	"os"
	"path/filepath"
)

// nautFile is the naut that a gate run starts, as it is at one moment.
type nautFile struct {
	commit string // what it was built from, "" if it doesn't say
	at     string
	info   os.FileInfo
}

// readNaut reads what Go wrote into the binary at path when it was built. Nothing is
// run. What naut prints as its version is no answer: whoever builds it can set that. A
// build from an edited tree, one that left the commit out, and a file that isn't a Go
// program (a script that starts naut, say) all give no commit; none is an error.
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
	commit, clean := "", false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			commit = s.Value
		case "vcs.modified":
			clean = s.Value == "false"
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
