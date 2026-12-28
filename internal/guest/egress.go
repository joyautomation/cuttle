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
// runner's account reach Cuttle, Anthropic and names, and nothing else, and lets
// nobody in but the PC, by ssh. Only root in the guest can change it.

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
	from   netip.Addr // an address of this guest, or none for the kernel's choice
	to     netip.AddrPort
	family int
	open   bool // must connect
}

// network is what the runner found out at its start. It is kept: later an
// outage of names or routes must not look like a fault of the firewall.
type network struct {
	cuttle, anthropic, gateway netip.Addr
	port                       uint16 // Cuttle's
	down                       map[string]bool
}

// checkEgress looks at the firewall at the first take, and then every
// egressEvery, before a take. What must be closed is a refusal each time. What
// must answer is one at first only: later it says nothing about the firewall,
// so it is a line in the log when it goes, and one when it is back. The same
// goes for an address outside this guest that has no route later.
func (g *Guest) checkEgress(ctx context.Context) error {
	h := g.host
	if now := h.Now(); !g.probedAt.IsZero() && now.Sub(g.probedAt) < egressEvery && !now.Before(g.probedAt) {
		return nil
	}
	n := g.net
	if n == nil {
		var err error
		if n, err = h.findNetwork(ctx, g.Reach); err != nil {
			return err
		}
	}
	own, done, err := h.Listen()
	if err != nil {
		return fmt.Errorf("can't listen on 127.0.0.1, by which the guest's firewall is tried: %w", err)
	}
	defer done()
	as := n.attempts(own, g.Reach.Closed)
	errs := make([]error, len(as))
	var wg sync.WaitGroup
	for i, a := range as {
		wg.Go(func() { errs[i] = h.Connect(a.family, a.from, a.to, probeTimeout) })
	}
	wg.Wait()
	lost := map[string]bool{} // by address: the host's three ports are one line in the log
	for i, a := range as {
		if a.open {
			continue
		}
		noRoute := g.net != nil && a.noRoute(errs[i])
		if !noRoute {
			if err := a.judge(errs[i]); err != nil {
				return err
			}
		}
		k := a.route()
		lost[k] = lost[k] || noRoute
	}
	for _, a := range as {
		k := a.route()
		if a.open || lost[k] == n.down[k] {
			continue
		}
		n.down[k] = lost[k]
		if lost[k] {
			g.log("no route to %s now, so the guest's firewall isn't tried there", k)
		} else {
			g.log("there is a route to %s again", k)
		}
	}
	for i, a := range as {
		if !a.open {
			continue
		}
		if g.net == nil && errs[i] != nil {
			return fmt.Errorf("the runner's account can't reach %s (%s): %w", a.what, a.to, errs[i])
		}
		if down := errs[i] != nil; down != n.down[a.what] {
			n.down[a.what] = down
			if down {
				g.log("the runner's account can't reach %s (%s) now: %v", a.what, a.to, errs[i])
			} else {
				g.log("the runner's account can reach %s (%s) again", a.what, a.to)
			}
		}
	}
	g.net, g.probedAt = n, h.Now()
	return nil
}

func (g *Guest) log(format string, a ...any) {
	if g.Log != nil {
		g.Log(format, a...)
	}
}

func (h *Host) findNetwork(ctx context.Context, r Reach) (*network, error) {
	host, port, err := net.SplitHostPort(r.Cuttle)
	if err != nil {
		return nil, fmt.Errorf("can't tell Cuttle's address: %w", err)
	}
	p, err := net.LookupPort("tcp", port)
	if err != nil {
		return nil, fmt.Errorf("can't tell Cuttle's port: %w", err)
	}
	n := &network{port: uint16(p), down: map[string]bool{}}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if n.cuttle, err = h.Resolve(ctx, host); err != nil {
		return nil, fmt.Errorf("can't find Cuttle's address: %w", err)
	}
	if n.anthropic, err = h.Resolve(ctx, anthropic); err != nil {
		return nil, fmt.Errorf("can't find the address of %s: %w", anthropic, err)
	}
	if n.gateway, err = h.gateway(); err != nil {
		return nil, err
	}
	return n, nil
}

// The account may ask names here, so its packets get as far as the firewall's rules for what comes in, which
// it can't read. The first of them refuses this one address of the guest, in a way that nothing else does.
// The address says which rules these are: every change of them in guest-setup takes another one.
var (
	names     = netip.MustParseAddrPort("127.0.0.53:53")
	inputFrom = netip.MustParseAddr("127.0.0.3")
)

const errInput = syscall.ENOPROTOOPT

// attempts are the connects to try. own is a listener of the runner's.
func (n *network) attempts(own netip.AddrPort, closed []netip.AddrPort) []attempt {
	var none netip.Addr
	as := []attempt{
		// Nothing but the firewall stops these two. The second is a socket whose
		// connection the kernel makes itself, so a rule that only knows
		// accounts doesn't see whose it is.
		{"this guest itself", none, own, unix.AF_INET, false},
		{"this guest itself, by SMC", none, own, unix.AF_SMC, false},
		{"the rules for what comes in", inputFrom, names, unix.AF_INET, false},
		{"Cuttle", none, netip.AddrPortFrom(n.cuttle, n.port), unix.AF_INET, true},
		{anthropic, none, netip.AddrPortFrom(n.anthropic, 443), unix.AF_INET, true},
		{anthropic + " without TLS", none, netip.AddrPortFrom(n.anthropic, 80), unix.AF_INET, false},
	}
	for _, port := range []uint16{22, 135, 445} {
		as = append(as, attempt{"the Windows host", none, netip.AddrPortFrom(n.gateway, port), unix.AF_INET, false})
	}
	for _, a := range closed {
		as = append(as, attempt{"a closed address", none, a, unix.AF_INET, false})
	}
	return as
}

// noRoute: the connect ended before the firewall was asked, for want of a route.
// This guest always has one to itself, so there it stays a refusal.
func (a attempt) noRoute(err error) bool {
	return errors.Is(err, syscall.ENETUNREACH) && !a.to.Addr().IsLoopback()
}

// route names where the attempt goes, whatever the port.
func (a attempt) route() string { return fmt.Sprintf("%s (%s)", a.what, a.to.Addr()) }

// judge says what the end of a connect that must fail means. Only the firewall's own refusal
// counts, which the kernel gives as EHOSTUNREACH. A timeout is something else that stopped it,
// today, and "permission denied" can come from a limit on the runner alone, with no firewall.
func (a attempt) judge(err error) error {
	const fix = "run `cuttle guest-setup`'s script again"
	if a.from.IsValid() {
		switch {
		case err == nil:
			return fmt.Errorf("the guest's firewall is off, or its rules are an older script's, which let more in or out: %s", fix)
		case errors.Is(err, errInput):
			return nil
		}
		return fmt.Errorf("can't tell whether the guest's firewall has rules for what comes in: from %s to %s it wasn't they that refused: %w: %s", a.from, a.to, err, fix)
	}
	switch {
	case err == nil:
		return fmt.Errorf("the guest's firewall is off or has a hole: the runner's account can reach %s (%s): %s", a.what, a.to, fix)
	case errors.Is(err, syscall.EHOSTUNREACH):
		return nil
	case a.family == unix.AF_SMC && errors.Is(err, errNoFamily):
		return nil
	}
	return fmt.Errorf("can't tell whether the guest's firewall is on: to %s (%s) it wasn't the firewall that refused: %w: %s", a.what, a.to, err, fix)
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

// connect opens a stream to an IPv4 address, from one if there is one, with the system calls themselves:
// a library that doesn't know the family would refuse before a packet leaves.
// It sends nothing.
func connect(family int, from netip.Addr, to netip.AddrPort, limit time.Duration) error {
	end := time.Now().Add(limit)
	got := make(chan error, 1)
	go func() {
		for {
			err := connectOnce(family, from, to, time.Until(end))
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

func connectOnce(family int, from netip.Addr, to netip.AddrPort, limit time.Duration) error {
	fd, err := stream(family, limit)
	if errors.Is(err, errNoFamily) {
		return err
	}
	if err != nil {
		return fmt.Errorf("no socket to try it with: %v", err) // not %w: only what connect says can be the firewall's
	}
	defer unix.Close(fd)
	if from.IsValid() {
		if err := unix.Bind(fd, &unix.SockaddrInet4{Addr: from.As4()}); err != nil {
			return fmt.Errorf("can't send from %s: %v", from, err)
		}
	}
	err = unix.Connect(fd, &unix.SockaddrInet4{Port: int(to.Port()), Addr: to.Addr().As4()})
	if errors.Is(err, unix.EINPROGRESS) || errors.Is(err, unix.EAGAIN) { // what a blocking connect says at its limit
		return os.ErrDeadlineExceeded
	}
	return err
}

// stream is a socket whose connect ends after limit.
func stream(family int, limit time.Duration) (int, error) {
	fd, err := unix.Socket(family, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if errors.Is(err, unix.EAFNOSUPPORT) {
		return -1, errNoFamily
	}
	if err != nil {
		return -1, err
	}
	tv := unix.NsecToTimeval(max(limit, time.Millisecond).Nanoseconds())
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_SNDTIMEO, &tv); err != nil {
		unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

// openSocket tries for a socket, and connects to nothing.
func openSocket(family, kind, proto int) error {
	fd, err := unix.Socket(family, kind|unix.SOCK_CLOEXEC, proto)
	if err != nil {
		return err
	}
	return unix.Close(fd)
}
