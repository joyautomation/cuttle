package guest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
)

// limaTypes and limaPaths are the mounts of a real guest: Lima 2.3.2 with
// Ubuntu 24.04 on Apple's virtualization, made as docs/Remote-runner.md says and
// looked at right after its first start, before guest-setup and without a runner.
// What is mounted later in a guest's life isn't here, so it is refused.
var limaTypes = []string{"bpf", "cgroup2", "configfs", "debugfs", "devpts", "devtmpfs", "efivarfs", "ext4", "fusectl",
	"hugetlbfs", "mqueue", "proc", "pstore", "securityfs", "sysfs", "tmpfs", "tracefs"}

var limaPaths = map[string][]Listed{
	"/boot/efi":                {{Type: "vfat", Writable: true}},
	"/proc/sys/fs/binfmt_misc": {{Type: "autofs", Writable: true}, {Type: "binfmt_misc", Writable: true}},
	limaDisk:                   {{Type: "iso9660"}}, // limaChecks has more on it
}

// limaDisk is where Lima mounts the disk with which it sets the guest up. It has
// the Mac's user name, ssh's public keys and Lima's settings on it.
const limaDisk = "/mnt/lima-cidata"

func limaMarks(ctx context.Context, h *Host) error { return h.checkNoContainer(ctx) }

func limaChecks(_ context.Context, g *Guest) error {
	if err := g.host.checkLimaDisk(); err != nil {
		return err
	}
	return g.host.checkLimaAgent()
}

// limaAgent is Lima's program in a guest, also as the kernel names it (15 characters). It tells
// the Mac which ports are listened on here, and Lima opens each of them on the Mac's 127.0.0.1.
// A guest made with --plain has none, and then the Mac's side doesn't look for ports either.
const limaAgent = "lima-guestagent"

// limaAgentFiles are its program and its unit, where Lima puts them unless it is told otherwise.
// One that is there starts with the guest.
var limaAgentFiles = []string{"/usr/local/bin/" + limaAgent, "/etc/systemd/system/" + limaAgent + ".service"}

// checkLimaAgent refuses a guest that wasn't made with --plain. It can't see the Mac's side: a
// forward that somebody set up there as static works without the agent.
func (h *Host) checkLimaAgent() error {
	const fix = "through it any program here can open ports on the Mac: make the guest anew with --plain, as docs/Remote-runner.md says"
	name, err := h.running([]string{limaAgent})
	if err != nil {
		return fmt.Errorf("whether Lima's agent runs here is unknown: %w", err)
	}
	if name != "" {
		return fmt.Errorf("Lima's agent (%s) runs here, and %s", name, fix)
	}
	for _, p := range limaAgentFiles {
		switch _, err := h.lstat(p); {
		case err == nil:
			return fmt.Errorf("Lima's agent is installed here (%s), and %s", p, fix)
		case !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("can't tell whether Lima's agent is installed here: %w", err)
		}
	}
	return nil
}

// checkLimaDisk: Lima's disk must be mounted so that only root can read it, as Lima does. It has
// modes of its own (Rock Ridge), and dmode= counts instead of them only with overriderockperm.
func (h *Host) checkLimaDisk() error {
	text, err := h.read(mountinfo)
	if err != nil {
		return fmt.Errorf("can't read %s: %w", mountinfo, err)
	}
	ms, err := parseMounts(text)
	if err != nil {
		return err
	}
	for _, m := range ms {
		if m.path != limaDisk {
			continue
		}
		for _, o := range []string{"uid=0", "dmode=700", "overriderockperm"} {
			if !slices.Contains(m.super, o) {
				return fmt.Errorf("%s is mounted without %s, so others than root may read it, and it has Lima's settings on it: restart the guest, and let only Lima mount it", limaDisk, o)
			}
		}
	}
	return nil
}
