package builder

import (
	"context"
	"regexp"

	"github.com/joyautomation/cuttle/internal/store"
)

// commitID is a whole commit id. GitFix puts nothing else into a command.
var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// GitFix is what somebody who may change main at the git server types in their clone of it, so
// that the revert r gets through, a command each. ours is the newest commit that Cuttle knows
// the server's main had. None: there is nothing that a command puts right, or an id is missing.
//
// The refs have their full names: a tag called main would make a short one fail.
func GitFix(r store.Request, ours string) []string {
	g := r.Remote
	if g == nil || g.MainPushed || !store.ValidID(r.ID) {
		return nil
	}
	var fetch []string
	if g.Phase == store.RemoteWaiting { // Cuttle's branch is there, with ours below it
		fetch = []string{"git fetch origin refs/heads/" + remoteBranch(r.ID)}
	}
	switch {
	case g.Trouble == store.TroubleDiverged && commitID.MatchString(g.Theirs) && commitID.MatchString(ours):
		// What somebody put on main stays, on a branch of its own. The lease refuses when
		// main has moved once more since Cuttle looked.
		return append(fetch,
			"git fetch origin refs/heads/main",
			"git push origin "+g.Theirs+":refs/heads/by-hand-"+g.Theirs[:12],
			"git push --force-with-lease=refs/heads/main:"+g.Theirs+" origin "+ours+":refs/heads/main")
	case g.Trouble == store.TroubleRefused && r.State == store.Applying && fetch != nil && commitID.MatchString(r.Merge):
		// This very commit, and no merge of the branch: that would be a commit of the
		// server's own, and main one that somebody changed.
		return append(fetch, "git push origin "+r.Merge+":refs/heads/main")
	}
	return nil
}

// gitFix is GitFix with what the store and main know.
func (b *Builder) gitFix(ctx context.Context, r store.Request) ([]string, error) {
	if b.Remote == nil || r.Remote == nil || r.State != store.Approved && r.State != store.Applying {
		return nil, nil
	}
	ours := ""
	if r.Remote.Trouble == store.TroubleDiverged {
		all, err := b.Store.List()
		if err != nil {
			return nil, err
		}
		has := map[string]bool{}
		for _, x := range all {
			has[x.ID] = pushed(x)
		}
		merges, err := b.WS.Merges(ctx, "")
		if err != nil {
			return nil, err
		}
		for _, m := range merges { // newest first
			if has[m.ID] {
				ours = m.Commit
				break
			}
		}
	}
	return GitFix(r, ours), nil
}
