package builder

import (
	"context"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// What a change has to say about anything that moves. The agent answers a fixed list of
// cases in its final message. Cuttle looks only at whether each is answered: whether an
// answer is right it doesn't know, and never says.

// moveCases are the cases, in the order of the card, by the names that the brief gives them.
var moveCases = []string{store.MoveSignalLost, store.MovePowerBack, store.MoveLimitByHand, store.MoveMoreDemand, store.MoveTwoAtOnce}

// nothingMoves is the line of an agent that says that the list has no place here.
const nothingMoves = "nothing moves"

// nothingLine takes that line as agents write it: a mark after the words, and then the
// reason, or no reason. Other words after them ("nothing moves except the valve") may say
// the opposite, so such a line is not it.
var nothingLine = regexp.MustCompile("(?is)^[*_`\\s]*nothing\\s+moves[*_`]*(?:\\s*$|\\s*[|:.–—]+(.*)|\\s+-+(.*))$")

// hasWords says that an agent's text says something: a letter or a digit that can be seen,
// and it isn't the brief's own <...>, left as it was.
func hasWords(s string) bool {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">") {
		return false
	}
	return strings.ContainsFunc(s, func(r rune) bool {
		switch r {
		case '\u115f', '\u1160', '\u3164', '\uffa0': // letters to Unicode, and blank
			return false
		}
		return unicode.IsLetter(r) || unicode.IsNumber(r)
	})
}

// parseMove reads one line of the agent's list into f. A line that isn't in the shape is
// kept as it is, and answers nothing.
func parseMove(f *store.FinalMessage, item string) {
	if item == "" {
		return
	}
	if len(f.Moves)+len(f.MovesOther) >= maxQuestions {
		return
	}
	plain := func(s string) string { return strings.ToLower(strings.Trim(strings.TrimSpace(s), "*`_ ")) }
	parts := strings.SplitN(item, "|", 3)
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if m := nothingLine.FindStringSubmatch(item); m != nil && f.NothingMoves == "" {
		why := strings.Trim(m[1]+m[2], "*`_ \t-|:–—")
		if f.NothingNoWhy = !hasWords(why); !f.NothingNoWhy {
			f.NothingMoves = cap(why, maxItem)
		}
		return
	}
	name := plain(parts[0])
	if len(parts) == 3 && slices.Contains(moveCases, name) && hasWords(parts[2]) {
		switch how := plain(parts[1]); how {
		case store.MoveAsked, store.MoveSaid, store.MoveAssumed:
			f.Moves = append(f.Moves, store.MoveAnswer{Case: name, How: how, Answer: cap(parts[2], maxItem)})
			return
		}
	}
	f.MovesOther = append(f.MovesOther, cap(item, maxItem))
}

// screenExts are the files that make up a unit's own screen app.
var screenExts = map[string]bool{".svelte": true, ".ts": true, ".js": true, ".mjs": true, ".css": true, ".html": true}

// noControl says that a changed file is known to hold nothing that controls: a screen, a
// test, a requirement or a text. Any other counts as control, also one that nobody knows.
func noControl(p string) bool {
	p = path.Clean(p)
	if p == system.LabelsFile { // which runner takes a request
		return true
	}
	low := strings.ToLower(p)
	ext := path.Ext(low)
	if ext == ".md" || binaryExts[ext] && ext != ".wasm" {
		return true
	}
	u := UnitOf(p)
	if u == "" {
		return false
	}
	in := strings.TrimPrefix(low, "units/"+u+"/")
	return strings.HasSuffix(in, ".mimic.json") || strings.HasSuffix(in, ".scene.json") || in == "requirements.yaml" || IsSuite(p) ||
		strings.HasPrefix(in, "hmi/") && screenExts[ext]
}

// Declared is what the units' manifests say at a commit about what they drive.
type Declared struct {
	Outputs  []string // the units that declare an output
	TagFiles []string // the files that a manifest names under tag-files: control, whatever their name
	Unclear  []string // the units with a manifest or such a file that can't be read
}

// movesIn is what Cuttle can tell of a change from base to commit: store.MovesOutput when
// it touches control in a unit that has an output before or after it, store.MovesUnsure when
// it touches control and no such unit has one, "" when it touches none. In a unit with a
// manifest or a tag file that can't be read, any file can be control.
func (b *Builder) movesIn(ctx context.Context, base, commit string, changed []string) (string, error) {
	if len(changed) == 0 {
		return "", nil
	}
	var d Declared
	for _, c := range []string{base, commit} {
		x, err := b.WS.Declared(ctx, c)
		if err != nil {
			return "", err
		}
		d.Outputs, d.TagFiles, d.Unclear = append(d.Outputs, x.Outputs...), append(d.TagFiles, x.TagFiles...), append(d.Unclear, x.Unclear...)
	}
	units, all := map[string]bool{}, false
	for _, p := range changed {
		u := UnitOf(p)
		if strings.HasPrefix(p, ".cuttle/") || noControl(p) && !slices.Contains(d.TagFiles, path.Clean(p)) && !slices.Contains(d.Unclear, u) {
			continue
		}
		units[u] = true
		all = all || u == "" // it can matter to any unit
	}
	if len(units) == 0 {
		return "", nil
	}
	if slices.ContainsFunc(d.Outputs, func(u string) bool { return all || units[u] }) {
		return store.MovesOutput, nil
	}
	return store.MovesUnsure, nil
}

// workedRound is the round whose work the latest one carries: that itself, or, after a clean
// rebase, which is Cuttle's own, the round that was rebased. Nil: there is none.
func workedRound(r store.Request) *store.Round {
	for i := len(r.Rounds) - 1; i >= 0; i-- {
		if x := &r.Rounds[i]; x.Kind != store.RoundRebase || x.Agent != CuttleAgent {
			return x
		}
	}
	return nil
}

// movesOf is what a person gets to see of it: nil when the latest round's change touches no
// control, and for a revert. After a clean rebase it is what the agent said of the change
// before it, against the change as it is now. Any later round of an agent answers anew.
func movesOf(r store.Request) *api.Moves {
	l, by := r.Latest(), workedRound(r)
	if l == nil || l.Moves == "" || by == nil {
		return nil
	}
	f := by.Final
	if f == nil {
		f = &store.FinalMessage{}
	}
	m := &api.Moves{Lines: []store.MoveAnswer{}, Nothing: f.NothingMoves, NoReason: f.NothingNoWhy, Other: f.MovesOther}
	if l.Moves != store.MovesOutput && len(f.Moves) == 0 {
		m.Unknown = true
		return m
	}
	for _, c := range moveCases {
		n := len(m.Lines)
		for _, a := range f.Moves { // two machines can have a line each
			if a.Case == c {
				m.Lines = append(m.Lines, a)
			}
		}
		if len(m.Lines) == n {
			m.Lines = append(m.Lines, store.MoveAnswer{Case: c})
		}
	}
	return m
}
