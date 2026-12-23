package gate

import (
	"context"
	"errors"
	"time"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

// Who may open screens, and when. Nothing here is called for a unit yet.

const (
	// requestTime is how long the browser may work for one request.
	requestTime = 15 * time.Minute
	// The browser is looked at again when the last look is this old. One that
	// failed was put right since, it may be.
	againFailed = 10 * time.Minute
	againPassed = 24 * time.Hour
)

// notNow is a reason that may be gone at the next render, and that says nothing
// about the browser itself.
type notNow struct{ error }

func (e notNow) Unwrap() error { return e.error }

// NotNow marks err as such a reason. What MayRender says always is one.
func NotNow(err error) error {
	if err == nil {
		return nil
	}
	return notNow{err}
}

// IsNotNow says whether NotNow marked err.
func IsNotNow(err error) bool {
	var n notNow
	return errors.As(err, &n)
}

func (b *Browser) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// turn waits until no one else uses the browser: a render may take as much
// memory as the check before it said is free. release may be called twice.
func (b *Browser) turn(ctx context.Context) (release func(), err error) {
	b.once.Do(func() { b.busy = make(chan struct{}, 1) })
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case b.busy <- struct{}{}:
		done := false
		return func() {
			if !done {
				done = true
				<-b.busy
			}
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// LookNow looks at the browser whatever is known of it, for serve's start.
func (b *Browser) LookNow(ctx context.Context) error {
	release, err := b.turn(ctx)
	if err != nil {
		return err
	}
	defer release()
	return b.look(ctx)
}

// look asks Look and keeps the answer, unless the look was cut short or
// something else than the browser was in the way. The caller has the turn.
func (b *Browser) look(ctx context.Context) error {
	err := b.Look(ctx)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !IsNotNow(err) {
		b.looked, b.found = b.now(), err
	}
	return err
}

// ready says why there can be no render now, nil when there can be one. The
// caller has the turn.
func (b *Browser) ready(ctx context.Context) error {
	if err := b.MayRender(); err != nil {
		return NotNow(err)
	}
	old, limit := b.now().Sub(b.looked), againPassed
	if b.found != nil {
		limit = againFailed
	}
	if b.looked.IsZero() || old < 0 || old >= limit {
		return b.look(ctx)
	}
	return b.found
}

// withBrowser waits for the browser, sees to it that it was looked at, and runs
// do. why says that there can be no render now: then do didn't run, and the unit
// isn't at fault. err is do's, or ctx's.
func (g *Gate) withBrowser(ctx context.Context, do func() error) (why, err error) {
	b := g.Browser
	if b == nil || b.Runner == nil || b.MayRender == nil || b.Look == nil {
		return errors.New("the gate has no browser"), nil
	}
	release, err := b.turn(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	why = b.ready(ctx)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if why != nil {
		return why, nil
	}
	return nil, do()
}

// renderTime is what the browser has worked for one request. Waiting for it, and
// looking at it, don't count.
type renderTime struct{ used time.Duration }

// enough says whether another unit's screens can be opened: a render that takes
// all the time it may must still fit. What a unit's render leads to, its repeat
// and the gate's own page, isn't refused later: without them there is no verdict.
func (t *renderTime) enough(one time.Duration) bool { return t.used+one <= requestTime }

// ownWord opens the gate's own page in a run of its own, for a verdict that asks
// for it: "done" when it opens as it must in a browser with all its walls, else what
// was wrong. It is the look that serve starts with, and its answer is kept: after a
// bad one no other unit is opened in this browser. The caller has it (withBrowser).
// Like every look it doesn't count as the request's time.
func (g *Gate) ownWord(ctx context.Context) (string, error) {
	err := g.Browser.look(ctx)
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "not done: " + err.Error(), nil
	}
	return "done", nil
}

// renderUnit opens the screens of the unit in dir and says how that ended. why
// is a fault of the machine: there is nothing to judge. The caller has the
// browser (withBrowser).
func (g *Gate) renderUnit(ctx context.Context, unit, dir string, t *renderTime) (r renderRun, why, err error) {
	from := g.Browser.now()
	o, bad, err := g.render(ctx, unit, dir, nil)
	t.used += max(0, g.Browser.now().Sub(from))
	switch {
	case ctx.Err() != nil:
		return r, nil, ctx.Err()
	case errors.Is(err, sandbox.ErrOOM):
		return renderRun{end: endMemory}, nil, nil
	case errors.Is(err, sandbox.ErrScopeKilled): // by whom, nobody can say: it gave no answer
		return renderRun{end: endAnswer, code: 137}, nil, nil
	case err != nil:
		return r, err, nil
	case bad != nil && bad.Diagnostics[0].ID == timeoutID:
		return renderRun{end: endTime}, nil, nil
	case bad != nil:
		return renderRun{end: endOutput}, nil, nil
	}
	return renderRun{end: endAnswer, code: o.code, out: o.out}, nil, nil
}
