// Package serve runs the instance: child supervision, the port pool and the
// run.json record.
package serve

import (
	"fmt"
	"net"
	"strconv"
	"sync"
)

// Origin is the http origin of a listener on host (an IP address), as a
// browser writes it: an IPv6 address goes in brackets.
func Origin(host string, port int) string {
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
}

// Pool hands out loopback ports from a fixed range. A port is checked free
// by binding it before it is handed out, so a port another process holds is
// skipped.
type Pool struct {
	mu     sync.Mutex
	lo, hi int
	used   map[int]*Lease
	kept   map[int]string // never handed out: port to the flag that names it

	twins    map[int]bool // twinports.go: only twins get these
	twinFile string
	twinErr  error
	// How many ports the units had at once, or need, at the most since the start. Nobody
	// knows it before the units of this start have been started.
	need    int
	started bool
}

// Lease is one reserved port. Releasing a lease frees the port only if the
// lease still owns it, so a late or repeated Release can't free a port that
// was since handed to someone else.
type Lease struct {
	Port  int
	Owner string
	pool  *Pool
}

// NewPool returns a pool over [lo, hi].
func NewPool(lo, hi int) (*Pool, error) {
	if lo <= 0 || hi > 65535 || lo > hi {
		return nil, fmt.Errorf("port pool: invalid range %d-%d", lo, hi)
	}
	return &Pool{lo: lo, hi: hi, used: map[int]*Lease{}, kept: map[int]string{}, twins: map[int]bool{}}, nil
}

// Keep makes Acquire pass over port, which the flag why names: a listener
// that opens after the first ports are handed out finds its port free.
func (p *Pool) Keep(port int, why string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if had := p.kept[port]; had != "" {
		why = had + " and " + why
	}
	p.kept[port] = why
}

// Acquire reserves a free port for a unit: never one that a twin had.
func (p *Pool) Acquire(owner string) (*Lease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for port := p.lo; port <= p.hi; port++ {
		if !p.twins[port] && p.free(port) {
			l := p.lease(port, owner)
			p.need = max(p.need, p.unitsHave())
			return l, nil
		}
	}
	return nil, p.exhausted()
}

// free reports whether port can be handed out now: nobody has it, no flag names
// it and no other program is on it.
func (p *Pool) free(port int) bool {
	if p.used[port] != nil || p.kept[port] != "" {
		return false
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

func (p *Pool) lease(port int, owner string) *Lease {
	l := &Lease{Port: port, Owner: owner, pool: p}
	p.used[port] = l
	return l
}

// Release frees the lease's port if it still holds it. It is safe to call
// more than once.
func (l *Lease) Release() {
	if l == nil {
		return
	}
	l.pool.mu.Lock()
	if l.pool.used[l.Port] == l {
		delete(l.pool.used, l.Port)
	}
	l.pool.mu.Unlock()
}

// Owners returns a copy of the reserved ports and their owners.
func (p *Pool) Owners() map[int]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make(map[int]string, len(p.used))
	for k, v := range p.used {
		out[k] = v.Owner
	}
	return out
}
