package builder

import (
	"context"
	"errors"
	"path"
	"strings"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

// Workspace is the builder's git: the system repo, written only by the
// builder. The hardened implementation is gitws;
// the tests here use an in-memory one. Every
// commit message and trailer is the builder's own text, never an agent's.
type Workspace interface {
	// Head returns main's HEAD.
	Head(ctx context.Context) (string, error)
	// Export writes commit's tree to dst (missing or empty) as plain
	// files: no .git, no symlinks, and no .reef/.
	Export(ctx context.Context, commit, dst string) error
	// Stays are commit's files in units/ that Ingest keeps although the agent's tree is without
	// them: protected ones, the output of tools, and what Export doesn't write.
	Stays(ctx context.Context, commit string) ([]string, error)
	// Ingest copies the agent's tree dir into a commit on req/<id> whose
	// parent is parent, under the rules QUESTIONS.md is read
	// out and never committed. If nothing changed, Commit is parent.
	// refused are paths refused before the walk (a runner's unsent paths,
	// the files its upload refused): each keeps the parent's version, at
	// or under it, and is listed in Refused.
	Ingest(ctx context.Context, id, parent, dir string, refused []Refusal) (Ingested, error)
	// Replace makes a commit on req/<id> that is parent with other bytes in these files, by their paths
	// from the root, and nothing else: each has to be a regular file there that Export writes, and keeps its
	// mode. If nothing changed, Commit is parent. Of Ingested only Commit, Tree and Changed are set.
	Replace(ctx context.Context, id, parent string, files map[string][]byte) (Ingested, error)
	// Diff lists the files changed from one commit to another, with their
	// unified diffs.
	Diff(ctx context.Context, from, to string) ([]api.FileDiff, error)
	// Rebase replays the request's change onto onto: everything from where
	// its rounds left main (the merge base of commit and onto) to commit.
	Rebase(ctx context.Context, id, commit, onto string) (Replayed, error)
	// RebaseTree is the tree that Rebase makes, or the conflict, with nothing kept. Export takes it.
	RebaseTree(ctx context.Context, commit, onto string) (Replayed, error)
	// Revert makes the inverse of the commits' changes, one after the other in the order
	// given, as one commit on top of onto. It keeps onto's .reef/, so the records of the
	// reverted requests stay.
	Revert(ctx context.Context, id string, commits []string, onto string) (Replayed, error)
	// RevertTree is the tree that Revert makes, or the conflict, with nothing kept. Export takes it.
	RevertTree(ctx context.Context, commits []string, onto string) (Replayed, error)
	// Merged returns the commit on main that carries the trailer
	// Reef-Request: <id>, if there is one.
	Merged(ctx context.Context, id string) (string, bool, error)
	// Merges lists every merge of a request on main, newest first, but for those that the
	// commit without holds ("": all of them).
	Merges(ctx context.Context, without string) ([]Merge, error)
	// Touching lists those of Merges that changed one of paths: files, or folders for all in them.
	Touching(ctx context.Context, without string, paths []string) ([]Merge, error)
	// ByHand are the commits on main's own line from one to another that change more than Reef's records,
	// newest first, with author and subject as they are.
	ByHand(ctx context.Context, from, to string) ([]api.HandCommit, error)
	// Merge puts one commit on main whose parent is onto (refused if main
	// isn't at onto) and whose tree is commit's tree plus the request's
	// record file at .reef/requests/<id>.md.
	Merge(ctx context.Context, m MergeSpec) (string, error)
	// Stage builds the commit Merge would put on main and keeps it, with
	// main untouched. It makes every check Merge makes.
	Stage(ctx context.Context, m MergeSpec) (string, error)
	// After: commit is old, or comes after it. An error when git couldn't look, or lacks one.
	After(ctx context.Context, commit, old string) (bool, error)
	// Back puts the request's branch, req/<id>, on commit again, which it was on before.
	Back(ctx context.Context, id, commit string) error
	// DropStage forgets the commit Stage kept for id (none is fine).
	DropStage(ctx context.Context, id string) error
	// Land moves main to staged, a commit Stage built for m, and to
	// nothing else: it refuses unless main is still at m.Onto and staged
	// is exactly the commit Stage builds for m now. A fast-forward.
	Land(ctx context.Context, m MergeSpec, staged string) (string, error)
	// Record puts the record file alone in a commit on main (a rejection).
	Record(ctx context.Context, m MergeSpec) (string, error)
	// File reads one file at a commit, by its path from the root, for the
	// files Reef itself obeys (runner-labels.yaml). fs.ErrNotExist when
	// there is none; ErrNotFile for anything but a regular file of at most
	// max bytes. Any other error is git's, and says nothing of the file.
	File(ctx context.Context, commit, path string, max int64) ([]byte, error)
	// ManifestKeys lists the unit manifests changed from one commit to
	// another whose protected keys (password-file, tls,
	// state-dir, audit, retain) changed, or that don't parse.
	ManifestKeys(ctx context.Context, from, to string) ([]KeyChange, error)
	// Declared is what the units' manifests say at commit about what they drive.
	Declared(ctx context.Context, commit string) (Declared, error)
	// CaseCollisions lists the names that one commit or the other holds
	// side by side, that a Mac or Windows disk takes for one, and that the
	// change from one commit to the other touches.
	CaseCollisions(ctx context.Context, from, to string) ([]CaseCollision, error)
	// Homes gives, by unit, the instances that any version of system.yaml had it on, up to
	// commit and without those that since holds ("": all).
	Homes(ctx context.Context, commit string) (map[string]map[string]bool, error)
	// OthersMayRun reports whether another instance may run units of this system, by what is saved here: a go-ahead,
	// or one version of system.yaml, up to commit, that names two instances.
	OthersMayRun(ctx context.Context, commit string) (bool, error)
}

// ErrNotFile is Workspace.File's error for a path that is there but isn't
// a regular file within the size limit.
var ErrNotFile = errors.New("not a regular file within the size limit")

// ErrBadName is Workspace.File's error for a path that no file of a unit may have (a colon, a .git in it). Another
// try has the same answer.
var ErrBadName = errors.New("not a name for a file")

// ErrSlowIngest is Ingest's error for a tree that it couldn't take in within its time limit.
// Its words are the reason that the request shows.
var ErrSlowIngest = errors.New("reading the change's files and writing them to the system repo took too long. Many or large files do that, or a slow disk. Try again, or ask for a change with fewer")

// KeyChange is one manifest whose protected keys changed, and how.
type KeyChange struct {
	Path string
	Why  string
	// Keeps is the card's line for a unit that the change only has keep more over a restart: no
	// protected key of Path changed otherwise, or another KeyChange says so. Why is empty then.
	Keeps string
	// New: the change adds the unit, so its key was not changed but set.
	New bool
}

// CaseCollision is two or more names in one tree that differ only in case, in
// how an accented letter is written (NFC or NFD), or in dots and spaces at the
// end of a name, which Windows drops.
type CaseCollision struct {
	Names   []string // the paths that clash, sorted; a directory ends in /
	Deleted []string // files at or under them that the change deletes, sorted
}

// Ingested is the result of Ingest.
type Ingested struct {
	Commit     string
	Tree       string
	Changed    []string  // paths changed against the parent
	Refused    []Refusal // paths ingest would not take
	Skipped    []string  // tool output and built binaries left out (gitws.Skip, ELF files), for the record
	Unexpected []string  // the skipped that aren't known tool output (ELF files): shown amber
	Questions  string    // QUESTIONS.md, as plain text; "" if none
	Plan       string    // PlanFile, the same
}

// Refusal is one path ingest would not take, and why.
type Refusal struct {
	Path string
	Why  string
}

// Replayed is the result of Rebase or Revert.
type Replayed struct {
	Commit   string
	Tree     string
	Conflict string   // the conflict, if the replay didn't apply; then Commit is ""
	Paths    []string // the files that the conflict is about, as far as git names them
	At       int      // from Revert and RevertTree: which of the commits the conflict is about
	Empty    bool     // from RevertTree: Tree is that of onto, so there is nothing to take out
}

// Merge is the commit on main that a request was merged by.
type Merge struct {
	ID     string // the request's
	Commit string
}

// MergeSpec is one commit on main.
type MergeSpec struct {
	ID       string
	Onto     string // main's HEAD the commit goes on; Merge refuses if main moved
	Commit   string // Merge: the commit whose tree goes on main; Record: ""
	Tree     string // Merge: Commit's tree as gated; Merge refuses a commit with another tree
	Record   []byte // .reef/requests/<id>.md
	Message  string // the subject line, written by Reef
	Trailers [][2]string
}

// GateSpec is one gate run on an export of an ingested commit.
type GateSpec struct {
	RequestID string
	Round     int
	Dir       string   // the export, read-only
	Units     []string // the units the change touches
	Changed   []string // every path the change touches; empty for an empty change
	Added     []string // the units that the change adds
	Removed   []string // the units whose manifest the change deletes
	// Unkept is what the units marked to be kept over a restart before the change, and nothing
	// kept (system.Unkept). Nil: not known.
	Unkept map[string]system.Marks
	// Links is what the units read of each other before the change (system.LinksOf), and Base an
	// export of that repo. Nil and "": not known, or neither repo has a link.
	Links *system.LinksBefore
	Base  string
	// Revert: a person asked to take a change out. Its units are checked
	// as always, but their screens aren't opened: that could take long.
	Revert bool
	// Look: only what the drawings are like is asked, of a tree that isn't the change's. The
	// tests don't run.
	Look bool
}

// Gate runs the gate in its sandbox.
type Gate interface {
	Run(ctx context.Context, spec GateSpec) ([]store.GateStep, error)
}

// ContextBuilder writes context.md for a round into dir (bound at
// /reef), from tree, a fresh export the agent hasn't touched yet.
type ContextBuilder interface {
	Build(ctx context.Context, r store.Request, tree, dir string) error
}

// EventSink takes the agent's events, for the request panel's stream.
type EventSink interface {
	Event(id string, round int, e Event)
}

// Diagrams reads the drawable models of one changed diagram file at two
// commits (naut diagram model, in a sandbox). It never returns an error: a
// naut that can't answer gives a side with a Fallback reason. It is slow, so
// the card never calls it; GET /requests/{id}/diagram does.
type Diagrams interface {
	Diagram(ctx context.Context, base, commit, path string) api.DiagramResponse
}

// LogicModels reads the drawable model of the program a unit's task runs, at
// a commit (naut diagram model and naut compose, in a sandbox). A task that
// does not exist is a not_found error; every other failure is a Diagram
// fallback with its reason.
type LogicModels interface {
	Logic(ctx context.Context, commit, unit, task string) (api.LogicDiagramResponse, error)
}

// DiagramFile reports whether a path is a file the diagram endpoint draws:
// a .ld, .fbd or .sfc file in a unit, where naut reads program and library
// files: the unit's root, lib/ at any depth (naut's stproject.LibDir), or
// programs/ (the convention). Never hmi/, tests/, tags/ or anything
// else, which naut ignores when it composes a project.
func DiagramFile(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".ld", ".fbd", ".sfc":
	default:
		return false
	}
	parts := strings.Split(path.Clean(p), "/")
	if len(parts) < 3 || parts[0] != "units" || path.Clean(p) != p {
		return false
	}
	return len(parts) == 3 || parts[2] == "lib" || parts[2] == "programs"
}
