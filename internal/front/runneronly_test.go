package front

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRunnerOnly(t *testing.T) {
	hit := ""
	runner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = r.URL.Path; w.WriteHeader(http.StatusNoContent) })
	h := RunnerOnly(runner, "127.0.0.1:8080")
	do := func(path, host string, hdr map[string]string) int {
		hit = ""
		r := httptest.NewRequest(http.MethodPost, "http://"+host+path, nil)
		r.Host = host
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if st := do("/_cuttle/runner/v1/take", "127.0.0.1:8080", nil); st != 204 || hit != "/_cuttle/runner/v1/take" {
		t.Errorf("the runner API: %d %q", st, hit)
	}
	for _, p := range []string{"/", "/_cuttle/", "/_cuttle/login", "/_cuttle/api/requests", "/_cuttle/mcp", "/_cuttle/service/v1/x", "/_cuttle/runner/", "/_cuttle/runner/v2/take"} {
		if st := do(p, "127.0.0.1:8080", nil); st != 404 || hit != "" {
			t.Errorf("%s: %d, reached %q", p, st, hit)
		}
	}
	for _, host := range []string{"evil.example:8080", "127.0.0.1", "localhost:8080", "127.0.0.1:8081"} {
		if st := do("/_cuttle/runner/v1/take", host, nil); st != 421 || hit != "" {
			t.Errorf("Host %s: %d", host, st)
		}
	}
	if st := do("/_cuttle/runner/v1/take", "127.0.0.1:8080", map[string]string{"Origin": "http://127.0.0.1:8080"}); st != 403 || hit != "" {
		t.Errorf("Origin: %d", st)
	}
}
