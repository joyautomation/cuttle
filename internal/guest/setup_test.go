package guest

import (
	"errors"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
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
	vm := "apple"
	if os.Getenv("CUTTLE_TEST_FIREWALL") != "" {
		vm = "microsoft"
		// What a guest for Hyper-V has beyond the others. (CI's machine only has the
		// name: no UEFI and none of Hyper-V's devices.)
		for what, f := range map[string]func() error{"no filter": h.checkNoFilter, "programs": h.checkDaemons, "sockets to the host": h.checkVsock, "sockets of the kernel's own": h.checkFamilies, "one number": h.checkOneUID} {
			if err := f(); err != nil {
				t.Errorf("%s: %v", what, err)
			}
		}
	}
	h.kinds = []Kind{{Name: "vm", VM: vm}}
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

// The runner's look for sockets that the guest's firewall can't stop, with the
// real kernel. CUTTLE_TEST_FAMILIES is the family that the runner must name, or
// "none" when it must pass.
func TestFamiliesFromTheSetup(t *testing.T) {
	want := os.Getenv("CUTTLE_TEST_FAMILIES")
	if want == "" {
		t.Skip("only in a guest that guest-setup made for Hyper-V")
	}
	err := ThisHost().checkFamilies()
	t.Logf("%s: %v", want, err)
	if want == "none" {
		if err != nil {
			t.Error(err)
		}
	} else if err == nil || !strings.Contains(err.Error(), "can open sockets of the family "+want+",") {
		t.Errorf("want a refusal for %s, got: %v", want, err)
	}
}

// The runner's look at the guest's firewall, with the real one, as the
// runner's account. CUTTLE_TEST_FIREWALL says what must be the case:
//
//	on        the rules are loaded, and the kernel has SMC
//	off       they aren't: the control, without which "on" proves nothing
//	old       the last rule only knows numbers from 1000: TCP is refused, and SMC gets out
//	last      only the last rule is so: SMC gets out, and the account may not answer it
//	blocked   the rules are loaded, and the kernel can't load SMC
//	noinput   the same with an older script's rules, which have none for what comes in
func TestFirewallFromTheSetup(t *testing.T) {
	state, cuttle := os.Getenv("CUTTLE_TEST_FIREWALL"), os.Getenv("CUTTLE_TEST_CUTTLE")
	if state == "" {
		t.Skip("only in a guest that guest-setup made for Hyper-V")
	}
	at, done, err := listen()
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	tcp, smc := connect(unix.AF_INET, netip.Addr{}, at, probeTimeout), connect(unix.AF_SMC, netip.Addr{}, at, probeTimeout)
	t.Logf("%s: TCP: %v; SMC: %v", state, tcp, smc)
	refused := func(err error) bool { return errors.Is(err, syscall.EHOSTUNREACH) }
	var ok bool
	switch state {
	case "on":
		ok = refused(tcp) && refused(smc)
	case "off":
		ok = tcp == nil && smc == nil
	case "old":
		ok = refused(tcp) && smc == nil
	case "last":
		ok = refused(tcp) && errors.Is(smc, os.ErrDeadlineExceeded)
	case "blocked", "noinput":
		ok = refused(tcp) && errors.Is(smc, errNoFamily)
	default:
		t.Fatalf("no such state: %q", state)
	}
	if !ok {
		t.Errorf("%s: TCP: %v; SMC: %v", state, tcp, smc)
	}
	h := ThisHost()
	g := &Guest{host: h, Reach: Reach{Cuttle: cuttle}}
	err = g.checkEgress(t.Context())
	t.Logf("the runner's check: %v", err)
	if hole := map[string]string{"off": "can reach this guest itself (", "old": "can reach this guest itself, by SMC (",
		"last": "to this guest itself, by SMC (", "noinput": "has no rules for what comes in, so another computer can connect to programs here: run `cuttle guest-setup`'s script again"}[state]; hole != "" {
		if err == nil || !strings.Contains(err.Error(), hole) {
			t.Errorf("%s: the runner's check says: %v", state, err)
		}
	} else if err != nil {
		t.Error(err)
	}
}
