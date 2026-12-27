// Package guest looks at the Linux that a runner is in.
package guest

import (
	"os"
	"path/filepath"
	"strings"
)

// WSLWarning is what a runner says at its start in WSL, in one line, or ""
// anywhere else. root is where /proc and /run are. A file that can't be read
// is no mark: the runner starts as on any Linux.
func WSLWarning(root string) string {
	if !isWSL(root) {
		return ""
	}
	return "this is WSL, which Cuttle doesn't support as a wall: an agent that breaks out of the sandbox can reach your Windows files and programs. Don't use it on a PC that can reach a plant"
}

// isWSL looks for WSL's own marks. Each is enough: a kernel that the person
// built may have another name, and interop can be off.
func isWSL(root string) bool {
	kernel, _ := os.ReadFile(filepath.Join(root, "/proc/sys/kernel/osrelease"))
	if strings.Contains(strings.ToLower(string(kernel)), "microsoft") {
		return true
	}
	for _, p := range []string{"/run/WSL", "/proc/sys/fs/binfmt_misc/WSLInterop*"} {
		if m, _ := filepath.Glob(filepath.Join(root, p)); len(m) > 0 {
			return true
		}
	}
	return false
}
