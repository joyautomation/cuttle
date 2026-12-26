package sandbox

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// tinyELF is a static program that exits with status 7 through the other
// ABI's call gate: on amd64 a 32-bit call (int 0x80), on arm64 a 32-bit ARM
// call (svc 0). The filters name their own architecture only, so such a call
// must kill the process. The bytes are built here: the repository holds no
// binary.
func tinyELF(t *testing.T) []byte {
	t.Helper()
	const base = 0x10000
	var code []byte
	var machine uint16
	var class byte
	switch runtime.GOARCH {
	case "amd64":
		class, machine = 1, 3 // 32-bit x86: the kernel runs it in compat mode
		code = []byte{0xb8, 1, 0, 0, 0, 0xbb, 7, 0, 0, 0, 0xcd, 0x80}
	case "arm64":
		class, machine = 1, 40                                           // 32-bit ARM
		for _, w := range []uint32{0xe3a07001, 0xe3a00007, 0xef000000} { // mov r7,#1; mov r0,#7; svc 0
			code = binary.LittleEndian.AppendUint32(code, w)
		}
	default:
		t.Skipf("no program of another ABI for %s", runtime.GOARCH)
	}
	const ehdr, phdr = 52, 32
	le := binary.LittleEndian
	var b bytes.Buffer
	b.Write([]byte{0x7f, 'E', 'L', 'F', class, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	var flags uint32
	if machine == 40 {
		flags = 0x05000000 // EABI version 5
	}
	for _, v := range []any{uint16(2), machine, uint32(1), uint32(base + ehdr + phdr), uint32(ehdr), uint32(0),
		flags, uint16(ehdr), uint16(phdr), uint16(1), uint16(0), uint16(0), uint16(0)} {
		binary.Write(&b, le, v)
	}
	size := uint32(ehdr + phdr + len(code))
	for _, v := range []uint32{1, 0, base, base, size, size, 5, 0x1000} { // PT_LOAD, r-x
		binary.Write(&b, le, v)
	}
	b.Write(code)
	return b.Bytes()
}

// A process that calls the kernel through another ABI than the filter's is
// killed, not let through under the wrong numbers.
func TestAProcessOfAnotherABIIsKilled(t *testing.T) {
	b := newTB(t)
	prog := filepath.Join(t.TempDir(), "other-abi")
	if err := os.WriteFile(prog, tinyELF(t), 0o755); err != nil {
		t.Fatal(err)
	}
	// First without a sandbox: the machine must run that ABI at all.
	err := exec.Command(prog).Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 7 {
		msg := "this machine doesn't run the other ABI (" + runtime.GOARCH + "): " + errString(err)
		if runtime.GOARCH == "amd64" && os.Getenv("CI") != "" {
			t.Fatal(msg) // the amd64 machines of CI have it
		}
		t.Skip(msg + "; so the kill of a process of another ABI isn't tested here")
	}
	b.Tools["other-abi"] = prog
	for _, p := range []Profile{Agent, Gate, Twin} {
		code, err, out := run(t, b, Spec{Profile: p, Argv: []string{ToolsDir + "/other-abi"}})
		// bwrap reports a child killed by signal n as 128+n.
		if code != 128+int(syscall.SIGSYS) {
			t.Errorf("%s: exit %d (%v), want the kill by SIGSYS (%d): %s", p, code, err, 128+int(syscall.SIGSYS), out)
		}
	}
}

func errString(err error) string {
	if err == nil {
		return "it ran with status 0"
	}
	return err.Error()
}

// Which of the two filters kills is not what the run above shows: the core
// lock's filter (the helper's own) stacks on the profile's and checks the
// architecture too, so either one alone would make that test pass. So each
// filter's own opening is read: load the architecture, and compare it with this
// one's, the rest being a kill.
func TestEachFilterChecksTheArchitectureFirst(t *testing.T) {
	prog, err := seccompProgram(Agent)
	if err != nil {
		t.Fatal(err)
	}
	var profile []unix.SockFilter
	for ; len(prog) >= 8; prog = prog[8:] {
		profile = append(profile, unix.SockFilter{Code: binary.NativeEndian.Uint16(prog), Jt: prog[2], Jf: prog[3], K: binary.NativeEndian.Uint32(prog[4:])})
	}
	core, err := coreLockProgram()
	if err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string][]unix.SockFilter{"profile": profile, "core lock": core} {
		if len(f) < 3 {
			t.Fatalf("%s: %d instructions", name, len(f))
		}
		if f[0].Code != unix.BPF_LD|unix.BPF_W|unix.BPF_ABS || f[0].K != offArch {
			t.Errorf("%s: the first instruction doesn't load the architecture: %+v", name, f[0])
		}
		// Equal goes on (jump 0), anything else jumps to the kill.
		if f[1].Code != unix.BPF_JMP|unix.BPF_JEQ|unix.BPF_K || f[1].K != auditArch[runtime.GOARCH] || f[1].Jt != 0 || f[1].Jf == 0 {
			t.Errorf("%s: the second instruction isn't a check of the architecture: %+v", name, f[1])
		}
		kill := 1 + 1 + int(f[1].Jf)
		if kill >= len(f) || f[kill].Code != unix.BPF_RET|unix.BPF_K || f[kill].K != unix.SECCOMP_RET_KILL_PROCESS {
			t.Errorf("%s: a different architecture doesn't go to a kill", name)
		}
	}
}
