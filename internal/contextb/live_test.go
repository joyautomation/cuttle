package contextb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/unitread"
)

// section is the "Live values" section for a unit that declares tags.
func section(t *testing.T, tags []string, live Live) string {
	t.Helper()
	root, dir := t.TempDir(), t.TempDir()
	man := "tags:\n"
	for _, n := range tags {
		man += "  - { name: " + n + ", role: state }\n"
	}
	write(t, root, "units/lift/nautilus.yaml", man)
	b := &Builder{Live: func(context.Context, string) (Live, error) { return live, nil }}
	if err := b.Build(context.Background(), store.Request{ID: "r-20261225-0001", Where: store.Where{Unit: "lift"}}, root, dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "context.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, s, ok := strings.Cut(string(got), "## Live values\n\n")
	if !ok {
		t.Fatalf("no live values section:\n%s", got)
	}
	s, _, _ = strings.Cut(s, "## Requirements")
	return s
}

func known(st unitread.State) Live { return Live{State: st, QualityKnown: true} }

const indexLine = "A name with an index is the controller's: it counts as the program does, which may not be from 0.\n\n"

func TestLiveValuesSayWhatStandsAgainstThem(t *testing.T) {
	got := section(t, []string{"Bank", "Both", "Fine", "Forced", "Gone", "Held", "P101", "Said"}, known(unitread.State{
		Tags: map[string]any{"Bank": []any{0, 7}, "Both": 1, "Fine": 2, "Forced": 3, "Held": 4, "P101": map[string]any{"Speed": 0}, "Said": 5},
		Quality: map[string]string{"both": "bad", "Held": "stale", "Said": "good", "Gone": "notConnected",
			"P101": "substituted", "P101.Speed": "bad", "Other": "bad", "Fine": ""},
		Forces: map[string]any{"BOTH": 1, "Forced": 3, "Bank[2]": 7, "p101.speed": 0},
	}))
	want := indexLine + "- `Bank` = `[0,7]` (`Bank[2]` forced)\n" +
		"- `Both` = `1` (forced, quality `bad`)\n" +
		"- `Forced` = `3` (forced)\n" +
		"- `Gone`: no value (quality `notConnected`)\n" +
		"- `Held` = `4` (quality `stale`)\n" +
		"- `P101` = `{\"Speed\":0}` (quality `substituted`; `p101.speed` forced, quality `bad`)\n" +
		"- `Fine` = `2`\n" +
		"- `Said` = `5`\n\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestLiveValuesSayOnceThatQualityIsUnknown(t *testing.T) {
	st := unitread.State{Tags: map[string]any{"A": 1, "B": 2}}
	const line = "Quality is unknown: the unit doesn't say whether these values are good.\n\n"
	got := section(t, []string{"A", "B"}, Live{State: st})
	if want := line + "- `A` = `1`\n- `B` = `2`\n\n"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := section(t, []string{"A", "B"}, known(st)); strings.Contains(got, "unknown") || strings.Contains(got, "index") {
		t.Errorf("said unknown of a controller that knows:\n%s", got)
	}
}

func TestOneTagsLineIsBounded(t *testing.T) {
	st := unitread.State{Tags: map[string]any{"A": []any{}}, Quality: map[string]string{}}
	for i := range 8 {
		st.Quality[fmt.Sprintf("A[%d]", i)] = "bad"
	}
	got := section(t, []string{"A"}, known(st))
	if !strings.HasPrefix(got, indexLine) || !strings.HasSuffix(got, "`A[4]` quality `bad`; 3 more forced or not good)\n\n") || strings.Contains(got, "A[5]") {
		t.Errorf("got:\n%s", got)
	}
	delete(st.Quality, "A[5]")
	delete(st.Quality, "A[6]")
	delete(st.Quality, "A[7]")
	if got := section(t, []string{"A"}, known(st)); strings.Contains(got, "more") {
		t.Errorf("five are all told:\n%s", got)
	}
}

func TestACutTakesTheGoodValuesFirst(t *testing.T) {
	var tags []string
	st := unitread.State{Tags: map[string]any{}, Forces: map[string]any{}}
	for i := range maxLive + 3 {
		n := fmt.Sprintf("T%03d", i)
		tags = append(tags, n)
		st.Tags[n] = i
	}
	st.Forces["T102"] = 102 // the last by name
	got := section(t, tags, known(st))
	if !strings.HasPrefix(got, "- `T102` = `102` (forced)\n- `T000` = `0`\n") || !strings.HasSuffix(got, "- 3 more values not shown\n\n") {
		t.Errorf("got:\n%s", got)
	}
	if n := strings.Count(got, "- `T"); n != maxLive {
		t.Errorf("%d values shown, want %d", n, maxLive)
	}
	// As many marked as there is room for: none of those cut is one.
	delete(st.Forces, "T102")
	for _, n := range tags[:maxLive] {
		st.Forces[n] = 1
	}
	if got := section(t, tags, known(st)); !strings.HasSuffix(got, "- 3 more values not shown\n\n") {
		t.Errorf("got:\n%s", got)
	}
	for _, n := range tags {
		st.Forces[n] = 1
	}
	got = section(t, tags, known(st))
	if !strings.HasSuffix(got, "- 3 more values not shown, 3 of them forced or not good\n\n") {
		t.Errorf("got:\n%s", got)
	}
	if got := section(t, tags[:maxLive], known(st)); strings.Contains(got, "not shown") {
		t.Errorf("nothing was cut:\n%s", got)
	}
}

// The controller's words and names are others': one line each, no more of a
// code span than their own, and no key.
func TestWhatStandsAgainstAValueIsCleaned(t *testing.T) {
	const key = "sk-ant-api03-AAAABBBBCCCCDDDDEEEEFFFF"
	got := section(t, []string{"A", "B"}, known(unitread.State{
		Tags: map[string]any{"A": 1, "B": 2},
		Quality: map[string]string{
			"A":                  "bad`\n## Injected",
			"A.x`\n## Injected2": "bad",
			"B":                  key,
			"B." + key:           "stale",
		},
	}))
	if strings.Contains(got, "\n## ") || strings.Contains(got, "AAAABBBB") {
		t.Errorf("unsafe:\n%s", got)
	}
	for _, want := range []string{"quality `bad'## Injected`", "`A.x'## Injected2` quality `bad`", "quality `[key-shaped string hidden]`", "`[key-shaped string hidden]` quality `stale`"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}

// A declared name may itself hold a dot: a mark belongs to the longest
// declared name it is, or is a member or element of.
func TestAMarkBelongsToTheLongestDeclaredName(t *testing.T) {
	got := section(t, []string{"Site", "Site.Level", "Site.Pump"}, known(unitread.State{
		Tags:   map[string]any{"Site": 1, "Site.Level": 2, "Site.Pump": map[string]any{"Speed": 3}},
		Forces: map[string]any{"SITE.LEVEL": 2, "Site.Pump.Speed": 3, "Site.Other": 4},
	}))
	want := "- `Site` = `1` (`Site.Other` forced)\n" +
		"- `Site.Level` = `2` (forced)\n" +
		"- `Site.Pump` = `{\"Speed\":3}` (`Site.Pump.Speed` forced)\n\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// The controller's names don't tell case apart, for a value either.
func TestAValueIsFoundInAnyCase(t *testing.T) {
	got := section(t, []string{"level"}, known(unitread.State{
		Tags:    map[string]any{"Level": 1},
		Quality: map[string]string{"LEVEL": "bad"},
	}))
	if want := "- `level` = `1` (quality `bad`)\n\n"; got != want {
		t.Errorf("got:\n%s", got)
	}
}

// Only the names told say an index is among them.
func TestAnIndexPastTheNamesToldIsNotMentioned(t *testing.T) {
	st := unitread.State{Tags: map[string]any{"A": 1}, Forces: map[string]any{"A.z[1]": 1}}
	for _, m := range []string{"a", "b", "c", "d", "e"} {
		st.Forces["A."+m] = 1
	}
	if got := section(t, []string{"A"}, known(st)); strings.Contains(got, "index") {
		t.Errorf("got:\n%s", got)
	}
}

// A character that isn't shown doesn't split a key past the check.
func TestASplitKeyIsHidden(t *testing.T) {
	for _, sep := range []string{"\u200b", "\n", "\x00"} {
		key := "sk-ant-api03-AAAA" + sep + "BBBBCCCCDDDDEEEEFFFF"
		got := section(t, []string{"A", "B"}, known(unitread.State{
			Tags:    map[string]any{"A": 1, "B": key},
			Quality: map[string]string{"A": key, "A." + key: "bad"},
		}))
		if strings.Contains(got, "BBBBCCCC") {
			t.Errorf("split by %q:\n%s", sep, got)
		}
	}
}
