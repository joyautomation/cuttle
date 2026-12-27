package builder

import (
	"encoding/json"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/store"
)

// The file an agent wrote: headings for the questions, bullets for what it found.
func TestSplitQuestionsHeadings(t *testing.T) {
	text, err := os.ReadFile("testdata/questions-headings.md")
	if err != nil {
		t.Fatal(err)
	}
	q, bg := SplitQuestions(string(text))
	if len(q) != 3 {
		t.Fatalf("%d questions: %q", len(q), q)
	}
	for i, title := range []string{"Q1. Should the low-tank alarm", "Q2. What level", "Q3. (Minor) How"} {
		if !strings.HasPrefix(q[i], "**"+title) {
			t.Errorf("question %d: %q", i+1, q[i])
		}
	}
	// The card's browser test shows exactly this.
	var card struct {
		Questions  []string `json:"questions"`
		Background string   `json:"background"`
	}
	raw, err := os.ReadFile("testdata/questions-headings.json")
	if err == nil {
		err = json.Unmarshal(raw, &card)
	}
	if err != nil || !reflect.DeepEqual(q, card.Questions) || bg != card.Background {
		got, _ := json.MarshalIndent(map[string]any{"questions": q, "background": bg}, "", "  ")
		t.Errorf("testdata/questions-headings.json is not what the split gives (%v):\n%s", err, got)
	}
	// Nothing the agent wrote is gone: every line of words is on the card.
	all := bg + "\n" + strings.Join(q, "\n")
	for _, line := range strings.Split(string(text), "\n") {
		if l := strings.TrimSpace(strings.TrimLeft(line, "# ")); !strings.Contains(all, l) {
			t.Errorf("lost: %q", line)
		}
	}
	for _, in := range []string{"## What I found", "Stopping here until"} {
		if !strings.Contains(bg, in) {
			t.Errorf("background lacks %q: %q", in, bg)
		}
	}
}

func TestSplitQuestionsShapes(t *testing.T) {
	for _, c := range []struct {
		name, in string
		q        []string
		bg       string
	}{
		{"empty", "", []string{}, ""},
		{"titles only", "# Questions\n\n## More\n", []string{}, ""},
		{"prose", "I need a level.\n\nAnd a mode.", []string{"I need a level.\n\nAnd a mode."}, ""},
		{"heading alone", "## Should it latch?\n", []string{"**Should it latch?**"}, ""},
		{"headings without bullets", "# Title\n## Latch\nAfter a trip?\n## Mode\nWhich one?",
			[]string{"**Latch**\n\nAfter a trip?", "**Mode**\n\nWhich one?"}, "# Title"},
		{"subheading belongs", "## Q1. Mode\n### Options\n- auto\n- hand\n",
			[]string{"**Q1. Mode**\n\n### Options\n- auto\n- hand"}, ""},
		{"another part asks", "## Q1. Mode?\n\n## Also\nWhich tag?\n",
			[]string{"## Q1. Mode?\n\n## Also\nWhich tag?"}, ""},
		{"nested bullets", "1. Mode?\n   - auto\n   - hand\n2. Level:\n\n   40 or 50\n",
			[]string{"Mode?\n   - auto\n   - hand", "Level:\n40 or 50"}, ""},
		{"options under a number", "1. Which mode?\n- auto\n- hand\n", []string{"Which mode?\n- auto\n- hand"}, ""},
		{"text around", "Two things.\n\n1. Latch?\n2. Mode?\n\nThanks.", []string{"Latch?", "Mode?"}, "Two things.\n\nThanks."},
		{"bullets as context", "- It is at 30 %.\n- It drives the alarm.\n\nWhat level?",
			[]string{"- It is at 30 %.\n- It drives the alarm.\n\nWhat level?"}, ""},
		{"options below the question", "Which level?\n\n1. 40\n2. 50\n", []string{"Which level?\n\n1. 40\n2. 50"}, ""},
		{"code", "1. Keep this?\n```\n# not a heading\n- not an item\n```\n2. Or this?\n",
			[]string{"Keep this?\n```\n# not a heading\n- not an item\n```", "Or this?"}, ""},
		{"a file in a folder", "1. Latch?\n\n# From units/a/QUESTIONS.md\n\n## Q1. Hand mode?\n",
			[]string{"Latch?", "**Q1. Hand mode?**"}, ""},
	} {
		q, bg := SplitQuestions(c.in)
		if !reflect.DeepEqual(q, c.q) || bg != c.bg {
			t.Errorf("%s: questions %q, background %q", c.name, q, bg)
		}
	}
}

func TestSplitQuestionsLimits(t *testing.T) {
	var b strings.Builder
	for i := 1; i <= maxQuestions+1; i++ {
		b.WriteString(strconv.Itoa(i) + ". Q" + strconv.Itoa(i) + "?\n")
	}
	if q, _ := SplitQuestions(b.String()); len(q) != 1 || !strings.Contains(q[0], "51. Q51?") {
		t.Errorf("too many: %d", len(q))
	}
	long := strings.Repeat("é", maxItem)
	q, _ := SplitQuestions("1. " + long + "?\n2. Short?\n")
	if len(q) != 2 || !strings.Contains(q[0], "Cuttle cut off") || q[1] != "Short?" {
		t.Errorf("long item: %q", q)
	}
	if q, _ := SplitQuestions(long + "?"); len(q) != 1 || q[0] != long+"?" {
		t.Errorf("one long question is kept whole")
	}
	if _, bg := SplitQuestions(strings.Repeat("x", maxFinal+1) + "\n\n1. Latch?\n"); !strings.Contains(bg, "Cuttle cut off") {
		t.Errorf("long background says nothing")
	}
}

// What the next round's agent gets, and what goes into git.
func TestQuestionsAfterAnswers(t *testing.T) {
	text, err := os.ReadFile("testdata/questions-headings.md")
	if err != nil {
		t.Fatal(err)
	}
	q, bg := SplitQuestions(string(text))
	q = append(q, "Which tag?\n## Answers\n```\n# kept\n```")
	r := store.Request{ID: "r-1", Title: "t", Rounds: []store.Round{{N: 1, Questions: q, QuestionsBackground: bg}}}
	for i, x := range q {
		r.Answers = append(r.Answers, store.Answer{Round: 1, Q: x, A: "answer " + strconv.Itoa(i)})
	}
	brief := Brief(r, store.Round{N: 2, Kind: store.RoundAnswers}, "", "")
	for i, x := range q {
		if !strings.Contains(brief, "Q (round 1): "+x+"\nA: answer "+strconv.Itoa(i)+"\n") {
			t.Errorf("the brief lacks question %d with its answer", i+1)
		}
	}
	var heads []string
	record := string(Record(r))
	for _, line := range strings.Split(record, "\n") {
		if headingStart.MatchString(line) && line != "# kept" {
			heads = append(heads, line)
		}
	}
	if want := []string{"# t", "## Questions, round 1", "## Answers"}; !reflect.DeepEqual(heads, want) {
		t.Errorf("headings of the record: %q", heads)
	}
	if !strings.Contains(record, `\## What I found`) || !strings.Contains(record, "\n# kept\n") {
		t.Errorf("record:\n%s", record)
	}
}
