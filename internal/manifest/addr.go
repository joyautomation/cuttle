package manifest

import (
	"fmt"
	"net/netip"
	"strings"
)

// Addresses of a design. In `reef: 1` one may be written "@control+11", address 11 of the network `control`.

// address is one place in the design that holds an address.
type address struct {
	at   string
	text string
	set  func(string)
	item string // the item whose own address it is; "" for one that only refers to another's
	net  string // the key that it has in an addr map: a network's id, or any other word
	list bool   // it is in an addr map
}

// addresses lists every place for an address, in a stable order.
func (m *Manifest) addresses() []address {
	var out []address
	field := func(item, at string, p *string) {
		if *p != "" {
			out = append(out, address{at: at, text: *p, set: func(s string) { *p = s }, item: item})
		}
	}
	addrs := func(item string, addr map[string]string) {
		for _, k := range sortedKeys(addr) {
			out = append(out, address{at: item + ".addr." + k, text: addr[k], set: func(s string) { addr[k] = s }, item: item, net: k, list: true})
		}
	}
	for _, id := range sortedKeys(m.Networks) {
		n := m.Networks[id]
		if n.Gateway != "" {
			out = append(out, address{at: "networks." + id + ".gateway", text: n.Gateway, set: func(s string) { n.Gateway = s; m.Networks[id] = n }, net: id})
		}
	}
	for _, id := range sortedKeys(m.Devices) {
		d, item := m.Devices[id], "devices."+id
		addrs(item, d.Addr)
		if d.BMC != nil {
			field(item, item+".bmc.addr", &d.BMC.Addr)
			for i := range d.BMC.NTP {
				field("", fmt.Sprintf("%s.bmc.ntp[%d]", item, i), &d.BMC.NTP[i])
			}
		}
		if d.Switch != nil {
			field(item, item+".switch.mgmt", &d.Switch.Mgmt)
		}
		if d.PLC != nil {
			field(item, item+".plc.addr", &d.PLC.Addr)
		}
	}
	for _, id := range sortedKeys(m.Clusters) {
		c, item := m.Clusters[id], "clusters."+id
		addrs(item, c.Addr)
		if c.API != nil {
			field(item, item+".api.vip", &c.API.VIP)
		}
		if c.VIP != "" {
			out = append(out, address{at: item + ".vip", text: c.VIP, item: item, set: func(s string) { c := m.Clusters[id]; c.VIP = s; m.Clusters[id] = c }})
		}
		for _, name := range sortedKeys(c.Daemons) {
			if d := c.Daemons[name]; d.VIP != "" {
				out = append(out, address{at: item + ".daemons." + name + ".vip", text: d.VIP, item: item, set: func(s string) { d.VIP = s; c.Daemons[name] = d }})
			}
		}
	}
	for _, id := range sortedKeys(m.Guests) {
		addrs("guests."+id, m.Guests[id].Addr)
	}
	for _, id := range sortedKeys(m.Services) {
		if s := m.Services[id]; s.Addr != "" { // where its machine is: no address of its own
			out = append(out, address{at: "services." + id + ".addr", text: s.Addr, set: func(a string) { s.Addr = a; m.Services[id] = s }})
		}
	}
	return out
}

// ParseNetwork reads a network's range: an address and a length, with nothing set past the length.
func ParseNetwork(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	switch {
	case err != nil || p.Addr().Is4In6():
		return netip.Prefix{}, fmt.Errorf("%q is not a network (10.20.0.0/24)", s)
	case p != p.Masked():
		return netip.Prefix{}, fmt.Errorf("%q is an address in a network, and the network is %s", s, p.Masked())
	}
	return p, nil
}

// parseNth reads "@control+11". The number has plain digits only, and no zero before them.
func parseNth(s string) (network string, n uint64, ok bool) {
	network, num, ok := strings.Cut(strings.TrimPrefix(s, "@"), "+")
	if !ok || !strings.HasPrefix(s, "@") || network == "" || len(num) > 1 && num[0] == '0' {
		return "", 0, false
	}
	n, ok = digits(num)
	return network, n, ok
}

// nth is address n of p, counted from p's first. ok is false when it isn't in p. The sum can't go round unseen: a
// network with room for 2^64 addresses begins with 64 zero bits at the end, and in a smaller one the address that
// a sum gone round gives is not in p.
func nth(p netip.Prefix, n uint64) (a netip.Addr, ok bool) {
	b := p.Addr().AsSlice()
	for i := len(b) - 1; i >= 0; i-- {
		n += uint64(b[i])
		b[i] = byte(n)
		n >>= 8
	}
	a, _ = netip.AddrFromSlice(b)
	return a, n == 0 && p.Contains(a)
}

// reservedIn is the network that an address is the first or last of.
type reservedIn struct{ what, network string }

// reservedOf lists the addresses that no machine can have: one that is so in more than one network is the first's.
func reservedOf(nets map[string]netip.Prefix) map[netip.Addr]reservedIn {
	out := map[netip.Addr]reservedIn{}
	for _, id := range sortedKeys(nets) {
		p := nets[id]
		if !p.Addr().Is4() || p.Bits() > 30 { // one of one or two addresses has none such
			continue
		}
		last := p.Addr().As4()
		for i := p.Bits(); i < 32; i++ {
			last[i/8] |= 0x80 >> (i % 8)
		}
		for a, what := range map[netip.Addr]string{p.Addr(): "network", netip.AddrFrom4(last): "broadcast"} {
			if _, there := out[a]; !there {
				out[a] = reservedIn{what, id}
			}
		}
	}
	return out
}

// resolveAddresses writes the address in the place of each "@network+n", so that no check sees one, and holds all
// addresses of the design to its networks. What is wrong is in m.early.
func (m *Manifest) resolveAddresses() {
	nets := map[string]netip.Prefix{}
	for id, n := range m.Networks {
		if p, err := ParseNetwork(n.CIDR); err == nil { // a bad one is reported by the check of the networks
			nets[id] = p
		}
	}
	bad := func(at, format string, args ...any) { m.early.add(Error, at, format, args...) }
	none := reservedOf(nets)
	type use struct{ item, at string }
	used := map[netip.Addr]use{}
	for _, x := range m.addresses() {
		ip, err := netip.ParseAddr(x.text)
		if strings.HasPrefix(x.text, "@") {
			name, n, ok := parseNth(x.text)
			p, known := nets[name]
			switch _, declared := m.Networks[name]; {
			case !ok:
				bad(x.at, "%q is not an address in a network (@control+11)", x.text)
				continue
			case !declared:
				bad(x.at, "%q: %q is not in networks", x.text, name)
				continue
			case !known:
				bad(x.at, "%q: the network %q has no cidr that can be read", x.text, name)
				continue
			}
			if ip, ok = nth(p, n); !ok {
				bad(x.at, "%q is outside the network, which is %s", x.text, p)
				continue
			}
			x.set(ip.String())
		} else if err != nil {
			if x.list || x.net != "" || x.item != "" {
				bad(x.at, "%q is not an IP address", x.text)
			}
			continue // a name, where one can be
		}
		ip = ip.Unmap()
		if p, ok := nets[x.net]; ok && !p.Contains(ip) {
			bad(x.at, "%s is outside the network %s, which is %s", ip, x.net, p)
		}
		if r, ok := none[ip]; ok {
			bad(x.at, "%s is the %s address of %s", ip, r.what, r.network)
		}
		if x.item == "" {
			continue
		}
		// One item may say its own address in more than one place, but not under two keys of its addr.
		prev, taken := used[ip]
		if taken && (prev.item != x.item || x.list) {
			bad(x.at, "%s is also the address at %s", ip, prev.at)
		}
		if !taken {
			used[ip] = use{x.item, x.at}
		}
	}
}
