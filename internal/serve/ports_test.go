package serve

import (
	"fmt"
	"math/rand/v2"
	"net"
	"slices"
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

// freeRange is the first of n loopback ports in a row that are all free now.
func freeRange(t *testing.T, n int) int {
	t.Helper()
next:
	for i := 0; i < 50; i++ {
		lo := 20000 + rand.IntN(10000)
		for port := lo; port < lo+n; port++ {
			l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				continue next
			}
			l.Close()
		}
		return lo
	}
	t.Skip("no free ports in a row")
	return 0
}

func TestPoolNeverHandsOutAKeptPort(t *testing.T) {
	lo := freeRange(t, 3)
	for _, kept := range []int{lo, lo + 1, lo + 2} {
		p, _ := NewPool(lo, lo+2)
		p.Keep(kept, "--addr")
		var got []int
		for {
			l, err := p.Acquire("x")
			if err != nil {
				want := fmt.Sprintf("port pool exhausted: of %d-%d, kept free are %d for --addr", lo, lo+2, kept)
				if err.Error() != want {
					t.Errorf("kept %d: %q, want %q", kept, err, want)
				}
				break
			}
			got = append(got, l.Port)
		}
		want := slices.DeleteFunc([]int{lo, lo + 1, lo + 2}, func(port int) bool { return port == kept })
		if !slices.Equal(got, want) {
			t.Errorf("kept %d: handed out %v, want %v", kept, got, want)
		}
	}
}

// Only the ports of the range are named, and each with every flag that has it.
func TestPoolSaysWhatItKeeps(t *testing.T) {
	lo := freeRange(t, 2)
	p, _ := NewPool(lo, lo+1)
	p.Keep(lo+1, "--runner-addr")
	p.Keep(lo, "--addr")
	p.Keep(lo, "--runner-addr")
	p.Keep(lo-1, "--below")
	p.Keep(lo+2, "--above")
	_, err := p.Acquire("x")
	want := fmt.Sprintf("port pool exhausted: of %d-%d, kept free are %d for --addr and --runner-addr, %d for --runner-addr", lo, lo+1, lo, lo+1)
	if err == nil || err.Error() != want {
		t.Errorf("%v, want %q", err, want)
	}
	one, _ := NewPool(lo, lo)
	one.Keep(lo, "--addr")
	want = fmt.Sprintf("port pool exhausted: of %d-%d, kept free are %d for --addr", lo, lo, lo)
	if _, err := one.Acquire("a"); err == nil || err.Error() != want {
		t.Errorf("a range of the front's port alone: %v, want %q", err, want)
	}
	out, _ := NewPool(lo, lo)
	out.Keep(lo+1, "--addr")
	out.Acquire("a")
	if _, err := out.Acquire("b"); err == nil || err.Error() != "port pool exhausted" {
		t.Errorf("a kept port outside the range: %v", err)
	}
}
