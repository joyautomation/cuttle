package remote

import (
	"context"
	"errors"
)

// PushOver puts the go-ahead commit k on the server where it has last, and leaves main as it is: how another
// instance becomes the builder. Nothing else is overwritten. A push that failed may have landed, and one that
// worked may have been followed by another: so the caller asks the server what it has now, whatever this gives.
func (r *Remote) PushOver(ctx context.Context, k, last string) error {
	if !oidRe.MatchString(k) || !oidRe.MatchString(last) {
		return errors.New("remote: bad go-ahead")
	}
	_, err := r.runPush(ctx, "--no-follow-tags", "--atomic", "--force-with-lease="+goRef+":"+last, r.cfg.URL, k+":"+goRef)
	if ge, ok := err.(*gitErr); ok && ctx.Err() == nil {
		return refusal(ge)
	}
	return err
}
