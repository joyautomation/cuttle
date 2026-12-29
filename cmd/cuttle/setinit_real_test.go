package main

// New initial values that a person ticks over the saved ones, through a whole cuttle serve with the
// real naut: there and back, with a kill in the apply, and with a change that fails.

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
)

// kept are the lift's saved values on the card of id, by name, once Cuttle has checked it.
func (l *realLift) kept(id string) map[string]api.LostValue {
	l.t.Helper()
	l.until(id, store.Review)
	waitFor(l.t, "the check of "+id, time.Minute, func() bool {
		d := l.c.detail(id)
		return len(d.Saved) == 1 && d.Saved[0].Why != contract.SavedChecking
	})
	st, b := l.c.do("GET", "/_cuttle/api/requests/"+id+"/lost", "", nil)
	var r api.LostResponse
	if st != http.StatusOK || json.Unmarshal(b, &r) != nil {
		l.t.Fatalf("the values: %d %s", st, b)
	}
	out := map[string]api.LostValue{}
	for _, v := range r.Units["lift"].Values {
		out[v.Name] = v
	}
	return out
}

// starts approves id with a tick for the new initial value of each of names.
func (l *realLift) starts(id string, vs map[string]api.LostValue, names ...string) {
	l.t.Helper()
	d := l.c.detail(id)
	a := api.ApproveBody{Round: d.Round, Commit: d.Commit, Tree: d.Tree}
	for _, n := range names {
		if vs[n].Tick == "" {
			l.t.Fatalf("%s can't be ticked: %+v", n, vs[n])
		}
		a.PutBack = append(a.PutBack, vs[n].Tick)
	}
	b, _ := json.Marshal(a)
	if st, out := l.c.do("POST", "/_cuttle/api/requests/"+id+"/approve", "application/json", strings.NewReader(string(b))); st != http.StatusOK {
		l.t.Fatalf("approve: %d %s", st, out)
	}
}

func wantSet(t *testing.T, d api.Detail, kind, names string) {
	t.Helper()
	u := d.Apply.Units[0]
	if got := staysIn(u.SetInit); got != kind+": "+names || u.PutBack != nil {
		t.Errorf("the result says %q, and of old values %+v", got, u.PutBack)
	}
}

func TestTickedInitialValuesThereAndBack(t *testing.T) {
	t.Parallel()
	l := realLiftWithProgram(t, agentMovesInits, staysManifest, staysProgram)
	defer func() { l.down() }()
	l.write(`{"name":"P101.SpeedSP","value":71.5}`)
	l.saved("61.5", "71.5")
	var change string
	l.c, change = l.fileRequestText("make the lift faster")
	vs := l.kept(change)
	for n, v := range vs {
		if other := v.Kind == contract.StaysOther; other == (v.Tick != "") {
			t.Errorf("%s: %+v", n, v)
		}
	}
	l.starts(change, vs, "Still", "Setpoint", "P101.SpeedSP", "Flag")
	d := l.until(change, store.Applied)
	wantSet(t, d, contract.PutDone, "Flag P101.SpeedSP Setpoint Still")
	stay := ""
	if u := d.Apply.Units[0]; u.Lost != nil || u.Stays == nil {
		t.Errorf("lost %+v, stays %+v", u.Lost, u.Stays)
	} else {
		stay = staysIn(u.Stays.Lines)
	}
	if !strings.HasPrefix(stay, "stays-init: NoType P102.SpeedSP Prog Rng Whole; stays-other: ") {
		t.Errorf("what wasn't ticked: %s", stay)
	}
	for _, c := range []struct{ want, got string }{
		{"75", l.tag("tags", "Still")}, {"55", l.tag("tags", "Setpoint")}, {"58", l.tag("tags", "P101", "SpeedSP")}, {"true", l.tag("tags", "Flag")},
		{"4", l.tag("tags", "Whole")}, {"50", l.tag("tags", "P102", "SpeedSP")}, {"33", l.tag("tags", "Same")},
	} {
		if c.got != c.want {
			t.Errorf("the lift has %s, want %s", c.got, c.want)
		}
	}
	resp, err := http.Get("http://" + nautAddr(t, l.one()) + "/api/parameters")
	if err != nil {
		t.Fatal(err)
	}
	var ps struct {
		Parameters []struct{ Name, State string } `json:"parameters"`
	}
	b := json.NewDecoder(resp.Body).Decode(&ps)
	resp.Body.Close()
	in := 0
	for _, p := range ps.Parameters {
		if slices.Contains([]string{"Still", "Setpoint", "P101.SpeedSP", "Flag"}, p.Name) {
			if in++; p.State != "in-step" {
				t.Errorf("naut says that %s is %s", p.Name, p.State)
			}
		}
	}
	if in != 4 {
		t.Errorf("naut lists %d of them: %+v %v", in, ps, b)
	}
	l.noChoiceLeft()
	clean := func(what, s string) {
		for _, v := range []string{"61.5", "71.5"} {
			if strings.Contains(s, v) {
				t.Errorf("%s gives %s away", what, v)
			}
		}
	}
	clean("main", gitOut(t, l.repo, "log", "-p", "main"))
	clean("the log", l.srv.out.String())
	for _, p := range []string{"requests", "twin", "gate", "export", filepath.Join("retain", "lift.inits")} {
		filepath.WalkDir(filepath.Join(l.state, p), func(p string, e fs.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				b, _ := os.ReadFile(p)
				clean(p, string(b))
			}
			return nil
		})
	}

	// The revert has the old initial value for what was ticked, and nothing to say of the rest.
	l.saved(`"Still": 75`, `"Setpoint": 55`)
	time.Sleep(6 * time.Second) // Cuttle copies what the unit saves every 5 s
	l.login()
	st, out := l.c.do("POST", "/_cuttle/api/requests/"+change+"/revert", "application/json", nil)
	var made api.CreateResponse
	if st != http.StatusCreated || json.Unmarshal(out, &made) != nil {
		t.Fatalf("revert: %d %s", st, out)
	}
	vs = l.kept(made.ID)
	var names []string
	for n, v := range vs {
		if v.Tick != "" {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	if want := []string{"Flag", "P101.SpeedSP", "Setpoint", "Still"}; !reflect.DeepEqual(names, want) || vs["Still"].Was != "75" || vs["Still"].Started != "70" {
		t.Errorf("the revert offers %v: %+v", names, vs)
	}
	l.starts(made.ID, vs, "Still")
	wantSet(t, l.until(made.ID, store.Applied), contract.PutDone, "Still")
	if a, b := l.tag("tags", "Still"), l.tag("tags", "Setpoint"); a != "70" || b != "55" {
		t.Errorf("after the revert Still is %s and Setpoint %s", a, b)
	}
}

// Cuttle is killed just after the approval of a change that is no revert.
func TestATickedInitialValueSurvivesAKill(t *testing.T) {
	t.Parallel()
	l := realLiftWithProgram(t, agentMovesInits, staysManifest, staysProgram)
	defer func() { l.down() }()
	l.saved("61.5")
	l.login()
	_, change := l.fileRequestText("make the lift faster")
	l.starts(change, l.kept(change), "Setpoint")
	l.srv.cmd.Process.Kill()
	<-l.srv.done
	l.up()
	l.login()
	wantSet(t, l.until(change, store.Applied), contract.PutDone, "Setpoint")
	if v := l.tag("tags", "Setpoint"); v != "55" {
		t.Errorf("the setpoint is %s, want 55", v)
	}
	l.noChoiceLeft()
}

// The change's version faults, so the lift has the saved value again.
func TestAChangeThatFailsTakesTheTickedInitialValueWithIt(t *testing.T) {
	t.Parallel()
	const reads = "Out := Few[REAL_TO_INT(Trip)];"
	l := realLiftWithProgram(t, "#!/bin/sh\ncd units/lift || exit 1\nsed -i 's/^Out := .*/"+reads+"/' main.st\nsed -i 's/init: 5.0/init: 6.0/' nautilus.yaml\necho '@cost 0.01'\n",
		putManifest, strings.Replace(putProgram, reads, "Out := Trip;", 1))
	defer func() { l.down() }()
	l.write(`{"name":"Old","value":8.5}`)
	l.write(`{"name":"Trip","value":99}`)
	l.saved(`"Old": 8.5`, `"Trip": 99`)
	l.login()
	_, change := l.fileRequestText("make the lift faster")
	l.starts(change, l.kept(change), "Old")
	d := l.until(change, store.ApplyFailed)
	if !d.Apply.Units[0].RolledBack {
		t.Fatalf("%+v", d.Apply.Units[0])
	}
	wantSet(t, d, contract.PutUndone, "Old")
	if v := l.tag("tags", "Old"); v != "8.5" {
		t.Errorf("Old is %s, want 8.5", v)
	}
	l.noChoiceLeft()
}
