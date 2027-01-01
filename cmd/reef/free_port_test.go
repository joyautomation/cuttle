package main

import (
	"net"
	"testing"
)

// A port that somebody took is passed over, and no port is handed out from the
// range that the kernel gives to listeners on :0.
func TestFreePortPassesOverATakenPort(t *testing.T) {
	first := freePort(t)
	held, err := net.Listen("tcp", "127.0.0.1:"+itoa(freePort(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	taken := held.Addr().(*net.TCPAddr).Port
	portNext.Store(uint32(taken - portLo - 1)) // it would be the next one
	got := freePort(t)
	if got == taken {
		t.Errorf("gave %d, which is listened on", got)
	}
	for _, p := range []int{first, taken, got} {
		if p < portLo || p >= portLo+portSpan || portLo+portSpan > 32768 {
			t.Errorf("port %d is outside [%d, %d)", p, portLo, portLo+portSpan)
		}
	}
}
