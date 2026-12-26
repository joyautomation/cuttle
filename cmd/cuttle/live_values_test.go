package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// A unit whose /api/meta can't be read, or says it has no quality, is one
// whose quality is unknown; its values are still read.
func TestLiveValuesQualityKnown(t *testing.T) {
	for _, c := range []struct {
		meta  string // "" is a 500
		known bool
	}{{`{"quality":true}`, true}, {`{"quality":false}`, false}, {"", false}, {`{"quality":true,"tags":5}`, false}} {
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

// What the agent is told of a failed read is one plain sentence: not a
// status, and not advice the context can't take.
func TestLiveValuesFailureWords(t *testing.T) {
	for name, answer := range map[string]func(http.ResponseWriter){
		"a 500":     func(w http.ResponseWriter) { w.WriteHeader(http.StatusInternalServerError) },
		"not JSON":  func(w http.ResponseWriter) { w.Write([]byte("<html>")) },
		"too large": func(w http.ResponseWriter) { w.Write([]byte(`{"tags":{"A":"` + strings.Repeat("a", 4<<20) + `"}}`)) },
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w) }))
		_, p, _ := net.SplitHostPort(srv.Listener.Addr().String())
		port, err := strconv.Atoi(p)
		if err != nil {
			t.Fatal(err)
		}
		_, err = liveValues(func(string) int { return port })(context.Background(), "lift")
		srv.Close()
		if want := "the unit's answer couldn't be read"; err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	_, err := liveValues(func(string) int { return 0 })(context.Background(), "lift")
	if want := "no such unit is running"; err == nil || err.Error() != want {
		t.Errorf("stopped: %v, want %q", err, want)
	}
}
