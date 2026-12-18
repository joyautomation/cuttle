package serve

import (
	"fmt"
	"net"
	"sync"
	"testing"
)

// busyPair holds a loopback port whose next port is free right now, and
// returns it with its release. The test used to assume the next port was
// free, and failed whenever something else held it.
func busyPair(t *testing.T) (busy int, release func()) {
	t.Helper()
	for i := 0; i < 50; i++ {
		hold, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		busy = hold.Addr().(*net.TCPAddr).Port
		if busy < 65535 {
			if next, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", busy+1)); err == nil {
				next.Close()
				return busy, func() { hold.Close() }
			}
		}
		hold.Close()
	}
	t.Skip("no pair of consecutive free ports")
	return 0, nil
}

func TestPoolSkipsBusyAndReleases(t *testing.T) {
	busy, release := busyPair(t)
	defer release()
	p, _ := NewPool(busy, busy+1)
	a, err := p.Acquire("a")
	if err != nil || a.Port != busy+1 {
		t.Fatalf("got %v, %v; want %d (busy port skipped)", a, err, busy+1)
	}
	if _, err := p.Acquire("b"); err == nil {
		t.Fatal("want exhausted")
	}
	a.Release()
	if b, err := p.Acquire("b"); err != nil || b.Port != a.Port {
		t.Fatalf("got %v, %v after release", b, err)
	}
}

func TestLateReleaseDoesNotFreeSomeoneElsesPort(t *testing.T) {
	hold, _ := net.Listen("tcp", "127.0.0.1:0")
	port := hold.Addr().(*net.TCPAddr).Port
	hold.Close()
	p, _ := NewPool(port, port)
	a, err := p.Acquire("a")
	if err != nil {
		t.Skip("port taken by someone else")
	}
	a.Release()
	b, _ := p.Acquire("b")
	a.Release() // late, repeated release
	if p.Owners()[port] != "b" {
		t.Fatal("a's late release freed b's port")
	}
	b.Release()
}

func TestPoolInvalidRange(t *testing.T) {
	if _, err := NewPool(10, 5); err == nil {
		t.Fatal("want error for lo > hi")
	}
}

func TestPoolConcurrentAcquireUnique(t *testing.T) {
	p, _ := NewPool(20000, 20200)
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[int]bool{}
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := p.Acquire("x")
			if err != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if seen[l.Port] {
				t.Errorf("port %d handed out twice", l.Port)
			}
			seen[l.Port] = true
		}()
	}
	wg.Wait()
}
