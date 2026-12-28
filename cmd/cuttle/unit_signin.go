package main

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"

	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/proxy"
)

// unitSignInMode reads --unit-sign-in. host is
// --addr's IP, where the units are served over http, and front the front's
// origin. A browser sends the session cookie to a unit's port only if the
// front is http at the same address: otherwise nobody can sign in there.
// With changes that is a warning (they stay refused); with all it would
// lock everyone out, so it is an error.
func unitSignInMode(mode, host, front string) (all bool, warn string, err error) {
	if mode != "changes" && mode != "all" {
		return false, "", fmt.Errorf("--unit-sign-in must be changes or all, got %q", mode)
	}
	all = mode == "all"
	u, err := url.Parse(front)
	if err != nil {
		return false, "", err
	}
	same := u.Hostname() == host
	if a, b := net.ParseIP(u.Hostname()), net.ParseIP(host); a != nil && b != nil {
		same = a.Equal(b)
	}
	if u.Scheme == "http" && same {
		return all, "", nil
	}
	why := fmt.Sprintf("the units are served at http://%s, and a browser doesn't send them a session from %s", host, front)
	if all {
		return false, "", fmt.Errorf("--unit-sign-in all would lock everyone out: %s", why)
	}
	return false, "nobody can sign in on a unit's port, so changes to a unit's program or configuration there are refused: " + why, nil
}

// guardPorts sets who may do what on the ports of inst's units and twins.
// The units' listeners open before the front exists: until f holds it,
// nobody is signed in.
func guardPorts(inst *instance.Instance, all bool, f *atomic.Pointer[front.Front], logf func(string, ...any)) {
	inst.Guard = proxy.Guard{All: all, Logf: logf, SignedIn: func(r *http.Request) (string, bool) {
		if f := f.Load(); f != nil {
			return f.SignedIn(r)
		}
		return "", false
	}}
	if inst.Twins != nil { // a following instance has none
		inst.Twins.Guard = inst.Guard
		inst.Twins.Guard.Origins = inst.Origins
	}
}
