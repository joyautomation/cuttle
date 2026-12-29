package serve

import (
	"context"
	"os"
	"path/filepath"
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
}
