package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/cuttle/internal/guest"
)

// runRunner on a host made of files, which change may change: what it exits
// with, what it says, and the bodies with which it asked for work.
func runOnHost(t *testing.T, change func(*guest.Host), kernel, vm string, args ...string) (code int, said string, takes []string) {
	t.Helper()
	dir := t.TempDir()
	write := func(p, s string, mode os.FileMode) string {
		p = filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("root/proc/sys/kernel/osrelease", kernel, 0o644)
	write("root/proc/self/mountinfo", "22 1 254:1 / / rw - ext4 /dev/vda1 rw\n", 0o644)
	old := thisHost
	t.Cleanup(func() { thisHost = old })
	thisHost = func() *guest.Host {
		h := guest.ThisHost()
		h.Root = filepath.Join(dir, "root")
		h.VM = func(context.Context) (string, error) { return vm, nil }
		h.Container = func(context.Context) (string, error) { return "none", nil }
		if change != nil {
			change(h)
		}
		return h
	}
	var mu sync.Mutex
	// The first take ends the runner, if it gets that far.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		takes = append(takes, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"code":"unauthenticated","message":"no"}}`)
	}))
	defer srv.Close()
	token := write("token", "cuttle_rt_"+strings.Repeat("a", 43)+"\n", 0o600)
	naut := write("naut", "#!/bin/sh\necho nautilus 0.0.0-test\n", 0o755)
	agent := write("agent", "#!/bin/sh\n", 0o755)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	out := make(chan string)
	go func() { b, _ := io.ReadAll(r); out <- string(b) }()
	code = runRunner(append([]string{"--server", srv.URL, "--token-file", token, "--state", filepath.Join(dir, "state"), "--naut", naut, "--fake-agent", agent}, args...))
	os.Stderr = stderr
	w.Close()
	mu.Lock()
	defer mu.Unlock()
	return code, <-out, takes
}

func TestRunnerInAGuest(t *testing.T) {
	const wsl = "6.6.87.2-microsoft-standard-WSL2"
	for _, c := range []struct {
		what, kernel, vm string
		args             []string
		code             int
		takes            bool
		says, not        string
	}{
		{"an ordinary Linux", "6.8.0-49-generic", "none", nil, exitStopTaken, true, "taking from", "guest"},
		{"a cloud VM", "6.17.0-1010-azure", "microsoft", nil, exitStopTaken, true, "taking from", "guest"},
		{"WSL", wsl, "microsoft", nil, exitStopTaken, true, "WARNING: this is WSL", "--guest"},
		{"a Mac's VM", "6.8.0-49-generic", "apple", nil, exitGuest, false, "this is a virtual machine on a Mac", "taking from"},
		{"a Mac's VM, declared", "6.8.0-49-generic", "apple", []string{"--guest=lima"}, exitGuest, false, "--guest=lima isn't ready: ", "taking from"},
		{"a Mac's VM, declared, with the switch", "6.8.0-49-generic", "apple", []string{"--guest=lima", "--guest-untried"}, exitGuest, false, "WARNING: --guest-untried: ", "isn't ready: "},
		{"the switch, and not a Mac's", "6.8.0-49-generic", "none", []string{"--guest=lima", "--guest-untried"}, exitGuest, false, `"none"`, "taking from"},
		{"the switch without a guest", "6.8.0-49-generic", "none", []string{"--guest-untried"}, 2, false, "--guest-untried is for a runner with --guest only", "taking from"},
		{"the switch on Hyper-V", "6.8.0-49-generic", "microsoft", []string{"--guest=hyperv", "--guest-untried"}, 2, false, "and hyperv isn't one", "taking from"},
		{"declared, and not one", "6.8.0-49-generic", "none", []string{"--guest=lima"}, exitGuest, false, `"none"`, "taking from"},
		{"WSL, declared as a kind", wsl, "microsoft", []string{"--guest=wsl"}, 2, false, "no such kind", "taking from"},
		{"WSL, declared as a Mac's", wsl, "apple", []string{"--guest=lima"}, exitGuest, false, "--guest=lima: this is WSL", "taking from"},
		{"no such kind", "6.8.0-49-generic", "none", []string{"--guest=docker"}, 2, false, "lima", "taking from"},
		{"an empty kind", "6.8.0-49-generic", "none", []string{"--guest="}, 2, false, "lima", "taking from"},
		{"declared as Hyper-V's, and not one", "6.8.0-49-generic", "kvm", []string{"--guest=hyperv"}, exitGuest, false, `"kvm"`, "taking from"},
		{"WSL, declared as Hyper-V's", wsl, "microsoft", []string{"--guest=hyperv"}, exitGuest, false, "--guest=hyperv: ", "taking from"},
		{"--egress-probe without a guest", "6.8.0-49-generic", "none", []string{"--egress-probe=192.0.2.1:22"}, 2, false, "--guest=hyperv only", "taking from"},
		{"--egress-probe on a Mac", "6.8.0-49-generic", "apple", []string{"--guest=lima", "--egress-probe=192.0.2.1:22"}, 2, false, "--guest=hyperv only", "taking from"},
		{"--max-disk without a guest", "6.8.0-49-generic", "none", []string{"--max-disk=64"}, 2, false, "--guest", "taking from"},
		{"--max-disk 0", "6.8.0-49-generic", "apple", []string{"--guest=lima", "--max-disk=0"}, 2, false, "--max-disk", "taking from"},
	} {
		t.Run(c.what, func(t *testing.T) {
			t0 := time.Now()
			code, said, takes := runOnHost(t, nil, c.kernel, c.vm, c.args...)
			if code != c.code || (len(takes) > 0) != c.takes || !strings.Contains(said, c.says) || c.not != "" && strings.Contains(said, c.not) {
				t.Errorf("exit %d after %d takes, want %d:\n%s", code, len(takes), c.code, said)
			}
			if d := time.Since(t0); d > 20*time.Second {
				t.Errorf("it took %v", d)
			}
		})
	}
}

// A folder of the Mac in the guest: the runner takes nothing.
func TestRunnerInAGuestWithAFolder(t *testing.T) {
	code, said, takes := runOnHost(t, func(h *guest.Host) {
		if err := os.WriteFile(filepath.Join(h.Root, "proc/self/mountinfo"), []byte("22 1 254:1 / / rw - ext4 /dev/vda1 rw\n23 22 0:44 / /Users/x ro - virtiofs m ro\n"), 0o644); err != nil {
			t.Error(err)
		}
	}, "6.8.0-49-generic", "apple", "--guest=lima", "--guest-untried")
	if code != exitGuest || len(takes) != 0 || !strings.Contains(said, `"/Users/x" (virtiofs) is mounted here`) {
		t.Errorf("exit %d after %d takes:\n%s", code, len(takes), said)
	}
}

// A guest that passes every check takes work and says which kernel it has.
// Its list of mounts is the test's own, so that one mount is enough.
func TestRunnerInAGuestThatPasses(t *testing.T) {
	kinds := guest.Kinds
	t.Cleanup(func() { guest.Kinds = kinds })
	guest.Kinds = []guest.Kind{{Name: "lima", VM: "apple", Types: []string{"ext4"}}}
	const ext4 = 0xef53
	for _, c := range []struct {
		what  string
		size  int64
		args  []string
		warns bool
	}{
		{"a small disk", 64 << 30, nil, false},
		{"a disk above the default", 257 << 30, nil, true},
		{"a disk above --max-disk", 64 << 30, []string{"--max-disk=63"}, true},
		{"a disk of --max-disk", 64 << 30, []string{"--max-disk=64"}, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			code, said, takes := runOnHost(t, func(h *guest.Host) {
				status := filepath.Join(h.Root, "proc/self/status")
				if err := os.WriteFile(status, []byte("CapInh:\t0\nCapPrm:\t0\nCapEff:\t0\nCapAmb:\t0\nNoNewPrivs:\t1\n"), 0o644); err != nil {
					t.Error(err)
				}
				h.UID, h.GID = 1001, 1001
				h.Groups = func() ([]int, error) { return []int{1001}, nil }
				h.Account = func(context.Context, int) error { return nil }
				h.Dial = func(string) error { return os.ErrNotExist }
				h.StateFS = func(string) (guest.FS, error) { return guest.FS{Magic: ext4, MountID: 22, Size: c.size}, nil }
			}, "6.8.0-49-generic", "apple", append([]string{"--guest=lima"}, c.args...)...)
			if code != exitStopTaken || len(takes) == 0 || !strings.Contains(takes[0], `"kernel":"6.8.0-49-generic"`) {
				t.Errorf("exit %d, takes %q:\n%s", code, takes, said)
			}
			if strings.Contains(said, "WARNING: the guest's disk may grow") != c.warns {
				t.Errorf("a warning about the disk, want %v:\n%s", c.warns, said)
			}
		})
	}
}

// On Hyper-V the runner tries the addresses that it was told, before it takes work.
func TestRunnerTriesItsAddresses(t *testing.T) {
	const noBlock = "a kernel with AF_RXRPC"
	for what, open := range map[string]string{"all is well": "", "the plant is open": "192.0.2.9:502", noBlock: "AF_RXRPC"} {
		t.Run(what, func(t *testing.T) {
			var mu sync.Mutex
			var tried []string
			code, said, takes := runOnHost(t, func(h *guest.Host) {
				for p, s := range map[string]string{
					"proc/self/status":                 "CapInh:\t0\nCapPrm:\t0\nCapEff:\t0\nCapAmb:\t0\nNoNewPrivs:\t1\nSeccomp:\t0\n",
					"proc/1/comm":                      "systemd\n",
					"proc/modules":                     "hv_netvsc 1 0 - Live 0x0\n",
					"proc/net/route":                   "Iface\neth0 00000000 010200C0 0003 0 0 0 00000000 0 0 0\n",
					"etc/subuid":                       "",
					"etc/subgid":                       "",
					"sys/bus/vmbus/devices/a/class_id": "{f8615163-df3e-46c5-913f-f2d2f965ed0e}\n",
					"lib/modules/6.8.0-163-generic/modules.builtin":                            "kernel/a.ko\n",
					"sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c": "\x06\x00\x00\x00\x01",
				} {
					p = filepath.Join(h.Root, p)
					os.MkdirAll(filepath.Dir(p), 0o755)
					if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
						t.Error(err)
					}
				}
				h.UID, h.GID = 1001, 1001
				h.Groups = func() ([]int, error) { return []int{1001}, nil }
				h.Account = func(context.Context, int) error { return nil }
				h.Dial = func(string) error { return os.ErrNotExist }
				h.StateFS = func(string) (guest.FS, error) { return guest.FS{Magic: 0xef53, MountID: 22, Size: 1 << 30}, nil }
				h.Container = func(context.Context) (string, error) { return "none", nil }
				h.Getenv = func(string) string { return "" }
				h.Socket = func(family, _, _ int) error {
					if what == noBlock && family == unix.AF_RXRPC {
						return nil
					}
					return syscall.EAFNOSUPPORT
				}
				h.Resolve = func(_ context.Context, host string) (netip.Addr, error) {
					if host == "127.0.0.1" {
						return netip.MustParseAddr(host), nil
					}
					return netip.MustParseAddr("160.79.104.10"), nil
				}
				h.Listen = func() (netip.AddrPort, func(), error) {
					return netip.MustParseAddrPort("127.0.0.1:1"), func() {}, nil
				}
				h.Connect = func(_ int, from netip.Addr, to netip.AddrPort, _ time.Duration) error {
					mu.Lock()
					defer mu.Unlock()
					tried = append(tried, to.String())
					if from.IsValid() { // the rules for what comes in
						return syscall.ENOPROTOOPT
					}
					if s := to.String(); s == open || to.Port() == 443 || to.Addr().IsLoopback() && to.Port() != 1 {
						return nil
					}
					return syscall.EHOSTUNREACH
				}
			}, "6.8.0-163-generic", "microsoft", "--guest=hyperv", "--egress-probe=192.0.2.9:502", "--egress-probe=192.0.2.9:102")
			for _, a := range []string{"192.0.2.9:502", "192.0.2.9:102"} {
				if what != noBlock && !slices.Contains(tried, a) {
					t.Errorf("%s wasn't tried: %v", a, tried)
				}
			}
			if open == "" && (code != exitStopTaken || len(takes) == 0) || open != "" && (code != exitGuest || len(takes) > 0 || !strings.Contains(said, open)) {
				t.Errorf("exit %d after %d takes:\n%s", code, len(takes), said)
			}
		})
	}
}

func TestHostPort(t *testing.T) {
	for s, want := range map[string]string{
		"https://cuttle.test:8443": "cuttle.test:8443", "https://cuttle.test": "cuttle.test:https",
		"http://127.0.0.1": "127.0.0.1:http", "https://[::1]:1": "[::1]:1",
	} {
		u, err := url.Parse(s)
		if err != nil {
			t.Fatal(err)
		}
		if got := hostPort(u); got != want {
			t.Errorf("%s: %q, want %q", s, got, want)
		}
	}
}
