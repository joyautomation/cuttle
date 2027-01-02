package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/report"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/system"
)

// A report every 15 s is no news for the pages, and an instance that falls silent is.
func TestUntickedReports(t *testing.T) {
	st := func(heard string, at time.Time, unit string) api.InstanceStatus {
		return api.InstanceStatus{Instances: []api.ReportedInstance{{Name: "b", Heard: heard, At: &at, Units: []api.ReportedUnit{{Unit: "well", State: unit}}}}}
	}
	now := time.Now()
	first := st(api.HeardNow, now, api.ReportedRuns)
	same := func(b api.InstanceStatus) bool { return reflect.DeepEqual(unticked(first), unticked(b)) }
	if !same(st(api.HeardNow, now.Add(15*time.Second), api.ReportedRuns)) {
		t.Error("a report with nothing new is news")
	}
	if same(st(api.HeardOnce, now, api.ReportedRuns)) || same(st(api.HeardNow, now, api.ReportedDown)) {
		t.Error("a change isn't news")
	}
	if once := st(api.HeardOnce, now, ""); unticked(once).Instances[0].At == nil || first.Instances[0].At == nil {
		t.Error("the time is gone where it is shown, or from the status itself")
	}
}

// A builder that has signed nothing yet is told from one whose go-ahead can't be read.
func TestSignedOf(t *testing.T) {
	if _, err := signedOf(goahead.Record{}, fmt.Errorf("x: %w", remote.ErrNoGoAhead)); !errors.Is(err, report.ErrNoneSigned) {
		t.Errorf("none yet: %v", err)
	}
	other := errors.New("x")
	if _, err := signedOf(goahead.Record{}, other); err != other {
		t.Errorf("unread: %v", err)
	}
	s, err := signedOf(goahead.Record{Builder: "a", Number: 3, Instances: []goahead.Instance{{Name: "b", Commit: "c1"}}}, nil)
	if err != nil || s.Builder != "a" || s.Number != 3 || len(s.Commits) != 1 || s.Commits["b"] != "c1" {
		t.Errorf("%+v %v", s, err)
	}
}

func TestHomes(t *testing.T) {
	dir, work := filepath.Join(t.TempDir(), "system.git"), t.TempDir()
	if err := gitws.Init(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", work, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	version := func(yaml string) string {
		if err := os.WriteFile(filepath.Join(work, "system.yaml"), []byte(yaml), 0o644); err != nil {
			t.Fatal(err)
		}
		git("add", "-A")
		git("commit", "-qm", "x")
		git("push", "-q", dir, "main")
		return git("rev-parse", "HEAD")
	}
	const head = "version: 1\ninstances: [{name: a}, {name: b}]\nroles: [{role: builder, on: a}]\n"
	one := version(head + "assign: [{unit: lift, on: a}, {unit: well, on: b}]\n")
	two := version(head + "assign: [{unit: well, on: a}]\n")
	bad := version("version: 1\nassign: 7\n")
	repo, err := gitws.Open(t.Context(), dir, t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	on := homes(repo)
	for _, c := range []struct {
		commit string
		want   map[string]string
	}{
		{one, map[string]string{"lift": "a", "well": "b"}}, {two, map[string]string{"well": "a"}},
		{bad, nil}, {strings.Repeat("0", 40), nil}, {one, map[string]string{"lift": "a", "well": "b"}},
	} {
		if got, err := on(context.Background(), c.commit); !reflect.DeepEqual(got, c.want) || (err != nil) != (c.want == nil) {
			t.Errorf("%s: %v %v", c.commit, got, err)
		}
	}
}

// What an instance says of itself: its own trouble in one word, and each unit as it is.
func TestReportOf(t *testing.T) {
	for want, n := range map[string]api.Follows{
		report.OK: {}, report.Waiting: {Waiting: "x", Refused: "x", Trouble: "x"}, report.Refused: {Refused: "x", Trouble: "x"}, report.Trouble: {Trouble: "x"},
	} {
		p := reportOf(&follow.Follower{}, api.InstanceStatus{Follows: &n, Units: []api.UnitStatus{{Unit: "well", Commit: "c1", Healthy: true}, {Unit: "tank"}}}, "0.1")
		if p.State != want || p.Naut != "0.1" || p.Reads != system.Reads || p.Moves != report.KnowsMoves || !reflect.DeepEqual(p.Units, []report.Unit{{Unit: "well", Commit: "c1", Healthy: true}, {Unit: "tank"}}) {
			t.Errorf("%s: %+v", want, p)
		}
	}
	at := time.Unix(1, 0)
	p := reportOf(&follow.Follower{}, api.InstanceStatus{Follows: &api.Follows{Held: &api.HeldHere{By: "ann", At: at, Left: "c1"}, HoldUnread: "x"}}, "")
	if p.Held == nil || *p.Held != (report.Held{By: "ann", At: at, Left: "c1"}) || !p.HoldUnread {
		t.Errorf("held: %+v", p)
	}
}

func TestKnownTo(t *testing.T) {
	state := t.TempDir()
	if _, err := runnertoken.AddInstance(state, "b", false, filepath.Join(t.TempDir(), "b"), time.Now()); err != nil {
		t.Fatal(err)
	}
	known := knownTo(runnertoken.OpenInstanceRegistry(state))
	if !known("b") || known("c") {
		t.Error("b has a token and c has none")
	}
	if err := runnertoken.RevokeInstance(state, "b", time.Now()); err != nil {
		t.Fatal(err)
	}
	if known("b") {
		t.Error("a revoked token counts")
	}
	if err := os.WriteFile(filepath.Join(state, runnertoken.InstanceFileName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !known("b") {
		t.Error("a file that can't be read counts as no token")
	}
}

// Another machine is only given an address that it can open.
func TestElsewhere(t *testing.T) {
	for in, want := range map[string]bool{
		"https://reef.example": true, "http://192.168.1.5:8080": true, "http://[fd00::1]:8080": true,
		"http://127.0.0.1:8080": false, "http://127.0.0.2": false, "http://localhost:8080": false, "http://LOCALHOST": false,
		"http://[::1]:8080": false, "http://0.0.0.0:8080": false, "": false,
	} {
		if got := elsewhere(in); (got == in && in != "") != want || !want && got != "" {
			t.Errorf("%q: %q", in, got)
		}
	}
}
