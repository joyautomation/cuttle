package instance

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/serve"
)

// A unit's listener knows its own origin as a browser sends it, with an IPv6
// address too, and is guarded as that unit.
func TestListenerOwnOrigin(t *testing.T) {
	for _, host := range []string{"127.0.0.1", "::1"} {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			t.Logf("no %s here: %v", host, err)
			continue
		}
		port := ln.Addr().(*net.TCPAddr).Port
		ln.Close()
		pool, _ := serve.NewPool(port, min(port+50, 65535))
		i := &Instance{Host: host, Pool: pool, Nauts: &serve.NautHost{Sup: serve.NewSupervisor(pool)}}
		l, err := i.openListener("lift")
		if err != nil {
			t.Fatal(err)
		}
		defer l.srv.Close()
		i.units = map[string]*listener{"lift": l}
		want := fmt.Sprintf("http://%s:%d", map[string]string{"127.0.0.1": "127.0.0.1", "::1": "[::1]"}[host], l.lease.Port)
		if u, err := url.Parse(l.url); l.url != want || err != nil || u.Hostname() != host {
			t.Errorf("own origin %q, want %q", l.url, want)
		}
		if i.Origins().Units[want] != "lift" {
			t.Errorf("origins %v", i.Origins())
		}
		for origin, want := range map[string]int{want: http.StatusServiceUnavailable /* past the guard; no naut runs */, "http://127.0.0.1:1": http.StatusForbidden} {
			req, _ := http.NewRequest("POST", l.url+"/api/tags", strings.NewReader("{}"))
			req.Header.Set("Origin", origin)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("%s: a button from %s: %d %s, want %d", l.url, origin, resp.StatusCode, b, want)
			}
		}
	}
}
