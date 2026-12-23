package front

import (
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// RunnerOnly is the handler of the runners' own loopback listener: the runner API routes and
// nothing else. No front, login, session, MCP, service API or unit; every other path is 404.
// Host must be hostport, or the host of origin (https://host[:port], "" for none), which is
// what a proxy in front of the listener passes on: a DNS name that merely points here is
// refused. A request with an Origin header is refused, besides the checks the runner API has.
func RunnerOnly(runner http.Handler, hostport, origin string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(runnerapi.Prefix, runner)
	outside := ""
	if u, err := url.Parse(origin); err == nil && u.Scheme == "https" && u.Host != "" {
		outside = httpsHost(u.Host)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != hostport && (outside == "" || httpsHost(r.Host) != outside) {
			wrongPlace(w, http.StatusMisdirectedRequest, "the runners' address doesn't go by this name: cuttle serve's --runner-origin gives the one other machines use")
			return
		}
		if r.Header.Get("Origin") != "" {
			http.Error(w, "the runner API isn't for browsers", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// httpsHost is an https URL's host in one form, to compare as text: lower
// case, the port always there, an IP address in its short form.
func httpsHost(h string) string {
	host, port, err := net.SplitHostPort(h)
	if err != nil {
		host, port = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]"), "443"
	}
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	return net.JoinHostPort(strings.ToLower(host), port)
}

// RunnerLocal is the runner API on a front on loopback with no runners'
// listener beside it: only for a caller that names a loopback host, as a
// runner on this machine does. A proxy that passes on the name it was
// called by gets no further, so what makes the front reachable for people
// doesn't make this reachable too.
func RunnerLocal(runner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) {
			wrongPlace(w, http.StatusMisdirectedRequest, "the runner API is only for this machine here: for other machines start cuttle serve with --runner-addr and --runner-origin")
			return
		}
		runner.ServeHTTP(w, r)
	})
}

// loopbackHost reports whether a Host header names loopback, on any port: a
// forwarded port is another one.
func loopbackHost(h string) bool {
	host, _, err := net.SplitHostPort(h)
	if err != nil {
		host = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// RunnerElsewhere answers for the runner API on a front that doesn't serve
// it: 404, and where it is.
func RunnerElsewhere() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wrongPlace(w, http.StatusNotFound, "the runner API isn't on this address: runners use cuttle serve's --runner-addr, or --runner-origin from other machines")
	})
}

// wrongPlace is a refusal in the runner API's shape, so a runner prints why.
func wrongPlace(w http.ResponseWriter, status int, why string) {
	b, _ := json.Marshal(runnerapi.ErrorBody{Error: runnerapi.Error{Code: runnerapi.CodeForbidden, Message: why}})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(b)
}
