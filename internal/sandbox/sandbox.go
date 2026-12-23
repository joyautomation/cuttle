// Package sandbox runs untrusted work under bubblewrap.
//
// This file is the contract other packages build against: the twin runner
// starts naut run through a Runner with the Twin profile, and the
// gate naut check with the Gate profile. Bwrap (bwrap.go) is the real
// Runner; Unsafe is for tests only.
package sandbox

import (
	"context"
	"io"
	"os"
	"time"
)

// Profile is one of the four sandboxes. The profile, not the
// caller, decides the namespaces, the seccomp filter, the read-only system
// binds, the network and the base environment. A Spec can only add to
// what its profile allows.
type Profile string

const (
	Agent Profile = "agent" // the agent's tree rw, context.md ro; network: the model proxy only
	Gate  Profile = "gate"  // an export ro, a scratch dir; no network
	Twin  Profile = "twin"  // an export ro, a scratch state dir; no network; reached by a forward
	// Render is naut check with a browser (Bwrap.Browser): an export ro,
	// nothing writable, no network but its own loopback. The page's script is
	// the agent's, and can read and print every file in here.
	Render Profile = "render"
)

// Bind maps a host path into the sandbox.
type Bind struct {
	Src string // host path, absolute
	Dst string // sandbox path, absolute
}

// Direction is which side of a Forward listens.
type Direction string

const (
	// In: the host connects to Socket and reaches 127.0.0.1:Port inside
	// (the proxy reaching a twin's naut run).
	In Direction = "in"
	// Out: the sandbox connects to 127.0.0.1:Port and reaches Socket on the
	// host (the agent reaching the model proxy).
	Out Direction = "out"
)

// Forward joins a loopback port inside the sandbox to a unix socket outside.
// The sandbox has no other network. For an In forward, the Runner creates
// Socket before Start returns, so the caller can dial it at once; every
// Runner, the dev one included, behaves the same way.
type Forward struct {
	Dir    Direction
	Port   int    // inside, on 127.0.0.1
	Socket string // outside, a unix socket path the Runner creates (In) or binds in (Out)
}

// Limits caps a sandbox's resources (systemd-run --user --scope, and tmpfs
// sizes). Zero means the profile's default.
type Limits struct {
	CPUQuotaPercent int // 100 = one CPU
	MemoryBytes     int64
	TasksMax        int
	TmpBytes        int64 // the size of the /tmp and $HOME tmpfs
	// DiskBytes and DiskFiles cap what the ReadWrite binds may hold; the
	// bwrap runner's watchdog kills the sandbox past either.
	DiskBytes int64
	DiskFiles int64
}

// Spec is one process to run.
type Spec struct {
	Profile   Profile
	Argv      []string          // Argv[0] is a path inside the sandbox
	Env       map[string]string // added to the profile's base allowlist; never inherited
	ReadOnly  []Bind
	ReadWrite []Bind // agent: its tree; gate and twin: scratch dirs only (the twin's state and retain dir)
	Dir       string // working directory inside the sandbox
	Forwards  []Forward
	Limits    Limits
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	// TokenPipe is the read end of a pipe the caller made and filled
	// (subscription mode): the command gets it as its fd 4, and no
	// other process in the sandbox does. Agent profile only, with an Out
	// forward: before the helper passes that forward's first connection
	// (no tool runs before the CLI's first request), it checks that the
	// pipe is empty, that the command's fd 4 is close-on-exec and that its
	// core limit is 1, and ends the run if not (exit PrecheckFailed). Start
	// doesn't close it: the caller closes its copy once Start returns.
	TokenPipe *os.File
	// Hosts are names the sandbox's /etc/hosts maps to 127.0.0.1 (the
	// relay's name). Agent profile only.
	Hosts []string
}

// PrecheckFailed is the exit code of a run the helper ended because the
// TokenPipe check failed.
const PrecheckFailed = 122

// Handle is a running sandboxed process.
type Handle interface {
	// Wait waits for the process to exit and returns its exit code.
	Wait() (exitCode int, err error)
	// Stop sends SIGTERM, then SIGKILL after grace if it is still running,
	// and tears down the scope and the forwards. It waits for the end, however
	// long that takes: End has a limit.
	Stop(grace time.Duration) error
}

// DefaultGrace is the wait between SIGTERM and SIGKILL.
const DefaultGrace = 10 * time.Second

// Runner starts sandboxed processes.
type Runner interface {
	Start(ctx context.Context, spec Spec) (Handle, error)
}
