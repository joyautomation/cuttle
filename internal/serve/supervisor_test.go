package serve

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func sh(script string) func(ctx context.Context, port int) *exec.Cmd {
	return func(ctx context.Context, port int) *exec.Cmd {
		c := exec.CommandContext(ctx, "sh", "-c", script)
		c.Env = Env([]string{"PATH"}, nil)
		return c
	}
}

func TestSupervisorRestartsExitedChild(t *testing.T) {
	s := NewSupervisor(nil)
	defer s.StopAll()
	s.Start(context.Background(), Spec{Name: "x", MinBackoff: 5 * time.Millisecond, MaxBackoff: 20 * time.Millisecond, Cmd: sh("exit 3")})
	waitFor(t, "two restarts", func() bool { st := s.Statuses(); return len(st) == 1 && st[0].Restarts >= 2 })
	if s.Statuses()[0].LastExit == "" {
		t.Fatal("last exit not recorded")
	}
}

func TestStopKillsWholeProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidf := dir + "/pid"
	s := NewSupervisor(nil)
	s.Start(context.Background(), Spec{Name: "g", Grace: 200 * time.Millisecond,
		Cmd: sh("sleep 60 & echo $! > " + pidf + "; wait")})
	waitFor(t, "grandchild pid", func() bool { b, _ := os.ReadFile(pidf); return len(b) > 1 })
	b, _ := os.ReadFile(pidf)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	done := make(chan struct{})
	go func() { s.StopAll(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("StopAll did not return")
	}
	waitFor(t, "grandchild gone", func() bool { return syscall.Kill(pid, 0) != nil })
}

func TestRefusesNilEnvAndPassesAllowlist(t *testing.T) {
	s := NewSupervisor(nil)
	defer s.StopAll()
	s.Start(context.Background(), Spec{Name: "noenv", MinBackoff: time.Hour,
		Cmd: func(ctx context.Context, _ int) *exec.Cmd { return exec.CommandContext(ctx, "true") }})
	waitFor(t, "refusal", func() bool {
		st := s.Statuses()
		return len(st) == 1 && strings.Contains(st[0].LastExit, "Env is nil")
	})
	t.Setenv("CUTTLE_CANARY_SECRET", "hunter2")
	t.Setenv("NAUTILUS_ADDR_X", "no")
	env := Env([]string{"PATH"}, map[string]string{"NAUTILUS_ADDR": "127.0.0.1:1"})
	var addr, canary bool
	for _, e := range env {
		addr = addr || e == "NAUTILUS_ADDR=127.0.0.1:1"
		canary = canary || strings.HasPrefix(e, "CUTTLE_CANARY")
	}
	if !addr || canary {
		t.Fatalf("env: %v", env)
	}
}

func TestPortLeasedPerRunAndReleased(t *testing.T) {
	pool, _ := NewPool(21000, 21050)
	s := NewSupervisor(pool)
	var seen []int
	s.Start(context.Background(), Spec{Name: "p", Port: true, MinBackoff: 5 * time.Millisecond,
		Cmd: func(ctx context.Context, port int) *exec.Cmd {
			seen = append(seen, port)
			return sh("sleep 0.05")(ctx, port)
		}})
	waitFor(t, "two runs", func() bool { st := s.Statuses(); return len(st) == 1 && st[0].Restarts >= 2 })
	st := s.Statuses()[0]
	if st.Running && len(pool.Owners()) != 1 {
		t.Fatalf("running child should hold exactly one port: %v", pool.Owners())
	}
	s.StopAll()
	if len(pool.Owners()) != 0 {
		t.Fatalf("ports leaked: %v", pool.Owners())
	}
	if seen[0] == 0 {
		t.Fatal("no port passed")
	}
}

func TestNameReusableAfterStop(t *testing.T) {
	s := NewSupervisor(nil)
	s.Start(context.Background(), Spec{Name: "r", Cmd: sh("sleep 60")})
	s.Stop("r")
	s.Start(context.Background(), Spec{Name: "r", Cmd: sh("sleep 60")})
	waitFor(t, "running again", func() bool { st := s.Statuses(); return len(st) == 1 && st[0].Running })
	s.StopAll()
}

func TestNilCmdIsError(t *testing.T) {
	if err := NewSupervisor(nil).Start(context.Background(), Spec{Name: "n"}); err == nil {
		t.Fatal("want error")
	}
}
