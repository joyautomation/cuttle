// Package report is how an instance that follows the builder tells it what it runs.
//
// The instance posts a small report with its token (Sender). The
// builder checks its form, keeps the last one and shows it beside what it signed (Book).
//
// A report is an instance's word. Nothing in Reef takes it as proof: no request changes its
// state by one, and the answer to it is a status code, on which the instance does nothing.
// Reports have no free text: what an instance says can come from code that an agent wrote.
package report

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/runnerapi"
)

const (
	// Prefix is where the instance API is, on the listener that runners use.
	Prefix = "/_reef/instance/v1/"
	// Path is the route that takes reports, and Pattern that for a net/http ServeMux.
	Path    = Prefix + "report"
	Pattern = "POST " + Path

	// Form is the version of the report that this package writes and reads. Fields can be
	// added to a form: a reader ignores those that it doesn't know.
	Form = 1
	// MaxBody is the most bytes of a report, and maxUnits the most units in one.
	MaxBody  = 64 << 10
	maxUnits = 256

	maxCount = 1 << 53 // what every JSON reader holds exactly

	// KnowsMoves is how far this Reef goes in moving a unit between instances, for Report.Moves. Each step that it learns
	// raises it, and a builder that moves units wants the newest from every instance.
	//	1: it obeys a go-ahead with moves. As the one that a unit leaves it stops the unit, as for any version without it, and
	//	   says nothing of that. As the one that gets it, it starts the unit without a check, and without its saved values.
	//	2: as 1, and each start is checked. The one that a unit left doesn't start it again, whatever version runs. The one
	//	   that gets it doesn't start it before each instance that had it has let go by the go-ahead.
	//	   Not checked is a controller that ended by itself and is started again within the same run of serve: the one that a
	//	   unit leaves stops it by the go-ahead (follow.release), and until then it runs there anyway. That is for an
	//	   instance that follows: a builder's own applies stop it as any unit that a version is without, with no release.
	//	3: as 2, and the one that a unit leaves stops it by the order alone, with a copy of what it saved last, and says in its
	//	   reports whether it has let go (Report.Leaves).
	KnowsMoves = 3
)

// The values of Report.State.
const (
	OK      = "ok"
	Refused = "refused" // it doesn't obey the newest go-ahead that it saw
	Waiting = "waiting" // it starts no unit before a person has done something
	Trouble = "trouble" // it can't get or apply anything newer now
)

// Report is what an instance says of itself.
type Report struct {
	V        int    `json:"v"`
	System   string `json:"system"`
	Instance string `json:"instance"`
	// Boot is new at each start of its reef serve, and Seq goes up with each report.
	Boot string `json:"boot"`
	Seq  uint64 `json:"seq"`
	// Sent is the instance's own clock: nothing rests on it.
	Sent time.Time `json:"sent"`
	Reef string    `json:"reef"`
	Naut string    `json:"naut,omitempty"`
	// Reads is the newest version of system.yaml that it can read. Absent: 1.
	Reads int `json:"reads,omitempty"`
	// Moves is its KnowsMoves. Absent: it obeys no go-ahead that has a move.
	Moves int    `json:"moves,omitempty"`
	Obeys Obeys  `json:"obeys"`
	State string `json:"state"`
	Units []Unit `json:"units"`
	// Held is there while a person holds units of it on what they ran before a version.
	Held *Held `json:"held,omitempty"`
	// HoldUnread: it can't read whether that is so, and runs nothing new.
	HoldUnread bool `json:"hold_unread,omitempty"`
	// Leaves are the units that the go-ahead in Obeys orders away from here, once they had their turn.
	Leaves []Leave `json:"leaves,omitempty"`
}

// Leave is how far one of them is. It has Claim or Why, never both.
type Leave struct {
	Unit  string `json:"unit"`
	Claim *Claim `json:"claim,omitempty"`
	Why   string `json:"why,omitempty"` // why there is none: a contract.NoClaim value, or one that a newer Reef has
}

// Claim is the instance's word that no controller of the unit runs on its machine, worked out for this one report.
type Claim struct {
	Values string    `json:"values"`          // as goahead.Move.Values
	At     time.Time `json:"at"`              // when they were saved
	Clean  bool      `json:"clean,omitempty"` // its controller ended by itself; else they can lack the last seconds
}

// Held is who went back, when, and from which version.
type Held struct {
	By   string    `json:"by"`
	At   time.Time `json:"at"`
	Left string    `json:"left"`
}

// maxBy is the longest name in Held, in bytes.
const maxBy = 200

// Obeys is the go-ahead that the instance obeys. The zero value is none.
type Obeys struct {
	Term   uint64 `json:"term"`
	Number uint64 `json:"number"`
	Hash   string `json:"hash,omitempty"`
}

// Unit is one unit on the instance.
type Unit struct {
	Unit    string `json:"unit"`
	Commit  string `json:"commit,omitempty"` // the version that it runs, "" when it is down
	Healthy bool   `json:"healthy"`
	Refused string `json:"refused,omitempty"` // the version that it didn't take
}

var (
	bootRE   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hashRE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitRE = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
	nameRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	whyRE    = regexp.MustCompile(`^[a-z][a-z-]{0,31}$`)
	systemRE = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
)

// errNewer is a report in a form that this Reef doesn't know.
var errNewer = errors.New("a newer form of report")

// read decodes one report. Unknown fields are let through and dropped.
func read(r io.Reader) (Report, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxBody+1))
	if err != nil {
		return Report{}, err
	}
	if len(b) > MaxBody {
		return Report{}, runnerapi.ErrBodyTooLarge
	}
	var form struct {
		V int `json:"v"`
	}
	if err := json.Unmarshal(b, &form); err != nil {
		return Report{}, errors.New("it isn't a report")
	}
	if form.V > Form {
		return Report{}, errNewer
	}
	var p Report
	if err := json.Unmarshal(b, &p); err != nil {
		return Report{}, errors.New("it isn't a report")
	}
	return p, p.check()
}

// check says what is wrong with p's form. No error quotes p.
func (p Report) check() error {
	bad := func(what string) error { return fmt.Errorf("bad %s", what) }
	switch {
	case p.V != Form:
		return bad("v")
	case !systemRE.MatchString(p.System):
		return bad("system")
	case !nameRE.MatchString(p.Instance):
		return bad("instance")
	case !bootRE.MatchString(p.Boot):
		return bad("boot")
	case p.Seq < 1 || p.Seq > maxCount:
		return bad("seq")
	case !runnerapi.ValidVersion(p.Reef):
		return bad("reef")
	case p.Naut != "" && !runnerapi.ValidVersion(p.Naut):
		return bad("naut")
	case p.State != OK && p.State != Refused && p.State != Waiting && p.State != Trouble:
		return bad("state")
	case p.Reads < 0 || p.Reads > 1<<20:
		return bad("reads")
	case p.Moves < 0 || p.Moves > 1<<20:
		return bad("moves")
	case len(p.Units) > maxUnits:
		return bad("units: too many")
	}
	if o := p.Obeys; o != (Obeys{}) && (o.Term < 1 || o.Term > maxCount || o.Number < 1 || o.Number > maxCount || !hashRE.MatchString(o.Hash)) {
		return bad("obeys")
	}
	if h := p.Held; h != nil && (h.By == "" || len(h.By) > maxBy || h.At.IsZero() || !commitRE.MatchString(h.Left)) {
		return bad("held")
	}
	seen := map[string]bool{}
	for _, u := range p.Units {
		if !nameRE.MatchString(u.Unit) || seen[u.Unit] || u.Commit != "" && !commitRE.MatchString(u.Commit) ||
			u.Refused != "" && !commitRE.MatchString(u.Refused) || u.Commit == "" && u.Healthy {
			return bad("unit")
		}
		seen[u.Unit] = true
	}
	if len(p.Leaves) > maxUnits || len(p.Leaves) > 0 && p.Obeys == (Obeys{}) {
		return bad("leaves")
	}
	leaves := map[string]bool{}
	for _, l := range p.Leaves {
		c := l.Claim
		if !nameRE.MatchString(l.Unit) || leaves[l.Unit] || (c == nil) == (l.Why == "") || l.Why != "" && !whyRE.MatchString(l.Why) ||
			c != nil && (c.At.IsZero() || c.Values != goahead.NoValues && !hashRE.MatchString(c.Values)) {
			return bad("leaves")
		}
		leaves[l.Unit] = true
	}
	return nil
}
