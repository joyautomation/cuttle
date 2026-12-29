package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
)

// rangeDir is a unit's folder whose manifest has tags.
func rangeDir(t *testing.T, tags string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nautilus.yaml"), []byte("name: u\ntags:\n"+tags), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestWhichOldValuesAreOutsideTheirRange(t *testing.T) {
	rs, err := readRanges(rangeDir(t, "  - { name: Both, min: 0, max: 40.5 }\n  - { name: Least, min: -5 }\n  - { name: Most, max: 1e6 }\n  - { name: Zero, max: 0 }\n  - { name: None, init: 3 }\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tag, was, want string }{
		{"Both", "0", ""}, {"Both", "40.5", ""}, {"Both", "40.6", "0 to 40.5"}, {"Both", "-0.1", "0 to 40.5"}, {"bOTH", "90", "0 to 40.5"},
		{"Least", "-5", ""}, {"Least", "1e30", ""}, {"Least", "-5.5", "at least -5"},
		{"Most", "1000000", ""}, {"Most", "-1e30", ""}, {"Most", "1000001", "at most 1000000"},
		{"Zero", "0", ""}, {"Zero", "1", "at most 0"},
		{"None", "1e30", ""}, {"Unknown", "1e30", ""},
		{"Both", "null", ""}, {"Both", "true", ""}, {"Both", `"90"`, ""}, {"Both", `{"Hi":90}`, ""},
	} {
		got := ""
		if r := rs.outside(tagPut(c.tag, c.was, "")); r != nil {
			got = r.String()
		}
		if got != c.want {
			t.Errorf("%s at %s: %q, want %q", c.tag, c.was, got, c.want)
		}
	}
	var none *ranges
	if none.bars(tagPut("Both", "90", "")) != "" {
		t.Error("without ranges a value is barred")
	}
	for _, place := range [][]string{{"members", "Both", "Both"}, {"locals", "Main", "Both"}} {
		if rs.outside(PutValue{Name: "Both", Place: place, Was: raw("90")}) != nil {
			t.Errorf("%v has the range of a tag", place)
		}
	}
}

// Main can get another range after the approval. The value then stays out at the start, and the
// others go in.
func TestARangeThatChangedAfterTheApproval(t *testing.T) {
	saved := `{"tags":{"SP":44,"Same":90,"Other":1,"Moved":5}}`
	vs := []PutValue{tagPut("SP", "71.5", "44"), tagPut("Same", "90", "7"), tagPut("Other", "2", "1"), tagPut("Moved", "90", "4")}
	rs, err := readRanges(rangeDir(t, "  - { name: SP, max: 40 }\n  - { name: Same, max: 40 }\n  - { name: Moved, max: 40 }\n"))
	if err != nil {
		t.Fatal(err)
	}
	out, lines, notes, err := putBack([]byte(saved), vs, rs)
	if err != nil || string(out) != `{"tags":{"Moved":5,"Other":2,"SP":44,"Same":90}}` || len(notes) != 1 {
		t.Errorf("%s, %+v, %v", out, notes, err)
	}
	got := map[string]string{}
	for _, l := range lines {
		for _, n := range l.Names {
			got[n] = l.Kind
		}
	}
	for n, want := range map[string]string{"SP": contract.PutRange, "Same": contract.PutDone, "Other": contract.PutDone, "Moved": contract.PutChanged} {
		if got[n] != want {
			t.Errorf("%s is %s, want %s", n, got[n], want)
		}
	}
}

// The same through a start: the version's own manifest counts, and nothing is said to be lost.
func TestTheStartLooksAtTheRangesItself(t *testing.T) {
	s := lostBoth(t)
	export := s.h.Export
	s.h.Export = func(ctx context.Context, commit, dir string) error {
		err := export(ctx, commit, dir)
		if err != nil || commit != "c4" {
			return err
		}
		f, err := os.OpenFile(filepath.Join(dir, "units", "u", "nautilus.yaml"), os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = f.WriteString("\ntags:\n  - { name: SP, max: 40 }\n")
		return err
	}
	if err := s.chooses("SP", "Pulses"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	if ua := s.reverts("c4", "c3", nil); !ua.OK || ua.Lost != nil {
		t.Errorf("%+v, lost %+v", ua, ua.Lost)
	}
	if got := s.has(); got != `{"tags":{"Pulses":9007199254740993,"SP":86420}}` {
		t.Errorf("it started on %s", got)
	}
	if got := s.became(); got != contract.PutDone+" Pulses, "+contract.PutRange+" SP" {
		t.Errorf("became: %s", got)
	}
	if got := string(s.h.withPutBack("u", "c4", []byte(`{"tags":{"SP":86420}}`))); got != `{"tags":{"Pulses":9007199254740993,"SP":86420}}` {
		t.Errorf("the start is said to have had %s", got)
	}
}

// What the version has can't be read: a number that can have a range stays out, and says why.
func TestTheStartCannotReadTheRanges(t *testing.T) {
	s := lostBoth(t)
	export := s.h.Export
	s.h.Export = func(ctx context.Context, commit, dir string) error {
		err := export(ctx, commit, dir)
		if err != nil || commit != "c4" {
			return err
		}
		p := filepath.Join(dir, "units", "u", "nautilus.yaml")
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(p, append(b, "\ntag-files: [gone.yaml]\n"...), 0o644)
	}
	if err := s.chooses("SP", "Pulses"); err != nil {
		t.Fatal(err)
	}
	s.h.UsePutBack("u", "r-1", "c4", approvedAt)
	if ua := s.reverts("c4", "c3", nil); !ua.OK || ua.Lost != nil {
		t.Errorf("%+v, lost %+v", ua, ua.Lost)
	}
	if got := s.has(); got != `{"tags":{"SP":86420}}` {
		t.Errorf("it started on %s", got)
	}
	if got := s.became(); got != contract.PutUnread+" Pulses SP" {
		t.Errorf("became: %s", got)
	}
	if got := string(s.h.withPutBack("u", "c4", []byte(`{"tags":{"SP":86420}}`))); got != `{"tags":{"SP":86420}}` {
		t.Errorf("the start is said to have had %s", got)
	}
	unread := &ranges{unread: true}
	for _, v := range []PutValue{tagPut("Lim", `{"Hi":1}`, ""), {Name: "P.SP", Place: []string{"members", "P", "SP"}, Was: raw("1")}} {
		if unread.bars(v) != "" {
			t.Errorf("%s has no range and stays out", v.Name)
		}
	}
}

func TestRangesInTagFiles(t *testing.T) {
	dir := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const files = "tags:\n  - { name: Own, max: 1 }\ntag-files: [tags.yaml, ./sub/../sub/more.yaml, empty.yaml]\n"
	put("u/nautilus.yaml", files)
	put("u/tags.yaml", "- { name: One, role: setpoint, type: REAL, min: 0, max: 40 }\n- { name: Free, init: 1 }\n")
	put("u/sub/more.yaml", "- { name: Two, min: 5 }\n")
	put("u/empty.yaml", "")
	put("out.yaml", "- { name: Out, max: 1 }\n")
	u := filepath.Join(dir, "u")
	rs, err := readRanges(u)
	if err != nil {
		t.Fatal(err)
	}
	for tag, want := range map[string]string{"Own": "at most 1", "One": "0 to 40", "Two": "at least 5", "Free": ""} {
		got := ""
		for _, was := range []string{"-90", "90"} {
			if r := rs.outside(tagPut(tag, was, "")); r != nil {
				got = r.String()
			}
		}
		if got != want {
			t.Errorf("%s has the range %q, want %q", tag, got, want)
		}
	}
	if err := os.Symlink("../out.yaml", filepath.Join(u, "link.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("tags.yaml", filepath.Join(u, "in.yaml")); err != nil {
		t.Fatal(err)
	}
	put("u/big.yaml", "- { name: Big, max: 1 }\n#"+strings.Repeat("x", maxRegular))
	for _, f := range []string{"gone.yaml", "../out.yaml", filepath.Join(dir, "out.yaml"), "link.yaml", "in.yaml", "sub", "big.yaml", "nautilus.yaml"} {
		put("u/nautilus.yaml", "tag-files: [tags.yaml, "+f+"]\n")
		if rs, err := readRanges(u); err == nil || rs != nil {
			t.Errorf("%s is read", f)
		}
	}
}

// naut only asks whether a number is below the one limit or above the other.
func TestLimitsThatAreNoNumber(t *testing.T) {
	rs, err := readRanges(rangeDir(t, "  - { name: NoMin, min: .nan, max: 10 }\n  - { name: Nan, min: .nan, max: .nan }\n  - { name: Far, min: 0, max: .inf }\n"+
		"  - { name: Open, min: -.inf, max: .inf }\n  - { name: Up, min: .inf }\n  - { name: Down, min: 0, max: -.inf }\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ tag, was, want string }{
		{"NoMin", "-1e300", ""}, {"NoMin", "11", "at most 10"}, {"Nan", "5", ""}, {"Far", "1e300", ""}, {"Far", "-1", "at least 0"},
		{"Open", "-1e300", ""}, {"Up", "1e300", "no number is in it"}, {"Down", "5", "no number is in it"},
	} {
		got := ""
		if r := rs.outside(tagPut(c.tag, c.was, "")); r != nil {
			got = r.String()
			if _, err := json.Marshal(r); err != nil {
				t.Errorf("%s: the answer with it would be empty: %v", c.tag, err)
			}
		}
		if got != c.want {
			t.Errorf("%s at %s: %q, want %q", c.tag, c.was, got, c.want)
		}
	}
}

func TestInitialValuesInTagFiles(t *testing.T) {
	dir := rangeDir(t, "  - { name: Own, role: setpoint, init: 1 }\ntag-files: [tags.yaml]\n")
	if _, ok := writtenInits(dir); ok {
		t.Error("without its tag file the initial values are known")
	}
	if err := os.WriteFile(filepath.Join(dir, "tags.yaml"), []byte("- { name: Wait, role: setpoint, init: T#5s }\n- { name: In, role: input, init: 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, ok := writtenInits(dir); !ok || len(got) != 2 || got["Own"] != 1.0 || got["Wait"] != "T#5s" {
		t.Errorf("%v %v", got, ok)
	}
}

// A file that the list names again, however it is written, is read once, at its last place.
func TestATagFileNamedAgainIsReadOnce(t *testing.T) {
	dir := rangeDir(t, "  []\ntag-files: [a.yaml, b.yaml"+strings.Repeat(", ./a.yaml", 50)+", c.yaml]\n")
	for name, text := range map[string]string{"a.yaml": "- { name: One, max: 1 }\n", "b.yaml": "- { name: One, max: 2 }\n", "c.yaml": "- { name: One, max: 3 }\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ts, err := readTags(dir)
	if err != nil || len(ts) != 3 || *ts[0].Max != 2 || *ts[1].Max != 1 || *ts[2].Max != 3 {
		t.Errorf("%v, %d tags", err, len(ts))
	}
}

// One reading has one allowance, and no more tag files than system takes, whatever they are called.
func TestTheTagFilesOfOneReadingAreBounded(t *testing.T) {
	var keys strings.Builder
	for i := range 10000 {
		fmt.Fprintf(&keys, "    k%d: 1\n", i)
	}
	big := "- name: a\n  init: &a\n" + keys.String() + "- {name: b, init: *a}\n"
	for name, c := range map[string]struct {
		n    int
		text string
		want string // in the error, "" for none
	}{
		"fifty small ones": {50, "- {name: a}\n", ""},
		"fifty-one":        {51, "- {name: a}\n", "nautilus.yaml: tag-files names 51 files, and 50 is the most"},
		"large ones":       {10, big, "t4.tags: too much to read"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			list := "tag-files:\n"
			for i := range c.n {
				list += fmt.Sprintf("- t%d.tags\n", i)
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("t%d.tags", i)), []byte(c.text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "nautilus.yaml"), []byte(list), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := readTags(dir)
			if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("%v, want %q", err, c.want)
			}
		})
	}
}

// What naut keys by tag name is read, at a real site's size.
func TestRangesOfAManifestKeyedByTag(t *testing.T) {
	var b strings.Builder
	b.WriteString("tags: [{ name: Own, max: 1 }]\ntag-meta:\n")
	for i := range 2500 {
		fmt.Fprintf(&b, "  k%d: { description: a pump }\n", i)
	}
	b.WriteString("target:\n  logix:\n    definitions:\n      tags:\n")
	for i := range 5000 {
		fmt.Fprintf(&b, "        k%d: a\n", i)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nautilus.yaml"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if ts, err := readTags(dir); err != nil || len(ts) != 1 {
		t.Errorf("%v, %d tags", err, len(ts))
	}
}
