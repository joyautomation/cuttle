package runnerapi

import (
	"context"
	"io"
	"time"
)

// Caller is the runner a call came from, as its token says: the
// handlers resolve the bearer, and pass this on. Nothing in it is runner
// says.
type Caller struct {
	TokenID string
	Name    string
	Owner   string
	Auth    Auth
	// Scope is the token's, as runnertoken issued it ("" for a token
	// from before scopes: ScopeOf reads it from Auth).
	Scope Scope
	// Labels are the token's, as they were when the bearer was
	// looked up. The admin can change them while a take waits, so the
	// match reads them from the token record again.
	Labels []string
}

// EffectiveScope is c's scope, ScopeOf its token's: "" when the pair
// isn't allowed, and such a caller takes nothing.
func (c Caller) EffectiveScope() Scope { return ScopeOf(c.Scope, c.Auth) }

// UploadBody is an upload's body, as the handler hands it over.
type UploadBody struct {
	R    io.Reader
	Gzip bool // Content-Encoding: gzip
	// SetDeadline bounds the body's reads: it must finish by the lease's
	// deadline, and never go silent for UploadIdle. Nil when the connection can't take one.
	SetDeadline func(time.Time) error
}

// ContextFile is a round's stored context.tar, sent as is.
type ContextFile struct {
	io.ReadSeekCloser
	Size int64
}

// Server is the runner routes' whole reach: exactly six methods,
// implemented by the builder. The handlers hold one of these and no
// api.Service, so a runner token has no decision method to call. Errors
// are *Error; any other error is answered as internal.
type Server interface {
	// Take is the long poll: a lease, or nil for 204.
	Take(ctx context.Context, c Caller, b TakeBody) (*Lease, error)
	Heartbeat(ctx context.Context, c Caller, lease string, b HeartbeatBody) (HeartbeatAnswer, error)
	Release(ctx context.Context, c Caller, lease string, b ReleaseBody) error
	Context(ctx context.Context, c Caller, lease string, n int) (ContextFile, error)
	Events(ctx context.Context, c Caller, lease string, n int, evs []Event) error
	Upload(ctx context.Context, c Caller, lease string, n int, body UploadBody) (UploadAnswer, error)
}
