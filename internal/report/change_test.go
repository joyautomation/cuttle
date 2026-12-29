package report

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
)

var (
	merge = strings.Repeat("3", 40) // after old, before cur
	alien = strings.Repeat("9", 40) // the builder doesn't have it
	well  = []contract.Elsewhere{{Unit: "well", On: "b"}}
)

// history is old, merge, cur.
func history(_ context.Context, commit, before string) (bool, error) {
	at := map[string]int{old: 1, merge: 2, cur: 3}
	if at[commit] == 0 || at[before] == 0 {
		return false, errors.New("no such commit")
	}
	return at[commit] >= at[before], nil
}

func (d *desk) change(away []contract.Elsewhere) ([]api.ReportedChange, []string) {
	return d.Changes(context.Background())(merge, away)
}

func TestWhatIsSaidOfAChange(t *testing.T) {
	out := []contract.Elsewhere{{Unit: "well", On: "b", Removed: true}}
	noWell := func(d *desk) { delete(d.homes, "well") }
	for name, c := range map[string]struct {
		unit   Unit
		number uint64
		away   []contract.Elsewhere
		set    func(d *desk)
		want   string
		on     bool
	}{
		"the change itself":                {Unit{Commit: merge, Healthy: true}, 42, well, nil, api.ChangeRuns, true},
		"a later version":                  {Unit{Commit: cur, Healthy: true}, 42, well, nil, api.ChangeRuns, true},
		"not on the newest go-ahead":       {Unit{Commit: merge, Healthy: true}, 41, well, nil, api.ChangeRuns, true},
		"refused what came later":          {Unit{Commit: merge, Healthy: true, Refused: cur}, 42, well, nil, api.ChangeRuns, true},
		"not healthy":                      {Unit{Commit: merge}, 42, well, nil, api.ChangeUnhealthy, false},
		"before it":                        {Unit{Commit: old, Healthy: true}, 41, well, nil, api.ChangeWithout, false},
		"refused it":                       {Unit{Commit: old, Healthy: true, Refused: merge}, 42, well, nil, api.ChangeRefused, false},
		"refused a later one":              {Unit{Commit: old, Healthy: true, Refused: cur}, 42, well, nil, api.ChangeRefused, false},
		"refused one before it":            {Unit{Commit: old, Healthy: true, Refused: old}, 42, well, nil, api.ChangeWithout, false},
		"refused it and is down":           {Unit{Refused: merge}, 42, well, nil, api.ChangeRefused, false},
		"down":                             {Unit{}, 42, well, nil, api.ChangeDown, false},
		"not there yet":                    {Unit{}, 41, well, nil, api.ChangeWithout, false},
		"a version from nowhere":           {Unit{Commit: alien, Healthy: true}, 42, well, nil, api.ChangeUnknown, false},
		"taken out later, and still runs":  {Unit{Commit: cur, Healthy: true}, 42, well, noWell, api.ChangeRuns, false},
		"moved later, and still runs":      {Unit{Commit: cur, Healthy: true}, 42, well, func(d *desk) { d.homes["well"] = "c" }, api.ChangeRuns, false},
		"taken out later":                  {Unit{}, 42, well, noWell, api.ChangeGone, false},
		"the change takes it out":          {Unit{}, 42, out, noWell, api.ChangeGone, false},
		"it is to go and isn't told yet":   {Unit{Commit: old, Healthy: true}, 41, out, noWell, api.ChangeStill, false},
		"it is to go and runs, up to date": {Unit{Commit: cur, Healthy: true}, 42, out, noWell, api.ChangeStill, false},
		"it is down and may start again":   {Unit{}, 41, out, noWell, api.ChangeWithout, false},
	} {
		d := newDesk(t)
		if c.set != nil {
			c.set(d)
		}
		p := good(1)
		c.unit.Unit = "well"
		p.Obeys.Number, p.Units = c.number, []Unit{c.unit}
		if got := d.send("b", p); got != 204 {
			t.Fatal(name, got)
		}
		said, on := d.change(c.away)
		if len(said) != 1 || said[0].State != c.want || said[0].Commit != c.unit.Commit || said[0].Heard != api.HeardNow || said[0].At == nil || said[0].Removed != c.away[0].Removed {
			t.Errorf("%s: %+v", name, said)
		}
		if want := map[bool][]string{true: {"b"}}[c.on]; !reflect.DeepEqual(on, want) {
			t.Errorf("%s: on %v", name, on)
		}
	}
}

// "Reported running" is said only while nothing speaks against it.
func TestReportedRunningNeedsAll(t *testing.T) {
	c := func() Report {
		p := good(1)
		p.Instance, p.Units = "c", []Unit{{Unit: "tank", Commit: merge, Healthy: true}}
		return p
	}
	both := append([]contract.Elsewhere{{Unit: "tank", On: "c"}}, well...)
	for name, x := range map[string]struct {
		do   func(d *desk)
		want []string
	}{
		"both say so":          {func(d *desk) { d.send("c", c()) }, []string{"b", "c"}},
		"one never spoke":      {func(d *desk) {}, nil},
		"one isn't well":       {func(d *desk) { p := c(); p.Units[0].Healthy = false; d.send("c", p) }, nil},
		"one speaks for both":  {func(d *desk) { p := good(2); p.Units = append(p.Units, c().Units...); d.send("b", p) }, nil},
		"one doesn't obey":     {func(d *desk) { p := c(); p.State = Refused; d.send("c", p) }, nil},
		"one waits":            {func(d *desk) { p := c(); p.State = Waiting; d.send("c", p) }, nil},
		"one gets nothing new": {func(d *desk) { p := c(); p.State = Trouble; d.send("c", p) }, []string{"b", "c"}},
		"silent":               {func(d *desk) { d.send("c", c()); d.at = d.at.Add(silentAfter) }, nil},
		"the builder started":  {func(d *desk) { d.send("c", c()); d.open() }, nil},
		"a newer form": {func(d *desk) {
			d.send("c", c())
			p := c()
			p.V = 2
			d.send("c", p)
		}, nil},
		"two programs": {func(d *desk) {
			for i, id := range []string{"c", "d", "c"} {
				p := c()
				p.Boot, p.Seq = strings.Repeat(id, 32), uint64(i+1)
				d.send("c", p)
			}
		}, nil},
		"one is out":          {func(d *desk) { d.send("c", c()); delete(d.signed.Commits, "c") }, nil},
		"nothing can be read": {func(d *desk) { d.send("c", c()); d.see("c"); d.err = errors.New("git") }, nil},
		"system.yaml is unread": {func(d *desk) {
			d.send("c", c())
			d.Homes = func(context.Context, string) (map[string]string, error) { return nil, errors.New("bad yaml") }
		}, []string{"b", "c"}},
	} {
		d := newDesk(t)
		d.send("b", good(1))
		x.do(d)
		said, on := d.change(both)
		if !reflect.DeepEqual(on, x.want) || len(said) != 2 {
			t.Errorf("%s: %v %+v", name, on, said)
		}
	}
	// By b's word c's unit is nowhere.
	d := newDesk(t)
	p := good(1)
	p.Units = append(p.Units, Unit{Unit: "tank", Commit: merge, Healthy: true})
	d.send("b", p)
	if said, on := d.change(both[:1]); on != nil || said[0] != (api.ReportedChange{Unit: "tank", On: "c", Heard: api.HeardNever}) {
		t.Errorf("%v %+v", on, said)
	}
	if d.change(well); len(d.afterOf) == 0 {
		t.Error("no answer of git is kept")
	}
}

// A report in a newer form is all that is said of the instance, also when it is the first one.
// Nothing from before it is, until a report can be read again.
func TestAChangeAndANewerForm(t *testing.T) {
	d := newDesk(t)
	newer := good(2)
	newer.V = 2
	want := api.ReportedChange{Unit: "well", On: "b", Newer: true, Heard: api.HeardNever}
	d.send("b", newer)
	if said, on := d.change(well); on != nil || len(said) != 1 || said[0] != want {
		t.Errorf("the first one: %v %+v", on, said)
	}
	d.send("b", good(1))
	if said, on := d.change(well); len(on) != 1 || said[0].Newer || said[0].State != api.ChangeRuns {
		t.Errorf("one that can be read: %v %+v", on, said)
	}
	d.send("b", newer)
	for range 2 {
		said, on := d.change(well)
		if on != nil || len(said) != 1 || !said[0].Newer || said[0].State != "" || said[0].Commit != "" {
			t.Errorf("after one that could be read: %v %+v", on, said)
		}
		d.at = d.at.Add(silentAfter)
	}
}

// Two boxes with one token take turns. A restart is no second box, and nor is a report that
// was held up on its way.
func TestTwoProgramsAsOne(t *testing.T) {
	d := newDesk(t)
	say := func(id string, seq uint64) int {
		p := good(seq)
		p.Boot = strings.Repeat(id, 32)
		return d.send("b", p)
	}
	twice := func() bool { return d.see("b").Twice }
	say("1", 7)
	say("2", 1)
	if twice() {
		t.Error("a restart is a second box")
	}
	if got := say("1", 7); got != 409 || twice() {
		t.Errorf("a late report of the run before: %d", got)
	}
	say("3", 1)
	say("4", 1)
	if twice() {
		t.Error("three restarts are a second box")
	}
	if say("3", 2); !twice() {
		t.Error("the run before is back, and nothing is said")
	}
	d.at = d.at.Add(warnFor)
	if say("3", 3); twice() {
		t.Error("said for ever")
	}
	say("5", 1)
	d.at = d.at.Add(warnFor)
	if say("3", 4); twice() {
		t.Error("after such a time it may be a box that was off")
	}
}

func TestBackToAnOlderGoAhead(t *testing.T) {
	d := newDesk(t)
	d.signed.Term = 2
	seq := uint64(0)
	say := func(term, number uint64) bool {
		seq++
		p := good(seq)
		if p.Obeys = (Obeys{term, number, hash}); number == 0 {
			p.Obeys = Obeys{}
		}
		if got := d.send("b", p); got != 204 {
			t.Fatal(got)
		}
		return d.see("b").Back
	}
	if say(1, 90) || say(2, 40) || say(2, 42) {
		t.Error("a newer one, also of a newer key, is no way back")
	}
	if say(0, 0) {
		t.Error("none yet is no older one")
	}
	d.open() // what it had is saved
	if !say(2, 41) {
		t.Error("41 after 42")
	}
	if !say(2, 42) {
		t.Error("over with the next report")
	}
	d.at = d.at.Add(warnFor)
	if say(2, 42) {
		t.Error("said for ever")
	}
	if !say(1, 99) {
		t.Error("an older key")
	}
	if d.at = d.at.Add(warnFor); !say(1, 99) || !d.see("b").Back {
		t.Error("it is still on the older one")
	}
	d.at = d.at.Add(2 * warnFor)
	if !d.see("b").Back {
		t.Error("forgotten while it is silent on the older one")
	}
	// A number that was never signed doesn't stay as the newest one.
	say(2, 5000)
	d.at = d.at.Add(warnFor)
	if say(2, 42) {
		t.Error("held against a number that nobody signed")
	}
}

func TestClockOff(t *testing.T) {
	for off, want := range map[time.Duration]int{0: 0, 80 * time.Second: 0, -80 * time.Second: 0, 7*time.Minute + 10*time.Second: 7, -2 * time.Hour: -120, 2 * time.Minute: 2} {
		d := newDesk(t)
		p := good(1)
		p.Sent = d.at.Add(2*time.Second + off)
		d.send("b", p)
		d.at = d.at.Add(time.Hour) // silence isn't a wrong clock
		if got := d.see("b").ClockOff; got != want {
			t.Errorf("%s: %d", off, got)
		}
		d.open()
		if got := d.see("b").ClockOff; got != want {
			t.Errorf("%s, after a restart: %d", off, got)
		}
	}
}

func TestUnknownVersions(t *testing.T) {
	d := newDesk(t)
	p := good(1)
	p.Units = []Unit{{Unit: "pump", Commit: old, Healthy: true}, {Unit: "well", Commit: alien, Healthy: true}}
	d.send("b", p)
	if us := d.see("b").Units; us[0].Unknown || !us[1].Unknown {
		t.Errorf("%+v", us)
	}
}

// Who can't be counted on to read a newer system.yaml.
func TestTooOld(t *testing.T) {
	d := newDesk(t)
	ask := func(version int) []string {
		got, err := d.TooOld(context.Background(), version, []string{"b", "new"})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := ask(2); !reflect.DeepEqual(got, []string{"b", "c", "new"}) {
		t.Errorf("nobody reported: %v", got)
	}
	d.send("b", good(1)) // from a Cuttle that doesn't know the field
	if got := ask(2); !reflect.DeepEqual(got, []string{"b", "c", "new"}) {
		t.Errorf("no field: %v", got)
	}
	if got := ask(1); len(got) != 0 {
		t.Errorf("version 1: %v", got)
	}
	p := good(2)
	p.Reads = 2
	d.send("b", p)
	d.open()
	d.at = d.at.Add(1000 * time.Hour)
	if got := ask(2); !reflect.DeepEqual(got, []string{"c", "new"}) {
		t.Errorf("b said it long ago: %v", got)
	}
	if got := ask(3); len(got) != 3 {
		t.Errorf("version 3: %v", got)
	}
	d.err = errors.New("git")
	if _, err := d.TooOld(context.Background(), 2, nil); err == nil {
		t.Error("no go-ahead can be read, and nobody is too old")
	}
}
