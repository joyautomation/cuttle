package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/report"
)

// leaving is b with well, which is to go to a.
type leaving struct {
	*pair
	f          *proc // b
	old, moved string
	pid        string // of well's controller
	order      goahead.Move
	told       chan report.Report // the newest report of b
}

// orders signs the go-ahead that has b let go of well.
func (l *leaving) orders(number uint64) {
	l.t.Helper()
	l.signsFor(l.old, l.moved, number, "", l.order)
}

// forgets drops what a b that has ended said last.
func (l *leaving) forgets() {
	select {
	case <-l.told:
	default:
	}
}

// hears takes b's reports in the builder's place.
func (l *leaving) hears() {
	l.t.Helper()
	l.told = make(chan report.Report, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p report.Report
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil || r.URL.Path != report.Path {
			l.t.Errorf("%s: %v", r.URL, err)
		}
		select {
		case <-l.told:
		default:
		}
		l.told <- p
		w.WriteHeader(http.StatusNoContent)
	}))
	l.t.Cleanup(srv.Close)
	l.reports(strings.TrimPrefix(srv.URL, "http://"))
}

// says waits until b reports this of well by the newest go-ahead, and gives its claim. Until then it must claim nothing.
func (l *leaving) says(why string) *report.Claim {
	l.t.Helper()
	rec, err := exec.Command("git", "--git-dir", l.server, "cat-file", "blob", "refs/reef/go:"+goahead.RecordFile).Output()
	if err != nil {
		l.t.Fatal(err)
	}
	var last report.Report
	for end := time.After(40 * time.Second); ; {
		select {
		case last = <-l.told:
		case <-end:
			l.t.Fatalf("b doesn't say %q of well, and last said %+v\n%s", why, last, l.f.out)
		}
		if last.Obeys.Hash != goahead.Hash(rec) || len(last.Leaves) != 1 || last.Leaves[0].Unit != "well" {
			continue
		}
		if x := last.Leaves[0]; x.Why == why {
			return x.Claim
		} else if x.Claim != nil {
			l.t.Fatalf("b claims well, and was to say %q: %+v", why, x.Claim)
		}
	}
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
	l.hears()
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
	p.says(contract.NoClaimNoCopy)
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
	copied := func() (b []byte, hash string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(p.state, "retain", "well.released"))
		var c struct {
			Values []byte `json:"values"`
			First  bool   `json:"first"`
			Salt   []byte `json:"salt"`
		}
		if err != nil || json.Unmarshal(b, &c) != nil || c.First || string(c.Values) != `{"tags":{"SP":71.5}}` {
			t.Fatalf("the copy: %v %s", err, b)
		}
		sum := sha256.Sum256(append(c.Salt, c.Values...))
		return b, hex.EncodeToString(sum[:])
	}
	was, hash := copied()
	claimed := p.says("")
	if claimed.Values != hash || claimed.At.IsZero() {
		t.Errorf("it claims %+v, and the copy has the hash %s", claimed, hash)
	}

	// The next start neither runs it nor makes another copy.
	p.ends(f)
	p.forgets()
	f, _ = p.follow()
	p.f = f
	waitFor(t, "b to release it once more", 60*time.Second, func() bool { return strings.Contains(f.out.String(), "well is released: it goes to a") })
	for range 10 {
		if n := runningIn(t, p.state); n != 0 {
			t.Fatalf("after a start %d controllers run", n)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if now, _ := copied(); !bytes.Equal(now, was) {
		t.Error("another copy, and so another hash")
	}
	if again := p.says(""); *again != *claimed {
		t.Errorf("it claims %+v, and before its end %+v", again, claimed)
	}

	// A new machine that joined under b's name runs nothing of well either, and can't know who does.
	p.ends(f)
	p.state = filepath.Join(p.tmp, "b-new")
	gitOut(t, p.repo, "update-ref", "refs/reef/go", gitOut(t, p.server, "rev-parse", "refs/reef/go"))
	if err := os.Remove(filepath.Join(p.tmp, "b.join")); err != nil {
		t.Fatal(err)
	}
	p.add(true, "b", "b.join")
	joined := p.asked(true, "b\n", "instance", "join", filepath.Join(p.tmp, "b.join"), "--state", p.state)
	_, token, _ := strings.Cut(joined, "REEF_TOKEN=")
	p.token = strings.Fields(token + " none")[0]
	p.forgets()
	p.f, _ = p.follow()
	p.says(contract.NoClaimNoMemory)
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
