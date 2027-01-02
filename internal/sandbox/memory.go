package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// MemoryLeft is what the limits around the sandboxes still allow, math.MaxInt64 with none. The machine may have less.
// systemd-run puts each sandbox below the user manager, wherever Reef runs, so a limit on Reef's own unit isn't one of theirs.
func MemoryLeft() (int64, error) {
	return memoryLeft("/proc/self/cgroup", "/sys/fs/cgroup", os.Getuid())
}

// sandboxesAt is the cgroup that the sandboxes of a process of uid in the cgroup own start in: app.slice of the user's
// manager, or own when no such manager is there, as in a container without systemd.
func sandboxesAt(own, root string, uid int) string {
	user := fmt.Sprintf("user@%d.service", uid)
	parts := strings.Split(own, "/")
	at := filepath.Join("/user.slice", fmt.Sprintf("user-%d.slice", uid), user)
	if i := slices.Index(parts, user); i >= 0 {
		at = filepath.Join("/", filepath.Join(parts[:i+1]...))
	} else if _, err := os.Stat(filepath.Join(root, at)); err != nil {
		return own
	}
	return filepath.Join(at, "app.slice")
}

// memoryLeft is MemoryLeft for the process of uid with this cgroup file, and the root of the cgroups. In a container the root is the container's.
func memoryLeft(file, root string, uid int) (int64, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	left := int64(math.MaxInt64)
	for l := range strings.Lines(string(b)) {
		path, ok := strings.CutPrefix(strings.TrimSpace(l), "0::")
		if !ok {
			continue // of cgroup v1, which systemd-run's limits aren't set in
		}
		for at := sandboxesAt(filepath.Join("/", path), root, uid); ; at = filepath.Dir(at) {
			dir := filepath.Join(root, at)
			for _, name := range []string{"memory.max", "memory.high"} {
				most, err := memoryLimit(filepath.Join(dir, name))
				if err != nil {
					return 0, err
				}
				if most == math.MaxInt64 {
					continue
				}
				used, err := memoryUsed(dir)
				if err != nil {
					return 0, err
				}
				left = min(left, max(0, most-used))
			}
			if at == "/" {
				break
			}
		}
	}
	return left, nil
}

// memoryLimit reads a limit, math.MaxInt64 for none. The root has no such file.
func memoryLimit(file string) (int64, error) {
	b, err := os.ReadFile(file)
	s := strings.TrimSpace(string(b))
	if errors.Is(err, fs.ErrNotExist) || err == nil && s == "max" {
		return math.MaxInt64, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s can't be read: %q", file, s)
	}
	return n, nil
}

// memoryUsed is what the cgroup in dir has in use, without the files that the kernel keeps in memory and can drop.
func memoryUsed(dir string) (int64, error) {
	b, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return 0, err
	}
	used, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0, err
	}
	if b, err = os.ReadFile(filepath.Join(dir, "memory.stat")); err != nil {
		return 0, err
	}
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) == 2 && (f[0] == "active_file" || f[0] == "inactive_file") {
			if n, err := strconv.ParseInt(f[1], 10, 64); err == nil {
				used -= n
			}
		}
	}
	return max(0, used), nil
}

// MemoryUsed is what h's sandbox has in use, 0 when that isn't known.
func MemoryUsed(h Handle) int64 {
	if m, ok := h.(interface{ MemoryUsed() int64 }); ok {
		return m.MemoryUsed()
	}
	return 0
}

// MemoryUsed is for the func of that name.
func (h *bwrapHandle) MemoryUsed() int64 {
	h.mu.Lock()
	dir := h.scopeDir
	h.mu.Unlock()
	if dir == "" {
		return 0
	}
	used, err := memoryUsed(dir)
	if err != nil {
		return 0
	}
	return used
}
