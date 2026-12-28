package builder

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/joyautomation/cuttle/internal/store"
)

// commitID is a whole commit id. GitFix puts nothing else into a command.
var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// GitFix is what somebody who may change main at the git server types in their clone of it, so
// that the revert r gets through. ours is the newest commit that Cuttle knows the server's
// main had. "": there is nothing that a command puts right, an id is missing, or Cuttle's
// branch isn't known to be there, and then a clone may not have the commit.
//
// It is one line, joined with &&. As lines of their own, a shell runs the last one, which
// moves main, also when the one that keeps what was there failed. A shell that doesn't know
// && refuses all of it.
//
// The refs have their full names: a tag called main would make a short one fail.
func GitFix(r store.Request, ours string) string {
	g := r.Remote
	if g == nil || g.MainPushed || !store.ValidID(r.ID) || g.AtBranch == "" {
		return ""
	}
	fetch := "git fetch origin refs/heads/" + remoteBranch(r.ID)
	own := g.AtBranch == r.Merge || g.AtBranch == g.Staged // the revert, with ours below it
	switch {
	case g.Trouble == store.TroubleDiverged && commitID.MatchString(g.Theirs) && commitID.MatchString(ours) && (own || g.AtBranch == ours):
		// What somebody put on main stays, on a branch of its own. The lease refuses when
		// main has moved once more since Cuttle looked.
		return strings.Join([]string{fetch,
			"git fetch origin refs/heads/main",
			"git push origin " + g.Theirs + ":refs/heads/by-hand-" + g.Theirs[:12],
			"git push --force-with-lease=refs/heads/main:" + g.Theirs + " origin " + ours + ":refs/heads/main"}, " && ")
	case g.Trouble == store.TroubleRefused && r.State == store.Applying && g.AtBranch == r.Merge && commitID.MatchString(r.Merge):
		// This very commit, and no merge of the branch: that would be a commit of the
		// server's own, and main one that somebody changed.
		return fetch + " && git push origin " + r.Merge + ":refs/heads/main"
	}
	return ""
}

// gitFix is GitFix with what the store and main know.
func (b *Builder) gitFix(ctx context.Context, r store.Request) (string, error) {
	if b.Remote == nil || r.Remote == nil || r.State != store.Approved && r.State != store.Applying {
		return "", nil
	}
	ours := ""
	if r.Remote.Trouble == store.TroubleDiverged {
		var err error
		if ours, err = b.ours(ctx); err != nil {
			return "", err
		}
	}
	return GitFix(r, ours), nil
}

// ours is the newest merge on main whose push got through, "" for none.
func (b *Builder) ours(ctx context.Context) (string, error) {
	all, err := b.Store.List()
	if err != nil {
		return "", err
	}
	has := map[string]bool{}
	for _, x := range all {
		has[x.ID] = pushed(x)
	}
	merges, err := b.WS.Merges(ctx, "")
	if err != nil {
		return "", err
	}
	for _, m := range merges { // newest first
		if has[m.ID] {
			return m.Commit, nil
		}
	}
	return "", nil
}

// keepOurs puts ours up as the branch of the approved revert id, which found main changed by
// hand before its own commit went up: main may have been replaced there, and then no clone
// has ours. Its record exists by now, so the branch goes away with it. It isn't the revert's
// upload: Phase stays, and nothing asks CI about it. The revert's own upload replaces it.
//
// It is pushed at every try, also when AtBranch says that it is there: somebody may have
// deleted or replaced it since, or the git server may be another one. The push isn't forced,
// so a commit of somebody's stays, and the card then has no commands.
func (b *Builder) keepOurs(ctx context.Context, id string) error {
	r, err := b.Store.Get(id)
	if err != nil || r.Remote == nil || r.Remote.Phase != store.RemoteFailed {
		return err // its own commit is up
	}
	ours, err := b.ours(ctx)
	if err != nil {
		b.Logf("builder: %s: which commit the git server's main had is unread: %v", id, err)
		return nil
	}
	if ours == "" {
		return nil
	}
	err = b.ask(ctx, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, revertAsks)
		defer cancel()
		return b.Remote.KeepBranch(ctx, id, ours)
	})
	if errors.Is(err, errPutOff) {
		return err
	}
	if err != nil {
		b.Logf("builder: %s: pushing the branch that the git commands need: %v", id, err)
	}
	_, uerr := b.Store.Update(id, func(x *store.Request) error {
		if err := stillGoing(*x, r); err != nil {
			return err
		}
		if x.Remote == nil {
			return &store.WrongStateError{State: x.Shown(), Why: "it has moved on"}
		}
		if err != nil {
			x.Remote.AtBranch = ""
			x.Remote.Detail += noBranch(id) + ": " + shortText(err.Error())
			return nil
		}
		x.Remote.AtBranch = ours
		return nil
	})
	return uerr
}

// noBranch says on the card why there are no commands.
func noBranch(id string) string {
	return ". The branch " + remoteBranch(id) + ", which the git commands to put this right need, didn't get there either"
}
