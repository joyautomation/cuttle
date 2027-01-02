package builder

import (
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/store"
)

// Where each value of the list (standson.go) came from. The agent says it in its final message; Reef looks for the
// words that it quotes in what a person wrote. Words that are found don't show that they are about this value: the
// card has them, so that a person can judge. Nothing here changes what an approval is of.

const (
	maxSourceLines = 400 // of the final message
	maxRowSources  = 6   // of one value
	maxStandsKeys  = 64  // of one value, that a source can name
	maxSourceNames = 64  // of one line, each once
	maxSourceOther = 12  // lines that fit no value
	maxAround      = 120 // characters: the words that are found, and those of the person around them

	// takenProposal is what the card's button answers: it takes what the agent proposed, and says nothing itself.
	takenProposal = "use your proposal"
)

// standsName is what a source can call a value of the list by, as the manifest has it.
type standsName struct {
	kind, name string
	is         api.Change
	keys       []string
}

// written is a text of a person, or of an agent where Reef can't tell.
type written struct {
	own   []rune // with one space for all white space
	low   []rune // own as squeezed gives it, one for one, with nothing to find where a proposal is taken
	place string // api.InRequest and so on
	plan  string // the request with the plan that it stands on, "" for the request itself
	asked string // the question that it answers
	takes bool   // it is an answer that takes the agent's proposal
}

func writtenAs(text, place, plan, asked string) written {
	text, _ = redactKeys(strings.ToValidUTF8(text, "\uFFFD"), false)
	own := strings.Join(strings.Fields(text), " ")
	w := written{own: []rune(own), low: []rune(strings.ToLower(own)), place: place, plan: plan, asked: asked}
	taken := []rune(takenProposal)
	for i := 0; i+len(taken) <= len(w.low); i++ {
		if slices.Equal(w.low[i:i+len(taken)], taken) {
			w.takes = place == api.InAnswer
			for k := range taken {
				w.low[i+k] = -1 // no text has it
			}
		}
	}
	return w
}

// isAll says whether word is all that was written, but for what ends a sentence.
func (w written) isAll(word string) bool {
	bare := func(s string) string { return strings.TrimRight(bareWords(s), ".,;:! ") }
	return bare(string(w.low)) == bare(word)
}

// around are the n characters at i as the person wrote them, and what stands before and after them, cut at a space.
func (w written) around(i, n int) (before, words, after string) {
	room := max(0, maxAround-n)
	a := max(0, i-room/2)
	z := min(len(w.own), i+n+room-(i-a))
	a = max(0, min(a, z-n-room))
	if a > 0 {
		if k := slices.Index(w.own[a:i], ' '); k >= 0 {
			a += k + 1
		}
		before = "…"
	}
	if z < len(w.own) {
		for k := z; k > i+n; k-- {
			if w.own[k] == ' ' {
				z = k
				break
			}
		}
		after = "…"
	}
	return before + escaped(string(w.own[a:i]), maxAround), escaped(string(w.own[i:i+n]), maxStandsText), escaped(string(w.own[i+n:z]), maxAround) + after
}

// alikes end a quote to the eye as " does.
var alikes = regexp.MustCompile("[\u00AB\u00BB\u02BA\u02DD\u02EE\u02F5\u02F6\u05F4\u1CD3\u201C-\u201F\u2033\u2034\u2036\u2037\u2057\u275D\u275E\u2760\u2E42\u3003\u301D-\u301F\uFF02]|[\u2018\u2019\u02BC\u2032']{2,}")

// escaped is s as it stands inside quotes, without them: no character of it can pass for the one that ends them.
func escaped(s string, most int) string {
	s, cut := cutText(s, most)
	s = strconv.Quote(s)
	if s = alikes.ReplaceAllString(s[1:len(s)-1], `\"`); cut != "" {
		s += "…"
	}
	return s
}

// squeezed is s with one space for all white space, in lower case.
func squeezed(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// personWrote is what a person wrote on r before round n: never an agent's or a service's text. notText: r's own
// text is an agent's. The text of an instance's request isn't a person's either: that one wrote it is that box's word.
func personWrote(r store.Request, n int, notText bool, plan string) []written {
	var out []written
	add := func(place, text, asked string) { out = append(out, writtenAs(text, place, plan, asked)) }
	// Who picked it up wrote what the agent got (forRound), whoever filed it.
	if r = forRound(r); !notText && r.RevertOf == "" && (r.PickedBy != "" || r.Service == "" && r.FromInstance == "" && r.Via == "") {
		add(api.InRequest, r.Text, "")
	}
	for _, a := range r.Answers {
		if a.Via == "" && a.Round < n {
			add(api.InAnswer, a.A, a.Q)
		}
	}
	for _, c := range r.Comments {
		if c.Via == "" && c.Round < n {
			add(api.InComment, c.Text, "")
		}
	}
	return out
}

// planOf is the request whose approved plan has r as a step, by Reef's record of that plan. step: r's text is a
// step's, which an agent wrote; that a person approved it, or changed some of it, doesn't make its words theirs.
func planOf(all []store.Request, r store.Request) (wish *store.Request, step bool) {
	for i := range all {
		if all[i].Plan == nil {
			continue
		}
		for n, st := range all[i].Plan.Steps {
			if st.Request != r.ID && !slices.Contains(st.Earlier, r.ID) {
				continue
			}
			if stepIs(all[i], n, r) == its {
				return &all[i], true
			}
			step = true
		}
	}
	return nil, step || r.OfPlan != nil
}

// found is where the words w stand in t, both squeezed, as whole words and numbers, or -1: "5 m" isn't in "4.5 m",
// "15 m", "-5 m" or "5 m/s".
func found(t, w []rune) int {
	if len(w) == 0 {
		return -1
	}
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' }
	at := func(i int) rune {
		if i < 0 || i >= len(t) {
			return ' '
		}
		return t[i]
	}
	first, last := w[0], w[len(w)-1]
	for i := 0; i+len(w) <= len(t); i++ {
		if t[i] != first || !slices.Equal(t[i:i+len(w)], w) {
			continue
		}
		a, a2, z, z2 := at(i-1), at(i-2), at(i+len(w)), at(i+len(w)+1)
		switch {
		case word(first) && word(a), word(last) && word(z):
		case (first == '.' || first == ',') && len(w) > 1 && unicode.IsNumber(w[1]) && unicode.IsNumber(a):
		case unicode.IsNumber(first) && (a == '.' || a == ',' && unicode.IsNumber(a2) || (a == '-' || a == '−') && !word(a2)):
		case unicode.IsNumber(last) && (z == '.' || z == ',') && unicode.IsNumber(z2):
		case word(last) && z == '/' && word(z2):
		default:
			return i
		}
	}
	return -1
}

// bareWords is s without the marks that an agent puts around a quote or a name.
func bareWords(s string) string {
	return strings.Trim(strings.TrimSpace(s), "\"'`*“”„‘’«» \t")
}

// sourceOf judges one line of the agent: how it says that it has a value, and its words.
func sourceOf(how, words string, by []written) api.StandsSource {
	words = bareWords(words)
	s := api.StandsSource{From: api.FromAssumed}
	if !hasWords(words) {
		words = ""
	} else {
		s.Words = escaped(words, maxStandsText)
	}
	if how == store.MoveAssumed {
		if words == "" {
			s.Why = api.AssumedNoWhy
		}
		return s
	}
	w := squeezed(words)
	if strings.Contains(w, takenProposal) && slices.ContainsFunc(by, func(x written) bool { return x.takes }) {
		s.Why = api.AssumedProposal
		return s
	}
	s.Why = api.AssumedNotFound
	one := !strings.Contains(w, " ")
	for _, x := range by {
		i := found(x.low, []rune(w))
		if i < 0 {
			continue
		}
		// One word stands somewhere in most texts, and says nothing there.
		if one && (x.place == api.InRequest || !x.isAll(w)) {
			s.Why = api.AssumedShort
			continue
		}
		s.From, s.Why, s.Place, s.Plan = api.FromPerson, "", x.place, x.plan
		s.Before, s.Words, s.After = x.around(i, len([]rune(w)))
		if one && hasWords(x.asked) {
			s.Asked = escaped(strings.Join(strings.Fields(x.asked), " "), maxStandsText)
		}
		return s
	}
	return s
}

const sourceAnswered = "answered"

// withSources gives each value of the lists where the agent says that it came from, by the lines of its final
// message. other are the lines that fit no value, or what of them doesn't. l is kept, so it stays as it is.
func (l standsList) withSources(lines []string, by []written) (units []api.StandsOn, other []string) {
	units = slices.Clone(l.units)
	has := make([][]map[string]bool, len(units)) // by value: the keys that have a source, "" for all
	for i := range units {
		units[i].Values = slices.Clone(units[i].Values)
		has[i] = make([]map[string]bool, len(units[i].Values))
	}
	more := 0
	miss := func(line string) {
		if len(other) == maxSourceOther {
			more++
			return
		}
		other = append(other, `"`+escaped(line, maxStandsText)+`"`)
	}
	for _, line := range lines {
		p := strings.SplitN(line, "|", 4)
		for i := range p {
			p[i] = strings.TrimSpace(p[i])
		}
		how := ""
		if len(p) == 4 {
			how = strings.ToLower(bareWords(p[2]))
		}
		u := slices.IndexFunc(units, func(u api.StandsOn) bool { return u.Unit == strings.TrimPrefix(bareWords(p[0]), "units/") })
		if u < 0 || how != store.MoveSaid && how != sourceAnswered && how != store.MoveAssumed {
			miss(line)
			continue
		}
		s := sourceOf(how, p[3], by)
		names := l.names[u]
		give := func(rows []int, key string) bool {
			ok := false
			for _, r := range rows {
				n, v := names[r], &units[u].Values[r]
				if key != "" && !slices.Contains(n.keys, key) && !(n.is == api.Added && (key == "unit" || key == "role")) {
					continue
				}
				if has[u][r] == nil {
					has[u][r] = map[string]bool{}
				}
				// The keys of one line stand together.
				if k := len(v.Sources) - 1; key != "" && k >= 0 && len(v.Sources[k].Keys) > 0 && sameSource(v.Sources[k], s) {
					if !has[u][r][key] {
						v.Sources[k].Keys = append(v.Sources[k].Keys, shownName(key))
					}
				} else if len(v.Sources) == maxRowSources {
					continue
				} else {
					x := s
					if key != "" {
						x.Keys = []string{shownName(key)}
					}
					v.Sources = append(v.Sources, x)
				}
				has[u][r][key], ok = true, true
			}
			return ok
		}
		if rows := rowsNamed(names, p[1]); len(rows) > 0 && give(rows, "") {
			continue
		}
		list, keys := p[1], []string{""}
		if i := strings.LastIndex(list, ":"); i >= 0 {
			list, keys = list[:i], strings.Split(list[i+1:], ",")
		}
		named, more1 := onceEach(strings.Split(list, ","), maxSourceNames, strings.ToLower)
		keys, more2 := onceEach(keys, maxStandsKeys, strings.Clone)
		missed := append(more1, more2...)
		for _, n := range named {
			rows := rowsNamed(names, n)
			for _, k := range keys {
				if !give(rows, k) {
					if k != "" {
						k = ": " + k
					}
					missed = append(missed, strings.TrimSpace(n)+k)
				}
			}
		}
		if len(missed) > 0 {
			miss(p[0] + " | " + strings.Join(missed, ", ") + " | " + p[2] + " | " + p[3])
		}
	}
	if more > 0 {
		other = append(other, fmt.Sprintf("and %d more", more))
	}
	for u := range units {
		for r := range units[u].Values {
			v, got := &units[u].Values[r], has[u][r]
			if v.Is == api.Deleted || got[""] {
				continue
			}
			var none []string
			for _, k := range l.names[u][r].keys {
				if !got[k] {
					none = append(none, shownName(k))
				}
			}
			if n := len(none) - maxStandsSets; n > 0 {
				none = append(none[:maxStandsSets], fmt.Sprintf("and %d more", n))
			}
			if len(none) > 0 {
				if len(got) == 0 {
					none = nil // it has no source at all
				}
				v.Sources = append(v.Sources, api.StandsSource{Keys: none})
			}
		}
	}
	return units, other
}

func sameSource(a, b api.StandsSource) bool {
	a.Keys, b.Keys = nil, nil
	return reflect.DeepEqual(a, b)
}

// onceEach are the first of the names or keys of a line, each once by what as makes of it, and those behind them.
func onceEach(in []string, most int, as func(string) string) (out, rest []string) {
	seen := map[string]bool{}
	for _, s := range in {
		s = bareWords(s)
		if k := as(s); seen[k] {
			continue
		} else if seen[k] = true; len(out) < most {
			out = append(out, s)
		} else {
			rest = append(rest, s)
		}
	}
	return out, rest
}

// rowsNamed are the values that a source calls n: a tag by its name; an alarm by its own behind "alarm", or without
// that when no tag has it; and the alarm rules and defaults, which have none.
func rowsNamed(names []standsName, n string) []int {
	n = bareWords(n)
	pick := func(fits func(standsName) bool) (out []int) {
		for i, x := range names {
			if fits(x) {
				out = append(out, i)
			}
		}
		return out
	}
	ofAlarms := words("alarm rule defaults")
	if out := pick(func(x standsName) bool { return !ofAlarms[x.kind] && n != "" && strings.EqualFold(x.name, n) }); out != nil {
		return out
	}
	low := strings.ToLower(n)
	switch low {
	case "":
		return nil
	case "alarm defaults":
		return pick(func(x standsName) bool { return x.kind == "defaults" })
	case "alarm rule", "alarm rules":
		return pick(func(x standsName) bool { return x.kind == "rule" })
	}
	low = strings.TrimPrefix(low, "alarm ")
	return pick(func(x standsName) bool { return x.kind == "alarm" && strings.EqualFold(x.name, bareWords(low)) })
}

// reefsOwn: x is a clean rebase, or put a person's values into the change. What the agent said of the round before it
// still is what there is to say.
func reefsOwn(x store.Round) bool {
	return x.Agent == ReefAgent && (x.Kind == store.RoundRebase || x.Kind == store.RoundValues)
}

// changedRound is the round whose work the card shows (tip): a later one can have ended with questions or with
// nothing, or be Reef's own. Nil: there is none.
func changedRound(r store.Request) *store.Round {
	for i := len(r.Rounds) - 1; i >= 0; i-- {
		if x := &r.Rounds[i]; x.Commit != "" && !reefsOwn(*x) {
			return x
		}
	}
	return nil
}

// sources lays what the agent of r's change says of its values over the list, for the card.
func (s *Service) sources(r store.Request, l standsList) (units []api.StandsOn, other []string, cut bool) {
	by := changedRound(r)
	if by == nil || by.Kind == store.RoundRevert {
		return l.units, nil, false
	}
	f := by.Final
	if f == nil {
		f = &store.FinalMessage{Sources: []string{}}
	}
	if f.Sources == nil { // from before agents were asked
		return l.units, nil, false
	}
	var wrote []written
	if len(f.Sources) > 0 {
		all, err := s.Store.List()
		if err != nil {
			s.Logf("service: %s: the plan that it is a step of is unread, so its text counts as an agent's: %v", r.ID, err)
		}
		wish, step := planOf(all, r)
		wrote = personWrote(r, by.N, step || err != nil, "")
		if wish != nil {
			wrote = append(wrote, personWrote(*wish, wish.Plan.Round, false, wish.ID)...)
		}
	}
	units, other = l.withSources(f.Sources, wrote)
	return units, other, f.SourcesCut
}
