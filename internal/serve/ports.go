// Package serve runs the instance: child supervision, the port pool and the
// run.json record.
package serve

import (
	"errors"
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
	return &Pool{lo: lo, hi: hi, used: map[int]*Lease{}}, nil
}

// Acquire reserves a free port for owner.
func (p *Pool) Acquire(owner string) (*Lease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for port := p.lo; port <= p.hi; port++ {
		if _, ok := p.used[port]; ok {
			continue
		}
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			continue
		}
		ln.Close()
		l := &Lease{Port: port, Owner: owner, pool: p}
		p.used[port] = l
		return l, nil
	}
	return nil, errors.New("port pool exhausted")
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
