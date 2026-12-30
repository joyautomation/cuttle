package sandbox

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// CrashDirs are where the usual core handlers keep what they are given:
// apport's reports and cores, and systemd-coredump's store.
var CrashDirs = []string{"/var/crash", "/var/lib/apport/coredump", "/var/lib/systemd/coredump"}

// CoreCheck is subscription mode's start-time check. It crashes a dummy that holds a random marker, in the
// agent profile under the helper's core limit of 1, and fails unless the
// kernel says it dumped no core (the wait status the helper reports) and
// no new file appeared in CrashDirs (apport's report on an exception in
// itself aside: apportOwnReport) or in its working directory. The
// kernel's word doesn't depend on the handler, so the check covers a file
// core_pattern, apport, systemd-coredump or any other.
//
// The dummy runs as a round's agent does, in a writable /work (a fresh
// dir under the first root): with a read-only cwd a relative file
// core_pattern could never be written, and the check would pass whatever
// the limit.
func (b *Bwrap) CoreCheck(ctx context.Context) error {
	if len(b.Roots) == 0 {
		return errors.New("sandbox: core check: no root for its working directory")
	}
	work, err := os.MkdirTemp(b.Roots[0], "core-check-")
	if err != nil {
		return fmt.Errorf("sandbox: core check: %w", err)
	}
	defer os.RemoveAll(work)
	before := crashFiles()
	var m [16]byte
	rand.Read(m[:])
	marker := "cuttle-core-check-" + hex.EncodeToString(m[:])
	var out bytes.Buffer
	h, err := b.Start(ctx, Spec{Profile: Agent, Argv: []string{helperPath, crashArg},
		ReadWrite: []Bind{{Src: work, Dst: "/work"}}, Dir: "/work",
		Stdin: strings.NewReader(marker), Stdout: &out, Stderr: &out})
	if err != nil {
		return fmt.Errorf("sandbox: core check: %w", err)
	}
	code, err := WaitOrEnd(ctx, h, 0, cmp.Or(b.stopLimit, StopLimit))
	if err != nil {
		return fmt.Errorf("sandbox: core check: %w", err)
	}
	line, dumpable := "", ""
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.HasPrefix(l, killedLine) {
			line = l
		}
		if strings.HasPrefix(l, dummyDumpableLine) {
			dumpable = strings.TrimSpace(strings.TrimPrefix(l, dummyDumpableLine))
		}
	}
	switch {
	case dumpable != "1":
		return fmt.Errorf("sandbox: core check: the dummy wasn't dumpable (%q), so its crash proves nothing", dumpable)
	case code != 128+6 || line == "":
		return fmt.Errorf("sandbox: core check: the dummy didn't die of SIGABRT (exit %d)", code)
	case !strings.HasSuffix(line, "core dumped: no"):
		return fmt.Errorf("sandbox: core check: the kernel dumped the dummy's core despite the limit of 1: %s", strings.TrimPrefix(line, "cuttle-sandbox-init: "))
	}
	// A handler, if one ran after all, may still be writing.
	time.Sleep(500 * time.Millisecond)
	if b.coreCheckHookForTests != nil {
		b.coreCheckHookForTests()
	}
	for p, mt := range crashFiles() {
		if old, ok := before[p]; (!ok || !old.Equal(mt)) && !apportOwnReport(p) {
			return fmt.Errorf("sandbox: core check: %s appeared after the dummy crashed", p)
		}
	}
	if ents, _ := os.ReadDir(work); len(ents) > 0 {
		return fmt.Errorf("sandbox: core check: %s appeared in the dummy's working directory after it crashed", ents[0].Name())
	}
	return nil
}

// Where apport, which runs as root, files its report on a Python exception
// in apport itself. Vars so the tests can point them at a temp dir and
// their own uid.
var apportOwnDir, apportOwnUID = "/var/crash", 0

// apportOwnReport says whether p is apport's report on a Python exception
// in apport itself, the one new file CoreCheck lets pass. Seen on GitHub's
// ubuntu-24.04 runner: systemd-coredump stores the core of
// a crash the kernel did dump (the tests' controls, at an unlimited
// limit), then hands it to apport, which stats the crashed executable by
// a path that exists only in the sandbox (/.cuttle/..., /opt/cuttle/...),
// gets FileNotFoundError, and files /var/crash/_usr_share_apport_apport.
// 0.crash about 4 s later, which can land inside a later check. That
// report is of apport's own Python state (its Traceback, /proc maps and
// status), with no core: apport_python_hook adds none.
//
// It passes only if it is all of: that exact name (apport names a report
// by the crashed ExecutablePath and the uid it runs as, so a report on our
// dummy is named after /.cuttle/cuttle-sandbox-init), in apportOwnDir,
// owned by apportOwnUID, readable by us, with a Traceback: key and no
// CoreDump: key. The last two matter because apport, handling a SIGNAL
// crash of the Python apport process, would give that report the same
// name (it rewrites a script's ExecutablePath to the script) and put the
// core in it; such a report has no Traceback (a Python exception's key),
// and a report written in part can't yet show it. A file we can't read
// fails the check (closed): there is no way to see that it holds no core.
func apportOwnReport(p string) bool {
	if filepath.Dir(p) != apportOwnDir || filepath.Base(p) != fmt.Sprintf("_usr_share_apport_apport.%d.crash", apportOwnUID) {
		return false
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // not a link, and a fifo can't hang it
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != apportOwnUID {
		return false
	}
	traceback, core, start := false, false, true
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadSlice('\n')
		if start {
			traceback = traceback || bytes.HasPrefix(line, []byte("Traceback:"))
			core = core || bytes.HasPrefix(line, []byte("CoreDump:"))
		}
		start = err == nil // a line longer than the buffer goes on in the next slice
		if err == io.EOF {
			break
		}
		if err != nil && err != bufio.ErrBufferFull {
			return false
		}
	}
	return traceback && !core
}

// crashFiles lists the regular files in CrashDirs, with their mtimes. A
// dir it can't read (or that doesn't exist) is skipped without a word: the
// kernel's core bit is the check's main word, and these dirs only add to
// it where they can be read.
func crashFiles() map[string]time.Time {
	m := map[string]time.Time{}
	for _, d := range CrashDirs {
		filepath.WalkDir(d, func(p string, e os.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if fi, err := e.Info(); err == nil {
					m[p] = fi.ModTime()
				}
			}
			return nil
		})
	}
	return m
}
