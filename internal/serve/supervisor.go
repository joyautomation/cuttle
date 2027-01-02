package serve

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"sort"
	"sync"
	"syscall"
	"time"
)

// Env builds a child's environment from an explicit allowlist of the
// parent's variables plus extra entries. Children never inherit the whole
// environment; the supervisor refuses a command with a nil Env.
func Env(allow []string, extra map[string]string) []string {
	env := []string{}
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	keys := make([]string, 0, len(extra))
	for k := range extra {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+extra[k])
	}
	return env
}

// Spec describes one supervised child.
type Spec struct {
	Name string
	// Cmd builds a fresh command for each (re)start, with exec.CommandContext
	// so stopping works. port is the pool port leased for this run (0 if
	// Port is false). cmd.Env must be set (see Env).
	Cmd func(ctx context.Context, port int) *exec.Cmd
	// ExecFailed, when there is one, is told the file that couldn't be executed at a start.
	ExecFailed func(path string)
	// Started, when there is one, is called each time that the child's process runs.
	Started func()
	// Port leases a pool port for each run and releases it when the run ends.
	Port bool
	// MinBackoff and MaxBackoff bound the restart delay (doubling).
	MinBackoff, MaxBackoff time.Duration
	// StableAfter: a child that ran this long resets the backoff.
	StableAfter time.Duration
	// Grace is the wait between SIGTERM and SIGKILL to the process group.
	Grace time.Duration
	// Lock, if set, is the unit's run lock. A run starts only once nobody
	// from an earlier run holds it (leftover.go), and the child holds it for
	// its life. A run that can't take it counts as a failed start.
	Lock *RunLock
	// Log is a file that the child's stderr is appended to, "" for none.
	Log string
}

// Status is a child's last known state, for the system home and /instance.
type Status struct {
	Name     string
	Running  bool
	Port     int
	Restarts int
	LastExit string
	LastAt   time.Time
}

// Supervisor restarts children that exit, with backoff, until stopped.
type Supervisor struct {
	Pool *Pool // optional; required for Spec.Port

	mu       sync.Mutex
	children map[string]*child
	wg       sync.WaitGroup
}

type child struct {
	cancel   context.CancelFunc
	done     chan struct{}
	st       Status
	clean    bool // its last run ended by itself and well
	unlocked bool // its run is without the lock that the runs of every state folder share
}

func NewSupervisor(pool *Pool) *Supervisor {
	return &Supervisor{Pool: pool, children: map[string]*child{}}
}

// Start supervises spec until Stop(name) or StopAll. Starting a name that
// already runs is a no-op.
func (s *Supervisor) Start(parent context.Context, spec Spec) error {
	if spec.Cmd == nil {
		return errors.New("supervisor: nil Cmd")
	}
	if spec.Port && s.Pool == nil {
		return errors.New("supervisor: Spec.Port needs a Pool")
	}
	if spec.MinBackoff == 0 {
		spec.MinBackoff = 500 * time.Millisecond
	}
	if spec.MaxBackoff == 0 {
		spec.MaxBackoff = 30 * time.Second
	}
	if spec.StableAfter == 0 {
		spec.StableAfter = 10 * time.Second
	}
	if spec.Grace == 0 {
		spec.Grace = 10 * time.Second
	}
	s.mu.Lock()
	if _, ok := s.children[spec.Name]; ok {
		s.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(parent)
	c := &child{cancel: cancel, done: make(chan struct{}), st: Status{Name: spec.Name}}
	s.children[spec.Name] = c
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			if s.children[spec.Name] == c {
				delete(s.children, spec.Name)
			}
			s.mu.Unlock()
			close(c.done)
		}()
		backoff := spec.MinBackoff
		for ctx.Err() == nil {
			started := time.Now()
			exit := s.runOnce(ctx, c, spec)
			s.set(c, func(st *Status) {
				st.Running = false
				st.Port = 0
				st.LastExit = exit
				st.LastAt = time.Now()
				st.Restarts++
			})
			if ctx.Err() != nil {
				return
			}
			if time.Since(started) >= spec.StableAfter {
				backoff = spec.MinBackoff
			}
			log.Printf("reef: %s: %s; restarting in %s", spec.Name, exit, backoff)
			t := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			if backoff *= 2; backoff > spec.MaxBackoff {
				backoff = spec.MaxBackoff
			}
		}
	}()
	return nil
}

// runOnce starts the child once and waits for it. It returns the exit text.
func (s *Supervisor) runOnce(ctx context.Context, c *child, spec Spec) string {
	port := 0
	if spec.Port {
		lease, err := s.Pool.Acquire(spec.Name)
		if err != nil {
			return err.Error()
		}
		defer lease.Release()
		port = lease.Port
	}
	cmd := spec.Cmd(ctx, port)
	if cmd == nil {
		return "Cmd returned nil"
	}
	if cmd.Env == nil {
		return "refused: cmd.Env is nil (children get an explicit allowlist, see Env)"
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var g procGroup
	cmd.Cancel = func() error { return g.signal(syscall.SIGTERM) }
	cmd.WaitDelay = spec.Grace
	if spec.Log != "" {
		if f := openLog(spec.Log); f != nil {
			cmd.Stderr = f
			defer f.Close()
		}
	}
	if spec.Lock != nil {
		lf, err := lockRun(ctx, *spec.Lock, spec.Grace)
		if err != nil {
			return err.Error()
		}
		cmd.ExtraFiles = append(cmd.ExtraFiles, lf)
		// The child holds the locks; our copies would outlive it.
		defer lf.Close()
		sf, has := shareLock(ctx, spec.Lock.Shared)
		if sf != nil {
			cmd.ExtraFiles = append(cmd.ExtraFiles, sf)
			defer sf.Close()
		}
		if !has {
			s.setUnlocked(c, true)
			defer s.setUnlocked(c, false)
		}
		if err := start(&g, cmd, spec); err != nil {
			return err.Error()
		}
		lf.Close()
		if has {
			sf.Close()
		} else if sf != nil {
			ended, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				if lockLater(sf, ended) {
					sf.Close()
					unshared.Delete(spec.Lock.Shared)
					s.setUnlocked(c, false)
				}
			}()
			defer func() { close(ended); <-done }()
		}
	} else if err := start(&g, cmd, spec); err != nil {
		return err.Error()
	}
	// After the grace period, the whole group dies, whatever it was doing.
	exited := make(chan struct{})
	defer close(exited)
	go func() {
		select {
		case <-exited:
			return
		case <-ctx.Done():
		}
		t := time.NewTimer(spec.Grace)
		defer t.Stop()
		select {
		case <-t.C:
			g.signal(syscall.SIGKILL) //nolint:errcheck // nobody may be left
		case <-exited:
		}
	}()
	s.set(c, func(st *Status) { st.Running = true; st.Port = port })
	if spec.Started != nil {
		spec.Started()
	}
	// Nothing the child started may outlive it.
	err := g.wait(cmd)
	s.mu.Lock()
	c.clean = cmd.ProcessState != nil && cmd.ProcessState.Success() // err isn't nil when it was told to end
	s.mu.Unlock()
	if err != nil {
		return fmt.Sprint(err)
	}
	return "exited"
}

func (s *Supervisor) set(c *child, f func(*Status)) {
	s.mu.Lock()
	f(&c.st)
	s.mu.Unlock()
}

func (s *Supervisor) setUnlocked(c *child, to bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c.unlocked = to
}

// Unlocked are the children whose run is without the lock RunLock.Shared, sorted by name.
func (s *Supervisor) Unlocked() (names []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for n, c := range s.children {
		if c.unlocked {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// Stop stops one child and waits for it to die. Concurrent Stops all wait.
func (s *Supervisor) Stop(name string) { s.Halt(name) }

// Halt is Stop, and says whether the child ran and ended by itself as it was told to: not after a crash, and not when it
// had to be killed.
func (s *Supervisor) Halt(name string) (clean bool) {
	s.mu.Lock()
	c := s.children[name]
	s.mu.Unlock()
	if c == nil {
		return false
	}
	c.cancel()
	<-c.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return c.clean
}

// StopAll stops every child and waits for all of them.
func (s *Supervisor) StopAll() {
	s.mu.Lock()
	for _, c := range s.children {
		c.cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

// Statuses lists every child's state, sorted by name.
func (s *Supervisor) Statuses() []Status {
	s.mu.Lock()
	out := make([]Status, 0, len(s.children))
	for _, c := range s.children {
		out = append(out, c.st)
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func start(g *procGroup, cmd *exec.Cmd, spec Spec) error {
	err := g.start(cmd)
	if err != nil && spec.ExecFailed != nil {
		spec.ExecFailed(cmd.Path)
	}
	return err
}
