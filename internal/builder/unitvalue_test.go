package builder

import (
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/unitvalue"
)

// What a person may set is on the card's list, also of a unit that is too large for either: the two readers stop
// at the same tag.
func TestEachValueToSetIsOnTheCardsList(t *testing.T) {
	tags := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "- {name: T%d, role: state, init: 1}\n", i)
		}
		return b.String()
	}
	const alarms = "alarms:\n  defaults: {on-delay: 5s}\n  defs:\n  - {id: last, tag: T, on-delay: 1s}\n"
	const sp = "- {name: SP, role: setpoint, init: 1.5, min: 0, max: 2}\n"
	for _, c := range []struct {
		name            string
		manifest, file  string
		offered         []string
		notReadInFullBy int // the card's notes
	}{
		{"a small one", "tag-files: [t.yaml]\n" + alarms, sp, []string{"SP init", "SP min", "SP max", " on-delay", "last on-delay"}, 0},
		{"just fits", alarms + "tags:\n" + tags(maxStandsRead-2), "", []string{" on-delay", "last on-delay"}, 0},
		{"no room for the alarm", alarms + "tags:\n" + sp + tags(maxStandsRead-2), "", nil, 1},
		{"no room for the defaults", "tag-files: [t.yaml]\n" + alarms, sp + tags(maxStandsRead-1), []string{"SP init", "SP min", "SP max"}, 1},
		{"a tag file that is too long", "tag-files: [t.yaml]\n" + alarms, sp + tags(maxStandsRead), nil, 1},
		{"a row that is none", "tag-files: [t.yaml]\n", sp + "- 5\n", nil, 1},
	} {
		get := func(name string, _ int64) ([]byte, error) {
			switch name {
			case "nautilus.yaml":
				return []byte(c.manifest), nil
			case "t.yaml":
				return []byte(c.file), nil
			}
			return nil, fs.ErrNotExist
		}
		card := readValues(get)
		if len(card.notes) != c.notReadInFullBy {
			t.Errorf("%s: the card's notes: %q", c.name, card.notes)
		}
		var offered []string
		for _, v := range unitvalue.Read(get).Values {
			offered = append(offered, v.Name+" "+v.Key)
			if !slices.ContainsFunc(card.rows, func(d declared) bool {
				return d.kind == v.Kind && d.name == v.Name && d.file == v.File && d.sets[v.Key] == v.Now
			}) {
				t.Errorf("%s: %s is offered, and the card's list doesn't have it", c.name, v.ID)
			}
		}
		slices.Sort(offered)
		slices.Sort(c.offered)
		if !slices.Equal(offered, c.offered) {
			t.Errorf("%s: offered %q, want %q", c.name, offered, c.offered)
		}
	}
}
