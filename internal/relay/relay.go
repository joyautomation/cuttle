// Package relay is subscription mode's blind relay. The agent sandbox's Out forward leads to its unix socket, and
// each connection is copied, byte for byte both ways, to one fixed
// upstream: api.anthropic.com:443, resolved on the host. TLS runs end to
// end between the CLI and the API, so the relay never sees the token or
// anything else inside. It keeps only counts: connections, bytes each way
// and the time.
package relay

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// Upstream is the only address the relay connects to.
const Upstream = "api.anthropic.com:443"

// Session is one round's relay.
type Session struct {
	// Socket is the unix socket to forward to (sandbox.Forward, Out), in a
	// fresh 0700 directory of its own.
	Socket string

	upstream string
	dir      string
	l        net.Listener
	wg       sync.WaitGroup
	conns    atomic.Int64
	up, down atomic.Int64
	start    time.Time
	once     sync.Once

	mu   sync.Mutex
	open map[net.Conn]bool // both ends of every live connection
}

// Open starts a relay to upstream ("" is Upstream; another address is for
// tests only).
func Open(upstream string) (*Session, error) {
	if upstream == "" {
		upstream = Upstream
	}
	dir, err := os.MkdirTemp("", "cuttle-relay-")
	if err != nil {
		return nil, err
	}
	sock := filepath.Join(dir, "relay.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	s := &Session{Socket: sock, upstream: upstream, dir: dir, l: l, start: time.Now(), open: map[net.Conn]bool{}}
	s.wg.Add(1)
	go s.serve()
	return s, nil
}

func (s *Session) serve() {
	defer s.wg.Done()
	for {
		c, err := s.l.Accept()
		if err != nil {
			return
		}
		s.conns.Add(1)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.pipe(c)
		}()
	}
}

// track adds c to the live set; false if the relay is closing.
func (s *Session) track(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open == nil {
		return false
	}
	s.open[c] = true
	return true
}

func (s *Session) untrack(c net.Conn) {
	s.mu.Lock()
	delete(s.open, c)
	s.mu.Unlock()
	c.Close()
}

func (s *Session) pipe(c net.Conn) {
	if !s.track(c) {
		c.Close()
		return
	}
	defer s.untrack(c)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	u, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.upstream)
	cancel()
	if err != nil {
		return
	}
	if !s.track(u) {
		u.Close()
		return
	}
	defer s.untrack(u)
	done := make(chan struct{})
	go func() {
		n, _ := io.Copy(u, c)
		s.up.Add(n)
		closeWrite(u)
		close(done)
	}()
	n, _ := io.Copy(c, u)
	s.down.Add(n)
	closeWrite(c)
	<-done
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
}

// Close stops the relay, cuts open connections, and removes the socket.
func (s *Session) Close() {
	s.once.Do(func() {
		s.l.Close()
		// The sandbox is gone by now; a connection left is cut.
		s.mu.Lock()
		for c := range s.open {
			c.Close()
		}
		s.open = nil
		s.mu.Unlock()
		s.wg.Wait()
		os.RemoveAll(s.dir)
	})
}

// Summary is the relay's whole log: counts and the time, nothing else.
func (s *Session) Summary() string {
	return fmt.Sprintf("relay: %d connections, %d bytes up, %d down, %s", s.conns.Load(), s.up.Load(), s.down.Load(),
		time.Since(s.start).Round(time.Second))
}
