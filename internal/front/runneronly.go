package front

import (
	"net/http"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// RunnerOnly is the handler of the runner's own loopback listener, which serve opens when the
// front is not on loopback (a runner's server must be): the runner API routes and
// nothing else. No front, login, session, MCP, service API or unit; every other path is 404.
// Host must be hostport (a DNS name that points here is refused) and a request with an Origin
// header is refused, besides the checks the runner API has.
func RunnerOnly(runner http.Handler, hostport string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle(runnerapi.Prefix, runner)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != hostport {
			http.Error(w, "wrong host", http.StatusMisdirectedRequest)
			return
		}
		if r.Header.Get("Origin") != "" {
			http.Error(w, "the runner API isn't for browsers", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
