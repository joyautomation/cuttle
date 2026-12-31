package guest

import (
	"context"
	_ "embed"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// /proc/self/mountinfo of four real guests: Lima 2.3.2 on a Mac with Apple's
// processor, Ubuntu 24.04, each right after its first start. The Mac's user is
// USER here, and the names of the shares, which Lima makes from their paths, are zeros.
var (
	//go:embed testdata/lima-stock.mountinfo
	limaStock string // as Lima makes it: the Mac's home, read-only
	//go:embed testdata/lima-ours.mountinfo
	limaOurs string // as docs/Remote-runner.md makes it
	//go:embed testdata/lima-one-folder.mountinfo
	limaOneFolder string // with one folder of the Mac, writable
	//go:embed testdata/lima-qemu.mountinfo
	limaQEMU string // no folder, on QEMU
)

// checkLima is the real kind's check of a guest with these mounts and this mark.
func checkLima(t *testing.T, mounts, vm string) error {
	t.Helper()
	return check(t, limaHost(t, mounts, vm), "lima")
}

func limaHost(t *testing.T, mounts, vm string) *Host {
	t.Helper()
	return limaHostWith(t, mounts, vm, nil)
}

func limaHostWith(t *testing.T, mounts, vm string, files map[string]string) *Host {
	t.Helper()
	all := map[string]string{"proc/self/mountinfo": mounts, "proc/1/comm": "systemd\n", "proc/77/comm": "sshd\n"}
	maps.Copy(all, files)
	h := good(t, all)
	h.AllowUntried = true
	h.Container = func(context.Context) (string, error) { return "none", nil }
	h.VM = func(context.Context) (string, error) { return vm, nil }
	h.StateFS = func(string) (FS, error) { return FS{Magic: magicExt, MountID: 32, Size: 64 << 30}, nil } // 32 is "/" in all four
	h.kinds = Kinds
	return h
}

// Until a runner has worked on a real Mac, a guest that passes every check is
// refused too. The switch lifts that refusal and no other.
func TestLimaIsUntried(t *testing.T) {
	h := limaHost(t, limaOurs, "apple")
	h.AllowUntried = false
	refused(t, "without the switch", check(t, h, "lima"), "--guest=lima isn't ready: no runner has worked on a real Mac yet")
	for what, c := range map[string]struct {
		change func(*Host)
		says   string
	}{
		"another mark": {func(h *Host) { h.VM = func(context.Context) (string, error) { return "qemu", nil } }, `"qemu"`},
		"WSL": {func(h *Host) {
			if err := os.MkdirAll(filepath.Join(h.Root, "run/WSL"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(h.Root, "run/WSL/1_interop"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}, "this is WSL"},
		"an empty answer": {func(h *Host) { h.Container = func(context.Context) (string, error) { return "", nil } }, `--container says ""`},
		"no kernel":       {func(h *Host) { h.Root = t.TempDir() }, "osrelease"},
		"a container":     {func(h *Host) { h.Container = func(context.Context) (string, error) { return "systemd-nspawn", nil } }, `"systemd-nspawn"`},
		"no answer to it": {func(h *Host) {
			h.Container = func(context.Context) (string, error) { return "", errors.New("not found") }
		}, "whether this is a container"},
		"root":             {func(h *Host) { h.UID = 0 }, "runs as root"},
		"a second group":   {func(h *Host) { h.Groups = func() ([]int, error) { return []int{1002, 27}, nil } }, "group 27"},
		"a rule of sudo":   {func(h *Host) { h.Account = func(context.Context, int) error { return errSudo } }, "sudo without a password"},
		"Docker":           {func(h *Host) { h.Dial = func(string) error { return nil } }, "can become root"},
		"the state's disk": {func(h *Host) { h.StateFS = func(string) (FS, error) { return FS{Magic: 1, MountID: 32}, nil } }, "another filesystem"},
	} {
		h := limaHost(t, limaOurs, "apple")
		c.change(h)
		refused(t, what, check(t, h, "lima"), "--guest=lima: ", c.says)
	}
	// Hyper-V's kind doesn't need it, and testKinds' neither.
	for _, k := range append(slices.Clone(testKinds), Kinds...) {
		if (k.Untried != "") != (k.Name == "lima") {
			t.Errorf("%s: untried %q", k.Name, k.Untried)
		}
	}
}

func TestLimaCaptures(t *testing.T) {
	if err := checkLima(t, limaOurs, "apple"); err != nil {
		t.Errorf("made as the page says: %v", err)
	}
	refused(t, "the Mac's home", checkLima(t, limaStock, "apple"), `--guest=lima: "/Users/USER" (virtiofs) is mounted here`)
	refused(t, "one folder", checkLima(t, limaOneFolder, "apple"), `--guest=lima: "/Users/USER/cuttle-mac/share" (virtiofs) is mounted here`)
	refused(t, "on QEMU", checkLima(t, limaQEMU, "qemu"), `systemd-detect-virt says "qemu" here, not "apple"`)
	// Only its mark tells that one: its mounts are those of a good guest.
	if err := checkLima(t, limaQEMU, "apple"); err != nil {
		t.Errorf("the mounts on QEMU: %v", err)
	}
}

// Beside a good guest's mounts, everything that could be the Mac's is refused, and
// so is what is listed for one path when it is at another.
func TestLimaMounts(t *testing.T) {
	for what, l := range map[string]string{
		"a folder of the Mac":              "90 32 0:50 / /data ro - virtiofs m ro",
		"the same, by 9p":                  "90 32 0:50 / /data ro - 9p m ro",
		"the same, by sshfs":               "90 32 0:50 / /data ro - fuse.sshfs :/x ro",
		"a folder on a listed path":        "90 67 0:50 / /mnt/lima-cidata ro - virtiofs m ro",
		"Lima's programs for Intel":        "90 32 0:50 / /mnt/lima-rosetta rw - virtiofs vz-rosetta rw",
		"a further disk of Lima's":         "90 32 253:32 / /mnt/lima-data rw - ext4 /dev/vdc1 rw",
		"Lima's own disk, writable":        "90 32 253:16 / /mnt/lima-cidata rw - iso9660 /dev/vdb rw",
		"another type in its place":        "90 32 253:16 / /mnt/lima-cidata ro - ext4 /dev/vdb ro",
		"below it":                         "90 67 253:16 / /mnt/lima-cidata/x ro - iso9660 /dev/vdb ro",
		"a CD elsewhere":                   "90 32 253:16 / /media ro - iso9660 /dev/vdb ro",
		"a FAT disk elsewhere":             "90 32 253:32 / /data ro - vfat /dev/vdc1 ro",
		"another disk on /boot/efi":        "90 48 253:32 / /boot/efi ro - ext4 /dev/vdc1 ro",
		"an autofs elsewhere":              "90 32 0:50 / /net ro - autofs x ro",
		"binfmt_misc elsewhere":            "90 32 0:37 / /data ro - binfmt_misc binfmt_misc ro",
		"another type over binfmt_misc":    "90 40 0:50 / /proc/sys/fs/binfmt_misc ro - tmpfs x ro",
		"a snap, which the capture hasn't": "90 32 7:0 / /snap/x/1 ro,nodev - squashfs /dev/loop0 ro",
	} {
		_, rest, _ := strings.Cut(l, " / ")
		path, _, _ := strings.Cut(rest, " ")
		refused(t, what, checkLima(t, limaOurs+l+"\n", "apple"), "--guest=lima: ", `"`+path+`"`, "is mounted here")
	}
}

// The list has what the capture has, and nothing more.
func TestLimaListIsTheCaptures(t *testing.T) {
	ms, err := parseMounts(limaOurs)
	if err != nil {
		t.Fatal(err)
	}
	for _, typ := range limaTypes {
		if !slices.ContainsFunc(ms, func(m mount) bool { _, byPath := limaPaths[m.path]; return m.fstype == typ && !byPath }) {
			t.Errorf("no mount of the capture needs the type %s", typ)
		}
	}
	for path, ls := range limaPaths {
		for _, l := range ls {
			if !slices.ContainsFunc(ms, func(m mount) bool { return m.path == path && m.fstype == l.Type && m.readOnly == !l.Writable }) {
				t.Errorf("the capture has no mount as %s's %+v", path, l)
			}
		}
	}
}

// Lima's own disk may be there because only root can read it: Lima mounts it so,
// and in the guest of the capture the runner's account was refused ("Permission
// denied"). Mounted otherwise it is refused.
func TestLimaDiskIsForRootAlone(t *testing.T) {
	const disk = ",uid=0,dmode=700,fmode=700,"
	if strings.Count(limaOurs, disk) != 1 {
		t.Fatal("the capture's disk has other options")
	}
	for with, says := range map[string]string{
		",dmode=700,fmode=700,":            "without uid=0",
		",uid=501,dmode=700,fmode=700,":    "without uid=0",
		",gid=0,dmode=700,fmode=700,":      "without uid=0",
		",uid=0,fmode=700,":                "without dmode=700",
		",uid=0,dmode=755,fmode=700,":      "without dmode=700",
		",uid=0,mode=700,fmode=700,":       "without dmode=700",
		",uid=01,dmode=700,fmode=700,":     "without uid=0",
		",uid=0,dmode=7000,fmode=700,x=1,": "without dmode=700",
	} {
		refused(t, with, checkLima(t, strings.Replace(limaOurs, disk, with, 1), "apple"), "--guest=lima: ", "/mnt/lima-cidata is mounted "+says)
	}
	// Without this one the disk's own modes count, and not dmode.
	if strings.Count(limaOurs, "overriderockperm") != 1 {
		t.Fatal("the capture's disk has other options")
	}
	for _, with := range []string{"norock", "xoverriderockperm", "overriderockperm=0"} {
		refused(t, with, checkLima(t, strings.Replace(limaOurs, "overriderockperm", with, 1), "apple"), "--guest=lima: ", "/mnt/lima-cidata is mounted without overriderockperm")
	}
	// The mount's own options say nothing about who can read it, and a second
	// disk over the first is looked at too.
	const second = "92 67 253:32 / /mnt/lima-cidata ro,uid=0,dmode=700 - iso9660 /dev/vdc ro\n"
	refused(t, "a second disk", checkLima(t, limaOurs+second, "apple"), "/mnt/lima-cidata is mounted without uid=0")
	// Without the disk there is nothing to read.
	var none []string
	for _, l := range strings.SplitAfter(limaOurs, "\n") {
		if !strings.Contains(l, " /mnt/lima-cidata ") {
			none = append(none, l)
		}
	}
	if err := checkLima(t, strings.Join(none, ""), "apple"); err != nil {
		t.Errorf("without the disk: %v", err)
	}
}

// Lima's agent, by which a port here gets to the Mac, isn't in a guest that was made with --plain.
func TestLimaAgent(t *testing.T) {
	for _, c := range []struct {
		what, file, text string
		says             string
	}{
		{"it runs", "proc/88/comm", "lima-guestagent\n", "(lima-guestagent) runs here, and through it any program here can open ports on the Mac: make the guest anew with --plain"},
		{"its program", "usr/local/bin/lima-guestagent", "x", "installed here (/usr/local/bin/lima-guestagent)"},
		{"its unit", "etc/systemd/system/lima-guestagent.service", "x", "installed here (/etc/systemd/system/lima-guestagent.service)"},
		{"others' programs hidden", "proc/1/comm", "ABSENT", "whether Lima's agent runs here is unknown"},
		{"a program that can't be read", "proc/88/comm/x", "", "whether Lima's agent runs here is unknown"},
		{"a place that can't be read", "usr/local/bin", "a file", "can't tell whether Lima's agent is installed here"},
	} {
		refused(t, c.what, check(t, limaHostWith(t, limaOurs, "apple", map[string]string{c.file: c.text}), "lima"), "--guest=lima: ", c.says)
	}
	// One that only looks like it, and one that has ended.
	h := limaHostWith(t, limaOurs, "apple", map[string]string{"proc/88/comm": "lima-guest\n", "proc/99/x": "", "usr/local/bin/lima": ""})
	if err := check(t, h, "lima"); err != nil {
		t.Error(err)
	}
}
