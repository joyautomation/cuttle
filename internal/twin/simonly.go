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

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/sandbox"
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
	unknownFlag  = "flag provided but not defined"

	maxLine   = 4096 // of naut's output, the rest of a line is dropped
	maxReason = 200  // runes of one of naut's texts on the card
	maxList   = 3    // pages or parts named before "and N more"
	maxOff    = 100  // different parts kept that are off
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
	off         []string // other parts that are off, maxOff of them
	offMore     int      // and how many more
	retainWhy   string   // why the project's retained values were not used
	dropped     int
	tokens      []string // names of service tokens that are off, maxOff of them
	tokensMore  int      // and how many more
	signIn      bool     // a request without a sign-in gets 401
}

// said reads naut's output as it comes. It keeps what the card may need and
// never blocks the writer. All of it is untrusted text.
type said struct {
	mu     sync.Mutex
	line   []byte
	f      facts // from the lines, for a unit whose /api/state needs a sign-in
	tail   []string
	up     bool     // its banner has come: what follows it says while it runs
	ran    []string // the last of that
	died   string   // Go's own line of a crash after the start, the first: the trace after it says less
	helper []string // the last lines of Cuttle's sandbox helper: for the log, never naut's words
	flag   string   // the line of a naut that doesn't know one of simArgs
	inHMI  int      // 1 the next indented line says why there are no screens, 2 in the list of pages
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

// helperLine starts what Cuttle's sandbox helper prints into naut's output.
const helperLine = sandbox.HelperName + ": "

// nauts is l without what the helper said, which is at its end when naut had not
// ended its own line. false: nothing of it is naut's.
func nauts(l string) (string, bool) {
	i := strings.Index(l, helperLine)
	if i < 0 {
		return l, true
	}
	return l[:i], i > 0
}

func (s *said) read(l string) {
	if i := strings.Index(l, helperLine); i >= 0 {
		s.helper = keepLast(s.helper, clip(l[i:]))
	}
	l, ok := nauts(l)
	if !ok {
		return
	}
	// naut says this first, and its usage after: it would leave the tail.
	if s.flag == "" && strings.HasPrefix(l, unknownFlag) {
		s.flag = clip(l)
	}
	s.tail = keepLast(s.tail, clip(l))
	if s.up {
		s.ran = keepLast(s.ran, clip(l))
	}
	if s.up && s.died == "" && (strings.HasPrefix(l, "panic: ") || strings.HasPrefix(l, "fatal error: ")) {
		s.died = clip(l)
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
	case strings.HasPrefix(l, tokenOff):
		s.f.addToken(l)
	case strings.HasPrefix(l, "sim-only: ") && strings.HasSuffix(l, " has no effect"):
		s.addOff(strings.TrimSuffix(strings.TrimPrefix(l, "sim-only: "), " has no effect"))
	default:
		s.readBanner(l)
	}
}

// tokenOff starts naut's line for a service token whose secret it was not
// given: "<tokenOff><name> has no effect: NAUTILUS_TOKEN_<NAME> is not set".
const tokenOff = "sim-only: auth.service-tokens."

// addToken keeps the token's name from l, and nothing else of the line.
func (f *facts) addToken(l string) {
	name, _, ok := strings.Cut(strings.TrimPrefix(l, tokenOff), " has no effect: NAUTILUS_TOKEN_")
	// naut allows letters, digits and '_' in a name.
	other := func(r rune) bool { return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }
	switch {
	case !ok || name == "" || strings.ContainsFunc(name, other) || slices.Contains(f.tokens, clip(name)):
	case len(f.tokens) < maxOff:
		f.tokens = append(f.tokens, clip(name))
	default:
		f.tokensMore++
	}
}

// readBanner reads naut's last line of the start: the project's name, quoted, and
// then parts divided by " — ". naut quotes what the change chose, the name and
// later texts too, so only a " — " outside quotes divides, and only a part that
// begins with the backstop's words says that it is off.
func (s *said) readBanner(l string) {
	rest, ok := strings.CutPrefix(l, bannerStart)
	if !ok {
		return
	}
	name, err := strconv.QuotedPrefix(rest)
	var parts []string
	ok = err == nil
	if ok {
		parts, ok = bannerParts(rest[len(name):])
	}
	if !ok {
		// Cut inside quotes, or worded another way: not "on".
		if strings.Contains(rest, " sim-only: ") {
			s.f.backstop = false
			s.isUp()
		}
		return
	}
	if !slices.ContainsFunc(parts, func(p string) bool { return strings.HasPrefix(p, "sim-only: ") }) {
		return
	}
	off := false
	for _, p := range parts {
		if why, ok := strings.CutPrefix(p, "kernel backstop: "); ok {
			off = true
			s.f.backstopWhy = clip(strings.TrimPrefix(why, "off, ")) // "<state>, <reason>"
		}
	}
	// Missing is not "on": only a whole banner that doesn't say otherwise.
	s.f.backstop = !off && len(l) < maxLine && strings.HasSuffix(l, "Ctrl+C to stop")
	s.isUp()
}

func (s *said) isUp() {
	s.up = true
	s.once.Do(func() { close(s.banner) })
}

// keepLast is the last three of lines and l.
func keepLast(lines []string, l string) []string {
	if lines = append(lines, l); len(lines) > 3 {
		lines = lines[1:]
	}
	return lines
}

// ending is what naut said as it ended, having run: its crash, or else the last
// that it printed after its start, and "" when that is nothing.
func (s *said) ending() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.died != "" {
		return s.died
	}
	t := s.ran
	if l, ok := nauts(string(s.line)); ok && s.up && l != "" {
		t = append(slices.Clone(t), clip(l))
	}
	return clip(strings.Join(t, " / "))
}

// bannerParts splits s at every " — " that is not inside quotes. false: a quote
// doesn't close.
func bannerParts(s string) ([]string, bool) {
	var parts []string
	from := 0
	for i := 0; i < len(s); {
		switch {
		case s[i] == '"':
			q, err := strconv.QuotedPrefix(s[i:])
			if err != nil {
				return nil, false
			}
			i += len(q)
		case strings.HasPrefix(s[i:], " — "):
			parts = append(parts, s[from:i])
			i += len(" — ")
			from = i
		default:
			i++
		}
	}
	return append(parts, s[from:]), true
}

func (s *said) addOff(key string) {
	if !plumbing(key) {
		s.f.addOff(key)
	}
}

// addOff keeps maxOff different parts and counts the rest: the change says how
// many there are.
func (f *facts) addOff(key string) {
	switch {
	case slices.Contains(f.off, key):
	case len(f.off) < maxOff:
		f.off = append(f.off, key)
	default:
		f.offMore++
	}
}

func (s *said) facts() facts {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.f
	f.pages, f.off, f.tokens = slices.Clone(f.pages), slices.Clone(f.off), slices.Clone(f.tokens)
	return f
}

// unknown is the line naming the flag that naut doesn't know, "" when none.
func (s *said) unknown() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flag
}

func (s *said) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tail
	if l, ok := nauts(string(s.line)); ok && l != "" {
		t = append(slices.Clone(t), clip(l))
	}
	return clip(strings.Join(t, " / "))
}

// helperSaid is what Cuttle's sandbox helper last printed, "" when nothing.
func (s *said) helperSaid() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.helper, " / ")
}

// plumbing is what sim-only replaces in nearly every unit and nobody looks
// for in a twin. Anything else that is replaced is named.
func plumbing(key string) bool {
	return key == "server.addr" || strings.HasPrefix(key, "tasks[") && strings.HasSuffix(key, ".priority")
}

// started waits until naut answers on sock and says that it runs sim-only,
// and returns what differs. no, when not nil, is why the twin must not be
// used.
func (m *Manager) started(ctx context.Context, sock string, out *said, exited <-chan struct{}) (f facts, no *contract.TwinRefused) {
	limit := cmp.Or(m.startLimit, defaultStart)
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}
	c := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	refuse := func(why, naut string) (facts, *contract.TwinRefused) {
		return f, &contract.TwinRefused{Why: why, Naut: naut}
	}
	ended := func() (facts, *contract.TwinRefused) {
		if flag := out.unknown(); flag != "" {
			return refuse("naut ended before it answered: it doesn't know a flag that a twin needs. "+needsNaut+".", flag)
		}
		return refuse("naut ended before it answered.", out.last())
	}
	over := func() (facts, *contract.TwinRefused) {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return refuse(fmt.Sprintf("naut took longer than %v to start.", limit), out.last())
		}
		return refuse("the start was stopped.", "")
	}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/state", innerPort), nil)
		if err != nil {
			return refuse(err.Error(), "")
		}
		resp, err := c.Do(req)
		if err == nil {
			defer resp.Body.Close()
			if resp.Header.Get(simHeader) != "1" {
				return refuse("naut answered without saying that it runs sim-only. "+needsNaut+".", "")
			}
			var st *simState
			if resp.StatusCode == http.StatusOK {
				st = readSimState(resp.Body)
			}
			// The banner comes a moment after the first answer, and all that
			// naut printed of the start is before it: without a block to read
			// (a sign-in is needed) that is all there is, and a token that is
			// off is in no block.
			select {
			case <-out.banner:
			case <-exited:
				if st == nil {
					return ended()
				}
				// It answered: watchEnd tells the end.
			case <-time.After(cmp.Or(m.bannerWait, 5*time.Second)):
			case <-ctx.Done():
				return over()
			}
			said := out.facts()
			if st != nil {
				f = st.facts()
				f.tokens, f.tokensMore = said.tokens, said.tokensMore
				return f, nil
			}
			said.signIn = resp.StatusCode == http.StatusUnauthorized
			return said, nil
		}
		select {
		case <-exited:
			return ended()
		case <-ctx.Done():
			return over()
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
			f.addOff("channel " + strconv.Quote(r.Name))
		case r.Action == "state-dir": // kept where Cuttle says: nothing is off
		case !plumbing(r.Key):
			f.addOff(r.Key)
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

// notes are what the card says: Cuttle's words, and naut's apart from them.
func (f facts) notes() []contract.TwinNote {
	var out []contract.TwinNote
	note := func(text, naut string) { out = append(out, contract.TwinNote{Text: text, Naut: naut}) }
	switch {
	case f.noScreens:
		note("This unit's own screens are not shown at all, only the built-in dashboard.", clip(f.screensWhy))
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
			note("Pages not shown"+more(len(gone)-maxList)+".", some(gone, "; "))
		}
		if len(part) > 0 {
			note("Pages that may show only in part"+more(len(part)-maxList)+".", some(part, "; "))
		}
	}
	if f.offline {
		note("No device is connected: inputs that nothing in the program writes read their initial values, and on the plant the logic can fault until the device answers. I/O settings can't be opened.", "")
	}
	if len(f.off) > 0 {
		var names []string
		for _, k := range f.off {
			names = append(names, cmp.Or(offNames[k], clip(k)))
		}
		note("Switched off here"+more(len(names)+f.offMore-maxList)+".", some(names, ", "))
	}
	if len(f.tokens) > 0 {
		text := "The unit's service tokens are off in this twin" + more(len(f.tokens)+f.tokensMore-maxList) + ": none can be used to sign in."
		if f.signIn {
			text += " Requests without a sign-in get 401."
		}
		note(text, some(f.tokens, ", "))
	}
	if f.retainWhy != "" && !slices.ContainsFunc(noRetained, func(p string) bool { return strings.HasPrefix(f.retainWhy, p) }) {
		note("The committed retained values are not used.", clip(f.retainWhy))
	}
	if f.dropped > 0 {
		note(fmt.Sprintf("Committed retained values not taken: %d.", f.dropped), "")
	}
	if !f.backstop {
		if f.backstopWhy == "" {
			note("naut's second barrier against the network is not on: naut didn't say that it is on.", "")
		} else {
			note("naut's second barrier against the network is not on.", clip(f.backstopWhy))
		}
	}
	return out
}

// more says how many of a list are not named.
func more(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" (%d more than are named here)", n)
}

// some is the first maxList of s.
func some(s []string, sep string) string {
	return strings.Join(s[:min(len(s), maxList)], sep)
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
