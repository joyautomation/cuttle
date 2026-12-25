package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/guest"
)

// runRunner on a host made of files: what it exits with, what it says, and
// how often it asked for work.
func runOnHost(t *testing.T, kernel, vm string, args ...string) (code int, said string, takes int32) {
	t.Helper()
	dir := t.TempDir()
	write := func(p, s string, mode os.FileMode) string {
		p = filepath.Join(dir, p)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("root/proc/sys/kernel/osrelease", kernel, 0o644)
	write("root/proc/self/mountinfo", "22 1 254:1 / / rw - ext4 /dev/vda1 rw\n", 0o644)
	old := thisHost
	t.Cleanup(func() { thisHost = old })
	thisHost = func() *guest.Host {
		h := guest.ThisHost()
		h.Root = filepath.Join(dir, "root")
		h.VM = func(context.Context) (string, error) { return vm, nil }
		return h
	}
	var n atomic.Int32
	// The first take ends the runner, if it gets that far.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"code":"unauthenticated","message":"no"}}`)
	}))
	defer srv.Close()
	token := write("token", "cuttle_rt_"+strings.Repeat("a", 43)+"\n", 0o600)
	naut := write("naut", "#!/bin/sh\necho nautilus 0.0.0-test\n", 0o755)
	agent := write("agent", "#!/bin/sh\n", 0o755)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	out := make(chan string)
	go func() { b, _ := io.ReadAll(r); out <- string(b) }()
	code = runRunner(append([]string{"--server", srv.URL, "--token-file", token, "--state", filepath.Join(dir, "state"), "--naut", naut, "--fake-agent", agent}, args...))
	os.Stderr = stderr
	w.Close()
	return code, <-out, n.Load()
}

func TestRunnerInAGuest(t *testing.T) {
	const wsl = "6.6.87.2-microsoft-standard-WSL2"
	for _, c := range []struct {
		what, kernel, vm string
		args             []string
		code             int
		takes            bool
		says, not        string
	}{
		{"an ordinary Linux", "6.8.0-49-generic", "none", nil, 1, true, "taking from", "guest"},
		{"a cloud VM", "6.17.0-1010-azure", "microsoft", nil, 1, true, "taking from", "guest"},
		{"WSL", wsl, "microsoft", nil, 1, true, "WARNING: this is WSL", "--guest"},
		{"a Mac's VM", "6.8.0-49-generic", "apple", nil, exitGuest, false, "--guest=lima", "taking from"},
		{"declared, and not one", "6.8.0-49-generic", "none", []string{"--guest=lima"}, exitGuest, false, `"none"`, "taking from"},
		{"declared, and a mount that isn't listed", "6.8.0-49-generic", "apple", []string{"--guest=lima"}, exitGuest, false, `"/" (ext4) is mounted here`, ""},
		{"a kind that isn't finished", wsl, "microsoft", []string{"--guest=wsl"}, 2, false, "not finished", "taking from"},
		{"no such kind", "6.8.0-49-generic", "none", []string{"--guest=docker"}, 2, false, "lima", "taking from"},
		{"an empty kind", "6.8.0-49-generic", "none", []string{"--guest="}, 2, false, "lima", "taking from"},
		{"--max-disk without a guest", "6.8.0-49-generic", "none", []string{"--max-disk=64"}, 2, false, "--guest", "taking from"},
		{"--max-disk 0", "6.8.0-49-generic", "apple", []string{"--guest=lima", "--max-disk=0"}, 2, false, "--max-disk", "taking from"},
	} {
		t.Run(c.what, func(t *testing.T) {
			t0 := time.Now()
			code, said, takes := runOnHost(t, c.kernel, c.vm, c.args...)
			if code != c.code || (takes > 0) != c.takes || !strings.Contains(said, c.says) || c.not != "" && strings.Contains(said, c.not) {
				t.Errorf("exit %d after %d takes, want %d:\n%s", code, takes, c.code, said)
			}
			if d := time.Since(t0); d > 20*time.Second {
				t.Errorf("it took %v", d)
			}
		})
	}
}
