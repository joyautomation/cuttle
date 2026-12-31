package guest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// What a virtual machine on Hyper-V needs beyond the checks for every kind.
// Each looks for one way between the guest and the Windows host, or out of the
// account. A file that can't be read is a refusal.

// hypervTypes and hypervPaths are the mounts of a real guest: Ubuntu Server
// 24.04 on Windows 11's Hyper-V, after guest-setup and with a runner at work.
var hypervTypes = []string{"bpf", "cgroup2", "configfs", "debugfs", "devpts", "devtmpfs", "efivarfs", "ext4", "fusectl",
	"hugetlbfs", "mqueue", "proc", "pstore", "securityfs", "sysfs", "tmpfs", "tracefs"}

var hypervPaths = map[string][]Listed{
	"/boot/efi":                {{Type: "vfat", Writable: true}},
	"/proc/sys/fs/binfmt_misc": {{Type: "autofs", Writable: true}, {Type: "binfmt_misc", Writable: true}},
}

// hypervMarks tells a machine of its own on Hyper-V from WSL, which runs on
// the same hypervisor and has the same name for systemd-detect-virt --vm.
func hypervMarks(ctx context.Context, h *Host) error {
	if err := h.checkNoContainer(ctx); err != nil {
		return err
	}
	if isWSL(h.Root) || h.Getenv("WSL_DISTRO_NAME") != "" {
		return errors.New("this is WSL")
	}
	if _, err := h.dir("/sys/firmware/efi"); err != nil {
		return fmt.Errorf("this machine didn't start by UEFI, as a generation 2 machine on Hyper-V does: %w", err)
	}
	return nil
}

func (h *Host) checkNoContainer(ctx context.Context) error {
	c, err := h.Container(ctx)
	if err != nil {
		return fmt.Errorf("can't tell whether this is a container: systemd-detect-virt: %w", err)
	}
	if c != "none" {
		return fmt.Errorf("systemd-detect-virt --container says %q here, not \"none\": the runner needs a virtual machine of its own", c)
	}
	return nil
}

func hypervChecks(ctx context.Context, g *Guest) error {
	h := g.host
	for _, f := range []func() error{
		func() error { return hypervMarks(ctx, h) },
		h.checkNoFilter, h.checkSecureBoot, h.checkVMBus, h.checkVsock, h.checkFamilies, h.checkOneUID,
	} {
		if err := f(); err != nil {
			return err
		}
	}
	return g.checkEgress(ctx)
}

// checkNoFilter: a filter of system calls on the runner alone answers in the
// kernel's place, so the tries for sockets below would say nothing about the
// account's other programs, which have no such filter.
func (h *Host) checkNoFilter() error {
	status, err := h.read("/proc/self/status")
	if err != nil {
		return fmt.Errorf("can't tell whether the runner has a filter of system calls: %w", err)
	}
	if v := statusField(status, "Seccomp"); v != "0" {
		return fmt.Errorf("the runner has a filter of system calls (/proc/self/status has Seccomp %q, not \"0\"), which can hide from it what other programs of its account can reach: "+
			"take RestrictAddressFamilies=, SystemCallFilter= and the like out of its systemd unit", v)
	}
	return nil
}

const secureBoot = "/sys/firmware/efi/efivars/SecureBoot-8be4df61-93ca-11d2-aa0d-00e098032b8c"

func (h *Host) checkSecureBoot() error {
	v, err := h.read(secureBoot)
	if err != nil {
		return fmt.Errorf("can't tell whether Secure Boot is on: %w", err)
	}
	if len(v) != 5 || v[4] != 1 { // four bytes of attributes, then the value
		return errors.New("Secure Boot is off: turn it on in the virtual machine's settings (template: Microsoft UEFI Certificate Authority)")
	}
	return nil
}

// The integration services through which the host and a guest exchange data and
// files, by the class of their device (Linux, include/linux/hyperv.h).
var hostServices = map[string]string{
	"a9a0f4e7-5a45-4d96-b827-8a841e8c03e6": "Key-Value Pair Exchange",
	"35fa2e29-ea23-4236-96ae-3a6ebacba440": "VSS",
	"34d14be3-dee4-41c8-9ae7-6b174977c192": "Guest Service Interface",
}

// Their programs in the guest, as the kernel names a process: 15 characters at most.
var hostDaemons = []string{"hv_kvp_daemon", "hv_vss_daemon", "hv_fcopy_daemon", "hv_fcopy_uio_da"}

const vmbus = "/sys/bus/vmbus/devices"

// checkVMBus: a service that is off in the machine's settings has no device here.
func (h *Host) checkVMBus() error {
	devices, err := h.dir(vmbus)
	if err != nil {
		return fmt.Errorf("can't read the devices that Hyper-V offers: %w", err)
	}
	if len(devices) == 0 {
		return fmt.Errorf("%s is empty, which it never is in a virtual machine on Hyper-V", vmbus)
	}
	for _, d := range devices {
		p := path.Join(vmbus, d, "class_id")
		id, err := h.read(p)
		if err != nil {
			return fmt.Errorf("can't tell what the host offers: %w", err)
		}
		id = strings.ToLower(strings.TrimSpace(id))
		class, ok := strings.CutPrefix(id, "{")
		class, ok2 := strings.CutSuffix(class, "}")
		if !ok || !ok2 || len(class) != 36 {
			return fmt.Errorf("%s can't be read: %s", p, short(id))
		}
		if name := hostServices[class]; name != "" {
			return fmt.Errorf("the host's service %q is on for this machine: turn it off in the machine's settings, under Integration Services", name)
		}
	}
	return h.checkDaemons()
}

func (h *Host) checkDaemons() error {
	name, err := h.running(hostDaemons)
	if err != nil {
		return fmt.Errorf("whether a program here exchanges data with the Windows host is unknown: %w", err)
	}
	if name != "" {
		return fmt.Errorf("%s runs here, which exchanges data with the Windows host: take the package linux-cloud-tools out of this guest", name)
	}
	return nil
}

// running is the first of the names, as the kernel has them, that a program here runs under, or "".
func (h *Host) running(names []string) (string, error) {
	procs, err := h.dir("/proc")
	if err != nil {
		return "", fmt.Errorf("can't read the list of programs that run: %w", err)
	}
	others := false
	for _, p := range procs {
		if strings.Trim(p, "0123456789") != "" {
			continue
		}
		name, err := h.read("/proc/" + p + "/comm")
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue // it has ended
		}
		if err != nil {
			return "", fmt.Errorf("can't read the list of programs that run: %w", err)
		}
		others = others || p == "1"
		if name = strings.TrimSpace(name); slices.Contains(names, name) {
			return name, nil
		}
	}
	if !others {
		return "", errors.New("/proc doesn't show the programs of other accounts")
	}
	return "", nil
}

// checkVsock: sockets to services on the Windows host. That one call fails
// proves little, so the module must be absent too, and not a part of the kernel.
func (h *Host) checkVsock() error {
	const block = "the setup of this guest blocks them: run `cuttle guest-setup`'s script again and restart the guest"
	switch err := h.Socket(unix.AF_VSOCK, unix.SOCK_STREAM, 0); {
	case err == nil:
		return errors.New("a program here can open sockets to the Windows host (AF_VSOCK): " + block)
	case !errors.Is(err, syscall.EAFNOSUPPORT):
		return fmt.Errorf("can't tell whether a program here can open sockets to the Windows host (AF_VSOCK): %w", err)
	}
	// After that try, which is what would load the module.
	mods, err := h.read("/proc/modules")
	if err != nil {
		return fmt.Errorf("can't tell which modules the kernel has loaded: %w", err)
	}
	if strings.TrimSpace(mods) == "" {
		return errors.New("/proc/modules is empty, so which modules the kernel has loaded is unknown")
	}
	for _, l := range strings.Split(mods, "\n") {
		name, _, _ := strings.Cut(l, " ")
		if name == "hv_sock" || strings.Contains(name, "vsock") {
			return fmt.Errorf("the kernel has the module %s, for sockets to the Windows host: %s", name, block)
		}
	}
	kernel, err := h.read(osrelease)
	if err != nil {
		return fmt.Errorf("can't read the kernel's release: %w", err)
	}
	p := path.Join("/lib/modules", strings.TrimSpace(kernel), "modules.builtin")
	builtin, err := h.read(p)
	if err != nil {
		return fmt.Errorf("can't tell what is built into the kernel: %w", err)
	}
	if strings.TrimSpace(builtin) == "" {
		return fmt.Errorf("%s is empty, so what is built into the kernel is unknown", p)
	}
	for _, l := range strings.Split(builtin, "\n") {
		if name := path.Base(l); name == "hv_sock.ko" || strings.Contains(name, "vsock") {
			return fmt.Errorf("this kernel has %s built in, for sockets to the Windows host, so nothing can take them away: use Ubuntu's own kernel (linux-generic)", name)
		}
	}
	return nil
}

// checkFamilies: sockets that the guest's firewall doesn't know as the account's.
// The packets of the first three are the kernel's own, and those of PPPOX are no
// IP, so the firewall never sees them. The block of their modules stops them, and
// that the firewall refuses a connect says nothing about the block. A family that
// is built in gives a socket too, so the try is enough.
func (h *Host) checkFamilies() error {
	const fix = "run `cuttle guest-setup`'s script again, then restart the guest"
	for _, f := range []struct {
		name                string
		family, kind, proto int
	}{
		{"AF_SMC", unix.AF_SMC, unix.SOCK_STREAM, 0},
		{"AF_RXRPC", unix.AF_RXRPC, unix.SOCK_DGRAM, unix.AF_INET}, // it has no other kind
		{"AF_RDS", unix.AF_RDS, unix.SOCK_SEQPACKET, 0},            // nor has this one
		{"AF_PPPOX", unix.AF_PPPOX, unix.SOCK_STREAM, 0},           // 0 is PPPoE
	} {
		switch err := h.Socket(f.family, f.kind, f.proto); {
		case err == nil:
			return fmt.Errorf("a program here can open sockets of the family %s, which the guest's firewall can't stop: %s", f.name, fix)
		case !errors.Is(err, syscall.EAFNOSUPPORT):
			return fmt.Errorf("can't tell whether a program here can open sockets of the family %s, which the guest's firewall can't stop: %w: %s", f.name, err, fix)
		}
	}
	return nil
}

// checkOneUID: the guest's firewall goes by the account's number, so the
// account must have no second one.
func (h *Host) checkOneUID() error {
	name, err := h.User()
	if err != nil || name == "" {
		return fmt.Errorf("can't tell the name of the runner's account: %w", first(err, errors.New("it has none")))
	}
	for _, p := range []string{"/etc/subuid", "/etc/subgid"} {
		text, err := h.read(p)
		if err != nil {
			return fmt.Errorf("can't tell whether the runner's account has further numbers: %w", err)
		}
		for _, l := range strings.Split(text, "\n") {
			who, _, _ := strings.Cut(l, ":")
			if who = strings.TrimSpace(who); who == name || who == strconv.Itoa(h.UID) {
				return fmt.Errorf("%s gives the runner's account further numbers, which the guest's firewall doesn't know: take its line out", p)
			}
		}
	}
	for _, d := range []string{"/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"} {
		for _, f := range []string{"newuidmap", "newgidmap"} {
			switch _, err := h.lstat(path.Join(d, f)); {
			case err == nil:
				return fmt.Errorf("%s/%s is here, by which an account can take another number: take the package uidmap out of this guest", d, f)
			case !errors.Is(err, fs.ErrNotExist):
				return fmt.Errorf("can't tell whether %s/%s is here: %w", d, f, err)
			}
		}
	}
	return nil
}
