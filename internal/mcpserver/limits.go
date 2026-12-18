package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// The limits that one token's calls count against.
const (
	maxRequests = 300 // HTTP requests of any kind in a window
	maxCalls    = 60  // tool calls in a window
	maxWrites   = 10  // calls of a writing tool in a window, refused ones too
	maxAtOnce   = 4   // tool calls running
	window      = time.Minute
)

// slotWait is how long a call over maxAtOnce waits for a place: a client
// may send several reads at once. A variable for the test.
var slotWait = 10 * time.Second

// limits counts each token's calls, by its name: only a valid token gets
// this far, and no two live ones share a name, so the map stays small.
type limits struct {
	mu sync.Mutex
	by map[string]*usage
}

type usage struct {
	requests, calls, writes []time.Time
	slots                   chan struct{}
}

// of is the usage of token. The caller holds mu.
func (l *limits) of(token string) *usage {
	u := l.by[token]
	if u == nil {
		if l.by == nil {
			l.by = map[string]*usage{}
		}
		u = &usage{slots: make(chan struct{}, maxAtOnce)}
		l.by[token] = u
	}
	return u
}

// take counts one more in ts, or returns how long until there is room.
func take(ts *[]time.Time, max int, now time.Time) time.Duration {
	keep := (*ts)[:0]
	for _, t := range *ts {
		if now.Sub(t) < window {
			keep = append(keep, t)
		}
	}
	*ts = keep
	if len(keep) >= max {
		return window - now.Sub(keep[0])
	}
	*ts = append(keep, now)
	return 0
}

// request counts an HTTP request of any kind. Over the limit, it returns
// how long to wait.
func (l *limits) request(token string, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return take(&l.of(token).requests, maxRequests, now)
}

// tool counts a tool call, of a writing tool or not, and takes one of the
// token's places, waiting a little for it. done gives the place back.
func (l *limits) tool(ctx context.Context, token string, writes bool, now time.Time) (done func(), err error) {
	l.mu.Lock()
	u := l.of(token)
	max, what := maxCalls, "calls"
	wait := take(&u.calls, maxCalls, now)
	if wait == 0 && writes {
		max, what = maxWrites, "calls that write"
		wait = take(&u.writes, maxWrites, now)
	}
	l.mu.Unlock()
	if wait > 0 {
		return nil, fmt.Errorf("over %d %s a minute: wait %d s", max, what, int(wait/time.Second)+1)
	}
	t := time.NewTimer(slotWait)
	defer t.Stop()
	select {
	case u.slots <- struct{}{}:
		return func() { <-u.slots }, nil
	case <-ctx.Done():
		return nil, errors.New("the call was cancelled")
	case <-t.C:
		return nil, fmt.Errorf("%d calls are running already: wait for one to end", maxAtOnce)
	}
}
