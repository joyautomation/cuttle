package builder

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// A twin that must not run leaves the card with why; another fault leaves it
// with nothing, as the log has it.
func TestARefusedTwinIsSaidOnTheCard(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want []string
	}{
		"refused": {fmt.Errorf("twin x/lift: %w", &contract.TwinRefused{Unit: "lift", Why: "old naut"}), []string{"No twin was started: old naut"}},
		"other":   {errors.New("copying the unit: /var/lib/x"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, editLift)
			e.twins.err = c.err
			id := e.create("trip the pump", "lift")
			e.step()
			e.want(id, store.Review)
			links := e.b.TwinLinks(id)
			if c.want == nil {
				if len(links) != 0 {
					t.Fatalf("%+v", links)
				}
				return
			}
			if len(links) != 1 || links[0].Unit != "lift" || links[0].URL != "" || !slices.Equal(links[0].Notes, c.want) {
				t.Fatalf("%+v", links)
			}
		})
	}
}
