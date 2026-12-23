package builder

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"sync"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// Runner labels: the admin labels each
// runner's token, and runner-labels.yaml on main says which labels each
// kind of round needs. A label only ever narrows what the owner and scope rules allow
// (mayTake).

// labelMap is runner-labels.yaml at one commit. The zero value needs
// nothing, as when there is no file. bad is why the file can't be read as
// a map, one clean line; then no round may be taken.
type labelMap struct {
	needs system.Needs
	bad   string
	none  bool // there is no file
}

// maxBadMap caps the reason shown for a bad map.
const maxBadMap = 300

// labelsAt reads the map at commit. An error is git's, never the file's: a
// bad file is a labelMap that says so.
func (b *Builder) labelsAt(ctx context.Context, commit string) (labelMap, error) {
	data, err := b.WS.File(ctx, commit, system.LabelsFile, system.MaxLabelsFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return labelMap{none: true}, nil
	case errors.Is(err, ErrNotFile):
		return labelMap{bad: ErrNotFile.Error()}, nil
	case err != nil:
		return labelMap{}, err
	}
	needs, err := system.ParseLabels(data)
	if err != nil {
		why := strings.TrimPrefix(err.Error(), system.LabelsFile+": ")
		return labelMap{bad: cleanText(strings.ReplaceAll(why, "\n", " "), maxBadMap, false)}, nil
	}
	return labelMap{needs: needs}, nil
}

// mapCache keeps the map of the last commit it was read at: a commit's
// file never changes, and the loop and every card ask for main's.
type mapCache struct {
	mu     sync.Mutex
	commit string
	m      labelMap
}

// labelsAtHead is the map on main now, never a request's branch or base:
// a round's own edit counts only once a person has approved it.
func (b *Builder) labelsAtHead(ctx context.Context) (labelMap, error) {
	head, err := b.WS.Head(ctx)
	if err != nil {
		return labelMap{}, err
	}
	return b.labelsOn(ctx, head)
}

// labelsOn is labelsAt through the cache.
func (b *Builder) labelsOn(ctx context.Context, commit string) (labelMap, error) {
	b.maps.mu.Lock()
	defer b.maps.mu.Unlock()
	if b.maps.commit == commit && commit != "" {
		return b.maps.m, nil
	}
	m, err := b.labelsAt(ctx, commit)
	if err != nil {
		return labelMap{}, err
	}
	if m.bad != "" && m.bad != b.maps.m.bad && b.Logf != nil {
		b.Logf("builder: %s on main (%s) is broken, so no round is leased until it is fixed: %s", system.LabelsFile, commit, m.bad)
	}
	b.maps.commit, b.maps.m = commit, m
	return m, nil
}

// need is the labels r's next round needs.
func (m labelMap) need(r store.Request) []string { return m.needs.For(string(needKind(r))) }

// needKind is the map's key for r's next round: its kind, but a gate or
// restart round's is that of the round it continues or repeats. Else a
// first round cut on a labelled runner could be redone by one without the
// label.
func needKind(r store.Request) store.RoundKind {
	inherits := func(k store.RoundKind) bool { return k == store.RoundGate || k == store.RoundRestart }
	k := r.NextRound
	for i := len(r.Rounds) - 1; i >= 0 && inherits(k); i-- {
		k = r.Rounds[i].Kind
	}
	if k == "" || inherits(k) {
		return store.RoundFirst
	}
	return k
}

// lacks is the labels of need that have doesn't hold.
func lacks(have, need []string) []string {
	var out []string
	for _, l := range need {
		if !slices.Contains(have, l) {
			out = append(out, l)
		}
	}
	return out
}

// current is c as its token record has it now, and whether the token is
// still good: the labels are the admin's to change while a take waits. A
// broken token file vouches for no label.
func (b *Builder) current(c runnerapi.Caller) (runnerapi.Caller, bool) {
	if b.Tokens == nil {
		return c, true
	}
	c.Labels = nil
	if b.Tokens.Check() != nil {
		return c, true
	}
	if !b.Tokens.Live(c.TokenID) {
		return c, false
	}
	for _, x := range b.Tokens.Callers() {
		if x.TokenID == c.TokenID {
			c.Labels = x.Labels
		}
	}
	return c, true
}

// needsFlag is the red flag for a change to the map, from the commit the
// request starts on to its own, saying what rounds needed and will need.
// nil when the map didn't change. A request may change the map, as it may
// system.yaml: the person who approves it must see what it drops, above
// all when it deletes the file.
func (b *Builder) needsFlag(ctx context.Context, from, to string, changed []string) (*store.Flag, error) {
	if !slices.Contains(changed, system.LabelsFile) {
		return nil, nil
	}
	var say [2]string
	for i, commit := range []string{from, to} {
		m, err := b.labelsAt(ctx, commit)
		switch {
		case err != nil:
			return nil, err
		case m.bad != "":
			// A file that doesn't parse is the agent's text: it is never
			// quoted here. The gate fails it, and says why.
			say[i] = "unreadable (the file is broken)"
		case m.none && i == 0:
			say[i] = "none (there was no file)"
		case m.none:
			say[i] = "none (the file is deleted, so every need is dropped)"
		default:
			say[i] = m.needs.String()
		}
	}
	return &store.Flag{Kind: store.FlagProtected, Severity: store.Red, Paths: []string{system.LabelsFile},
		Detail: fmt.Sprintf("%s changed: which labels a runner needs. Old needs: %s. New needs: %s", system.LabelsFile, say[0], say[1])}, nil
}

// waitView is what decides why a queued request waits, read once for a
// card or a whole list.
type waitView struct {
	ok      bool // false: no token registry to ask (tests), so nothing to say
	broken  bool // the token file can't be read, so who has a runner is unknown
	m       labelMap
	tokens  []runnerapi.Caller
	runners map[string]runnerState // connected ones: token id →
}

// waitView reads the map on main, the live tokens, and the runners heard
// from in the last minute.
func (b *Builder) waitView(ctx context.Context) (waitView, error) {
	b.init()
	if b.Tokens == nil {
		return waitView{}, nil
	}
	m, err := b.labelsAtHead(ctx)
	if err != nil {
		return waitView{}, err
	}
	broken := b.Tokens.Check() != nil // it leaves no tokens: no runner can take anything
	v := waitView{ok: true, broken: broken, m: m, tokens: b.Tokens.Callers(), runners: map[string]runnerState{}}
	now := b.Now()
	b.l.mu.Lock()
	defer b.l.mu.Unlock()
	for id, s := range b.l.runners {
		if now.Sub(s.seen) < b.Times.TTL {
			v.runners[id] = *s
		}
	}
	return v, nil
}

// waiting says why r, for viewer, is queued with no runner to take it,
// or nil: it isn't queued, no runner runs
// it, or a runner that may take it is connected, and it only waits its
// turn. It asks mayTake, so it can't disagree with the match.
func (b *Builder) waiting(v waitView, r store.Request, viewer string) *api.Waiting {
	if !v.ok || r.State != store.Queued || !needsAgent(r) {
		return nil
	}
	need := v.m.need(r)
	w := &api.Waiting{Needs: need, Owner: r.PickedBy}
	if r.Personal {
		w.Owner = r.By
	}
	say := func(why, format string, a ...any) *api.Waiting {
		w.Why, w.Text = why, fmt.Sprintf(format, a...)
		return w
	}
	if v.m.bad != "" {
		return say(api.WaitLabelsFile, "%s on main is broken: %s", system.LabelsFile, v.m.bad)
	}
	// The tokens the owner and scope rules allow, then those that have the labels too. A
	// token is asked as if its runner were up to date; one that isn't is
	// blocked, below.
	var allowed, able []runnerapi.Caller
	for _, c := range v.tokens {
		if mayWork(c, runnerapi.LeaseVersion, r) != nil {
			continue
		}
		allowed = append(allowed, c)
		if mayTake(c, runnerapi.LeaseVersion, r, v.m) == nil {
			able = append(able, c)
		}
	}
	if len(allowed) > 0 && len(able) == 0 {
		for _, l := range need {
			if !slices.ContainsFunc(allowed, func(c runnerapi.Caller) bool { return slices.Contains(c.Labels, l) }) {
				w.Missing = append(w.Missing, l)
			}
		}
		switch len(w.Missing) {
		case 0: // each label is on some runner, all of them on none
			return say(api.WaitLabels, "no runner that may take it has all of the labels %s", strings.Join(need, ", "))
		case 1:
			return say(api.WaitLabels, "no runner that may take it has the label %s", w.Missing[0])
		}
		return say(api.WaitLabels, "no runner that may take it has any of the labels %s", strings.Join(w.Missing, ", "))
	}
	var blocked, lacking []string
	missing := need // of them, the ones no connected runner has
	for _, c := range allowed {
		s, ok := v.runners[c.TokenID]
		if !ok {
			continue
		}
		missing = lacks(c.Labels, missing)
		if no := lacks(c.Labels, need); len(no) > 0 {
			lacking = append(lacking, c.Name+" lacks "+strings.Join(no, ", "))
			continue
		}
		why := s.blocked
		// A runner only heard from by heartbeat since serve started has
		// not said what it reads.
		if why == "" && !s.polled.IsZero() && mayTake(c, s.leases, r, v.m) != nil {
			why = "update it: it can't work a picked-up request"
		}
		if why == "" {
			return nil // it is in the queue
		}
		blocked = append(blocked, c.Name+": "+why)
	}
	switch {
	case len(blocked) > 0:
		return say(api.WaitBlocked, "waiting for a runner (%s)", strings.Join(append(blocked, lacking...), "; "))
	case len(lacking) > 0:
		// The runners with the labels are off, and one that is on isn't
		// taking it: say why.
		w.Missing = missing
		label := "label"
		if len(need) > 1 {
			label = "labels"
		}
		return say(api.WaitLabels, "waiting for a runner with the %s %s (%s)", label, strings.Join(need, ", "), strings.Join(lacking, "; "))
	case w.Owner != "":
		whose, who := w.Owner+"'s", w.Owner+" has"
		if w.Owner == viewer {
			whose, who = "your", "you have"
		}
		// A personal request is filed, and a shared one picked up, whether
		// or not that person has a runner: then it waits until they connect
		// one, share it or drop it.
		if !v.broken && !slices.ContainsFunc(v.tokens, func(c runnerapi.Caller) bool {
			return c.EffectiveScope() == runnerapi.ScopePersonal && c.Owner == w.Owner
		}) {
			return say(api.WaitYourRunner, "waiting for %s runner: %s none", whose, who)
		}
		return say(api.WaitYourRunner, "waiting for %s runner", whose)
	}
	if who, did := barredBy(v, r); who != "" {
		whose := r.By + "'s"
		if r.By == viewer {
			whose = "your"
		}
		if who == viewer {
			who = "you"
		}
		return say(api.WaitRunner, "waiting for a pool runner: %s %s, so %s own runner can't work it", who, did, whose)
	}
	return say(api.WaitRunner, "waiting for a runner")
}

// waitingTurn says what an approval or a revert, which no runner takes, waits for:
// Cuttle does one thing at a time (pick). nil: nothing, or it isn't one of these.
func waitingTurn(all []store.Request, r store.Request) *api.Waiting {
	approved := r.State == store.Approved && r.Remote == nil // with a remote the card says where it is
	if !approved && (r.State != store.Queued || needsAgent(r)) {
		return nil
	}
	const long = "Opening screens in a browser is part of them, which can take some minutes"
	if approved && checksAgain(r) {
		return &api.Waiting{Why: api.WaitChecks, Text: "main moved, so the checks run once more before this is merged. " + long}
	}
	var round *api.Waiting
	for _, x := range all {
		switch {
		case x.State == store.Gating || x.State == store.Approved && x.Remote == nil && checksAgain(x):
			return &api.Waiting{Why: api.WaitChecks, Text: "waiting for the checks of " + x.ID + " to end. " + long}
		case x.State == store.Working && x.Lease != nil && !endSaved(x.Latest()):
			round = &api.Waiting{Why: api.WaitRound, Text: "waiting for the runner that works on " + x.ID + " to end its round"}
		}
	}
	return round
}

// checksAgain: r is approved, and was put on a main that moved, where its checks
// haven't ended.
func checksAgain(r store.Request) bool {
	l := r.Latest()
	return l != nil && l.Kind == store.RoundRebase && len(l.Gate) == 0
}

// barredBy is whose words keep r from its requester's own runner, and
// what they did; "" when the requester has no runner that could work it
// without them. Nothing on the request brings that runner
// back, so the card has to say why it sits idle.
//
// A runner that may work r as it is never gives a name here, with or
// without the first mayWork below: waiting asks only for a request no one
// picked up, so a runner that may work it alone is r.By's, and mayWork
// refuses that one for exactly the words the loops look for, those by
// anyone but r.By.
func barredBy(v waitView, r store.Request) (who, did string) {
	alone := r
	alone.Answers, alone.Comments = nil, nil
	if !slices.ContainsFunc(v.tokens, func(c runnerapi.Caller) bool {
		return c.EffectiveScope() == runnerapi.ScopePersonal &&
			mayWork(c, runnerapi.LeaseVersion, r) != nil && mayWork(c, runnerapi.LeaseVersion, alone) == nil
	}) {
		return "", ""
	}
	for _, x := range r.Comments {
		if x.By != r.By {
			return cmp.Or(x.By, "someone"), "commented on it"
		}
	}
	for _, a := range r.Answers {
		if a.By != r.By {
			return cmp.Or(a.By, "someone"), "answered its questions"
		}
	}
	return "", ""
}
