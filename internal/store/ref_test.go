package store

import (
	"strings"
	"testing"
)

func TestRefValid(t *testing.T) {
	good := []string{"a", "gap-1", "plant/lift-station/req-7.2", "x_y", "a.b", strings.Repeat("a", MaxRefID), "./a", "a/"}
	for _, id := range good {
		if err := (Ref{Kind: RefReefGap, ID: id}).Valid(); err != nil {
			t.Errorf("%q: %v", id, err)
		}
	}
	bad := []string{"", strings.Repeat("a", MaxRefID+1), "..", "a/../b", "a..b", "A", "gap 1", "gap\n1", "gap-1\n", "\ngap-1", "gap-1\r",
		"gap\r1", "gap:1", "gap\x00", "gap\t1", "é", "gap#1", "gap x", "Cuttle-Approved-By: x", "a\\b", "~a"}
	for _, id := range bad {
		if err := (Ref{Kind: RefReefGap, ID: id}).Valid(); err == nil {
			t.Errorf("%q: accepted", id)
		}
	}
	for _, k := range []RefKind{"", "reef", "REEF-GAP", "reef-gap ", "other"} {
		if err := (Ref{Kind: k, ID: "gap-1"}).Valid(); err == nil {
			t.Errorf("kind %q: accepted", k)
		}
	}
}

func TestValidRefs(t *testing.T) {
	r := func(id string) Ref { return Ref{Kind: RefReefGap, ID: id} }
	if err := ValidRefs(nil); err != nil {
		t.Error(err)
	}
	var ten []Ref
	for i := 0; i < MaxRefs; i++ {
		ten = append(ten, r(strings.Repeat("a", i+1)))
	}
	if err := ValidRefs(ten); err != nil {
		t.Error(err)
	}
	if err := ValidRefs(append(ten, r("b"))); err == nil {
		t.Error("11 refs accepted")
	}
	if err := ValidRefs([]Ref{r("a"), r("a")}); err == nil {
		t.Error("a duplicate accepted")
	}
	if err := ValidRefs([]Ref{r("a"), r("..")}); err == nil {
		t.Error("a bad ref among good ones accepted")
	}
	if got := r("gap-1").String(); got != "reef-gap:gap-1" {
		t.Errorf("String: %q", got)
	}
}
