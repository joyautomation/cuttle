package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
)

// leaving is b with well, which is to go to a.
type leaving struct {
	*pair
	f          *proc // b
	old, moved string
	pid        string // of well's controller
	order      goahead.Move
}

// orders signs the go-ahead that has b let go of well.
func (l *leaving) orders(number uint64) {
	l.t.Helper()
	l.signsFor(l.old, l.moved, number, "", l.order)
}

// saves has well's controller have saved v.
func (l *leaving) saves(v string) {
	l.t.Helper()
	if err := os.WriteFile(filepath.Join("/proc", l.pid, "cwd", "retain.json"), []byte(v), 0o600); err != nil {
		l.t.Fatal(err)
	}
}

// newLeaving has b run well, whose saved file is damaged, and be told to let go of it. It runs on then.
func newLeaving(t *testing.T) *leaving {
	t.Helper()
	l := &leaving{pair: newPairWith(t, followedSystem, []string{"well"}, map[string]string{"units/well/nautilus.yaml": "name: well\nretain:\n  file: retain.json\n"}),
		order: goahead.Move{Unit: "well", From: "b", To: "a", State: goahead.Ordered}}
	l.signed()
	l.ends(l.builder)
	l.old = gitOut(t, l.repo, "rev-parse", "main")
	l.moved = l.commitWith(strings.Replace(followedSystem, "{unit: well, on: b}", "{unit: well, on: a}", 1), l.old)
	l.add(true, "b", "b.join")
	l.join()
	l.f, _ = l.follow()
	waitFor(t, "well to run on b", 60*time.Second, func() bool { return runningIn(t, l.state) == 1 })
	l.pid, l.goesOn = pidsIn(t, l.state)[0], true
	l.saves(`{"tags":{"SP"`)
	l.orders(20)
	waitFor(t, "b to say that well runs on", 60*time.Second, func() bool {
		return strings.Contains(l.f.out.String(), "well is to go to a, and isn't released")
	})
	if said := l.f.out.String(); !strings.Contains(said, "retain.json is damaged") || !strings.Contains(said, "runs on here") {
		t.Errorf("it doesn't say why: %s", said)
	}
	return l
}

// b runs well, and the go-ahead orders it to a. It runs on while what it saved can't be copied. Then it is stopped with the
// copy, and isn't started again here.
func TestAnInstanceLetsGoOfAUnit(t *testing.T) {
	p := newLeaving(t)
	f := p.f
	// The file is whole again, and nobody has asked once more.
	p.saves(`{"tags":{"SP":71.5}}`)
	for range 15 { // more than one question to the git server each
		if got := pidsIn(t, p.state); len(got) != 1 || got[0] != p.pid {
			t.Fatalf("well didn't run on: %v, not %s", got, p.pid)
		}
		time.Sleep(200 * time.Millisecond)
	}

	p.orders(21)
	waitFor(t, "well to be released", 60*time.Second, func() bool { return strings.Contains(f.out.String(), "well is released: it goes to a") })
	if n := runningIn(t, p.state); n != 0 {
		t.Fatalf("%d controllers run", n)
	}
	copied := func() (b []byte) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(p.state, "retain", "well.released"))
		var c struct {
			Values []byte `json:"values"`
			First  bool   `json:"first"`
		}
		if err != nil || json.Unmarshal(b, &c) != nil || c.First || string(c.Values) != `{"tags":{"SP":71.5}}` {
			t.Fatalf("the copy: %v %s", err, b)
		}
		return b
	}
	was := string(copied())

	// The next start neither runs it nor makes another copy.
	p.ends(f)
	f, _ = p.follow()
	waitFor(t, "b to release it once more", 60*time.Second, func() bool { return strings.Contains(f.out.String(), "well is released: it goes to a") })
	for range 10 {
		if n := runningIn(t, p.state); n != 0 {
			t.Fatalf("after a start %d controllers run", n)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if string(copied()) != was {
		t.Error("another copy, and so another hash")
	}
}

// serve is started again while the file is still damaged: well is down then, and b says so, and not that it runs on.
func TestADamagedUnitIsDownAfterARestart(t *testing.T) {
	p := newLeaving(t)
	p.ends(p.f)
	f, page := p.follow()
	waitFor(t, "b to say that well isn't released", 60*time.Second, func() bool { return strings.Contains(f.out.String(), "well is to go to a, and isn't released") })
	if said := f.out.String(); strings.Contains(said, "runs on here") || strings.Contains(said, "well is released") || !strings.Contains(said, "it was stopped, and its saved values can't be copied") {
		t.Errorf("it says: %s", said)
	}
	if n := runningIn(t, p.state); n != 0 {
		t.Errorf("%d controllers run", n)
	}
	us := p.status(page).Units
	if len(us) != 1 || us[0].Unit != "well" || us[0].Commit != "" || us[0].Healthy || us[0].LastApply == nil || us[0].LastApply.OK || us[0].LastApply.Untouched ||
		!strings.Contains(us[0].LastApply.Error, "it was stopped") {
		t.Errorf("the page has: %+v", us)
	}
}
