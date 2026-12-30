package serve

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
)

// since is what the card of a revert of c3 would get: "name was>now", or why not.
func (s *savedHost) since(pick func([]contract.LostList) (int, error)) string {
	s.t.Helper()
	l, found, err := s.h.LostAt(s.h.Ctx, "u", pick)
	if err != nil {
		s.t.Fatal(err)
	}
	if !found {
		return "none"
	}
	out := []string{}
	if l.Why != "" {
		out = append(out, l.Why)
	}
	for _, v := range l.Values {
		out = append(out, v.What+" "+v.Name+" "+string(v.Was)+">"+string(v.Now)+v.NowWhy)
	}
	if l.Some {
		out = append(out, "some")
	}
	return strings.Join(out, ", ")
}

func by3(all []contract.LostList) (int, error) {
	return slices.IndexFunc(all, func(l contract.LostList) bool { return l.From == "c1" && l.To == "c3" && l.N > 0 && !l.Unread }), nil
}

func (s *savedHost) wantsSince(what, want string) {
	s.t.Helper()
	if got := s.since(by3); got != want {
		s.t.Errorf("%s: %q, want %q", what, got, want)
	}
}

// keeps puts b where Cuttle copies what the unit saves.
func (s *savedHost) keeps(b string) {
	s.t.Helper()
	if err := os.WriteFile(s.h.retainPath("u"), []byte(b), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func TestWhatARevertedChangeLost(t *testing.T) {
	s := newSavedHost(t)
	s.wantsSince("before anything ran", "none")
	s.runsA()
	ua := s.apply3(`{"tags":{"SP":86420}}`, refusedLine(spRefused))
	if !ua.OK || ua.Lost == nil {
		t.Fatalf("%+v", ua)
	}
	s.h.SaveRetain()
	const both = "tag Pulses 9007199254740993>, tag SP 71.5>86420"
	s.wantsSince("right after", both)
	s.keeps(`{"tags":{"SP":62}}`)
	s.wantsSince("a new value", "tag Pulses 9007199254740993>, tag SP 71.5>62")
	s.keeps(`{"tags":{"SP": 71.5}}`)
	s.wantsSince("one is back", "tag Pulses 9007199254740993>")
	s.h.mu.Lock()
	answer := filepath.Join(s.h.roots["u"], "answer")
	s.h.mu.Unlock()
	const names = ", tag Pulses >, tag SP >"
	s.keeps(`{"tags":{"SP":62}}`)
	for code, why := range map[string]string{"401": LostSignIn, "500": LostNoWord} {
		os.WriteFile(answer, []byte(code), 0o600)
		s.wantsSince(code, why+names)
	}
	s.keeps(`{"tags":{"SP":71.5,"Pulses":9007199254740993}}`)
	s.wantsSince("all are back, and it asks for a sign-in", "")
	os.Remove(answer)
	s.wantsSince("all are back", "")
	s.keeps(`{"tags":{"SP":71.5},"locals":{"Pulses":{"x":1}},"members":{"Pulses":{"x":{"type":"INT","value":1}}}}`)
	s.wantsSince("another thing of that name", "tag Pulses 9007199254740993>")
	s.keeps(`{"tags"`)
	s.wantsSince("nobody can read what is saved", LostUnread)
	os.Remove(s.h.retainPath("u"))
	s.wantsSince("nothing is saved", "tag Pulses 9007199254740993>, tag SP 71.5>")

	if _, _, err := s.h.LostAt(s.h.Ctx, "u", func([]contract.LostList) (int, error) { return 0, errors.New("git") }); err == nil {
		t.Error("the error is gone")
	}
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	s.wantsSince("stopped, and it was open", both)
	// Another version ran since: nobody can ask it whether it shows its values.
	s.keep("c3", "c4", kindStart)
	s.wantsSince("stopped on another version", "tag Pulses 9007199254740993>no-word, tag SP 71.5>no-word")
	s.keep("c4", "c3", kindStart)
	n := ua.Lost.N
	p := s.h.lostPath("u", n)
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, []byte(strings.Replace(string(b), `"open":true`, `"open":false`, 1)), 0o600)
	s.wantsSince("stopped, and it asked for a sign-in", LostNoWord+names)
	for _, from := range []string{"", `"from":"unknown",`} {
		os.WriteFile(p, []byte(strings.Replace(string(b), `"from":"c1",`, from, 1)), 0o600)
		s.since(func(all []contract.LostList) (int, error) {
			if len(all) != 1 {
				t.Fatalf("%+v", all)
			}
			l := all[0]
			if l.From != "" || l.To != "c3" || !l.At.Equal(ua.Lost.At) || l.N != ua.Lost.N {
				t.Errorf("%q: the list is %+v", from, l)
			}
			return -1, nil
		})
	}
	// One that can't be read has what the name of the copy beside it says.
	is := func(what string, want contract.LostList) {
		t.Helper()
		s.since(func(all []contract.LostList) (int, error) {
			if len(all) != 1 || all[0].N != want.N || all[0].To != want.To || all[0].From != want.From || !all[0].Unread {
				t.Errorf("%s: %+v, want %+v", what, all, want)
			}
			return -1, nil
		})
		if _, found, err := s.h.LostAt(s.h.Ctx, "u", func([]contract.LostList) (int, error) { return 0, nil }); found || err == nil {
			t.Errorf("%s: it is read all the same", what)
		}
	}
	os.WriteFile(p, b[:len(b)/2], 0o600)
	is("cut off", contract.LostList{N: n, From: "c1", To: "c3"})
	os.Remove(p)
	if err := os.Symlink(s.h.retainPath("u"), p); err != nil {
		t.Fatal(err)
	}
	is("a link", contract.LostList{N: n, From: "c1", To: "c3"})
	for _, c := range s.h.copies("u") {
		if c.n == n {
			os.Remove(filepath.Join(s.h.beforeDir("u"), c.name))
		}
	}
	is("without its copy", contract.LostList{N: n})
}

// The list as the Cuttle before wrote it: without what each name is, and without the version before.
func TestAListOfAnOlderCuttle(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	for _, c := range []struct{ line, want string }{
		{"", " A 1>old-list,  Main.N 3>old-list,  SP 71.5>old-list"},
		{`,{"kind":"` + contract.LostNoStore + `"}`, " SP 71.5>old-list"}, // that version left the file as it was
		{`,{"kind":"` + contract.LostNoStoreUnsure + `"}`, " SP 71.5>old-list"},
	} {
		if err := writeSynced(s.h.lostPath("u", 9), []byte(`{"commit":"c3","lost":{"n":9,"at":"2026-12-20T14:02:00Z","lines":[{"kind":"lost-type","names":["A"]}`+c.line+`]},"values":[`+
			`{"kind":"lost-type","name":"A","was":1},{"kind":"lost-gone","name":"Main.N","was":3},{"kind":"lost-type","name":"SP","was":71.5,"started":50},{"kind":"lost-substitute","name":"PT","was":null}],"open":true}`)); err != nil {
			t.Fatal(err)
		}
		s.keeps(`{"tags":{"A":1,"SP":50},"locals":{"Main":{"N":3}}}`)
		if got := s.since(func(all []contract.LostList) (int, error) { return len(all) - 1, nil }); got != c.want {
			t.Errorf("%s: %q, want %q", c.line, got, c.want)
		}
	}
	if err := s.h.Stop("u"); err != nil {
		t.Fatal(err)
	}
	if got := s.since(func([]contract.LostList) (int, error) { return 0, nil }); !strings.Contains(got, ">old-list") || strings.Contains(got, LostNoWord) {
		t.Errorf("stopped: %q", got)
	}
}

// A version that failed and was put back lost nothing. What came with the next one counts from
// the version that the unit went back to.
func TestTheListAfterAFailedTry(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	s.failedSaves()
	if ua := s.apply("c2", "c1", nil); !ua.RolledBack {
		t.Fatalf("%+v", ua)
	}
	s.wantsSince("only the failed one", "none")
	if ua := s.apply3(`{"tags":{"SP":86420}}`, refusedLine(spRefused)); !ua.OK || ua.Lost == nil {
		t.Fatalf("%+v", ua)
	}
	s.h.SaveRetain()
	s.wantsSince("after the next", "tag Pulses 9007199254740993>, tag SP 71.5>86420")
}

// The old values are set aside at its start, so its revert has to offer them.
func TestTheRevertOfAVersionThatSavesNothingHasTheOldValues(t *testing.T) {
	s := newSavedHost(t)
	s.bare("", "c3")
	s.runsA()
	if ua := s.apply3("", ""); !ua.OK || ua.Lost == nil {
		t.Fatalf("%+v", ua)
	}
	s.wantsSince("it saves nothing", "tag Pulses 9007199254740993>, tag SP 71.5>")
}

// The first of two starts that brought it counts.
func TestTheFirstListCounts(t *testing.T) {
	s := newSavedHost(t)
	for i, was := range []string{"1", "2", "3"} {
		commit := "c3"
		if i == 0 {
			commit = "c2"
		}
		if err := writeSynced(s.h.lostPath("u", 9+i), []byte(`{"commit":"`+commit+`","from":"c1","open":true,"lost":{"n":9,"at":"2026-12-20T14:02:00Z","lines":[]},"values":[{"kind":"lost-gone","what":"tag","name":"A","was":`+was+`}]}`)); err != nil {
			t.Fatal(err)
		}
	}
	s.wantsSince("three lists", "tag A 2>no-word") // the unit never ran here
}

func TestAStructMemberIsLookedUpInItsStruct(t *testing.T) {
	s := newSavedHost(t)
	s.runsA()
	if err := writeSynced(s.h.lostPath("u", 9), []byte(`{"commit":"c3","from":"c1","open":true,"lost":{"n":9,"at":"2026-12-20T14:02:00Z","lines":[{"kind":"lost-type"},{"kind":"lost-some"}]},"values":[`+
		`{"kind":"lost-type","what":"tag","name":"Cfg.SP","was":71.5},{"kind":"lost-type","what":"member","name":"P1[1].SP","was":4},{"kind":"lost-type","what":"variable","name":"Main.N","was":3},{"kind":"lost-substitute","name":"PT"}]}`)); err != nil {
		t.Fatal(err)
	}
	s.keeps(`{"tags":{"Cfg":{"SP":62}},"members":{"P1":{"[1].SP":{"type":"DINT","value":5}}},"locals":{"Main":{"N":7}}}`)
	s.wantsSince("now", "tag Cfg.SP 71.5>62, member P1[1].SP 4>5, variable Main.N 3>7, some")
}
