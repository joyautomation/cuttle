package gatebrowser

import (
	"errors"
	"fmt"
	"time"
)

// Public bugs in an old Chrome are half of a way out of the sandbox. So an old
// browser isn't used at all, and there is no setting for it. The days count
// from the pin's release date.
const (
	WarnDays = 60
	StopDays = 90
)

var (
	// ErrTooOld: the browser is StopDays old or more.
	ErrTooOld = errors.New("too old")
	// ErrClock: the clock stands before the day the browser was released, so it
	// can't tell the browser's age.
	ErrClock = errors.New("the machine's clock is wrong")
)

// Days is the browser's age at now, in whole days.
func (p Pin) Days(now time.Time) int { return int(now.Sub(p.Released.Time).Hours()) / 24 }

// MayRender is asked before every render, since Cuttle runs for months: nil, or
// an error with ErrTooOld or ErrClock in it. now is the time.
func (p Pin) MayRender(now time.Time) error {
	released := p.Released.Format(time.DateOnly)
	if now.Before(p.Released.Time) {
		return fmt.Errorf("%w: it says %s, and the browser was released on %s", ErrClock, now.UTC().Format(time.DateOnly), released)
	}
	if d := p.Days(now); d >= StopDays {
		return fmt.Errorf("Chrome %s is %w: it was released on %s, %d days ago, and is used for %d days", p.Version, ErrTooOld, released, d, StopDays)
	}
	return nil
}
