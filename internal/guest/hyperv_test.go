package guest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// /proc/self/mountinfo of a real guest: Ubuntu Server 24.04 on Windows 11's
// Hyper-V, after guest-setup.
const hypervMounts = `25 31 0:23 / /sys rw,nosuid,nodev,noexec,relatime shared:7 - sysfs sysfs rw
26 31 0:24 / /proc rw,nosuid,nodev,noexec,relatime shared:13 - proc proc rw
27 31 0:5 / /dev rw,nosuid,relatime shared:2 - devtmpfs udev rw,size=1955396k,nr_inodes=488849,mode=755,inode64
28 27 0:25 / /dev/pts rw,nosuid,noexec,relatime shared:3 - devpts devpts rw,gid=5,mode=620,ptmxmode=000
29 31 0:26 / /run rw,nosuid,nodev,noexec,relatime shared:5 - tmpfs tmpfs rw,size=400928k,mode=755,inode64
30 25 0:27 / /sys/firmware/efi/efivars rw,nosuid,nodev,noexec,relatime shared:8 - efivarfs efivarfs rw
31 1 8:2 / / rw,relatime shared:1 - ext4 /dev/sda2 rw
32 25 0:6 / /sys/kernel/security rw,nosuid,nodev,noexec,relatime shared:9 - securityfs securityfs rw
33 27 0:28 / /dev/shm rw,nosuid,nodev shared:4 - tmpfs tmpfs rw,inode64
34 29 0:29 / /run/lock rw,nosuid,nodev,noexec,relatime shared:6 - tmpfs tmpfs rw,size=5120k,inode64
35 25 0:30 / /sys/fs/cgroup rw,nosuid,nodev,noexec,relatime shared:10 - cgroup2 cgroup2 rw,nsdelegate,memory_recursiveprot
36 25 0:31 / /sys/fs/pstore rw,nosuid,nodev,noexec,relatime shared:11 - pstore pstore rw
37 25 0:32 / /sys/fs/bpf rw,nosuid,nodev,noexec,relatime shared:12 - bpf bpf rw,mode=700
38 26 0:33 / /proc/sys/fs/binfmt_misc rw,relatime shared:14 - autofs systemd-1 rw,fd=32,pgrp=1,timeout=0,minproto=5,maxproto=5,direct,pipe_ino=4108
39 27 0:20 / /dev/mqueue rw,nosuid,nodev,noexec,relatime shared:15 - mqueue mqueue rw
40 27 0:34 / /dev/hugepages rw,nosuid,nodev,relatime shared:16 - hugetlbfs hugetlbfs rw,pagesize=2M
41 25 0:7 / /sys/kernel/debug rw,nosuid,nodev,noexec,relatime shared:17 - debugfs debugfs rw
42 25 0:12 / /sys/kernel/tracing rw,nosuid,nodev,noexec,relatime shared:18 - tracefs tracefs rw
43 25 0:35 / /sys/fs/fuse/connections rw,nosuid,nodev,noexec,relatime shared:19 - fusectl fusectl rw
65 25 0:21 / /sys/kernel/config rw,nosuid,nodev,noexec,relatime shared:20 - configfs configfs rw
46 31 8:1 / /boot/efi rw,relatime shared:54 - vfat /dev/sda1 rw,fmask=0022,dmask=0022,codepage=437,iocharset=iso8859-1,shortname=mixed,errors=remount-ro
49 38 0:37 / /proc/sys/fs/binfmt_misc rw,nosuid,nodev,noexec,relatime shared:75 - binfmt_misc binfmt_misc rw
60 29 0:45 / /run/user/1001 rw,nosuid,nodev,relatime shared:211 - tmpfs tmpfs rw,size=400924k,nr_inodes=100231,mode=700,uid=1001,gid=1001,inode64
`

const (
	aDevice  = "sys/bus/vmbus/devices/00000000-0000-8899-0000-000000000000/class_id"
	aModules = "proc/modules"
	aBuiltin = "lib/modules/6.8.0-163-generic/modules.builtin"
	aSecure  = "sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c"
	aRoute   = "proc/net/route"
)

// net is a stand-in for the network, with the guest's firewall on.
type fakeNet struct {
	mu     sync.Mutex
	tried  map[string]int // "family address"
	answer map[string]error
}

const (
	theListener = "127.0.0.1:40001"
	theInput    = "127.0.0.3 127.0.0.53:53" // what the rules for what comes in refuse
)

func (n *fakeNet) connect(family int, from netip.Addr, to netip.AddrPort, limit time.Duration) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	k := to.String()
	if family == unix.AF_SMC {
		k = "smc " + k
	} else if family != unix.AF_INET {
		return errors.New("a family that nobody asked for")
	}
	if from.IsValid() {
		k = from.String() + " " + k
	}
	if limit != 5*time.Second {
		return errors.New("another limit")
	}
	n.tried[k]++
	if err, ok := n.answer[k]; ok {
		return err
	}
	if k == "192.0.2.7:8443" || k == "160.79.104.10:443" {
		return nil
	}
	if k == theInput {
		return syscall.ENOPROTOOPT
	}
	return syscall.EHOSTUNREACH
}

// The runner's try must come from the address that the script's rules refuse.
func TestInputFromIsTheScripts(t *testing.T) {
	script, err := os.ReadFile("../guestsetup/setup.sh")
	if err != nil {
		t.Fatal(err)
	}
	rule := fmt.Sprintf("\n    ip saddr %s ip daddr %s tcp dport %d reject with icmp type prot-unreachable\n", inputFrom, names.Addr(), names.Port())
	if n := strings.Count(string(script), rule); n != 1 {
		t.Errorf("the script has this rule %d times: %s", n, rule)
	}
}

// sockets is a kernel that has none of the families, but for the answers given.
// No test asks the real one, which would load their modules.
func sockets(answer map[int]error) func(family, kind, proto int) error {
	return func(family, kind, proto int) error {
		switch [3]int{family, kind, proto} {
		case [3]int{unix.AF_VSOCK, unix.SOCK_STREAM, 0}, [3]int{unix.AF_SMC, unix.SOCK_STREAM, 0}, [3]int{unix.AF_RXRPC, unix.SOCK_DGRAM, unix.AF_INET},
			[3]int{unix.AF_RDS, unix.SOCK_SEQPACKET, 0}, [3]int{unix.AF_PPPOX, unix.SOCK_STREAM, 0}:
		default:
			return errors.New("a socket that nobody asked for")
		}
		if err, ok := answer[family]; ok {
			return err
		}
		return syscall.EAFNOSUPPORT
	}
}

// goodHyperV is a host on which every check of the kind hyperv passes.
func goodHyperV(t *testing.T, files map[string]string) (*Host, *fakeNet) {
	t.Helper()
	all := map[string]string{
		"proc/sys/kernel/osrelease": "6.8.0-163-generic\n",
		"proc/self/mountinfo":       hypervMounts,
		"proc/1/comm":               "systemd\n",
		"proc/812/comm":             "sshd\n",
		aModules:                    "hv_netvsc 122880 0 - Live 0x0000000000000000\nhv_storvsc 24576 3 - Live 0x0000000000000000\n",
		aBuiltin:                    "kernel/drivers/hv/hv_vmbus.ko\nkernel/net/ipv6/ipv6.ko\n",
		aSecure:                     "\x06\x00\x00\x00\x01",
		aDevice:                     "{f8615163-df3e-46c5-913f-f2d2f965ed0e}\n",
		aRoute: "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n" +
			"eth0\t08020000\t00000000\t0001\t0\t0\t0\tF8FFFFFF\t0\t0\t0\n" +
			"eth0\t00000000\t010200C0\t0003\t0\t0\t0\t00000000\t0\t0\t0\n",
		"etc/subuid": "admin:100000:65536\n",
		"etc/subgid": "admin:100000:65536\n",
	}
	maps.Copy(all, files)
	h := good(t, all)
	n := &fakeNet{tried: map[string]int{}, answer: map[string]error{}}
	h.kinds = Kinds
	h.VM = func(context.Context) (string, error) { return "microsoft", nil }
	h.Container = func(context.Context) (string, error) { return "none", nil }
	h.Getenv = func(string) string { return "" }
	h.User = func() (string, error) { return "cuttle", nil }
	h.Socket = sockets(nil)
	h.StateFS = func(string) (FS, error) { return FS{Magic: magicExt, MountID: 31, Size: 64 << 30}, nil }
	h.Resolve = func(_ context.Context, host string) (netip.Addr, error) {
		switch host {
		case "cuttle.test":
			return netip.MustParseAddr("192.0.2.7"), nil
		case "api.anthropic.com":
			return netip.MustParseAddr("160.79.104.10"), nil
		}
		return netip.Addr{}, errors.New("no such name: " + host)
	}
	h.Listen = func() (netip.AddrPort, func(), error) {
		return netip.MustParseAddrPort(theListener), func() {}, nil
	}
	h.Connect = n.connect
	return h, n
}

func declareHyperV(t *testing.T, h *Host) (*Guest, error) {
	t.Helper()
	g, err := h.Declare(t.Context(), "hyperv")
	if err == nil {
		g.Reach = Reach{Cuttle: "cuttle.test:8443", Closed: []netip.AddrPort{netip.MustParseAddrPort("192.0.2.99:502")}}
	}
	return g, err
}

func checkHyperV(t *testing.T, h *Host) error {
	t.Helper()
	g, err := declareHyperV(t, h)
	if err != nil {
		return err
	}
	return g.Check(t.Context(), "/state")
}

func TestHyperVPasses(t *testing.T) {
	h, n := goodHyperV(t, nil)
	if err := checkHyperV(t, h); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{theListener, "smc " + theListener, theInput, "192.0.2.7:8443", "160.79.104.10:443", "160.79.104.10:80",
		"192.0.2.1:22", "192.0.2.1:135", "192.0.2.1:445", "192.0.2.99:502"} {
		if n.tried[k] != 1 {
			t.Errorf("%s was tried %d times", k, n.tried[k])
		}
	}
	if len(n.tried) != 10 {
		t.Errorf("tried: %v", n.tried)
	}
}

// Each mount of the capture is listed, and what a Windows disk or a folder of
// the host would show is not.
func TestHyperVMounts(t *testing.T) {
	for what, l := range map[string]string{
		"a Windows disk":            "90 31 8:17 / /data rw - ntfs3 /dev/sdb1 rw",
		"the same, by fuse":         "90 31 8:17 / /data ro - fuseblk /dev/sdb1 ro",
		"a FAT disk":                "90 31 8:17 / /data rw - vfat /dev/sdb1 rw",
		"a folder of the host":      "90 31 0:50 / /data rw - 9p x rw",
		"a share":                   "90 31 0:50 / /data rw - cifs //pc/c rw",
		"another disk on /boot/efi": "90 31 0:50 / /boot/efi rw - ntfs3 /dev/sdb1 rw",
		"a CD":                      "90 31 11:0 / /media ro - iso9660 /dev/sr0 ro",
		"an autofs elsewhere":       "90 31 0:50 / /net rw - autofs x rw",
	} {
		h, _ := goodHyperV(t, map[string]string{"proc/self/mountinfo": hypervMounts + l + "\n"})
		refused(t, what, checkHyperV(t, h), "--guest=hyperv", "is mounted here")
	}
}

func TestHyperVIsNotWSLOrAnother(t *testing.T) {
	for _, c := range []struct {
		what   string
		files  map[string]string
		change func(*Host)
		says   string
	}{
		{"another hypervisor", nil, func(h *Host) { h.VM = func(context.Context) (string, error) { return "kvm", nil } }, `"kvm"`},
		{"WSL by its kernel", map[string]string{"proc/sys/kernel/osrelease": "6.6.87.2-microsoft-standard-WSL2"}, nil, "this is WSL"},
		{"WSL by interop", map[string]string{"proc/sys/fs/binfmt_misc/WSLInterop": ""}, nil, "this is WSL"},
		{"WSL by /run/WSL", map[string]string{"run/WSL/1_interop": ""}, nil, "this is WSL"},
		{"WSL by its variable", nil, func(h *Host) {
			h.Getenv = func(k string) string { return map[string]string{"WSL_DISTRO_NAME": "Ubuntu"}[k] }
		}, "this is WSL"},
		{"WSL as a container", nil, func(h *Host) { h.Container = func(context.Context) (string, error) { return "wsl", nil } }, `"wsl"`},
		{"no word on containers", nil, func(h *Host) {
			h.Container = func(context.Context) (string, error) { return "", errors.New("not found") }
		}, "not found"},
		{"no UEFI", map[string]string{aSecure: "ABSENT"}, nil, "UEFI"},
	} {
		h, _ := goodHyperV(t, c.files)
		if c.change != nil {
			c.change(h)
		}
		_, err := declareHyperV(t, h)
		refused(t, c.what, err, "--guest=hyperv", c.says)
	}
	// And again before each take.
	h, _ := goodHyperV(t, nil)
	g, err := declareHyperV(t, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(h.Root, "run/WSL"), 0o755); err != nil {
		t.Fatal(err)
	}
	refused(t, "WSL's mark, later", g.Check(t.Context(), "/state"), "this is WSL")
	h.Container = func(context.Context) (string, error) { return "wsl", nil }
	refused(t, "later", g.Check(t.Context(), "/state"), `"wsl"`)
}

func TestHyperVFiles(t *testing.T) {
	device := func(id string) map[string]string {
		return map[string]string{"sys/bus/vmbus/devices/another/class_id": id}
	}
	for _, c := range []struct {
		what  string
		files map[string]string
		says  string
	}{
		{"Secure Boot off", map[string]string{aSecure: "\x06\x00\x00\x00\x00"}, "Secure Boot is off"},
		{"Secure Boot, cut off", map[string]string{aSecure: "\x06\x00\x00\x00"}, "Secure Boot is off"},
		{"Secure Boot, empty", map[string]string{aSecure: ""}, "Secure Boot is off"},
		{"Secure Boot, too long", map[string]string{aSecure: "\x06\x00\x00\x00\x01\x01"}, "Secure Boot is off"},
		{"no word on Secure Boot", map[string]string{aSecure: "ABSENT", "sys/firmware/efi/x": ""}, "can't tell whether Secure Boot"},

		{"no tree of devices", map[string]string{aDevice: "ABSENT"}, "can't read the devices"},
		{"data exchange", device("{a9a0f4e7-5a45-4d96-b827-8a841e8c03e6}\n"), "Key-Value Pair Exchange"},
		{"data exchange, in capitals", device("{A9A0F4E7-5A45-4D96-B827-8A841E8C03E6}\n"), "Key-Value Pair Exchange"},
		{"backup", device("{35fa2e29-ea23-4236-96ae-3a6ebacba440}\n"), "VSS"},
		{"file copy", device("{34d14be3-dee4-41c8-9ae7-6b174977c192}\n"), "Guest Service Interface"},
		{"a device without a class", device("\n"), "can't be read"},
		{"a class in another form", device("a9a0f4e7-5a45-4d96-b827-8a841e8c03e6\n"), "can't be read"},
		{"a device that says nothing", map[string]string{"sys/bus/vmbus/devices/another/x": ""}, "can't tell what the host offers"},
		{"the daemon for data", map[string]string{"proc/77/comm": "hv_kvp_daemon\n"}, "hv_kvp_daemon"},
		{"the daemon for backups", map[string]string{"proc/77/comm": "hv_vss_daemon\n"}, "hv_vss_daemon"},
		{"the daemon for files", map[string]string{"proc/77/comm": "hv_fcopy_daemon\n"}, "hv_fcopy_daemon"},
		{"the newer daemon for files", map[string]string{"proc/77/comm": "hv_fcopy_uio_da\n"}, "hv_fcopy_uio_da"},
		{"others' programs hidden", map[string]string{"proc/1/comm": "ABSENT"}, "programs of other accounts"},

		{"vsock loaded", map[string]string{aModules: "vsock 61440 0 - Live 0x0\n"}, "module vsock"},
		{"hv_sock loaded", map[string]string{aModules: "a 1 0 - Live 0x0\nhv_sock 1 0 - Live 0x0\n"}, "module hv_sock"},
		{"another way for vsock", map[string]string{aModules: "vmw_vsock_virtio_transport 1 0 - Live 0x0\n"}, "vmw_vsock_virtio_transport"},
		{"no list of modules", map[string]string{aModules: "ABSENT"}, "can't tell which modules"},
		{"an empty list of modules", map[string]string{aModules: ""}, "/proc/modules is empty"},
		{"vsock built in", map[string]string{aBuiltin: "kernel/net/vmw_vsock/vsock.ko\n"}, "vsock.ko built in"},
		{"hv_sock built in", map[string]string{aBuiltin: "kernel/a.ko\nkernel/net/vmw_vsock/hv_sock.ko\n"}, "hv_sock.ko built in"},
		{"no list of what is built in", map[string]string{aBuiltin: "ABSENT"}, "can't tell what is built into"},
		{"an empty one", map[string]string{aBuiltin: ""}, "is empty"},

		{"more user numbers", map[string]string{"etc/subuid": "admin:1:1\ncuttle:165536:65536\n"}, "/etc/subuid gives"},
		{"more group numbers", map[string]string{"etc/subgid": "cuttle:165536:65536\n"}, "/etc/subgid gives"},
		{"more, by number", map[string]string{"etc/subuid": "1001:165536:65536\n"}, "/etc/subuid gives"},
		{"no word on user numbers", map[string]string{"etc/subuid": "ABSENT"}, "further numbers"},
		{"no word on group numbers", map[string]string{"etc/subgid": "ABSENT"}, "further numbers"},
		{"newuidmap", map[string]string{"usr/bin/newuidmap": ""}, "/usr/bin/newuidmap is here"},
		{"newgidmap elsewhere", map[string]string{"usr/local/sbin/newgidmap": ""}, "/usr/local/sbin/newgidmap is here"},
	} {
		h, _ := goodHyperV(t, c.files)
		refused(t, c.what, checkHyperV(t, h), "--guest=hyperv", c.says)
	}

	h, _ := goodHyperV(t, map[string]string{aDevice: "ABSENT"})
	if err := os.MkdirAll(filepath.Join(h.Root, "sys/bus/vmbus/devices"), 0o755); err != nil {
		t.Fatal(err)
	}
	refused(t, "an empty tree of devices", checkHyperV(t, h), "is empty")

	// Not a file, so it can't be read.
	for _, p := range []string{aSecure, aDevice, "proc/77/comm", aModules, aBuiltin, "etc/subuid", "etc/subgid", aRoute} {
		h, _ := goodHyperV(t, map[string]string{p: "ABSENT", p + "/x": "", "sys/firmware/efi/x": ""})
		refused(t, p, checkHyperV(t, h), "is a directory")
	}
	// The account of a number that only looks like ours, and one that has ended.
	h, _ = goodHyperV(t, map[string]string{"etc/subuid": "cuttle2:1:1\n10011:1:1\n# cuttle\n", "proc/99/x": ""})
	if err := checkHyperV(t, h); err != nil {
		t.Error(err)
	}
}

// A filter of system calls answers for the kernel. Also one that can't be seen refuses.
func TestHyperVWithAFilter(t *testing.T) {
	for what, status := range map[string]string{
		"strict":        strings.Replace(cleanStatus, "Seccomp:\t0", "Seccomp:\t1", 1),
		"a filter":      strings.Replace(cleanStatus, "Seccomp:\t0", "Seccomp:\t2", 1),
		"no word on it": strings.Replace(cleanStatus, "Seccomp:\t0\n", "", 1),
		"by a name":     strings.Replace(strings.Replace(cleanStatus, "Seccomp:\t0\n", "", 1), "cuttle", "x Seccomp:\t0", 1),
	} {
		h, n := goodHyperV(t, map[string]string{"proc/self/status": status})
		refused(t, what, checkHyperV(t, h), "--guest=hyperv", "filter of system calls", "RestrictAddressFamilies=")
		if len(n.tried) != 0 {
			t.Errorf("%s: it tried the network first", what)
		}
	}
}

func TestHyperVAccountsName(t *testing.T) {
	for what, f := range map[string]func() (string, error){
		"none":     func() (string, error) { return "", nil },
		"an error": func() (string, error) { return "cuttle", errors.New("unknown") },
	} {
		h, _ := goodHyperV(t, nil)
		h.User = f
		refused(t, what, checkHyperV(t, h), "the name of the runner's account")
	}
}

func TestHyperVSocketsToTheHost(t *testing.T) {
	for what, c := range map[string]struct {
		err  error
		says string
	}{
		"a socket":        {nil, "can open sockets to the Windows host"},
		"another refusal": {syscall.EPERM, "can't tell"},
		"no memory":       {syscall.ENOBUFS, "can't tell"},
	} {
		h, _ := goodHyperV(t, nil)
		h.Socket = sockets(map[int]error{unix.AF_VSOCK: c.err})
		refused(t, what, checkHyperV(t, h), c.says)
	}
	// The try is what loads the module, so the list is read after it.
	h, _ := goodHyperV(t, nil)
	h.Socket = func(int, int, int) error {
		os.WriteFile(filepath.Join(h.Root, aModules), []byte("vsock 1 0 - Live 0x0\n"), 0o644)
		return syscall.EAFNOSUPPORT
	}
	refused(t, "loaded by the try", checkHyperV(t, h), "module vsock")
}

// Also with a firewall that refuses every connect, as it does here.
func TestHyperVFamiliesOfTheKernelsOwn(t *testing.T) {
	const fix = "run `cuttle guest-setup`'s script again, then restart the guest"
	for family, name := range map[int]string{unix.AF_SMC: "AF_SMC", unix.AF_RXRPC: "AF_RXRPC", unix.AF_RDS: "AF_RDS", unix.AF_PPPOX: "AF_PPPOX"} {
		for _, c := range []struct {
			err  error
			says string
		}{
			{nil, "can open sockets of the family " + name},
			{syscall.EPERM, "can't tell"},
			{syscall.EACCES, "can't tell"},
			{syscall.ENOBUFS, "can't tell"},
			{syscall.ESOCKTNOSUPPORT, "can't tell"},
			{syscall.EPROTONOSUPPORT, "can't tell"},
		} {
			h, n := goodHyperV(t, nil)
			h.Socket = sockets(map[int]error{family: c.err})
			err := checkHyperV(t, h)
			refused(t, fmt.Sprintf("%s: %v", name, c.err), err, "--guest=hyperv", c.says, name, fix)
			if err != nil && strings.Contains(err.Error(), "\n") {
				t.Errorf("more than one line: %q", err)
			}
			if len(n.tried) != 0 {
				t.Errorf("%s: %v: it tried the network first", name, c.err)
			}
		}
	}
	// And again before each take, not only when the firewall is tried.
	h, _ := goodHyperV(t, nil)
	g, err := declareHyperV(t, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Check(t.Context(), "/state"); err != nil {
		t.Fatal(err)
	}
	h.Socket = sockets(map[int]error{unix.AF_RXRPC: nil})
	refused(t, "later", g.Check(t.Context(), "/state"), "AF_RXRPC")
}

func TestGuestsFirewall(t *testing.T) {
	closed := []string{theListener, "smc " + theListener, "160.79.104.10:80", "192.0.2.1:22", "192.0.2.1:135", "192.0.2.1:445", "192.0.2.99:502"}
	for _, k := range closed {
		for what, c := range map[string]struct {
			err  error
			says string
		}{
			"connects":       {nil, "off or has a hole"},
			"a timeout":      {os.ErrDeadlineExceeded, "it wasn't the firewall"},
			"nobody listens": {syscall.ECONNREFUSED, "it wasn't the firewall"},
			"no way there":   {syscall.ENETUNREACH, "it wasn't the firewall"},
			"a limit's no":   {syscall.EACCES, "it wasn't the firewall"},
			"a limit's no 2": {syscall.EPERM, "it wasn't the firewall"},
		} {
			h, n := goodHyperV(t, nil)
			n.answer[k] = c.err
			refused(t, k+" "+what, checkHyperV(t, h), c.says)
		}
	}
	// The rules for what comes in, which a guest of an older script doesn't have. The other rules' refusal is not theirs.
	for _, c := range []struct {
		err  error
		says string
	}{
		{nil, "its rules are an older script's"},
		{syscall.EHOSTUNREACH, "can't tell whether the guest's firewall has rules for what comes in"},
		{syscall.ECONNREFUSED, "can't tell"},
		{syscall.ENETUNREACH, "can't tell"},
		{os.ErrDeadlineExceeded, "can't tell"},
		{errNoFamily, "can't tell"},
	} {
		h, n := goodHyperV(t, nil)
		n.answer[theInput] = c.err
		refused(t, fmt.Sprintf("what comes in: %v", c.err), checkHyperV(t, h), c.says, "run `cuttle guest-setup`'s script again")
	}
	// And their answer is one for that try alone.
	for _, k := range closed {
		h, n := goodHyperV(t, nil)
		n.answer[k] = syscall.ENOPROTOOPT
		refused(t, k+" with the other rules' answer", checkHyperV(t, h), "it wasn't the firewall")
	}
	// No such family is an answer for SMC alone.
	h, n := goodHyperV(t, nil)
	n.answer["smc "+theListener] = errNoFamily
	if err := checkHyperV(t, h); err != nil {
		t.Error(err)
	}
	n.answer[theListener] = errNoFamily
	refused(t, "TCP without a family", checkHyperV(t, h), "it wasn't the firewall")

	for k, says := range map[string]string{"192.0.2.7:8443": "can't reach Cuttle", "160.79.104.10:443": "can't reach api.anthropic.com"} {
		h, n := goodHyperV(t, nil)
		n.answer[k] = syscall.EHOSTUNREACH
		refused(t, k, checkHyperV(t, h), says)
	}
}

func TestGuestsFirewallWithoutAnAddress(t *testing.T) {
	route := func(lines string) map[string]string { return map[string]string{aRoute: "Iface Destination\n" + lines} }
	for _, c := range []struct {
		what   string
		files  map[string]string
		change func(*Host, *Guest)
		says   string
	}{
		{"no way out", route("eth0 08020000 00000000 0001 0 0 0 F8FFFFFF 0 0 0\n"), nil, "no way out"},
		{"half of everything", route("tun0 00000000 010200C0 0003 0 0 0 00000080 0 0 0\n"), nil, "no way out"},
		{"a way out without a gateway", route("ppp0 00000000 00000000 0001 0 0 0 00000000 0 0 0\n"), nil, "no way out"},
		{"a gateway that can't be read", route("eth0 00000000 0102 0003 0 0 0 00000000 0 0 0\n"), nil, "can't be read"},
		{"no routes", map[string]string{aRoute: "ABSENT"}, nil, "the Windows host's address"},
		{"nobody said where Cuttle is", nil, func(_ *Host, g *Guest) { g.Reach.Cuttle = "" }, "Cuttle's address"},
		{"no such name", nil, func(_ *Host, g *Guest) { g.Reach.Cuttle = "other.test:1" }, "no such name: other.test"},
		{"no such port", nil, func(_ *Host, g *Guest) { g.Reach.Cuttle = "cuttle.test:nothing-has-this" }, "Cuttle's port"},
		{"no names", nil, func(h *Host, _ *Guest) {
			old := h.Resolve
			h.Resolve = func(ctx context.Context, n string) (netip.Addr, error) {
				if n == anthropic {
					return netip.Addr{}, errors.New("no answer")
				}
				return old(ctx, n)
			}
		}, "no answer"},
		{"can't listen", nil, func(h *Host, _ *Guest) {
			h.Listen = func() (netip.AddrPort, func(), error) {
				return netip.AddrPort{}, nil, errors.New("no port")
			}
		}, "no port"},
	} {
		h, _ := goodHyperV(t, c.files)
		g, err := declareHyperV(t, h)
		if err != nil {
			t.Fatal(err)
		}
		if c.change != nil {
			c.change(h, g)
		}
		refused(t, c.what, g.Check(t.Context(), "/state"), c.says)
	}
}

// The probes run at the first take, then every 10 minutes, and after a
// refusal again at once.
func TestGuestsFirewallEvery10Minutes(t *testing.T) {
	h, n := goodHyperV(t, nil)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	h.Now = func() time.Time { return now }
	done := 0
	h.Listen = func() (netip.AddrPort, func(), error) {
		return netip.MustParseAddrPort(theListener), func() { done++ }, nil
	}
	g, err := declareHyperV(t, h)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		after time.Duration
		smc   error
		tries int
		ok    bool
	}{
		{0, syscall.EHOSTUNREACH, 1, true},
		{10*time.Minute - time.Second, nil, 1, true},
		{time.Second, nil, 2, false},
		{time.Second, nil, 3, false},
		{time.Second, syscall.EHOSTUNREACH, 4, true},
		{9 * time.Minute, nil, 4, true},
		{-20 * time.Minute, syscall.EHOSTUNREACH, 5, true}, // the clock was set back
	} {
		now = now.Add(c.after)
		n.answer["smc "+theListener] = c.smc
		err := g.Check(t.Context(), "/state")
		if (err == nil) != c.ok || n.tried[theListener] != c.tries || done != c.tries {
			t.Errorf("after %v: %v, %d tries, %d listeners ended; want %+v", c.after, err, n.tried[theListener], done, c)
		}
	}
}

// The real calls, with no firewall: a listener that is there, one that isn't,
// and one that never answers. By TCP only: a try of SMC would load a module
// into the kernel of whoever runs the tests.
func TestConnect(t *testing.T) {
	at, done, err := listen()
	if err != nil {
		t.Fatal(err)
	}
	if !at.Addr().IsLoopback() || at.Port() == 0 {
		t.Errorf("listens on %s", at)
	}
	if err := connect(unix.AF_INET, netip.Addr{}, at, 5*time.Second); err != nil {
		t.Errorf("a listener: %v", err)
	}
	for from, ok := range map[string]bool{"127.0.0.3": true, "192.0.2.1": false} {
		if err := connect(unix.AF_INET, netip.MustParseAddr(from), at, 5*time.Second); (err == nil) != ok {
			t.Errorf("from %s: %v", from, err)
		}
	}
	done()
	if err := connect(unix.AF_INET, netip.Addr{}, at, 5*time.Second); !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("no listener: %v", err)
	}
	if err := connect(12345, netip.Addr{}, at, time.Second); !errors.Is(err, errNoFamily) {
		t.Errorf("no such family: %v", err)
	}

	// A queue that is full: the kernel drops the next one's first packet.
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := errors.Join(unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}), unix.Listen(fd, 0)); err != nil {
		t.Fatal(err)
	}
	sa, err := unix.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	full := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), uint16(sa.(*unix.SockaddrInet4).Port))
	for i := 0; ; i++ {
		t0 := time.Now()
		err := connect(unix.AF_INET, netip.Addr{}, full, 300*time.Millisecond)
		if err == nil && i < 5 {
			continue
		}
		if d := time.Since(t0); !errors.Is(err, os.ErrDeadlineExceeded) || d < 200*time.Millisecond || d > 5*time.Second {
			t.Errorf("a listener that doesn't answer: %v after %v", err, d)
		}
		break
	}
}

// Without a socket nothing was tried, so whatever the kernel said then must not
// read as an answer of the firewall. Here the process may open no more files.
func TestConnectWithoutASocket(t *testing.T) {
	var old unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &old); err != nil {
		t.Fatal(err)
	}
	none := old
	none.Cur = 0
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &none); err != nil {
		t.Fatal(err)
	}
	err := connect(unix.AF_INET, netip.Addr{}, netip.MustParseAddrPort("127.0.0.1:1"), time.Second)
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &old); err != nil {
		t.Fatal(err)
	}
	if err == nil || !strings.Contains(err.Error(), "too many open files") {
		t.Fatalf("it had a socket: %v", err)
	}
	var no syscall.Errno
	if errors.As(err, &no) {
		t.Errorf("reads as an answer of connect: %#v", no)
	}
}

func TestResolve(t *testing.T) {
	a, err := resolve(t.Context(), "127.0.0.9")
	if err != nil || a != netip.MustParseAddr("127.0.0.9") {
		t.Errorf("%v, %v", a, err)
	}
	if a, err := resolve(t.Context(), "::1"); err == nil {
		t.Errorf("an IPv6 address: %v", a)
	}
}

// The host's own ways to find out are set, all of them.
func TestThisHostHasTheWaysForHyperV(t *testing.T) {
	h := ThisHost()
	if h.Container == nil || h.Getenv == nil || h.Socket == nil || h.Resolve == nil || h.Listen == nil || h.Connect == nil {
		t.Errorf("%+v", h)
	}
	if n, err := h.User(); err != nil || n == "" || strings.ContainsAny(n, ":\n") {
		t.Errorf("%q, %v", n, err)
	}
}

// Later an outage is a line in the log when it begins and one when it ends. It
// neither stops the runner nor hides a hole.
func TestOutageIsNoFaultOfTheFirewall(t *testing.T) {
	const cuttle, model = "192.0.2.7:8443", "160.79.104.10:443"
	h, n := goodHyperV(t, nil)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	h.Now = func() time.Time { return now }
	g, err := declareHyperV(t, h)
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	g.Log = func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	if err := g.Check(t.Context(), "/state"); err != nil || len(log) != 0 {
		t.Fatalf("%v, %q", err, log)
	}
	// Names and the route are gone too: they were needed at the start only.
	h.Resolve = func(context.Context, string) (netip.Addr, error) { return netip.Addr{}, errors.New("no names") }
	if err := os.Remove(filepath.Join(h.Root, aRoute)); err != nil {
		t.Fatal(err)
	}
	for i, c := range []struct {
		cuttle, model error
		says          []string
	}{
		{os.ErrDeadlineExceeded, nil, []string{"can't reach Cuttle"}},
		{syscall.ECONNREFUSED, nil, nil},
		{syscall.ECONNREFUSED, os.ErrDeadlineExceeded, []string{"can't reach api.anthropic.com"}},
		{nil, nil, []string{"can reach Cuttle", "can reach api.anthropic.com"}},
		{nil, nil, nil},
		{os.ErrDeadlineExceeded, os.ErrDeadlineExceeded, []string{"can't reach Cuttle", "can't reach api.anthropic.com"}},
	} {
		now, log = now.Add(egressEvery), nil
		n.answer[cuttle], n.answer[model] = c.cuttle, c.model
		if err := g.Check(t.Context(), "/state"); err != nil {
			t.Errorf("%d: %v", i, err)
		}
		if len(log) != len(c.says) {
			t.Fatalf("%d: %q, want %q", i, log, c.says)
		}
		for j := range log {
			if !strings.Contains(log[j], c.says[j]) {
				t.Errorf("%d: %q, want %q", i, log[j], c.says[j])
			}
		}
	}
	for _, k := range []string{theListener, "smc " + theListener, "192.0.2.1:445"} {
		now = now.Add(egressEvery)
		n.answer[k] = nil
		refused(t, k+" during an outage", g.Check(t.Context(), "/state"), "off or has a hole")
		delete(n.answer, k)
	}
}

// A guest that loses its routes gets ENETUNREACH from the kernel for every
// address but its own, before the firewall is asked.
func TestLostRouteIsNoFaultOfTheFirewall(t *testing.T) {
	outside := []string{"192.0.2.7:8443", "160.79.104.10:443", "160.79.104.10:80", "192.0.2.1:22", "192.0.2.1:135", "192.0.2.1:445", "192.0.2.99:502"}
	h, n := goodHyperV(t, nil)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	h.Now = func() time.Time { return now }
	g, err := declareHyperV(t, h)
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	g.Log = func(f string, a ...any) { log = append(log, fmt.Sprintf(f, a...)) }
	check := func() error {
		now, log = now.Add(egressEvery), nil
		return g.Check(t.Context(), "/state")
	}
	says := func(what string, want ...string) {
		t.Helper()
		if err := check(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if len(log) != len(want) {
			t.Fatalf("%s: %q, want %q", what, log, want)
		}
		for i := range log {
			if !strings.Contains(log[i], want[i]) {
				t.Errorf("%s: %q, want %q", what, log[i], want[i])
			}
		}
	}
	says("at the start")
	for _, k := range outside {
		n.answer[k] = syscall.ENETUNREACH
	}
	says("the routes go", "no route to api.anthropic.com without TLS (160.79.104.10)", "no route to the Windows host (192.0.2.1)",
		"no route to a closed address (192.0.2.99)", "can't reach Cuttle", "can't reach api.anthropic.com")
	says("still gone")

	// The connects to itself need no route, so they still show the firewall.
	for _, k := range []string{theListener, "smc " + theListener} {
		for _, c := range []struct {
			err  error
			says string
		}{
			{nil, "off or has a hole"},
			{os.ErrDeadlineExceeded, "it wasn't the firewall"},
			{syscall.ENETUNREACH, "it wasn't the firewall"},
		} {
			n.answer[k] = c.err
			refused(t, fmt.Sprintf("%s: %v without routes", k, c.err), check(), c.says)
		}
		delete(n.answer, k)
	}
	// A lost route excuses only itself: any other answer from outside still counts.
	for _, k := range outside[2:] {
		for _, c := range []struct {
			err  error
			says string
		}{
			{nil, "off or has a hole"},
			{os.ErrDeadlineExceeded, "it wasn't the firewall"},
			{syscall.ECONNREFUSED, "it wasn't the firewall"},
		} {
			n.answer[k] = c.err
			refused(t, fmt.Sprintf("%s: %v without routes", k, c.err), check(), c.says)
		}
		n.answer[k] = syscall.ENETUNREACH
	}

	clear(n.answer)
	says("the routes are back", "a route to api.anthropic.com without TLS", "a route to the Windows host", "a route to a closed address",
		"can reach Cuttle", "can reach api.anthropic.com")
	says("still there")
}
