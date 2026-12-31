package builder

import (
	"fmt"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"github.com/joyautomation/cuttle/internal/store"
)

// What a person's own agent files, answers and comments on. It acts as its person: By is theirs, and every rule that compares
// people (ownerOnly) reads By alone. Via, the token's name, says an agent
// did it, on the card, in the record and in the commit.

var (
	// says are who may put words on a request: its answers and comments.
	says = []authz.Kind{authz.Front, authz.Agent}
	// onCard and decides are who may decide one: a person on the front page,
	// never an agent. Approve and Reject check onCard themselves, and give
	// act decides: two lists, so a test can open one wall and see that the
	// other holds.
	onCard  = []authz.Kind{authz.Front}
	decides = []authz.Kind{authz.Front}
)

// MaxAgentRounds is how many rounds in a row agents may start on one
// request. Then a person must answer or comment by hand: a question is there
// to get a person's judgement, and two agents mustn't talk to each other for
// good.
const MaxAgentRounds = 3

// startsRound counts the round c starts on r by filing, answering or
// commenting. It runs inside the create or the transition, so two calls at
// once can't both take the last one.
func startsRound(c api.Caller, r *store.Request) error {
	if c.From != authz.Agent {
		r.AgentRounds = 0
		return nil
	}
	if r.AgentRounds >= MaxAgentRounds {
		return &api.Error{Code: api.CodeWrongState, Message: fmt.Sprintf(
			"agents started the last %d rounds of this request: a person must answer or comment next, on its card", r.AgentRounds)}
	}
	r.AgentRounds++
	return nil
}

// said is the text c puts on a request, cleaned. A person's is cut at max. An
// agent's is refused instead where it is
//   - over max: an agent doesn't see the card, so it wouldn't know that its
//     last words are missing;
//   - key-shaped: an agent reads untrusted text and often sits next to
//     secrets, its person hasn't seen what it sends, and the record keeps it
//     in git for good. One split by a line break or a space counts too
//     (holdsKey). The error doesn't repeat it.
//
// An agent's text also loses every character that shows nothing (visible): the
// runner's agent would read what the card can't show. Its blank lines in a row
// become one, so that its last line can't stand screens below the others.
//
// An instance's text is that box's word, so all of this holds for it but the rule on keys: a
// person at its page is told of a key as one at the front is, on the card.
func said(c api.Caller, text string, max int) (string, error) {
	if c.From != authz.Agent && c.From != authz.Follower {
		return cleanText(text, max, true), nil
	}
	if n := utf8.RuneCountInString(text); n > max {
		return "", verr(fmt.Sprintf("the text has %d characters, and at most %d are taken", n, max))
	}
	text = blankLines.ReplaceAllString(cleanText(visible(text), max, true), "\n\n")
	if c.From == authz.Agent && holdsKey(text) {
		return "", verr("the text holds something shaped like a key or token, so none of it was taken: it would stay in the repo for good. Say where the key is kept, not what it is")
	}
	return text, nil
}

// blankLines are two or more blank lines in a row. One that holds only space is
// blank too; U+2800 is a Braille cell with no dots.
var blankLines = regexp.MustCompile(`\n(?:[\t\p{Z}\x{2800}]*\n){2,}`)

// refileTime is how long an agent's or an instance's request stands in for the same one filed
// again: a client that gave up on a call often repeats it, though the first
// was filed.
const refileTime = 10 * time.Minute

// filedAlready is the open request that f filed in the last refileTime with
// r's text, unit and Personal, and for an instance its page, element and files (st) too, nil if none. One from a moment the clock hasn't
// reached (it was set back) counts as filed just now. The caller holds createMu.
func (s *Service) filedAlready(f filer, r store.Request, st *staged) (*store.Request, error) {
	x, err := s.index(f)
	if err != nil {
		return nil, err
	}
	for _, id := range x.open {
		was, err := s.Store.Get(id)
		if err != nil {
			return nil, err
		}
		if was.State.Terminal() || was.Text != r.Text || was.Where.Unit != r.Where.Unit || was.Personal != r.Personal || s.Now().Sub(was.CreatedAt) >= refileTime {
			continue
		}
		if f.instance != "" {
			if was.Where.Page != r.Where.Page || was.Where.Element != r.Where.Element || was.Where.File != r.Where.File {
				continue
			}
			if same, err := s.sameFiles(was, st); err != nil || !same {
				if err != nil {
					return nil, err
				}
				continue
			}
		}
		return &was, nil
	}
	return nil, nil
}

// running says whether unit runs now, by its exact name.
func (s *Service) running(unit string) bool {
	if s.Running == nil {
		return false
	}
	return s.Running()[unit] != ""
}

// byVia is who did something: "admin", or "admin, via agent (laptop)".
func byVia(by, via string) string {
	if via == "" {
		return by
	}
	return fmt.Sprintf("%s, via agent (%s)", by, via)
}

// withVia adds a Cuttle-Via-Agent trailer for each kind of act and token:
// "filed laptop", "answered laptop". The order is the request's own, since
// Land builds the message again and wants the same one. A token's name is
// checked where it was made, and again here, where it becomes commit text.
func withVia(t [][2]string, r store.Request) ([][2]string, error) {
	var acts []string
	add := func(act, via string) error {
		if via == "" || slices.Contains(acts, act+" "+via) {
			return nil
		}
		if !runnertoken.ValidName(via) {
			return fmt.Errorf("builder: %s: %s via a token with a bad name", r.ID, act)
		}
		acts = append(acts, act+" "+via)
		return nil
	}
	if err := add("filed", r.Via); err != nil {
		return nil, err
	}
	for _, a := range r.Answers {
		if err := add("answered", a.Via); err != nil {
			return nil, err
		}
	}
	for _, c := range r.Comments {
		if err := add("commented", c.Via); err != nil {
			return nil, err
		}
	}
	for _, a := range acts {
		t = append(t, [2]string{"Cuttle-Via-Agent", a})
	}
	return t, nil
}
