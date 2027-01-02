package front

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/authz"
)

func TestTwinFrameIsForATwinOnly(t *testing.T) {
	o := authz.Origins{Front: frontO, Units: map[string]string{unitO: "lift"}, Twins: map[string]string{twinO: "r-1"}}
	get := func(at string) *http.Response {
		w := httptest.NewRecorder()
		TwinFrame(func() authz.Origins { return o }).ServeHTTP(w, httptest.NewRequest("GET", TwinFramePath+"?at="+url.QueryEscape(at), nil))
		return w.Result()
	}
	r := get(twinO)
	csp := r.Header.Get("Content-Security-Policy")
	if r.StatusCode != 200 || !strings.HasSuffix(csp, "; frame-src "+twinO+"; connect-src "+twinO) || !strings.Contains(csp, "default-src 'none'; frame-ancestors 'self';") || r.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("a twin: %d %v", r.StatusCode, r.Header)
	}
	for _, at := range []string{"", unitO, frontO, "http://evil.test", twinO + "/", strings.ToUpper(twinO), twinO + "; frame-src *"} {
		if r := get(at); r.StatusCode != 404 || strings.Contains(r.Header.Get("Content-Security-Policy"), "frame-src") {
			t.Errorf("%q: %d %v", at, r.StatusCode, r.Header)
		}
	}
	o.Units[twinO] = "lift" // a port that has gone to a unit since
	if r := get(twinO); r.StatusCode != 404 {
		t.Errorf("a unit's port: %d", r.StatusCode)
	}
}
