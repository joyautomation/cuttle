package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
			dir := t.TempDir()
			write := func(p, s string, mode os.FileMode) string {
				p = filepath.Join(dir, p)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(s), mode); err != nil {
					t.Fatal(err)
				}
				return p
			}
			if c.kernel != "" {
				write("root/proc/sys/kernel/osrelease", c.kernel, 0o644)
			}
			old := hostRoot
			hostRoot = filepath.Join(dir, "root")
			defer func() { hostRoot = old }()

			// The first take ends the runner, if it gets that far.
			takes := make(chan struct{}, 10)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				takes <- struct{}{}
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
			code := runRunner([]string{"--server", srv.URL, "--token-file", token, "--state", filepath.Join(dir, "state"), "--naut", naut, "--fake-agent", agent})
			os.Stderr = stderr
			w.Close()
			said := <-out

			if code != 1 || len(takes) != 1 || !strings.Contains(said, "taking from") {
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
