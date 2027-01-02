package sandbox

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestMemoryLeftGoesByEveryLimitAroundTheSandboxes(t *testing.T) {
	const user = "user.slice/user-7.slice/user@7.service"
	const stat = "anon 10\nfile 90\ninactive_file 50\nactive_file 20\nshmem 20\n"
	for name, c := range map[string]struct {
		self string
		in   map[string]string // below the root of the cgroups
		want int64             // -1: an error
	}{
		"no limit":      {"0::/a/b\n", map[string]string{"a/memory.max": "max\n"}, math.MaxInt64},
		"its own":       {"0::/a/b\n", map[string]string{"a/b/memory.max": "1000\n", "a/b/memory.current": "300\n"}, 770},
		"a parent's":    {"0::/a/b\n", map[string]string{"a/b/memory.max": "1000\n", "a/b/memory.current": "300\n", "a/memory.max": "900", "a/memory.current": "600"}, 370},
		"a container's": {"0::/\n", map[string]string{"memory.max": "1000\n", "memory.current": "300\n"}, 770},
		"a soft one":    {"0::/a\n", map[string]string{"a/memory.max": "1000", "a/memory.high": "500", "a/memory.current": "300"}, 270},
		"used up":       {"0::/a\n", map[string]string{"a/memory.max": "100", "a/memory.current": "300"}, 0},
		"the old kind":  {"5:memory:/a\n", map[string]string{"a/memory.max": "1000"}, math.MaxInt64},
		"unreadable":    {"0::/a\n", map[string]string{"a/memory.max": "lots"}, -1},
		"no use":        {"0::/a\n", map[string]string{"a/memory.max": "1000"}, -1},

		// The sandboxes are in the user manager's app.slice, wherever Reef is.
		"of Reef's own unit":     {"0::/" + user + "/app.slice/reef.service\n", map[string]string{user + "/app.slice/reef.service/memory.max": "0", user + "/app.slice/reef.service/memory.current": "1"}, math.MaxInt64},
		"of Reef's own slice":    {"0::/" + user + "/my.slice/reef.scope\n", map[string]string{user + "/my.slice/memory.max": "0", user + "/my.slice/memory.current": "1"}, math.MaxInt64},
		"of Reef's session":      {"0::/user.slice/user-7.slice/session-3.scope\n", map[string]string{user + "/memory.max": "max", "user.slice/user-7.slice/session-3.scope/memory.max": "0", "user.slice/user-7.slice/session-3.scope/memory.current": "1"}, math.MaxInt64},
		"of Reef, by the system": {"0::/system.slice/reef.service\n", map[string]string{user + "/memory.max": "max", "system.slice/reef.service/memory.max": "0", "system.slice/reef.service/memory.current": "1"}, math.MaxInt64},
		"of app.slice":           {"0::/user.slice/user-7.slice/session-3.scope\n", map[string]string{user + "/app.slice/memory.max": "1000", user + "/app.slice/memory.current": "300"}, 770},
		"of the manager":         {"0::/system.slice/reef.service\n", map[string]string{user + "/memory.max": "1000", user + "/memory.current": "300"}, 770},
		"of all the user has":    {"0::/" + user + "/app.slice/reef.service\n", map[string]string{"user.slice/user-7.slice/memory.high": "1000", "user.slice/user-7.slice/memory.current": "300"}, 770},
		"a manager elsewhere":    {"0::/box/user@7.service/app.slice/reef.service\n", map[string]string{"box/memory.max": "1000", "box/memory.current": "300", "box/user@7.service/app.slice/reef.service/memory.max": "0", "box/user@7.service/app.slice/reef.service/memory.current": "1"}, 770},
		"another user's":         {"0::/a/user@8.service/b\n", map[string]string{"a/user@8.service/b/memory.max": "1000", "a/user@8.service/b/memory.current": "300"}, 770},
	} {
		t.Run(name, func(t *testing.T) {
			root, self := t.TempDir(), filepath.Join(t.TempDir(), "cgroup")
			write := func(p, s string) {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			write(self, c.self)
			for p, s := range c.in {
				write(filepath.Join(root, p), s)
				write(filepath.Join(root, filepath.Dir(p), "memory.stat"), stat)
			}
			got, err := memoryLeft(self, root, 7)
			if (err != nil) != (c.want < 0) || err == nil && got != c.want {
				t.Errorf("%d, %v, want %d", got, err, c.want)
			}
		})
	}
	if _, err := MemoryLeft(); err != nil {
		t.Errorf("of this process: %v", err)
	}
}

func TestMemoryUsedByASandbox(t *testing.T) {
	dir := t.TempDir()
	h := &bwrapHandle{}
	if n := MemoryUsed(h); n != 0 {
		t.Errorf("its scope was never seen: %d", n)
	}
	h.scopeDir = dir
	if n := MemoryUsed(h); n != 0 {
		t.Errorf("unreadable: %d", n)
	}
	for f, s := range map[string]string{"memory.current": "300\n", "memory.stat": "inactive_file 50\nactive_file 20\n"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if n := MemoryUsed(h); n != 230 {
		t.Errorf("%d", n)
	}
}
