package guest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWSLWarning(t *testing.T) {
	const kernel, plain = "proc/sys/kernel/osrelease", "6.8.0-49-generic\n"
	for _, c := range []struct {
		what  string
		files map[string]string
		warns bool
	}{
		{"an ordinary Linux", map[string]string{kernel: plain, "proc/sys/fs/binfmt_misc/status": "enabled\n", "run/lock/x": ""}, false},
		{"a cloud VM on Hyper-V", map[string]string{kernel: "6.17.0-1010-azure\n"}, false},
		{"nothing readable", nil, false},
		{"WSL 2's kernel", map[string]string{kernel: "6.6.87.2-microsoft-standard-WSL2\n"}, true},
		{"WSL 1's kernel", map[string]string{kernel: "4.4.0-19041-Microsoft\n"}, true},
		{"only /run/WSL", map[string]string{kernel: plain, "run/WSL/1_interop": ""}, true},
		{"only WSLInterop", map[string]string{kernel: plain, "proc/sys/fs/binfmt_misc/WSLInterop": ""}, true},
		{"only WSLInterop-late", map[string]string{kernel: plain, "proc/sys/fs/binfmt_misc/WSLInterop-late": ""}, true},
		{"/run/WSL, and no kernel's name", map[string]string{"run/WSL/1_interop": ""}, true},
	} {
		root := t.TempDir()
		for p, s := range c.files {
			p = filepath.Join(root, p)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		w := WSLWarning(root)
		if (w != "") != c.warns || strings.Contains(w, "\n") {
			t.Errorf("%s: %q", c.what, w)
		}
		for _, s := range []string{"this is WSL", "doesn't support", "Windows files and programs", "a plant"} {
			if c.warns && !strings.Contains(w, s) {
				t.Errorf("%s: %q doesn't say %q", c.what, w, s)
			}
		}
	}
}
