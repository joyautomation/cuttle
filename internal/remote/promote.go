package remote

import (
	"context"
	"errors"
	"fmt"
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

// MayLead says whether an instance could build with this remote: the server lets it push over its go-ahead last, which
// the repo has, and the CI answers for the server's main. Nothing moves. A server whose rules refuse the ref itself
// says so only to the push. main is the server's, "" for none.
func (r *Remote) MayLead(ctx context.Context, last string) (main string, err error) {
	if !oidRe.MatchString(last) {
		return "", errors.New("remote: bad go-ahead")
	}
	if err := r.atomic(ctx, last); err != nil {
		return "", fmt.Errorf("this instance can't push to the git server: %w", err)
	}
	srv, err := r.serverRefs(ctx)
	if err != nil {
		return "", err
	}
	if r.HasCI() && srv.main != "" {
		if _, err := r.CI(ctx, srv.main); err != nil {
			return "", fmt.Errorf("the CI can't be asked, so no change could go through: %w", err)
		}
	}
	return srv.main, nil
}
