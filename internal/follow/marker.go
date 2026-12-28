package follow

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Can a box tell that it was put back from a copy? All that it saved was copied too, so
// nothing sure exists here. But a file that is copied is a new file: it has another inode
// number, or another time of birth. So each save makes a small new file, the marker, and
// the state says what the file system knows of it.
//
// A copy of the whole disk, a snapshot and a clone keep all of that: they are NOT noticed.
//
// A false alarm is worse here than one that is missing, since no unit starts after it. So
// only a value that is there twice and differs counts, and only on file systems that were
// seen to keep it over a remount.

// marker is what the state says of its marker file.
type marker struct {
	Name    string `json:"name"`
	FS      int64  `json:"fs,omitempty"`      // the file system's kind, as statfs has it
	Inode   uint64 `json:"inode,omitempty"`   // 0: not known, or not kept by this file system
	Born    string `json:"born,omitempty"`    // likewise ""
	Machine string `json:"machine,omitempty"` // /etc/machine-id, likewise
}

// keeps are the file systems that were seen to keep a file's inode number and time of birth
// over a remount: ext2 to ext4 (one number), xfs and btrfs. FAT gives new inode numbers.
// Overlay did keep them, but the kernel's documents don't promise it.
var keeps = map[int64]bool{unix.EXT4_SUPER_MAGIC: true, unix.XFS_SUPER_MAGIC: true, unix.BTRFS_SUPER_MAGIC: true}

// look is what the file system and the machine say of the marker file at path now. A value
// that can't be had is left out.
func look(path string) marker {
	m := marker{Name: filepath.Base(path), Machine: machineID("/etc")}
	var fs unix.Statfs_t
	if unix.Statfs(filepath.Dir(path), &fs) != nil {
		return m
	}
	m.FS = int64(fs.Type)
	if !keeps[m.FS] {
		return m
	}
	var st unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_INO|unix.STATX_BTIME, &st) != nil {
		return m
	}
	if st.Mask&unix.STATX_INO != 0 {
		m.Inode = st.Ino
	}
	if st.Mask&unix.STATX_BTIME != 0 && st.Btime.Sec > 0 {
		m.Born = strconv.FormatInt(st.Btime.Sec, 10) + "." + strconv.FormatUint(uint64(st.Btime.Nsec), 10)
	}
	return m
}

// machineID is the machine's id, "" for none that lasts: one that is mounted over the file
// is made anew at each boot.
func machineID(etc string) string {
	var dir, file unix.Stat_t
	p := filepath.Join(etc, "machine-id")
	if unix.Stat(etc, &dir) != nil || unix.Stat(p, &file) != nil || dir.Dev != file.Dev {
		return ""
	}
	b, err := os.ReadFile(p)
	id := strings.TrimSpace(string(b))
	if err != nil || len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		return ""
	}
	return id
}

// blind reports that the file says nothing of a copy on this file system.
func (m marker) blind() bool { return m.Inode == 0 && m.Born == "" }

// copied is how now, the marker file as it is, shows that was, the state's word of it, is
// from a copy. "" for no sign.
func (was marker) copied(now marker) string {
	switch {
	case was.Machine != "" && now.Machine != "" && was.Machine != now.Machine:
		return "it was saved on another machine, or this machine's system was installed anew"
	case was.FS != 0 && now.FS != 0 && was.FS != now.FS:
		return "it was saved on another file system"
	case was.Inode != 0 && now.Inode != 0 && was.Inode != now.Inode,
		was.Born != "" && now.Born != "" && was.Born != now.Born:
		return "its files are copies of the ones that were saved"
	}
	return ""
}
