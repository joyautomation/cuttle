package system

import (
	"reflect"
	"strings"
	"testing"
)

const good = `version: 1
instances:
  - name: dev-1
assign:
  - { unit: lift-station, on: dev-1 }
  - { unit: overview,     on: dev-1 }
roles:
  - { role: builder, on: dev-1 }
`

func TestParseGood(t *testing.T) {
	s, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if got := s.UnitsOn("dev-1"); !reflect.DeepEqual(got, []string{"lift-station", "overview"}) {
		t.Fatalf("units: %v", got)
	}
	if len(s.UnitsOn("other")) != 0 {
		t.Fatal("other has units")
	}
}

func TestParseRefusals(t *testing.T) {
	cases := map[string]struct{ in, want string }{
		"unknown key":      {good + "extra: 1\n", "field extra"},
		"bad version":      {strings.Replace(good, "version: 1", "version: 2", 1), "version must be 1"},
		"unknown instance": {strings.Replace(good, "on: dev-1 }\n  - { unit: overview", "on: nope }\n  - { unit: overview", 1), "unknown instance"},
		"dup instance":     {strings.Replace(good, "  - name: dev-1\n", "  - name: dev-1\n  - name: dev-1\n", 1), "declared twice"},
		"path unit":        {strings.Replace(good, "lift-station", "../x", 1), "not valid"},
		"dup assign":       {strings.Replace(good, "overview", "lift-station", 1), "twice"},
		"empty":            {"", "empty"},
		"no instances":     {"version: 1\n", "at least one"},
		"second document":  {good + "---\nversion: 1\n", "more than one"},
		"unknown role":     {strings.Replace(good, "role: builder", "role: boss", 1), "unknown role"},
		"role instance":    {strings.Replace(good, "builder, on: dev-1", "builder, on: x", 1), "unknown instance"},
	}
	for name, c := range cases {
		_, err := Parse([]byte(c.in))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err=%v, want containing %q", name, err, c.want)
		}
	}
}

// A Cuttle that reads a newer version still reads the files from before it.
func TestReadsEachVersionUpToItsOwn(t *testing.T) {
	s, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	for version, ok := range map[int]bool{-1: false, 0: false, 1: true, 2: true, 3: false} {
		s.Version = version
		if err := s.validate(2); (err == nil) != ok || !ok && !strings.Contains(err.Error(), "version must be 1 to 2") {
			t.Errorf("version %d: %v", version, err)
		}
	}
}
