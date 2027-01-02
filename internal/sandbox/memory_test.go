package sandbox

import (
	"math"
	"os"
	"path/filepath"
	"testing"
)

func TestMemoryLeftGoesByEveryLimitAroundReef(t *testing.T) {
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
			got, err := memoryLeft(self, root)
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
