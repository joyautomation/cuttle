package main

import (
	"context"

	"github.com/joyautomation/cuttle/internal/crashlock"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

// Every runner that a test here starts in subscription mode runs the real core check,
// and internal/sandbox's tests crash programs for the host's handler meanwhile.
func init() {
	check := coreCheck
	coreCheck = func(ctx context.Context, b *sandbox.Bwrap) error {
		release, err := crashlock.Hold()
		if err != nil {
			return err
		}
		defer release()
		return check(ctx, b)
	}
}
