package testns

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// A process outside that holds a file lock can't be seen or signalled from
// inside. The helper tries on that one process only, so a hole here costs
// nothing but the decoy.
func TestAProcessOutsideIsOutOfReach(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	decoy := exec.Command("sleep", "60")
	decoy.ExtraFiles = []*os.File{f}
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { decoy.Process.Kill(); decoy.Wait() }()
	if b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/fdinfo/3", decoy.Process.Pid)); !strings.Contains(string(b), "FLOCK") {
		t.Fatalf("the decoy holds no lock, the test tests nothing: %s", b)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a := Args(dir, self, "-test.run=^TestHelperInside$", "-test.v")
	c := exec.Command(a[0], a[1:]...)
	c.Env = append(os.Environ(), "CUTTLE_TESTNS_DECOY="+strconv.Itoa(decoy.Process.Pid))
	out, err := c.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestHelperInside") {
		t.Fatalf("inside: %v\n%s", err, out)
	}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", decoy.Process.Pid)); err != nil || strings.Contains(string(b), ") Z ") {
		t.Fatalf("the decoy did not survive: %s %v", b, err)
	}
}

// TestHelperInside is the other half of the test above.
func TestHelperInside(t *testing.T) {
	pid, err := strconv.Atoi(os.Getenv("CUTTLE_TESTNS_DECOY"))
	if err != nil {
		t.Skip("a helper of TestAProcessOutsideIsOutOfReach")
	}
	if !Inside() {
		t.Fatal("not inside")
	}
	if err := syscall.Kill(pid, syscall.SIGTERM); err != syscall.ESRCH {
		t.Errorf("signalling the decoy: %v, want no such process", err)
	}
	ents, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err == nil {
			n++
		}
	}
	if n == 0 || n > 5 {
		t.Errorf("%d processes in /proc, want this one and bwrap's", n)
	}
	if _, err := os.Stat("/run/user"); !os.IsNotExist(err) {
		t.Errorf("the user's systemd is in reach: %v", err)
	}
}

func TestOutsideIsNotInside(t *testing.T) {
	if ns, _ := os.Readlink("/proc/self/ns/pid"); ns != hostPIDs {
		t.Skip("in a container")
	}
	if Inside() {
		t.Fatal("the host counts as inside")
	}
}
