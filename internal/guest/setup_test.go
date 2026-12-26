package guest

import (
	"os"
	"slices"
	"testing"
)

// The checks of the account and of the disk, with the real sudo, user manager
// and user database, in a guest that `cuttle guest-setup` made. CI runs this
// there as the runner's account. The mounts aren't checked: no kind has its
// list yet.
func TestGuestFromTheSetup(t *testing.T) {
	if os.Getenv("CUTTLE_TEST_GUEST") != "1" {
		t.Skip("only in a guest that guest-setup made")
	}
	h := ThisHost()
	h.kinds = []Kind{{Name: "vm", VM: "apple"}}
	g, err := h.Declare(t.Context(), "vm")
	if err != nil {
		t.Fatal(err)
	}
	if err := g.checkRoot(t.Context()); err != nil {
		t.Errorf("the account: %v", err)
	}
	text, err := h.read(mountinfo)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := parseMounts(text)
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := g.checkState(home, ms); err != nil {
		t.Errorf("the disk: %v", err)
	}
	if i := slices.IndexFunc(ms, func(m mount) bool { return hostShare(m.fstype) }); i >= 0 {
		t.Errorf("a folder of the host is mounted: %+v", ms[i])
	}
}
