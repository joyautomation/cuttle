package system

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/contract"
)

const two = `version: 1
instances: [{name: plc-1}, {name: plc-2}]
assign: [{unit: lift, on: plc-1}, {unit: pump, on: plc-2}]
roles: [{role: builder, on: plc-1}]
`

func TestOneUnitOneInstanceAndOneBuilder(t *testing.T) {
	one := "version: 1\ninstances: [{name: plc-1}]\n"
	for name, c := range map[string]struct{ in, want, builder string }{
		"one instance, no role":        {one, "", "plc-1"},
		"one instance, role twice":     {one + "roles: [{role: builder, on: plc-1}, {role: builder, on: plc-1}]\n", "", "plc-1"},
		"two with a builder":           {two, "", "plc-1"},
		"a unit on two":                {strings.Replace(two, "unit: pump", "unit: lift", 1), `unit "lift" is assigned to "plc-1" and to "plc-2": a unit runs on one instance`, ""},
		"two builders":                 {strings.Replace(two, "roles: [", "roles: [{role: builder, on: plc-2}, ", 1), "the builder is on plc-2 and plc-1: only one", ""},
		"two instances and no builder": {strings.Replace(two, "roles: [{role: builder, on: plc-1}]", "", 1), "there are 2 instances and none is the builder", ""},
	} {
		s, err := Parse([]byte(c.in))
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want == "" && s.Builder() != c.builder:
			t.Errorf("%s: builder %q", name, s.Builder())
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: err=%v, want containing %q", name, err, c.want)
		}
	}
}

func TestCanServe(t *testing.T) {
	s, err := Parse([]byte(two))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"plc-1": "",
		"plc-2": `instance "plc-2" (CUTTLE_INSTANCE) is not the builder, "plc-1" is`,
		"PLC-1": `no instance is named "PLC-1" (CUTTLE_INSTANCE). It names: plc-1, plc-2`,
		"":      `no instance is named ""`,
	} {
		err := s.CanServe(name)
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), "system.yaml: "+want) {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestElsewhere(t *testing.T) {
	sys := func(assign string) *System {
		s, err := Parse([]byte("version: 1\ninstances: [{name: a}, {name: b}, {name: c}]\nroles: [{role: builder, on: a}]\nassign: [" + assign + "]\n"))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	base := "{unit: here, on: a}, {unit: far, on: b}"
	on := func(unit, instance string) contract.Elsewhere { return contract.Elsewhere{Unit: unit, On: instance} }
	off := func(unit, instance string) contract.Elsewhere {
		return contract.Elsewhere{Unit: unit, On: instance, Removed: true}
	}
	for name, c := range map[string]struct {
		prev, next, touched string
		away                []contract.Elsewhere
		local               bool
	}{
		"nothing runs it":            {base, base, "", nil, false},
		"only here":                  {base, base, "here", nil, true},
		"only elsewhere":             {base, base, "far", []contract.Elsewhere{on("far", "b")}, false},
		"both":                       {base, base, "here far", []contract.Elsewhere{on("far", "b")}, true},
		"assigned elsewhere":         {"{unit: here, on: a}", base, "", []contract.Elsewhere{on("far", "b")}, false},
		"taken off elsewhere":        {base, "{unit: here, on: a}", "", []contract.Elsewhere{off("far", "b")}, false},
		"moved away from here":       {base, "{unit: here, on: b}, {unit: far, on: b}", "", []contract.Elsewhere{on("here", "b")}, true},
		"moved here":                 {base, "{unit: here, on: a}, {unit: far, on: a}", "", []contract.Elsewhere{off("far", "b")}, true},
		"moved between two others":   {base, "{unit: here, on: a}, {unit: far, on: c}", "", []contract.Elsewhere{on("far", "c"), off("far", "b")}, false},
		"taken off here":             {base, "{unit: far, on: b}", "", nil, true},
		"a unit nobody is assigned":  {base, base, "spare", nil, false},
		"a file that every unit has": {base, base, "here far spare", []contract.Elsewhere{on("far", "b")}, true},
	} {
		away, local := Elsewhere(sys(c.prev), sys(c.next), "a", func(u string) bool { return strings.Contains(" "+c.touched+" ", " "+u+" ") })
		if !reflect.DeepEqual(away, c.away) || local != c.local {
			t.Errorf("%s: %v %v, want %v %v", name, away, local, c.away, c.local)
		}
	}
	// Without a readable system.yaml before the change, only what it touches is named.
	if away, _ := Elsewhere(nil, sys(base), "a", func(string) bool { return false }); away != nil {
		t.Errorf("no prev: %v", away)
	}
}

func TestUnassigned(t *testing.T) {
	sys := func(assign string) *System {
		s, err := Parse([]byte("version: 1\ninstances: [{name: a}, {name: b}]\nroles: [{role: builder, on: a}]\nassign: [" + assign + "]\n"))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	both, one := "{unit: here, on: a}, {unit: far, on: b}", "{unit: here, on: a}"
	for name, c := range map[string]struct {
		prev    *System
		next    string
		changed []string
		there   bool
		want    []string
	}{
		"assigned, here and elsewhere":  {sys(both), both, []string{"here", "far"}, true, nil},
		"nobody's":                      {sys(both), both, []string{"z", "b", "here"}, true, []string{"b", "z"}},
		"nobody's, removed":             {sys(both), both, []string{"z"}, false, []string{"z"}},
		"taken off and removed":         {sys(both), one, []string{"far"}, false, nil},
		"taken off and changed":         {sys(both), one, []string{"far"}, true, []string{"far"}},
		"taken off, none of it changed": {sys(both), one, nil, true, []string{"far"}},
		"no system.yaml before":         {nil, both, []string{"z", "far"}, true, []string{"z"}},
	} {
		got, err := Unassigned(c.prev, sys(c.next), c.changed, func(string) (bool, error) { return c.there, nil })
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v (%v)", name, got, c.want, err)
		}
	}
	if _, err := Unassigned(sys(both), sys(one), nil, func(string) (bool, error) { return false, errors.New("git") }); err == nil {
		t.Error("a repo that can't be read passes")
	}
}
