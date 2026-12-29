package guest

// limaTypes and limaPaths are the mounts of a real guest: Lima 2.3.2 with
// Ubuntu 24.04 on Apple's virtualization, made as docs/Remote-runner.md says and
// looked at right after its first start, before guest-setup and without a runner.
// What is mounted later in a guest's life isn't here, so it is refused.
var limaTypes = []string{"bpf", "cgroup2", "configfs", "debugfs", "devpts", "devtmpfs", "efivarfs", "ext4", "fusectl",
	"hugetlbfs", "mqueue", "proc", "pstore", "securityfs", "sysfs", "tmpfs", "tracefs"}

var limaPaths = map[string][]Listed{
	"/boot/efi":                {{Type: "vfat", Writable: true}},
	"/proc/sys/fs/binfmt_misc": {{Type: "autofs", Writable: true}, {Type: "binfmt_misc", Writable: true}},
	// The disk with which Lima sets the guest up. Lima mounts it for root alone.
	"/mnt/lima-cidata": {{Type: "iso9660"}},
}
