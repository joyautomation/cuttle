package guest

import (
	"context"
	_ "embed"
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
	h := good(t, map[string]string{"proc/self/mountinfo": mounts})
	h.VM = func(context.Context) (string, error) { return vm, nil }
	h.StateFS = func(string) (FS, error) { return FS{Magic: magicExt, MountID: 32, Size: 64 << 30}, nil } // 32 is "/" in all four
	h.kinds = Kinds
	return check(t, h, "lima")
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

// Lima's own disk is on the list although it has the Mac's user name, ssh's public
// keys and Lima's settings on it: Lima mounts it so that only root can read it. In
// the guest of the capture the runner's account was refused ("Permission denied").
func TestLimaDiskIsForRootAlone(t *testing.T) {
	for what, text := range map[string]string{"stock": limaStock, "ours": limaOurs, "one folder": limaOneFolder, "qemu": limaQEMU} {
		found := false
		for _, l := range strings.Split(text, "\n") {
			if f := strings.Fields(l); len(f) > 4 && f[4] == "/mnt/lima-cidata" {
				found = true
				opts := strings.Split(f[len(f)-1], ",")
				for _, o := range []string{"ro", "uid=0", "dmode=700", "fmode=700"} {
					if !slices.Contains(opts, o) {
						t.Errorf("%s: it is mounted without %s: %s", what, o, l)
					}
				}
			}
		}
		if !found {
			t.Errorf("%s: it isn't there", what)
		}
	}
}
