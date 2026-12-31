package builder

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// Where each value of the list (standson.go) came from. The agent says it in its final message; Cuttle looks for the
// words that it quotes in what a person wrote. Words that are found don't show that they are about this value: the
// card has them, so that a person can judge. Nothing here changes what an approval is of.

const (
	maxSourceLines = 400 // of the final message
	maxRowSources  = 6   // of one value
	maxStandsKeys  = 64  // of one value, that a source can name
	maxSourceOther = 12  // lines that fit no value

	// takenProposal is what the card's button answers: it takes what the agent proposed, and says nothing itself.
	takenProposal = "use your proposal"
)

// standsName is what a source can call a value of the list by, as the manifest has it.
type standsName struct {
	kind, name string
	is         api.Change
	keys       []string
}

// written is a text of a person, or of an agent where Cuttle can't tell.
type written struct {
	text  string // as squeezed gives it
	place string // api.InRequest and so on
	plan  string // the request with the plan that it stands on, "" for the request itself
}

// squeezed is s with one space for all white space, in lower case.
func squeezed(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// personWrote is what a person wrote on r before round n: never an agent's or a service's text. notText: r's own
// text is an agent's.
func personWrote(r store.Request, n int, notText bool, plan string) []written {
	var out []written
	add := func(place, text string) {
		// Around a taken proposal there can be words of the person's own.
		for _, t := range strings.Split(squeezed(text), takenProposal) {
			out = append(out, written{t, place, plan})
		}
	}
	// Who picked it up wrote what the agent got (forRound), whoever filed it.
	if r = forRound(r); !notText && r.RevertOf == "" && (r.PickedBy != "" || r.Service == "" && r.Via == "") {
		add(api.InRequest, r.Text)
	}
	for _, a := range r.Answers {
		if a.Via == "" && a.Round < n {
			add(api.InAnswer, a.A)
		}
	}
	for _, c := range r.Comments {
		if c.Via == "" && c.Round < n {
			add(api.InComment, c.Text)
		}
	}
	return out
}

// planOf is the request whose approved plan has r as a step, by Cuttle's record of that plan. step: r's text is a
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

// found says whether the words stand in text, both squeezed, as whole words and numbers: "5 m" isn't in "4.5 m",
// "15 m", "-5 m" or "5 m/s".
func found(text, words string) bool {
	if words == "" {
		return false
	}
	t, w := []rune(text), []rune(words)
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
			return true
		}
	}
	return false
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
		s.Words = inQuotesTo(words, maxStandsText)
	}
	if how == store.MoveAssumed {
		if words == "" {
			s.Why = api.AssumedNoWhy
		}
		return s
	}
	w := squeezed(words)
	if strings.Contains(w, takenProposal) {
		s.Why = api.AssumedProposal
		return s
	}
	for _, x := range by {
		if found(x.text, w) {
			s.From, s.Place, s.Plan = api.FromPerson, x.place, x.plan
			return s
		}
	}
	s.Why = api.AssumedNotFound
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
		other = append(other, inQuotesTo(line, maxStandsText))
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
				if k := len(v.Sources) - 1; key != "" && k >= 0 && len(v.Sources[k].Keys) > 0 && v.Sources[k].Words == s.Words && v.Sources[k].Why == s.Why && v.Sources[k].From == s.From {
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
		var missed []string
		for _, n := range strings.Split(list, ",") {
			rows := rowsNamed(names, n)
			for _, k := range keys {
				if k = bareWords(k); !give(rows, k) {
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

// changedRound is the round whose work the card shows (tip): a later one can have ended with questions or with
// nothing, and a clean rebase is Cuttle's own. Nil: there is none.
func changedRound(r store.Request) *store.Round {
	for i := len(r.Rounds) - 1; i >= 0; i-- {
		if x := &r.Rounds[i]; x.Commit != "" && (x.Kind != store.RoundRebase || x.Agent != CuttleAgent) {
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
