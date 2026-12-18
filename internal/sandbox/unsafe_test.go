package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnsafeRefusesWithoutEnv(t *testing.T) {
	t.Setenv(UnsafeEnv, "")
	u := &Unsafe{Allow: []Profile{Agent}}
	if _, err := u.Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/bin/true"}}); !errors.Is(err, ErrUnsafeOff) {
		t.Fatalf("got %v", err)
	}
	t.Setenv(UnsafeEnv, "1")
	if _, err := u.Start(context.Background(), Spec{Profile: Twin, Argv: []string{"/bin/true"}}); err == nil {
		t.Fatal("started a profile not in Allow")
	}
}

func TestUnsafeEnvAndBinds(t *testing.T) {
	t.Setenv(UnsafeEnv, "1")
	t.Setenv("CUTTLE_SECRET_TEST", "leak")
	tree, ctxDir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(ctxDir, "context.md"), []byte("ctx"), 0o600)
	var out bytes.Buffer
	u := &Unsafe{Allow: []Profile{Agent}}
	h, err := u.Start(context.Background(), Spec{
		Profile:   Agent,
		Argv:      []string{"/bin/sh", "-c", `env | sort; pwd; cat "$CTX/context.md"; echo hi > made`},
		Env:       map[string]string{"CTX": "/cuttle", "ROUND": "2"},
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}},
		ReadOnly:  []Bind{{Src: ctxDir, Dst: "/cuttle"}},
		Dir:       "/work",
		Stdout:    &out,
		Stderr:    &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, err := h.Wait(); code != 0 || err != nil {
		t.Fatalf("exit %d %v: %s", code, err, out.String())
	}
	s := out.String()
	if strings.Contains(s, "CUTTLE_SECRET_TEST") || strings.Contains(s, "HOME=") {
		t.Errorf("environment inherited:\n%s", s)
	}
	if !strings.Contains(s, "ROUND=2") || !strings.Contains(s, "\n"+tree+"\n") || !strings.Contains(s, "ctx") {
		t.Errorf("binds or env not applied:\n%s", s)
	}
	if b, _ := os.ReadFile(filepath.Join(tree, "made")); string(b) != "hi\n" {
		t.Errorf("not run in the tree")
	}
}

func TestUnsafeStopKillsTheGroup(t *testing.T) {
	t.Setenv(UnsafeEnv, "1")
	u := &Unsafe{Allow: []Profile{Agent}}
	// The shell ignores TERM, so Stop must fall through to KILL.
	h, err := u.Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/bin/sh", "-c", "trap '' TERM; sleep 30 & wait"}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	h.Stop(200 * time.Millisecond)
	if code, _ := h.Wait(); code != 128+9 {
		t.Errorf("exit %d, want SIGKILL", code)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("Stop took too long")
	}
}

func TestUnsafeContextCancelStops(t *testing.T) {
	t.Setenv(UnsafeEnv, "1")
	ctx, cancel := context.WithCancel(context.Background())
	u := &Unsafe{Allow: []Profile{Agent}}
	h, err := u.Start(ctx, Spec{Profile: Agent, Argv: []string{"/bin/sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	done := make(chan int)
	go func() { c, _ := h.Wait(); done <- c }()
	select {
	case c := <-done:
		if c == 0 {
			t.Error("exit 0 after cancel")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("not stopped")
	}
}

func TestUnsafeInForward(t *testing.T) {
	t.Setenv(UnsafeEnv, "1")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err == nil {
			io.WriteString(c, "pong")
			c.Close()
		}
	}()
	sock := filepath.Join(t.TempDir(), "twin.sock")
	u := &Unsafe{Allow: []Profile{Twin}}
	h, err := u.Start(context.Background(), Spec{Profile: Twin, Argv: []string{"/bin/sleep", "5"},
		Forwards: []Forward{{Dir: In, Port: l.Addr().(*net.TCPAddr).Port, Socket: sock}}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(time.Second)
	// The socket exists as soon as Start returns.
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(c)
	if string(b) != "pong" {
		t.Errorf("got %q", b)
	}
}
