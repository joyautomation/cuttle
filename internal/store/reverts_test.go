package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	rv1 = "r-20261212-0001"
	rv2 = "r-20261212-0002"
)

func TestARevertListIsReadWholeOrNotAtAll(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{rv1, []string{rv1}},
		{rv2 + " " + rv1, []string{rv2, rv1}},
		{rv1 + " " + rv2, []string{rv1, rv2}}, // main has the order
		{"", nil},
		{" ", nil},
		{rv1 + " ", nil},
		{" " + rv1, nil},
		{rv2 + "  " + rv1, nil},
		{rv2 + "," + rv1, nil},
		{rv2 + "\n" + rv1, nil},
		{rv2 + "\t" + rv1, nil},
		{rv1 + " " + rv1, nil},
		{rv2 + " " + rv1 + " " + rv2, nil},
		{rv2 + " x", nil},
		{rv2 + " ../" + rv1, nil},
	} {
		got, err := RevertList(c.text).IDs()
		if !slices.Equal(got, c.want) || (err == nil) != (c.want != nil) || err != nil && !errors.Is(err, ErrRevertList) {
			t.Errorf("%q: %q %v, want %q", c.text, got, err, c.want)
		}
	}
	if got := Reverts(rv2, rv1); got != RevertList(rv2+" "+rv1) || !got.Names(rv1) || !got.Names(rv2) || got.Names("") || got.Names("r-20261212") {
		t.Errorf("%q", got)
	}
	if RevertList("").Names("") || Reverts() != "" {
		t.Error("no revert names something")
	}
}

// The file of a revert of one request has what it always had. A list, also a bad one, stays as it
// is through a write, and a bad one doesn't keep the others from being read.
func TestARevertListInTheFile(t *testing.T) {
	f := open(t)
	for _, text := range []string{rv1, rv2 + " " + rv1, rv2 + "  " + rv1, "what"} {
		r, err := f.CreateNew(Request{Title: "x", Text: "x", By: "ana", State: Queued, RevertOf: RevertList(text)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Update(r.ID, func(x *Request) error { x.Title = "y"; return nil }); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(f.dir, r.ID+".json"))
		if want, _ := json.Marshal(text); err != nil || !strings.Contains(string(b), "\n  \"revert_of\": "+string(want)+",\n") {
			t.Errorf("%q: %v\n%s", text, err, b)
		}
		if got, err := f.Get(r.ID); err != nil || got.RevertOf != RevertList(text) {
			t.Errorf("%q: %q %v", text, got.RevertOf, err)
		}
	}
	r, err := f.CreateNew(Request{Title: "x", Text: "x", By: "ana", State: Queued})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.dir, r.ID+".json")); strings.Contains(string(b), "revert_of") {
		t.Errorf("no revert: %s", b)
	}
	if all, err := f.List(); err != nil || len(all) != 5 {
		t.Errorf("%d %v", len(all), err)
	}
}
