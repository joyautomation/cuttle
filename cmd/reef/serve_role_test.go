package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/system"
	"github.com/joyautomation/reef/internal/unitmoves"
)

// namedHistory is a history that answers each question with its own name.
type namedHistory string

func (s namedHistory) Changes(context.Context, string, string) (map[string][]string, error) {
	return nil, errors.New(string(s) + " changes")
}

func (s namedHistory) Gaps(context.Context, string, string, string) ([]reconcile.Gap, error) {
	return nil, errors.New(string(s) + " gaps")
}

func (s namedHistory) LinkCuts(context.Context, string, string) (map[string][]string, error) {
	return nil, errors.New(string(s) + " cuts")
}

func (s namedHistory) UnitTree(context.Context, string, string) (string, error) {
	return "", errors.New(string(s) + " tree")
}

func (s namedHistory) UnitsAt(context.Context, string) (map[string]map[string]bool, error) {
	return nil, errors.New(string(s) + " units")
}

func (s namedHistory) Homes(context.Context, string) (map[string]map[string]bool, error) {
	return nil, errors.New(string(s) + " homes")
}

func (s namedHistory) versions() versions {
	return versions{func(context.Context, string, string) error { return errors.New(string(s) + " export") }, s,
		func(context.Context) (unitmoves.Held, error) {
			return unitmoves.Held{Record: goahead.Record{Instances: []goahead.Instance{{Name: "a"}},
				Moves: []goahead.Move{{Unit: "u", From: "a", To: string(s)}}}}, nil
		}}
}

// All that the units ask about versions goes to the role that the instance has now, also when the role changes
// while they ask; what began before that ends with the role it began with.
func TestTheUnitsAskTheRoleOfNow(t *testing.T) {
	nauts := &serve.NautHost{}
	inst := &instance.Instance{Nauts: nauts, Rec: &reconcile.Reconciler{Host: nauts}}
	inst.Name, inst.StateDir = "a", t.TempDir()
	if err := unitmoves.MarkFor(inst.StateDir, unitmoves.Box{}, goahead.Record{Moves: []goahead.Move{{Unit: "u"}}}); err != nil {
		t.Fatal(err)
	}
	r := newRoleVersions(namedHistory("follower").versions())
	r.give(nauts, inst)
	ctx := t.Context()
	ask := map[string]func() error{
		"export": func() error { return nauts.Export(ctx, "c", "d") },
		"gaps":   func() error { _, err := nauts.Gaps(ctx, "a", "b", "u"); return err },
		"homes": func() error {
			err := nauts.MayStart(ctx, "stays", "c")
			_, last, _ := strings.Cut(fmt.Sprint(err), "can't be read: ")
			return errors.New(last)
		},
		"order": func() error { // u went to another one by it
			_, last, _ := strings.Cut(fmt.Sprint(nauts.MayStart(ctx, "u", "c")), "it went from here to ")
			to, _, _ := strings.Cut(last, ",")
			return errors.New(to + " order")
		},
		"tree": func() error { _, err := inst.UnitTree(ctx, "c", "u"); return err },
		"cuts": func() error { _, err := inst.Rec.Cuts(ctx, "a", "b"); return err },
		"changes": func() error {
			_, err := nauts.Changes(ctx, "a", "b")
			if _, rec := inst.Rec.Changes(ctx, "a", "b"); rec == nil || err == nil || rec.Error() != err.Error() && rec.Error() != "builder changes" {
				t.Errorf("the host is told %v, the reconciler after it %v", err, rec)
			}
			return err
		},
	}
	all := func(who string) {
		t.Helper()
		for what, f := range ask {
			if err := f(); err == nil || err.Error() != who+" "+what {
				t.Errorf("%s asks %v, want the %s", what, err, who)
			}
		}
	}
	all("follower")

	// one export is under way when the role changes
	began, goOn, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	slow := namedHistory("follower").versions()
	slow.Export = func(context.Context, string, string) error {
		close(began)
		<-goOn
		return errors.New("follower export")
	}
	r.turn(slow)
	go func() { ended <- nauts.Export(ctx, "c", "d") }()
	<-began

	stop := make(chan struct{})
	var asking, once sync.WaitGroup
	for what, f := range ask {
		if what == "export" {
			continue
		}
		once.Add(1)
		asking.Go(func() {
			for n := 0; ; n++ {
				if err := f(); err == nil || err.Error() != "follower "+what && err.Error() != "builder "+what {
					t.Errorf("%s: %v", what, err)
				}
				if n == 0 {
					once.Done()
				}
				select {
				case <-stop:
					return
				default:
				}
			}
		})
	}
	once.Wait()
	r.turn(namedHistory("builder").versions())
	all("builder")
	close(stop)
	asking.Wait()
	close(goOn)
	if err := <-ended; err.Error() != "follower export" {
		t.Errorf("the export that was under way: %v", err)
	}
}

// Who may run its units as a builder: by the signed go-ahead, and by the file only without one.
func TestWhoCanServe(t *testing.T) {
	sys, err := system.Parse([]byte("version: 1\ninstances: [{name: a}, {name: b}]\nroles: [{role: builder, on: a}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		leader, name string
		ok           bool
	}{{"", "a", true}, {"", "b", false}, {"b", "b", true}, {"b", "a", true}, {"b", "c", false}} {
		if err := canServe(sys, c.leader, c.name); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

// The go-ahead that this builder signed is its own, whatever its name was then, and that of a builder that took over isn't.
func TestWhoseGoAheadTheBuilderHolds(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	if err := gitws.Init(ctx, filepath.Join(dir, "repo.git")); err != nil {
		t.Fatal(err)
	}
	repo, err := gitws.Open(ctx, filepath.Join(dir, "repo.git"), filepath.Join(dir, "git"), nil)
	if err != nil {
		t.Fatal(err)
	}
	held := ofBuilder(&deps{Repo: repo}).Held
	if h, err := held(ctx); err != nil || h.Mine || len(h.Record.Instances) != 0 {
		t.Errorf("none: %+v %v", h, err)
	}
	for _, c := range []struct {
		ref, builder string
		mine         bool
	}{{"go", "old-name", true}, {"replaced-by", "b", false}} {
		key, err := goahead.NewKey(c.builder, "")
		if err != nil {
			t.Fatal(err)
		}
		rec, sig, err := key.Sign(goahead.Record{Term: 1, Number: 1, At: "2027-01-02T03:04:05Z", Complete: true,
			Instances: []goahead.Instance{{Name: c.builder, Commit: strings.Repeat("1", 40), Files: strings.Repeat("2", 64)}}})
		if err != nil {
			t.Fatal(err)
		}
		oid, err := repo.WriteGoAhead(ctx, rec, sig, nil)
		if err == nil {
			err = repo.SetGoRef(ctx, c.ref, oid)
		}
		if err != nil {
			t.Fatal(err)
		}
		if h, err := held(ctx); err != nil || h.Mine != c.mine || h.Record.Builder != c.builder {
			t.Errorf("%s: %+v %v", c.ref, h, err)
		}
	}
}
