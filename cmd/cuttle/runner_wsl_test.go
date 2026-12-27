package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/guest"
)

// A runner in WSL warns once, before it asks for work, and goes on, and any other runner
// says nothing of it, also where the kernel's name can't be read.
func TestRunnerWarnsInWSL(t *testing.T) {
	const warning = "cuttle runner: WARNING: this is WSL, which Cuttle doesn't support as a wall: an agent that breaks out of the sandbox can reach your Windows files and programs. Don't use it on a PC that can reach a plant\n"
	for _, c := range []struct {
		what, kernel string
		warnings     int
	}{
		{"WSL", "6.6.87.2-microsoft-standard-WSL2\n", 1},
		{"an ordinary Linux", "6.8.0-49-generic\n", 0},
		{"no kernel's name", "", 0},
	} {
		t.Run(c.what, func(t *testing.T) {
			code, said, takes := runOnHost(t, func(h *guest.Host) {
				if c.kernel == "" {
					os.Remove(filepath.Join(h.Root, "proc/sys/kernel/osrelease"))
				}
			}, c.kernel, "none")
			if code != exitStopTaken || len(takes) != 1 || !strings.Contains(said, "taking from") {
				t.Errorf("exit %d after %d takes:\n%s", code, len(takes), said)
			}
			if n := strings.Count(said, warning); n != c.warnings {
				t.Errorf("%d warnings, want %d:\n%s", n, c.warnings, said)
			}
			if c.warnings > 0 && strings.Index(said, warning) > strings.Index(said, "taking from") {
				t.Errorf("the warning comes after the runner asked for work:\n%s", said)
			}
		})
	}
}
