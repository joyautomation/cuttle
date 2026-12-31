package main

// The runner side of `cuttle serve`: the flags that moved
// to cuttle runner, the test lease times, the bearer lookup, and the hook
// that runs a runner in-process for --fake-agent.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/mcpserver"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/runnertoken"
)

// movedFlags are serve's flags that moved to cuttle runner with the agent:
// serve refuses them.
var movedFlags = []string{"anthropic-key-file", "claude", "model", "daily-budget-usd", "round-budget-usd"}

// devRunner is what serve gives the in-process runner of --fake-agent: its
// own front's URL, an in-memory token, naut and its version, the script,
// and its state dir, always <state>/dev-runner (never the state dir).
type devRunner struct {
	BaseURL, Token, NautPath, NautVersion, Script, State string
}

// startDevRunner runs the dev runner until ctx ends. cuttle runner
// (internal/runner) sets it; nil in a build without one.
var startDevRunner func(ctx context.Context, d devRunner) error

// leaseTimes parses CUTTLE_TEST_LEASE_TIMES, for tests only:
// "heartbeat=1s,ttl=3s,sweep=200ms,supersede=2s,slack=5s,answer=1s". Empty
// is the protocol's own times.
func leaseTimes(s string) (builder.Times, error) {
	var t builder.Times
	if s == "" {
		return t, nil
	}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		d, err := time.ParseDuration(v)
		if !ok || err != nil || d <= 0 || d > time.Hour {
			return builder.Times{}, fmt.Errorf("%q is not name=duration (above 0, at most 1h)", kv)
		}
		switch k {
		case "heartbeat":
			t.Heartbeat = d
		case "ttl":
			t.TTL = d
		case "sweep":
			t.Sweep = d
		case "supersede":
			t.Supersede = d
		case "slack":
			t.Slack = d
		case "answer":
			t.Answer = d
		default:
			return builder.Times{}, fmt.Errorf("unknown time %q (heartbeat, ttl, sweep, supersede, slack, answer)", k)
		}
	}
	return t, nil
}

// rolloutTimes checks --rollout-window. In less than a minute nobody would see that an instance fell silent. test is
// CUTTLE_TEST_ROLLOUT_TIMES, for tests only: "window=2s,least=1s,grace=20s,look=500ms".
func rolloutTimes(window time.Duration, test string) (builder.RolloutTimes, error) {
	t := builder.RolloutTimes{Window: window}
	if window < time.Minute || window > 24*time.Hour {
		return t, errors.New("--rollout-window must be 1m to 24h")
	}
	if test == "" {
		return t, nil
	}
	for _, kv := range strings.Split(test, ",") {
		k, v, _ := strings.Cut(kv, "=")
		to := map[string]*time.Duration{"window": &t.Window, "least": &t.Least, "grace": &t.Grace, "look": &t.Look}[k]
		d, err := time.ParseDuration(v)
		if to == nil || err != nil || d <= 0 || d > time.Hour {
			return t, fmt.Errorf("CUTTLE_TEST_ROLLOUT_TIMES: %q is not window, least, grace or look=duration (above 0, at most 1h)", kv)
		}
		*to = d
	}
	return t, nil
}

// lookup turns a bearer into the runner API's caller.
func lookup(reg *runnertoken.Registry) func(string) (runnerapi.Caller, error) {
	return func(bearer string) (runnerapi.Caller, error) {
		t, err := reg.Lookup(bearer)
		switch {
		case errors.Is(err, runnertoken.ErrUnknown):
			return runnerapi.Caller{}, err
		case err != nil:
			return runnerapi.Caller{}, fmt.Errorf("%w: %v", front.ErrTokenFile, err)
		}
		return t.Caller(), nil
	}
}

// serviceLookup turns a bearer into the service API's caller: the
// service's name.
func serviceLookup(reg *runnertoken.Registry) func(string) (string, error) {
	return func(bearer string) (string, error) {
		t, err := reg.Lookup(bearer)
		if err != nil {
			return "", err
		}
		return t.Name, nil
	}
}

// patLookup turns a bearer into the MCP server's caller: the personal
// access token's name, and the person it is for.
func patLookup(reg *runnertoken.Registry) func(string) (name, owner string, err error) {
	return func(bearer string) (string, string, error) {
		t, err := reg.Lookup(bearer)
		if err != nil {
			return "", "", err
		}
		return t.Name, t.Owner, nil
	}
}

// tailnet are the ranges Tailscale gives its nodes.
var tailnet = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// mcpAddr says whether the MCP server is served when the front listens on
// ip, and why not. A personal access token travels in plain http there, so
// the address must be loopback or in the tailnet's ranges, where WireGuard
// encrypts the way. The range is all it checks: it doesn't prove the address
// is Tailscale's. This is the whole rule: without the tailnet line it is
// loopback only.
func mcpAddr(ip net.IP) (ok bool, why string) {
	a, valid := netip.AddrFromSlice(ip)
	a = a.Unmap()
	switch {
	case valid && a.IsLoopback():
		return true, ""
	case valid && slices.ContainsFunc(tailnet, func(p netip.Prefix) bool { return p.Contains(a) }):
		return true, ""
	}
	return false, fmt.Sprintf("--addr %s is neither loopback nor a tailnet address, and a personal access token would cross that network unencrypted", ip)
}

// agentHandler is the front's MCP route for a front that listens on ip: nil,
// so 404, where mcpAddr refuses, and serve's log says why.
func agentHandler(ip net.IP, reg *runnertoken.Registry, c mcpserver.Cuttle, u mcpserver.Units, logf func(string, ...any)) http.Handler {
	if ok, why := mcpAddr(ip); !ok {
		logf("the MCP server (%s) is off: %s", front.AgentPath, why)
		return nil
	}
	m := mcpserver.New(c, u, logf)
	return (&front.Agent{Lookup: patLookup(reg), Admit: m.Admit, Serve: m.ServeAgent}).Handler()
}

// unticked is st without what moves on every heartbeat (each runner's
// seen_at) or report, for deciding whether the instance event goes out.
func unticked(st api.InstanceStatus) api.InstanceStatus {
	rs := make([]api.RunnerStatus, len(st.Runners))
	for i, r := range st.Runners {
		r.SeenAt = time.Time{}
		rs[i] = r
	}
	st.Runners = rs
	st.Instances = slices.Clone(st.Instances)
	for i, x := range st.Instances {
		if x.Heard == api.HeardNow {
			st.Instances[i].At = nil
		}
	}
	return st
}
