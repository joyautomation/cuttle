package guest

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The guest's own firewall (nftables, written by guest-setup) lets the
// runner's account reach Cuttle, Anthropic and names, and nothing else. Only
// root in the guest can change it, so the runner looks for it at its first
// take and then every egressEvery.

const (
	egressEvery  = 10 * time.Minute
	probeTimeout = 5 * time.Second // the refusal takes about 1 s: the kernel sends the first packet twice
	anthropic    = "api.anthropic.com"
)

// Reach is what the runner is told about the network.
type Reach struct {
	Cuttle string           // host:port, which the account must reach
	Closed []netip.AddrPort // further addresses that it must not reach
}

// errNoFamily: the kernel has no sockets of the family, so nothing was sent.
var errNoFamily = errors.New("no such family of sockets")

type attempt struct {
	what   string
	to     netip.AddrPort
	family int
	open   bool // must connect
}

func (g *Guest) checkEgress(ctx context.Context) error {
	h := g.host
	if now := h.Now(); !g.probedAt.IsZero() && now.Sub(g.probedAt) < egressEvery && !now.Before(g.probedAt) {
		return nil
	}
	ps, done, err := h.attempts(ctx, g.Reach)
	if err != nil {
		return err
	}
	defer done()
	errs := make([]error, len(ps))
	var wg sync.WaitGroup
	for i, p := range ps {
		wg.Go(func() { errs[i] = p.judge(h.Connect(p.family, p.to, probeTimeout)) })
	}
	wg.Wait()
	if err := first(errs...); err != nil {
		return err
	}
	g.probedAt = h.Now()
	return nil
}

// attempts are the connects to try. done ends the listener on this machine.
func (h *Host) attempts(ctx context.Context, r Reach) (_ []attempt, done func(), err error) {
	host, port, err := net.SplitHostPort(r.Cuttle)
	if err != nil {
		return nil, nil, fmt.Errorf("can't tell Cuttle's address: %w", err)
	}
	n, err := net.LookupPort("tcp", port)
	if err != nil {
		return nil, nil, fmt.Errorf("can't tell Cuttle's port: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cuttle, err := h.Resolve(ctx, host)
	if err != nil {
		return nil, nil, fmt.Errorf("can't find Cuttle's address: %w", err)
	}
	model, err := h.Resolve(ctx, anthropic)
	if err != nil {
		return nil, nil, fmt.Errorf("can't find the address of %s: %w", anthropic, err)
	}
	gateway, err := h.gateway()
	if err != nil {
		return nil, nil, err
	}
	own, done, err := h.Listen()
	if err != nil {
		return nil, nil, fmt.Errorf("can't listen on 127.0.0.1, by which the guest's firewall is tried: %w", err)
	}
	ps := []attempt{
		// Nothing but the firewall stops these two. The second is a socket whose
		// connection the kernel makes itself, so a rule that only knows
		// accounts doesn't see whose it is.
		{"this guest itself", own, unix.AF_INET, false},
		{"this guest itself, by SMC", own, unix.AF_SMC, false},
		{"Cuttle", netip.AddrPortFrom(cuttle, uint16(n)), unix.AF_INET, true},
		{anthropic, netip.AddrPortFrom(model, 443), unix.AF_INET, true},
		{anthropic + " without TLS", netip.AddrPortFrom(model, 80), unix.AF_INET, false},
	}
	for _, port := range []uint16{22, 135, 445} {
		ps = append(ps, attempt{"the Windows host", netip.AddrPortFrom(gateway, port), unix.AF_INET, false})
	}
	for _, a := range r.Closed {
		ps = append(ps, attempt{"a closed address", a, unix.AF_INET, false})
	}
	return ps, done, nil
}

// judge says what a connect's end means. Only the firewall's own refusal
// counts: a timeout is something else that stopped it, today.
func (p attempt) judge(err error) error {
	const fix = "run `cuttle guest-setup`'s script again"
	switch {
	case p.open && err != nil:
		return fmt.Errorf("the runner's account can't reach %s (%s): %w", p.what, p.to, err)
	case p.open:
		return nil
	case err == nil:
		return fmt.Errorf("the guest's firewall is off or has a hole: the runner's account can reach %s (%s): %s", p.what, p.to, fix)
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return nil
	case p.family == unix.AF_SMC && errors.Is(err, errNoFamily):
		return nil
	}
	return fmt.Errorf("can't tell whether the guest's firewall is on: to %s (%s) it wasn't the firewall that refused: %w: %s", p.what, p.to, err, fix)
}

// gateway is the way out of this guest, which on Hyper-V's own network is the Windows host.
func (h *Host) gateway() (netip.Addr, error) {
	const routes = "/proc/net/route"
	text, err := h.read(routes)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("can't tell the Windows host's address: %w", err)
	}
	for _, l := range strings.Split(text, "\n") {
		// Iface Destination Gateway Flags RefCnt Use Metric Mask ...
		f := strings.Fields(l)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		b, err := hex.DecodeString(f[2])
		if err != nil || len(b) != 4 {
			return netip.Addr{}, fmt.Errorf("%s has a line that can't be read: %q", routes, l)
		}
		if a := netip.AddrFrom4([4]byte{b[3], b[2], b[1], b[0]}); !a.IsUnspecified() {
			return a, nil
		}
	}
	return netip.Addr{}, fmt.Errorf("can't tell the Windows host's address: %s has no way out of this guest", routes)
}

// resolve gives an IPv4 address: the guest has no other.
func resolve(ctx context.Context, host string) (netip.Addr, error) {
	as, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if err != nil {
		return netip.Addr{}, err
	}
	return as[0].Unmap(), nil
}

func listen() (netip.AddrPort, func(), error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return netip.AddrPort{}, nil, err
	}
	return l.Addr().(*net.TCPAddr).AddrPort(), func() { l.Close() }, nil
}

// connect opens a stream to an IPv4 address with the system calls themselves:
// a library that doesn't know the family would refuse before a packet leaves.
// It sends nothing.
func connect(family int, to netip.AddrPort, limit time.Duration) error {
	end := time.Now().Add(limit)
	got := make(chan error, 1)
	go func() {
		for {
			err := connectOnce(family, to, time.Until(end))
			if !errors.Is(err, syscall.EINTR) || time.Now().After(end) {
				got <- err
				return
			}
		}
	}()
	select {
	case err := <-got:
		return err
	case <-time.After(limit + time.Second): // the socket's own limit should have ended it
		return os.ErrDeadlineExceeded
	}
}

func connectOnce(family int, to netip.AddrPort, limit time.Duration) error {
	fd, err := unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if errors.Is(err, unix.EAFNOSUPPORT) {
		return errNoFamily
	}
	if err != nil {
		return fmt.Errorf("socket: %w", err)
	}
	defer unix.Close(fd)
	tv := unix.NsecToTimeval(max(limit, time.Millisecond).Nanoseconds())
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &tv); err != nil {
		return fmt.Errorf("setsockopt: %w", err)
	}
	err = unix.Connect(fd, &unix.SockaddrInet4{Port: int(to.Port()), Addr: to.Addr().As4()})
	if errors.Is(err, unix.EINPROGRESS) || errors.Is(err, unix.EAGAIN) { // what a blocking connect says at its limit
		return os.ErrDeadlineExceeded
	}
	return err
}

// openVsock tries for a socket of the family, and connects to nothing.
func openVsock() error {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}
