package builder

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// A twin that didn't start leaves the card with why, naut's words apart, and
// says that the request has no twin at all, whatever the fault.
func TestARefusedTwinIsSaidOnTheCard(t *testing.T) {
	no := &contract.TwinRefused{Unit: "lift", Why: "naut ended before it answered.", Naut: "bad key"}
	said := contract.TwinNote{Text: "No twin was started for any unit of this request: naut ended before it answered.", Naut: "bad key"}
	other := errors.New("copying the unit: /var/lib/x")
	for name, c := range map[string]struct {
		err  error
		want contract.TwinNote
	}{
		"refused":               {fmt.Errorf("twin x/lift: %w", no), said},
		"refused behind others": {errors.Join(other, fmt.Errorf("twin x/lift: %w", no)), said},
		"other":                 {other, contract.TwinNote{Text: "No twin was started for any unit of this request: the log of cuttle serve says why."}},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t, editLift)
			e.twins.err = c.err
			id := e.create("trip the pump", "lift")
			e.step()
			e.want(id, store.Review)
			links := e.b.TwinLinks(id)
			if len(links) != 1 || links[0].Unit != "lift" || links[0].URL != "" || !slices.Equal(links[0].Notes, []contract.TwinNote{c.want}) {
				t.Fatalf("%+v", links)
			}
		})
	}
}
