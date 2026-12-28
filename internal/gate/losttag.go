package gate

import (
	"fmt"
	"strings"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
)

// unbound is how naut check says that a drawn screen has a tag which the unit doesn't declare, by
// the ID: "<file>: <where> binds <tag>, which ...", one among others of that ID. It warns of a tag
// that is only shown; one that a button, a toggle or a setpoint writes is an error.
var unbound = map[string]string{
	"mimics/warning": ", which this manifest doesn't declare",
	"mimics/error":   ", which the project doesn't declare",
}

// lostTagsNamed is how many places the notice names.
const lostTagsNamed = 5

// lostTags is the notice for a revert that leaves a screen with a tag which the unit doesn't
// have then: a later change put it on the screen, and the revert takes the tag away. naut hmi
// build refuses such a screen in words of its own; the person who decides is told what it is.
func lostTags(diags []store.Diagnostic) []store.Diagnostic {
	var at []string
	for _, d := range diags {
		said := unbound[d.ID]
		if said == "" {
			continue
		}
		if where, _, ok := strings.Cut(d.Message, said); ok {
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
	return notices(builder.ScreenLostTag, []string{clip("With this revert, a screen uses a tag that the unit doesn't have: "+strings.Join(at, "; ")+more+
		". Take it off the screen first, with a change of its own.", maxMessage)})
}
