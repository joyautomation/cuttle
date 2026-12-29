package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// far is a builder that a Sender talks to without a network.
type far struct {
	mu     sync.Mutex
	status int
	err    error
	hang   bool // no answer until the caller gives up
	got    []Report
	tokens []string
	at     []time.Time
}

func (f *far) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var p Report
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		return nil, err
	}
	f.got, f.tokens, f.at = append(f.got, p), append(f.tokens, r.Header.Get("Authorization")), append(f.at, time.Now())
	if f.hang {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	w := httptest.NewRecorder()
	w.WriteHeader(f.status)
	w.WriteString("words of whoever answers there")
	return w.Result(), nil
}

func (f *far) set(status int, err error) {
	f.mu.Lock()
	f.status, f.err = status, err
	f.mu.Unlock()
}

func (f *far) calls() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.got) }

func TestSender(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		b := &far{status: 204}
		var mu sync.Mutex
		token, tokErr := "one", error(nil)
		file := func(s string, err error) { mu.Lock(); token, tokErr = s, err; mu.Unlock() }
		var log []string
		s := &Sender{Server: "https://b", HTTP: &http.Client{Transport: b}, Logf: func(f string, a ...any) { mu.Lock(); log = append(log, f); mu.Unlock() },
			Token: func() (string, error) { mu.Lock(); defer mu.Unlock(); return token, tokErr }}
		done := make(chan struct{})
		go func() { defer close(done); s.Run(ctx) }()
		p := good(1)
		p.V, p.Boot, p.Seq, p.Sent = 0, "", 0, time.Time{}
		// tell is serve's loop, for d.
		tell := func(d time.Duration) int {
			was := b.calls()
			for range d / (5 * time.Second) {
				s.Tell(p)
				synctest.Wait()
				time.Sleep(5 * time.Second)
			}
			return b.calls() - was
		}
		if n := tell(time.Minute); n != 4 {
			t.Errorf("%d reports in a minute", n)
		}
		time.Sleep(10 * time.Minute)
		if n := b.calls(); n != 4 {
			t.Errorf("%d: it reports without having been told anything", n)
		}
		s.Tell(p)
		synctest.Wait()
		p.Units = []Unit{{Unit: "well"}}
		time.Sleep(5 * time.Second)
		was := b.calls()
		s.Tell(p)
		synctest.Wait()
		if b.calls() != was+1 {
			t.Error("a change waits")
		}
		for i, r := range b.got {
			if r.Seq != uint64(i+1) || r.Boot != b.got[0].Boot || r.V != Form || len(r.Boot) != 32 || b.tokens[i] != "Bearer one" {
				t.Errorf("report %d: %+v %s", i, r, b.tokens[i])
			}
		}
		if n := s.News(); n.TakenAt == nil || n.Trouble != "" {
			t.Errorf("%+v", n)
		}

		// Refused: once a minute, until there is a new token in the file. No restart.
		b.set(401, nil)
		time.Sleep(Every)
		if n := tell(3 * time.Minute); n != 3 {
			t.Errorf("%d tries in 3 minutes with a revoked token", n)
		}
		if n := s.News(); n.TakenAt == nil || !strings.Contains(n.Trouble, "instance-token add") || strings.Contains(n.Trouble, "whoever") {
			t.Errorf("%+v", n)
		}
		// 5 s after a refusal, well before the next try with the old one.
		s.Tell(p)
		synctest.Wait()
		time.Sleep(5 * time.Second)
		b.set(204, nil)
		was = b.calls()
		s.Tell(p)
		synctest.Wait()
		if b.calls() != was {
			t.Error("the old token is tried again within the minute")
		}
		file("two", nil)
		s.Tell(p)
		synctest.Wait()
		if n := s.News(); n.Trouble != "" || b.tokens[len(b.tokens)-1] != "Bearer two" {
			t.Errorf("the new token isn't used at once: %+v", n)
		}
		// No file: no call, and it is said.
		file("", errors.New("token file: gone"))
		if n := tell(time.Minute); n != 0 || s.News().Trouble != "token file: gone" {
			t.Errorf("%d calls, %+v", n, s.News())
		}
		file("two", nil)
		b.set(0, errors.New("no route"))
		if n := tell(time.Minute); n != 4 || !strings.Contains(s.News().Trouble, "no route") {
			t.Errorf("%d tries in a minute without a network, %+v", n, s.News())
		}
		mu.Lock()
		if len(log) != 4 { // refused, taken again, no file, no network: each once
			t.Errorf("log: %q", log)
		}
		mu.Unlock()
		cancel()
		<-done
	})
}

// A builder that takes the connection and never answers holds up no more than one call, and an
// error that differs each time fills no log.
func TestSenderGivesUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		b := &far{status: 204, hang: true}
		var mu sync.Mutex
		var lines, n int
		s := &Sender{Server: "https://b", HTTP: &http.Client{Transport: b}, Logf: func(string, ...any) { mu.Lock(); lines++; mu.Unlock() },
			Token: func() (string, error) { return "one", nil },
			Words: func(err error) error { n++; return fmt.Errorf("port %d: %w", n, err) }}
		done := make(chan struct{})
		go func() { defer close(done); s.Run(ctx) }()
		s.Tell(good(1))
		time.Sleep(callTime + time.Second)
		if n := s.News(); !strings.Contains(n.Trouble, "port 1") {
			t.Errorf("it waits on: %+v", n)
		}
		b.mu.Lock()
		b.hang, b.err = false, errors.New("reset")
		b.mu.Unlock()
		for range 60 { // 5 minutes
			s.Tell(good(1))
			time.Sleep(5 * time.Second)
		}
		mu.Lock()
		if lines < 4 || lines > 6 {
			t.Errorf("%d lines in 5 minutes", lines)
		}
		mu.Unlock()
		b.set(204, nil)
		time.Sleep(Every)
		s.Tell(good(1))
		synctest.Wait()
		if n := s.News(); n.Trouble != "" {
			t.Errorf("%+v", n)
		}
		cancel()
		<-done
	})
}
