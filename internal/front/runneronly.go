package front

import (
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/joyautomation/cuttle/internal/report"
	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// RunnerOnly is the handler of the runners' own loopback listener: the runner API routes,
// those of the instance API if instances isn't nil, and nothing else. No front, login, session, MCP, service API or unit; every other path is 404.
// Host must be hostport, or the host of origin (https://host[:port], "" for none), which is
// what a proxy in front of the listener passes on, or localhost with hostport's port, as a
// runner on this machine may say: a DNS name that merely points here is refused. A request
// with an Origin header is refused, besides the checks the runner API has.
func RunnerOnly(runner, instances http.Handler, hostport, origin string) http.Handler {
	mux := muxOf(runnerOnlyRoutes(runner, instances))
	outside := ""
	if u, err := url.Parse(origin); err == nil && u.Scheme == "https" && u.Host != "" {
		outside = httpsHost(u.Host)
	}
	local := ""
	if _, port, err := net.SplitHostPort(hostport); err == nil {
		local = net.JoinHostPort("localhost", port)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != hostport && !strings.EqualFold(r.Host, local) && (outside == "" || httpsHost(r.Host) != outside) {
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

func runnerOnlyRoutes(runner, instances http.Handler) []route {
	rs := []route{{runnerapi.Prefix, runner}}
	if instances != nil {
		rs = append(rs, route{report.Prefix, instances})
	}
	return rs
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
// runner on this machine does (an ssh tunnel's end too), and that no proxy
// says it forwards. This keeps out a proxy that passes on the name it was
// called by, or says that it is one. It is no wall: a proxy that rewrites
// Host and adds no header looks like a caller on this machine, and the
// runner token is what guards the API then. --runner-addr takes the API off
// the front altogether.
func RunnerLocal(runner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) || forwarded(r) {
			wrongPlace(w, http.StatusMisdirectedRequest, "the runner API is only for this machine here: for other machines start cuttle serve with --runner-addr and --runner-origin")
			return
		}
		runner.ServeHTTP(w, r)
	})
}

// forwarded reports whether a proxy says it passed r on.
func forwarded(r *http.Request) bool {
	for _, k := range []string{"X-Forwarded-For", "X-Forwarded-Host", "Forwarded", "Via"} {
		if len(r.Header.Values(k)) > 0 {
			return true
		}
	}
	return false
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
	instanceErr(w, status, runnerapi.CodeForbidden, why)
}

// instanceErr answers with an error in the runner API's shape and a status of its own.
func instanceErr(w http.ResponseWriter, status int, code, why string) {
	b, _ := json.Marshal(runnerapi.ErrorBody{Error: runnerapi.Error{Code: code, Message: why}})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(b)
}
