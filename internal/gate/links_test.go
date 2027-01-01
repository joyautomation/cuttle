package gate

import (
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/system"
)

// The system check of a revert knows which links main had broken: it asks about no others.
func TestARevertsCheckKnowsWhatWasBroken(t *testing.T) {
	old := checkSystem
	defer func() { checkSystem = old }()
	var got system.Change
	checkSystem = func(_ string, ch system.Change) ([]system.Finding, error) {
		got = ch
		return nil, nil
	}
	g, exp := setup(t, map[string]map[string]string{"u": unitFiles(nil)})
	was := &system.LinksBefore{Broken: []string{"units/u: x"}}
	if _, err := g.Run(t.Context(), builder.GateSpec{Dir: exp, Units: []string{"u"}, Changed: []string{"units/u/x"}, Revert: true, Links: was, Unkept: map[string]system.Marks{}}); err != nil {
		t.Fatal(err)
	}
	if !got.Revert || got.Links != was || got.Unkept != nil {
		t.Errorf("%+v", got)
	}
}
