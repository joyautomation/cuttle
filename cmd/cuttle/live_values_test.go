package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// A unit whose /api/meta can't be read, or says it has no quality, is one
// whose quality is unknown; its values are still read.
func TestLiveValuesQualityKnown(t *testing.T) {
	for _, c := range []struct {
		meta  string // "" is a 500
		known bool
	}{{`{"quality":true}`, true}, {`{"quality":false}`, false}, {"", false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/api/state":
				w.Write([]byte(`{"tags":{"A":1},"forces":{"A":1}}`))
			case c.meta == "":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.Write([]byte(c.meta))
			}
		}))
		_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
		port, err := strconv.Atoi(p)
		if err != nil {
			t.Fatal(err)
		}
		got, err := liveValues(func(string) int { return port })(t.Context(), "lift")
		srv.Close()
		if err != nil || got.QualityKnown != c.known || len(got.Tags) != 1 || len(got.Forces) != 1 {
			t.Errorf("meta %q: %+v, %v", c.meta, got, err)
		}
	}
}
