package guest

import (
	"context"
	"fmt"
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

// limaChecks: Lima's disk must be mounted so that only root can read it, as Lima does.
func limaChecks(_ context.Context, g *Guest) error {
	text, err := g.host.read(mountinfo)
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
		for _, o := range []string{"uid=0", "dmode=700"} {
			if !slices.Contains(m.super, o) {
				return fmt.Errorf("%s is mounted without %s, so others than root may read it, and it has Lima's settings on it: restart the guest, and let only Lima mount it", limaDisk, o)
			}
		}
	}
	return nil
}
