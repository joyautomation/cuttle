package builder

import (
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/links"
	"github.com/joyautomation/cuttle/internal/store"
)

// linksOff is the flag of a change that brings or changes a links.yaml while no link gives a value
// (Builder.LinksOff), nil for any other.
func (b *Builder) linksOff(diffs []api.FileDiff) *store.Flag {
	if b.LinksOff == "" {
		return nil
	}
	var units, paths []string
	for _, d := range diffs {
		if u := UnitOf(d.Path); u != "" && d.Change != api.Deleted && d.Path == "units/"+u+"/"+links.Name {
			units, paths = append(units, u), append(paths, d.Path)
		}
	}
	if len(units) == 0 {
		return nil
	}
	return &store.Flag{Kind: store.FlagLinksOff, Severity: store.Amber, Paths: paths,
		Detail: "On this machine no value comes over a link yet: " + b.LinksOff + ". What " + strings.Join(units, ", ") + " reads of other units stays marked as not connected, and __Online FALSE."}
}

// withCuts is flags with those for the links that r, a revert, breaks, and for those that were broken before.
func withCuts(r store.Request, flags []store.Flag) []store.Flag {
	flags = slices.DeleteFunc(slices.Clone(flags), func(f store.Flag) bool { return f.Kind == store.FlagLinksCut || f.Kind == store.FlagLinksBroken })
	if old := r.OldCuts(); len(old) > 0 {
		flags = append(flags, store.Flag{Kind: store.FlagLinksBroken, Severity: store.Amber,
			Detail: "These links between units didn't work before this revert either. It doesn't mend them. " + strings.Join(old, "; ")})
	}
	cut := r.CutLinks()
	if len(cut) == 0 {
		return flags
	}
	return append(flags, store.Flag{Kind: store.FlagLinksCut, Severity: store.Red,
		Detail: "This revert breaks links between units. Don't go by their values until another change mends them. " + strings.Join(cut, "; ")})
}
