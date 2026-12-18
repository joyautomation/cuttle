package relay

import (
	"bufio"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// The relay copies bytes both ways to its one upstream, counts them, and
// cuts what is left open when it closes.
func TestRelay(t *testing.T) {
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	go func() {
		for {
			c, err := up.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				io.WriteString(c, "echo "+line)
			}()
		}
	}()
	s, err := Open(up.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("unix", s.Socket)
	if err != nil {
		t.Fatal(err)
	}
	io.WriteString(c, "hello\n")
	got, _ := bufio.NewReader(c).ReadString('\n')
	if got != "echo hello\n" {
		t.Errorf("got %q", got)
	}
	c.Close()
	// One left open: Close must not wait on it.
	hang, err := net.Dial("unix", s.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer hang.Close()
	time.Sleep(50 * time.Millisecond)
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close hung on an open connection")
	}
	if sum := s.Summary(); !strings.HasPrefix(sum, "relay: 2 connections, 6 bytes up, 11 down") {
		t.Errorf("summary %q", sum)
	}
}
