package builder

import (
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

const (
	antKey = "sk-ant-api03-AAAABBBBCCCCDDDDEEEEFFFF"
	patKey = "cuttle_pat_AAAABBBBCCCCDDDDEEEEFFFF"
	pem    = "-----BEGIN RSA PRIVATE KEY-----\nMIIEbody1\n@@ MIIEbody2\ndiff MIIEbody3\n+MIIEbody4\n-----END RSA PRIVATE KEY-----"
)

func TestWordsHidesKeys(t *testing.T) {
	for name, s := range map[string]string{
		"anthropic":           "use " + antKey + " now",
		"cuttle":              "use " + patKey + " now",
		"split by zero width": "use sk-ant-api03-AAAA​BBBBCCCCDDDDEEEEFFFF now",
		"split by a joiner":   "use sk-ant-api03-AAAA‍BBBBCCCCDDDDEEEEFFFF now",
		"split by a selector": "use sk-ant-api03-AAAA️BBBBCCCCDDDDEEEEFFFF now",
		"split by a control":  "use sk-ant-api03-AAAA\x00BBBBCCCCDDDDEEEEFFFF now",
		"a header":            "x-api-key: AAAABBBBCCCCDDDDEEEEFFFF now",
	} {
		for _, got := range []string{Words(s, false), Words(s, true), Name(s)} {
			if strings.Contains(got, "BBBB") || !strings.Contains(got, "now") {
				t.Errorf("%s: %q", name, got)
			}
		}
	}
	// The controls: the same words with no key come through.
	for _, s := range []string{"a bearer token", "sk-ant is a prefix", "Tank 1 < 5 & > 2\n\tEND_IF;"} {
		if got := Words(s, false); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

// In a program's source no line ends a key but its END: the diff's rule, where
// a hunk does, would show what follows.
func TestWordsHidesAWholePEM(t *testing.T) {
	src := "a := 1;\n" + pem + "\nb := 2;"
	got := Words(src, false)
	if strings.Contains(got, "MIIE") || strings.Contains(got, "+") {
		t.Errorf("the source shows the key's body:\n%s", got)
	}
	if n, want := strings.Count(got, "\n"), strings.Count(src, "\n"); n != want {
		t.Errorf("%d line ends, want %d: the line numbers moved", n, want)
	}
	if !strings.HasPrefix(got, "a := 1;\n") || !strings.HasSuffix(got, "\nb := 2;") {
		t.Errorf("the rest is gone:\n%s", got)
	}
	// A diff's next hunk is still shown.
	d := Words("@@ -1 +1 @@\n+-----BEGIN PRIVATE KEY-----\n+MIIEbody\n@@ -9 +9 @@\n+b := 2;", true)
	if strings.Contains(d, "MIIE") || !strings.HasSuffix(d, "@@ -9 +9 @@\n+b := 2;") {
		t.Errorf("the diff:\n%s", d)
	}
}

// Cleaned first, hidden after: a character that shows nothing can't keep a PEM
// header from its pattern, and its body shown.
func TestWordsCleansBeforeItHides(t *testing.T) {
	for _, c := range []string{"\u200b", "\u00ad", "\u202e", "\x00"} {
		got := Words("a\n-----BEGIN"+c+" PRIVATE KEY-----\nMIIEbody\n-----END PRIVATE KEY-----\nb", false)
		if strings.Contains(got, "MIIE") || !strings.HasPrefix(got, "a\n") || !strings.HasSuffix(got, "\nb") {
			t.Errorf("%q: %q", c, got)
		}
	}
}

func TestWordsKeepsLines(t *testing.T) {
	if got := Words("  a\r\n\n\tb c‮\x1b[31m  \n", false); got != "  a\n\n\tbc[31m  \n" {
		t.Errorf("%q", got)
	}
	if got := Words("a\xffb", false); got != "a�b" {
		t.Errorf("%q", got)
	}
}

func TestName(t *testing.T) {
	for in, want := range map[string]string{
		"P101.Speed":                            "P101.Speed",
		"a\nb\tc‮d":                             "a b cd",
		"dir/with  two spaces.st":               "dir/with  two spaces.st",
		strings.Repeat("é", 300):                strings.Repeat("é", 200),
		strings.Repeat("x", 190) + " " + antKey: strings.Repeat("x", 190) + " [key-shap",
	} {
		if got := Name(in); got != want {
			t.Errorf("Name(%q) = %q, want %q", in, got, want)
		}
	}
}

// A title is cut at 80 characters when it is filed. A key cut by that must
// not be shown as the start of one.
func TestAgentTitle(t *testing.T) {
	pad := strings.Repeat("x", 62) + " "
	for name, c := range map[string]struct{ text, want string }{
		"plain":          {"Trip on high level\nand more", "Trip on high level"},
		"a key":          {"Use " + antKey + " here", "Use [key-shaped string hidden] here"},
		"a key cut":      {pad + "Bearer AAAABBBBCCCCDDDDEEEEFFFF and more", pad + KeyRedacted},
		"a key past it":  {strings.Repeat("z", 90) + antKey, strings.Repeat("z", 80)},
		"nothing hidden": {strings.Repeat("y", 100), strings.Repeat("y", 80)},
	} {
		r := store.Request{Text: c.text, Title: title(c.text)}
		if got := AgentTitle(r); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	// A title that isn't the text's start is cleaned as it is.
	if got := AgentTitle(store.Request{Title: "Revert: " + antKey, Text: "Revert request r-1"}); strings.Contains(got, "AAAA") || !strings.HasPrefix(got, "Revert: ") {
		t.Errorf("a revert: %q", got)
	}
}

// An agent lists what its person's front page lists, of every unit, and
// each title with its keys hidden.
func TestAgentListsAsTheFront(t *testing.T) {
	e, s := svcSetup(t, editLift)
	for _, c := range []api.Caller{front, {User: "admin", From: "unit", Unit: "lift"}, {User: "admin", From: "unit", Unit: "other"}} {
		if _, err := s.Create(e.ctx, c, api.CreateInput{Text: "Use " + antKey}); err != nil {
			t.Fatal(err)
		}
	}
	want, err := s.List(e.ctx, front, api.ListQuery{})
	if err != nil || len(want.Requests) != 3 {
		t.Fatalf("%+v %v", want, err)
	}
	got, err := s.List(e.ctx, agent, api.ListQuery{})
	if err != nil || len(got.Requests) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	for i, r := range got.Requests {
		if r.ID != want.Requests[i].ID || r.Unit != want.Requests[i].Unit {
			t.Errorf("row %d: %+v, want %+v", i, r, want.Requests[i])
		}
		if r.Title != "Use "+KeyRedacted || want.Requests[i].Title != r.Title {
			t.Errorf("titles: the agent's %q, the front's %q", r.Title, want.Requests[i].Title)
		}
	}
}

// A revert's own words don't copy a key, or the half of one that the cut left
// in the title.
func TestARevertCopiesNoKey(t *testing.T) {
	e, s := svcSetup(t, editLift)
	text := strings.Repeat("x", 60) + " " + antKey
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: text})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(res.ID, store.Review)
	d, err := s.Get(e.ctx, front, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Approve(e.ctx, front, res.ID, api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree}); err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(res.ID, store.Applied)
	rv, err := s.Revert(e.ctx, front, res.ID, api.RevertBody{})
	if err != nil {
		t.Fatal(err)
	}
	if r := e.get(rv.ID); strings.Contains(r.Title+r.Text, "sk-ant") || !strings.HasPrefix(r.Title, "Revert: xxx") || !strings.Contains(r.Text, KeyRedacted) {
		t.Errorf("%q %q", r.Title, r.Text)
	}
}

// A person's lists, on the front page and on a unit's, hide a key in a title
// and change no other title. The card and the record keep what was typed.
func TestAPersonsListHidesKeys(t *testing.T) {
	e, s := svcSetup(t, editLift)
	unit := api.Caller{User: "admin", From: "unit", Unit: "lift"}
	emoji := "Stop the \U0001F469\u200d\U0001F527 pump \u26a0\ufe0f" // a joiner and a selector, which an agent's title loses
	plain := "Check the authorization configuration of pump 2"       // redact takes the third word for a key
	texts := []string{plain, "Use " + antKey + "\nplease", "Use " + antKey[:24], strings.Repeat("x", 60) + " " + antKey, emoji, strings.Repeat("y", 100)}
	for _, x := range texts {
		if _, err := s.Create(e.ctx, unit, api.CreateInput{Text: x}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []api.Caller{front, unit} {
		l, err := s.List(e.ctx, c, api.ListQuery{})
		if err != nil || len(l.Requests) != len(texts) {
			t.Fatalf("%+v %v", l, err)
		}
		got := map[string]bool{}
		for _, r := range l.Requests {
			got[r.Title] = true
		}
		for _, want := range []string{plain, "Use " + KeyRedacted, "Use sk-ant-[redacted]", strings.Repeat("x", 60) + " " + KeyRedacted, emoji, strings.Repeat("y", 80)} {
			if !got[want] {
				t.Errorf("%s: no %q in %v", c.From, want, got)
			}
		}
		for _, r := range l.Requests {
			d, err := s.Get(e.ctx, front, r.ID)
			if err != nil || !slices.Contains(texts, d.Text) || d.Title != title(d.Text) {
				t.Errorf("the card: %q %q %v", d.Title, d.Text, err)
			}
		}
	}
}
