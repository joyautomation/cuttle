// Package serve runs the instance: child supervision, the port pool and the
// run.json record.
package serve

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strconv"
	"strings"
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
	return &Pool{lo: lo, hi: hi, used: map[int]*Lease{}, kept: map[int]string{}}, nil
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

// Acquire reserves a free port for owner.
func (p *Pool) Acquire(owner string) (*Lease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for port := p.lo; port <= p.hi; port++ {
		if _, ok := p.used[port]; ok {
			continue
		}
		if _, ok := p.kept[port]; ok {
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
	var kept []string
	for _, port := range slices.Sorted(maps.Keys(p.kept)) {
		if port >= p.lo && port <= p.hi {
			kept = append(kept, fmt.Sprintf("%d for %s", port, p.kept[port]))
		}
	}
	if kept != nil {
		return nil, fmt.Errorf("port pool exhausted: of %d-%d, kept free are %s", p.lo, p.hi, strings.Join(kept, ", "))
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
