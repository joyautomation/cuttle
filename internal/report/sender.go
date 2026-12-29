package report

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
)

const (
	// Every is how often an instance reports when nothing has changed.
	Every = 15 * time.Second
	// apart is the least time between two reports.
	apart = 2 * time.Second
	// refusedWait is the wait after an answer that the next report would get too.
	refusedWait = time.Minute
	callTime    = 10 * time.Second
)

// Sender tells the builder what this instance runs. Nothing on the instance waits for it, and
// it takes nothing from the answer but the status, for a person to read. Set the fields before Run.
type Sender struct {
	Server string       // the builder's address for runners, https://host[:port]
	HTTP   *http.Client // it must follow no redirect
	// Token reads the token's file.
	Token func() (string, error)
	// Words puts an error of HTTP into the words of this instance's flags. Nil: as it is.
	Words func(error) error
	Logf  func(format string, a ...any)

	once sync.Once
	next chan Report // the newest one that wasn't sent: an older one is dropped

	mu   sync.Mutex
	news api.Reports
	said string    // the trouble that was logged last, "" once a report is taken
	when time.Time // it was
}

func (s *Sender) init() { s.once.Do(func() { s.next = make(chan Report, 1) }) }

// Tell hands over what the instance runs now. It never waits. Only one caller at a time.
func (s *Sender) Tell(p Report) {
	s.init()
	select {
	case <-s.next:
	default:
	}
	s.next <- p
}

// News is what the instance's page says of its reports.
func (s *Sender) News() *api.Reports {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.news
	return &n
}

// Run sends until ctx ends. Each report is one that Tell gave, sent once: when nothing new is
// told, as when the units can't be asked, the builder hears nothing.
func (s *Sender) Run(ctx context.Context) {
	s.init()
	var (
		id    [16]byte
		seq   uint64
		sent  Report
		at    time.Time // of the last try
		wait  time.Duration
		token string
	)
	rand.Read(id[:])
	for {
		var p Report
		select {
		case <-ctx.Done():
			return
		case p = <-s.next:
		}
		// The file is read before each try: a person can put a new token there while the units run.
		tok, err := s.Token()
		if err != nil {
			s.trouble(err.Error())
			continue
		}
		since := time.Since(at)
		switch {
		case at.IsZero() || tok != token: // at once
		case wait > 0 && since < wait, since < apart, wait == 0 && same(sent, p) && since < Every:
			continue
		}
		told := p
		seq++
		p.V, p.Boot, p.Seq, p.Sent = Form, hex.EncodeToString(id[:]), seq, time.Now().UTC().Truncate(time.Second)
		at, token = time.Now(), tok
		status, err := s.send(ctx, tok, p)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			wait = Every
			if s.Words != nil {
				err = s.Words(err)
			}
			s.trouble(err.Error())
		case status == http.StatusNoContent:
			wait, sent = 0, told
			now := time.Now().UTC().Truncate(time.Second)
			s.mu.Lock()
			again := s.said != ""
			s.news, s.said = api.Reports{TakenAt: &now}, ""
			s.mu.Unlock()
			if again {
				s.Logf("cuttle serve: the builder takes this instance's reports again")
			}
		default:
			wait = refusedWait
			if status >= 500 || status == http.StatusTooManyRequests || status == http.StatusConflict {
				wait = Every
			}
			s.trouble(words(status))
		}
	}
}

func (s *Sender) trouble(why string) {
	s.mu.Lock()
	s.news.Trouble = why
	// A network error can name another port each time, so another text isn't enough for a line.
	log := s.said != why && (s.when.IsZero() || time.Since(s.when) >= time.Minute)
	if log {
		s.said, s.when = why, time.Now()
	}
	s.mu.Unlock()
	if log {
		s.Logf("cuttle serve: this instance's report didn't reach the builder, and the units run on: %s", why)
	}
}

func (s *Sender) send(ctx context.Context, token string, p Report) (status int, err error) {
	b, err := json.Marshal(p)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Server+Path, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) // so that the connection is used again
	return resp.StatusCode, nil
}

// words says what an answer means. The answer's own text isn't shown: what answers there need
// not be the builder.
func words(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "the builder doesn't know the token: it was revoked, or is another builder's. Make a new one there with cuttle instance-token add and put it into the file. A restart isn't needed"
	case http.StatusForbidden:
		return "the builder refuses the token for this instance: it was made for another one, or the system doesn't name this one"
	case http.StatusNotFound, http.StatusMisdirectedRequest, http.StatusMethodNotAllowed:
		return "no builder that takes reports answers at that address: give the one that runners use, cuttle serve's --runner-origin. The builder needs a --signing-key, and a Cuttle that is not older than this one"
	case http.StatusUnprocessableEntity:
		return "the builder is an older Cuttle and can't read this one's reports: update it"
	case http.StatusConflict:
		return "the builder has had a later report"
	}
	return fmt.Sprintf("the builder's answer was %d", status)
}
