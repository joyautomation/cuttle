package builder

import (
	"context"
	"path"
	"slices"
	"strings"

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
	name := plain(parts[0])
	if name == nothingMoves && len(parts) > 1 && f.NothingMoves == "" {
		if why := strings.TrimSpace(strings.Join(parts[1:], " | ")); why != "" {
			f.NothingMoves = cap(why, maxItem)
			return
		}
	}
	if len(parts) == 3 && slices.Contains(moveCases, name) && parts[2] != "" {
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

// movesIn is what Cuttle can tell of a change from base to commit: store.MovesOutput when
// it touches control in a unit that has an output before or after it, store.MovesUnsure when
// it touches control and no such unit has one, "" when it touches none.
func (b *Builder) movesIn(ctx context.Context, base, commit string, changed []string) (string, error) {
	units, all := map[string]bool{}, false
	for _, p := range changed {
		if strings.HasPrefix(p, ".cuttle/") || noControl(p) {
			continue
		}
		u := UnitOf(p)
		units[u] = true
		all = all || u == "" // it can matter to any unit
	}
	if len(units) == 0 {
		return "", nil
	}
	for _, c := range []string{base, commit} {
		outs, err := b.WS.Outputs(ctx, c)
		if err != nil {
			return "", err
		}
		if slices.ContainsFunc(outs, func(u string) bool { return all || units[u] }) {
			return store.MovesOutput, nil
		}
	}
	return store.MovesUnsure, nil
}

// movesOf is what a person gets to see of it: nil when the round's change touches no
// control, and for a round that no agent worked.
func movesOf(l *store.Round) *api.Moves {
	if l == nil || l.Moves == "" {
		return nil
	}
	f := l.Final
	if f == nil {
		f = &store.FinalMessage{}
	}
	m := &api.Moves{Lines: []store.MoveAnswer{}, Nothing: f.NothingMoves, Other: f.MovesOther}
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
