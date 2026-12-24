package twin

// A twin runs the unapproved change with naut's sim-only mode: a second
// barrier under the sandbox, which the change can't turn off. This file
// starts it, waits for naut to say that it is on, and says what the person
// sees differently there.

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// simArgs are naut's arguments for a twin. The units of the plant run without
// them (serve's own arguments).
func simArgs() []string {
	return []string{NautPath, "run", "--sim-only", "--sim-drivers=offline", "--retain-from-project",
		"--state-dir", "/scratch/state", "-m", "nautilus.yaml", "."}
}

const (
	simHeader    = "Naut-Sim-Only"
	defaultStart = 2 * time.Minute // naut builds the unit's screens before it answers
	bannerStart  = "nautilus · "
	needsNaut    = "Cuttle needs one built from Nautilus ebe6bf2b0 or newer"

	maxLine   = 4096 // of naut's output, the rest of a line is dropped
	maxReason = 200  // runes of one of naut's texts on the card
	maxList   = 3    // pages or parts named before "and N more"
)

type simPage struct {
	Page    string `json:"page"`
	Message string `json:"message"`
	Partly  bool   `json:"partly"`
}

type simReplaced struct {
	Key    string `json:"key"`
	Action string `json:"action"`
	Name   string `json:"name"`
}

type simState struct {
	KernelBackstop string        `json:"kernelBackstop"`
	Reason         string        `json:"reason"`
	Replaced       []simReplaced `json:"replaced"`
	Screens        *struct {
		Built   bool      `json:"built"`
		Errors  []string  `json:"errors"`
		LeftOut []simPage `json:"leftOut"`
	} `json:"screens"`
	Retained *struct {
		Used    bool              `json:"used"`
		Reason  string            `json:"reason"`
		Dropped []json.RawMessage `json:"dropped"`
	} `json:"retained"`
}

// facts is what naut said of a twin that differs from a plain run.
type facts struct {
	backstop    bool // it said the kernel backstop is on
	backstopWhy string
	noScreens   bool
	screensWhy  string
	pages       []simPage
	offline     bool     // a driver that is not connected
	off         []string // other parts that are off
	retainWhy   string   // why the project's retained values were not used
	dropped     int
}

// said reads naut's output as it comes. It keeps what the card may need and
// never blocks the writer. All of it is untrusted text.
type said struct {
	mu     sync.Mutex
	line   []byte
	f      facts // from the lines, for a unit whose /api/state needs a sign-in
	tail   []string
	inHMI  int // 1 the next indented line says why there are no screens, 2 in the list of pages
	banner chan struct{}
	once   sync.Once
}

func newSaid() *said { return &said{banner: make(chan struct{})} }

func (s *said) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		part := p
		if i >= 0 {
			part = p[:i]
		}
		if room := maxLine - len(s.line); room > 0 {
			s.line = append(s.line, part[:min(room, len(part))]...)
		}
		if i < 0 {
			break
		}
		s.read(string(s.line))
		s.line = s.line[:0]
		p = p[i+1:]
	}
	return n, nil
}

func (s *said) read(l string) {
	if s.tail = append(s.tail, clip(l)); len(s.tail) > 3 {
		s.tail = s.tail[1:]
	}
	if in := s.inHMI; in != 0 {
		if rest, ok := strings.CutPrefix(l, "  "); ok {
			switch {
			case in == 1:
				s.f.screensWhy, s.inHMI = clip(rest), 0
			case strings.HasPrefix(rest, "page ") && len(s.f.pages) < 100:
				page, why, _ := strings.Cut(strings.TrimPrefix(rest, "page "), ": ")
				s.f.pages = append(s.f.pages, simPage{Page: page, Message: why})
			}
			return
		}
		s.inHMI = 0
	}
	switch {
	case strings.HasPrefix(l, "naut run: hmi: ") && strings.Contains(l, "so the built-in dashboard has"):
		s.f.noScreens, s.inHMI = true, 1
	case strings.HasPrefix(l, "naut run: hmi: ") && strings.HasSuffix(l, " in sim-only:"):
		s.inHMI = 2
	case strings.HasPrefix(l, "sim-only: driver ") && strings.Contains(l, " is not connected: "):
		s.f.offline = true
	case strings.HasPrefix(l, "sim-only: channel ") && strings.Contains(l, " reaches no peer: "):
		name, _ := strconv.QuotedPrefix(strings.TrimPrefix(l, "sim-only: channel "))
		s.addOff("channel " + name)
	case strings.HasPrefix(l, "sim-only: the project's retained values are not used: "):
		why := strings.TrimPrefix(l, "sim-only: the project's retained values are not used: ")
		s.f.retainWhy = clip(why)
	case strings.HasPrefix(l, "sim-only: ") && strings.HasSuffix(l, " has no effect"):
		s.addOff(strings.TrimSuffix(strings.TrimPrefix(l, "sim-only: "), " has no effect"))
	case strings.HasPrefix(l, bannerStart) && strings.Contains(l, " sim-only: "):
		// Missing is not "on": only a whole banner that doesn't say otherwise.
		if _, why, off := strings.Cut(l, "kernel backstop: "); off {
			why, _, _ = strings.Cut(why, " — ")
			why = strings.TrimPrefix(why, "off, ") // banner: "kernel backstop: <state>, <reason>"
			s.f.backstop, s.f.backstopWhy = false, clip(why)
		} else {
			s.f.backstop = len(l) < maxLine && strings.HasSuffix(l, "Ctrl+C to stop")
		}
		s.once.Do(func() { close(s.banner) })
	}
}

func (s *said) addOff(key string) {
	if !plumbing(key) && len(s.f.off) < 100 {
		s.f.off = append(s.f.off, key)
	}
}

func (s *said) facts() facts {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.f
	f.pages, f.off = slices.Clone(f.pages), slices.Clone(f.off)
	return f
}

func (s *said) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tail
	if len(s.line) > 0 {
		t = append(slices.Clone(t), clip(string(s.line)))
	}
	return clip(strings.Join(t, " / "))
}

// plumbing is what sim-only replaces in nearly every unit and nobody looks
// for in a twin. Anything else that is replaced is named.
func plumbing(key string) bool {
	return key == "server.addr" || strings.HasPrefix(key, "tasks[") && strings.HasSuffix(key, ".priority")
}

// started waits until naut answers on sock and says that it runs sim-only,
// and returns what differs. why, when not empty, is why the twin must not be
// used.
func (m *Manager) started(ctx context.Context, sock string, out *said, exited <-chan struct{}) (f facts, why string) {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(m.startLimit, defaultStart))
	defer cancel()
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}
	c := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ended := func() string {
		return "naut ended before it answered (" + out.last() + "). If it doesn't know --sim-only: " + needsNaut
	}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/state", innerPort), nil)
		if err != nil {
			return f, err.Error()
		}
		resp, err := c.Do(req)
		if err == nil {
			defer resp.Body.Close()
			if resp.Header.Get(simHeader) != "1" {
				return f, "naut answered without saying that it runs sim-only. " + needsNaut
			}
			var st *simState
			if resp.StatusCode == http.StatusOK {
				st = readSimState(resp.Body)
			}
			if st != nil {
				return st.facts(), ""
			}
			// No block to read (a sign-in is needed): what naut printed. Its
			// banner comes a moment after the first answer.
			select {
			case <-out.banner:
			case <-exited:
				return f, ended()
			case <-time.After(5 * time.Second):
			case <-ctx.Done():
			}
			return out.facts(), ""
		}
		select {
		case <-exited:
			return f, ended()
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return f, "naut didn't answer in time (" + out.last() + ")"
			}
			return f, "the start was stopped"
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// readSimState returns the simOnly block of an /api/state body, or nil.
func readSimState(r io.Reader) *simState {
	d := json.NewDecoder(io.LimitReader(r, 16<<20))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil
		}
		if key != "simOnly" {
			var skip json.RawMessage
			if d.Decode(&skip) != nil {
				return nil
			}
			continue
		}
		var st *simState
		if d.Decode(&st) != nil {
			return nil
		}
		return st
	}
	return nil
}

func (st *simState) facts() facts {
	f := facts{backstop: st.KernelBackstop == "on", backstopWhy: st.Reason}
	if s := st.Screens; s != nil {
		if !s.Built {
			f.noScreens = true
			if len(s.Errors) > 0 {
				f.screensWhy = s.Errors[0]
			}
		}
		f.pages = s.LeftOut
	}
	for _, r := range st.Replaced {
		switch {
		case r.Action == "offline" && r.Key == "drivers":
			f.offline = true
		case r.Action == "offline":
			f.off = append(f.off, "channel "+strconv.Quote(r.Name))
		case r.Action == "state-dir": // kept where Cuttle says: nothing is off
		case !plumbing(r.Key):
			f.off = append(f.off, r.Key)
		}
	}
	if r := st.Retained; r != nil {
		if !r.Used {
			f.retainWhy = r.Reason
		}
		f.dropped = len(r.Dropped)
	}
	return f
}

var offNames = map[string]string{"cameras": "cameras", "sparkplug": "Sparkplug", "opcua": "the OPC UA server",
	"server.historian": "the historian", "redundancy": "redundancy"}

// noRetained are the beginnings of naut's reasons for a unit that commits no
// retained values: there is nothing to tell then. A reason it words another
// way is shown.
var noRetained = []string{"it has no retain: section", "the project has no "}

// notes are the sentences for the card.
func (f facts) notes() []string {
	var out []string
	switch {
	case f.noScreens:
		out = append(out, strings.TrimSuffix("This unit's own screens are not shown at all, only the built-in dashboard: "+clip(f.screensWhy), ": "))
	default:
		var gone, part []string
		for _, p := range f.pages {
			s := clip(p.Page) + " (" + clip(p.Message) + ")"
			if p.Partly {
				part = append(part, s)
			} else {
				gone = append(gone, s)
			}
		}
		if len(gone) > 0 {
			out = append(out, "Pages not shown: "+some(gone, "; "))
		}
		if len(part) > 0 {
			out = append(out, "Pages that may show only in part: "+some(part, "; "))
		}
	}
	if f.offline {
		out = append(out, "No device is connected: inputs read their initial values, and on the plant the logic can fault until the device answers. I/O settings can't be opened.")
	}
	if len(f.off) > 0 {
		var names []string
		for _, k := range f.off {
			if n := cmp.Or(offNames[k], clip(k)); !slices.Contains(names, n) {
				names = append(names, n)
			}
		}
		out = append(out, "Switched off here: "+some(names, ", ")+".")
	}
	if f.retainWhy != "" && !slices.ContainsFunc(noRetained, func(p string) bool { return strings.HasPrefix(f.retainWhy, p) }) {
		out = append(out, "The committed retained values are not used: "+clip(f.retainWhy))
	}
	if f.dropped > 0 {
		out = append(out, fmt.Sprintf("Committed retained values not taken: %d.", f.dropped))
	}
	if !f.backstop {
		why := "naut didn't say that it is on"
		if f.backstopWhy != "" {
			why = clip(f.backstopWhy)
		}
		out = append(out, "naut's second barrier against the network is not on: "+why)
	}
	return out
}

func some(s []string, sep string) string {
	if len(s) <= maxList {
		return strings.Join(s, sep)
	}
	return strings.Join(s[:maxList], sep) + sep + fmt.Sprintf("and %d more", len(s)-maxList)
}

// clip bounds one of naut's texts and drops what could reorder or break it.
func clip(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == maxReason {
			b.WriteRune('…')
			break
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			r = ' '
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}
