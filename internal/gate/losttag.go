package gate

import (
	"fmt"
	"strings"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
)

// unboundID and unbound are how naut check says that a drawn screen shows a tag which the unit
// doesn't declare: one warning among others of that ID, "<file>: <where> binds <tag>, which ...".
const (
	unboundID = "mimics/warning"
	unbound   = ", which this manifest doesn't declare"
)

// lostTagsNamed is how many places the notice names.
const lostTagsNamed = 5

// lostTags is the notice for a revert that leaves a screen with a tag which the unit doesn't
// have then: a later change put it on the screen, and the revert takes the tag away. naut hmi
// build refuses such a screen in words of its own; the person who decides is told what it is.
func lostTags(diags []store.Diagnostic) []store.Diagnostic {
	var at []string
	for _, d := range diags {
		if d.ID != unboundID {
			continue
		}
		if where, _, ok := strings.Cut(d.Message, unbound); ok {
			at = append(at, where)
		}
	}
	if len(at) == 0 {
		return nil
	}
	more := ""
	if n := len(at) - lostTagsNamed; n > 0 {
		at, more = at[:lostTagsNamed], fmt.Sprintf("; and %d more", n)
	}
	return notices(builder.ScreenLostTag, []string{clip("With this revert, a screen shows a tag that the unit doesn't have: "+strings.Join(at, "; ")+more+
		". Take it off the screen first, with a change of its own.", maxMessage)})
}
