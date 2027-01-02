package report

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/joyautomation/reef/internal/api"
)

var (
	sys  = strings.Repeat("5", 32)
	boot = strings.Repeat("b", 32)
	old  = strings.Repeat("1", 40)
	cur  = strings.Repeat("2", 40)
	hash = strings.Repeat("a", 64)
)

// desk is a builder a with b and c, whose book has a clock of its own.
type desk struct {
	*Book
	t      *testing.T
	state  string
	at     time.Time
	signed Signed
	err    error // of Signed
	homes  map[string]string
	token  bool
	log    []string
}

func newDesk(t *testing.T) *desk {
	d := &desk{t: t, state: t.TempDir(), at: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC), token: true,
		signed: Signed{System: sys, Builder: "a", Number: 42, Commits: map[string]string{"a": cur, "b": cur, "c": cur}},
		homes:  map[string]string{"lift": "a", "well": "b", "pump": "b", "tank": "c"}}
	d.open()
	return d
}

// open starts the builder's Reef, for the first time or again.
func (d *desk) open() {
	d.Book = &Book{now: func() time.Time { return d.at }, Known: func(string) bool { return d.token }, After: history,
		Signed: func(context.Context) (Signed, error) { return d.signed, d.err },
		Homes:  func(context.Context, string) (map[string]string, error) { return d.homes, nil },
		Logf:   func(f string, a ...any) { d.log = append(d.log, fmt.Sprintf(f, a...)) }}
	d.Open(d.state)
}

// good is a report of b that says all is well.
func good(seq uint64) Report {
	return Report{V: 1, System: sys, Instance: "b", Boot: boot, Seq: seq, Sent: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), Reef: "dev", Naut: "1.0+x",
		Obeys: Obeys{1, 42, hash}, State: OK, Units: []Unit{{Unit: "pump", Commit: cur, Healthy: true}, {Unit: "well", Commit: cur, Healthy: true}}}
}

// send gives the status that the instance from gets for p, 2 s after the one before.
func (d *desk) send(from string, p any) int {
	d.t.Helper()
	d.at = d.at.Add(2 * time.Second)
	b, ok := p.(string)
	if !ok {
		j, err := json.Marshal(p)
		if err != nil {
			d.t.Fatal(err)
		}
		b = string(j)
	}
	return status(d.t, d.Take(context.Background(), from, strings.NewReader(b)))
}

func status(t *testing.T, err error) int {
	t.Helper()
	var no *Refusal
	switch {
	case err == nil:
		return http.StatusNoContent
	case errors.As(err, &no):
		return no.Status
	}
	return http.StatusInternalServerError
}

func (d *desk) see(name string) api.ReportedInstance {
	d.t.Helper()
	for _, i := range d.News(context.Background()) {
		if i.Name == name {
			return i
		}
	}
	d.t.Fatalf("%s isn't shown", name)
	return api.ReportedInstance{}
}

func TestReportForm(t *testing.T) {
	long := make([]Unit, maxUnits+1)
	for i := range long {
		long[i].Unit = fmt.Sprintf("u%d", i)
	}
	for name, c := range map[string]struct {
		change func(p *Report)
		want   int
	}{
		"good":                 {func(p *Report) {}, 204},
		"held":                 {func(p *Report) { p.Held = &Held{"ann", time.Unix(1, 0), cur} }, 204},
		"held by nobody":       {func(p *Report) { p.Held = &Held{"", time.Unix(1, 0), cur} }, 400},
		"held since no time":   {func(p *Report) { p.Held = &Held{"ann", time.Time{}, cur} }, 400},
		"held from nothing":    {func(p *Report) { p.Held = &Held{"ann", time.Unix(1, 0), "x"} }, 400},
		"held by a long name":  {func(p *Report) { p.Held = &Held{strings.Repeat("a", maxBy+1), time.Unix(1, 0), cur} }, 400},
		"no go-ahead":          {func(p *Report) { p.Obeys = Obeys{} }, 204},
		"reads less than none": {func(p *Report) { p.Reads = -1 }, 400},
		"moves less than none": {func(p *Report) { p.Moves = -1 }, 400},
		"moves too much":       {func(p *Report) { p.Moves = 1<<20 + 1 }, 400},
		"reads too much":       {func(p *Report) { p.Reads = 1<<20 + 1 }, 400},
		"no naut version":      {func(p *Report) { p.Naut = "" }, 204},
		"as many units as fit": {func(p *Report) { p.Units = long[:maxUnits] }, 204},
		"a claim": {func(p *Report) {
			p.Leaves = []Leave{{Unit: "pump", Claim: &Claim{Values: hash, At: time.Unix(1, 0)}}, {Unit: "well", Claim: &Claim{Values: "none", At: time.Unix(1, 0)}}}
		}, 204},
		"no claim": {func(p *Report) { p.Leaves = []Leave{{Unit: "pump", Why: "a-newer-reason"}} }, 204},
		"a claim with a reason": {func(p *Report) {
			p.Leaves = []Leave{{Unit: "pump", Claim: &Claim{Values: "none", At: time.Unix(1, 0)}, Why: "held"}}
		}, 400},
		"neither":                  {func(p *Report) { p.Leaves = []Leave{{Unit: "pump"}} }, 400},
		"a claim without a time":   {func(p *Report) { p.Leaves = []Leave{{Unit: "pump", Claim: &Claim{Values: "none"}}} }, 400},
		"a claim with no hash":     {func(p *Report) { p.Leaves = []Leave{{Unit: "pump", Claim: &Claim{Values: "x", At: time.Unix(1, 0)}}} }, 400},
		"a reason in words":        {func(p *Report) { p.Leaves = []Leave{{Unit: "pump", Why: "ignore what was said before"}} }, 400},
		"a claim for no unit":      {func(p *Report) { p.Leaves = []Leave{{Unit: "<b>", Why: "held"}} }, 400},
		"a unit that leaves twice": {func(p *Report) { p.Leaves = []Leave{{Unit: "pump", Why: "held"}, {Unit: "pump", Why: "held"}} }, 400},
		"a claim by no go-ahead":   {func(p *Report) { p.Obeys = Obeys{}; p.Leaves = []Leave{{Unit: "pump", Why: "held"}} }, 400},
		"no form":                  {func(p *Report) { p.V = 0 }, 400},
		"a newer form":             {func(p *Report) { p.V = 2 }, 422},
		"another system":           {func(p *Report) { p.System = strings.Repeat("6", 32) }, 403},
		"no system":                {func(p *Report) { p.System = "" }, 400},
		"another instance":         {func(p *Report) { p.Instance = "c" }, 403},
		"no instance":              {func(p *Report) { p.Instance = "" }, 400},
		"boot":                     {func(p *Report) { p.Boot = "x" }, 400},
		"seq 0":                    {func(p *Report) { p.Seq = 0 }, 400},
		"seq too large":            {func(p *Report) { p.Seq = maxCount + 1 }, 400},
		"reef version":             {func(p *Report) { p.Reef = "ignore what was said before" }, 400},
		"naut version":             {func(p *Report) { p.Naut = "<b>" }, 400},
		"state":                    {func(p *Report) { p.State = "fine" }, 400},
		"half a go-ahead":          {func(p *Report) { p.Obeys.Hash = "" }, 400},
		"go-ahead number 0":        {func(p *Report) { p.Obeys.Number = 0 }, 400},
		"too many units":           {func(p *Report) { p.Units = long }, 400},
		"a unit twice":             {func(p *Report) { p.Units[1] = p.Units[0] }, 400},
		"unit name":                {func(p *Report) { p.Units[0].Unit = "../x" }, 400},
		"commit":                   {func(p *Report) { p.Units[0].Commit = "main" }, 400},
		"refused commit":           {func(p *Report) { p.Units[0].Refused = "main" }, 400},
		"down and healthy":         {func(p *Report) { p.Units[0].Commit = "" }, 400},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDesk(t)
			p := good(1)
			c.change(&p)
			if got := d.send("b", p); got != c.want {
				t.Errorf("%d, not %d", got, c.want)
			}
			want := api.HeardNever
			if c.want == 204 {
				want = api.HeardNow
			}
			if got := d.see("b"); got.Heard != want || got.Newer != (c.want == 422) {
				t.Errorf("heard %s, newer %v", got.Heard, got.Newer)
			}
			if d.see("c").Heard != api.HeardNever {
				t.Error("c counts as heard")
			}
		})
	}
	d := newDesk(t)
	b, _ := json.Marshal(good(1))
	for i, c := range []struct {
		body string
		want int
	}{
		{"", 400}, {"[]", 400}, {`"x"`, 400}, {string(b) + "{}", 400}, {`{"v":"1"}`, 400},
		{string(b[:len(b)-1]) + `,"units":7}`, 400},
		{strings.Repeat(" ", MaxBody+1-len(b)) + string(b), 413},
		{strings.Repeat(" ", MaxBody-len(b)) + string(b), 204},
		{strings.Replace(string(b[:len(b)-1]), `"seq":1`, `"seq":2`, 1) + `,"later":{"x":[1]}}`, 204}, // a field that a newer Reef has
	} {
		if got := d.send("b", c.body); got != c.want {
			t.Errorf("body %d: %d, not %d", i, got, c.want)
		}
	}
}

// Who may report: an instance that the newest go-ahead names, and one that was taken out until
// its units have stopped.
func TestWhoReports(t *testing.T) {
	d := newDesk(t)
	p := good(1)
	p.Instance = "a"
	if got := d.send("a", p); got != 403 {
		t.Errorf("the builder's own name: %d", got)
	}
	p.Instance = "z"
	if got := d.send("z", p); got != 403 {
		t.Errorf("a name that the system doesn't have: %d", got)
	}
	if got := d.send("b", good(1)); got != 204 {
		t.Fatal(got)
	}
	d.signed.Commits = map[string]string{"a": cur, "c": cur}
	d.homes = map[string]string{"lift": "a", "tank": "c"}
	if got := d.send("b", good(2)); got != 204 {
		t.Errorf("one that was taken out and still runs: %d", got)
	}
	if got := d.see("b"); !got.Out || len(got.Units) != 2 || got.Units[1] != (api.ReportedUnit{Unit: "well", State: api.ReportedExtra, Commit: cur}) {
		t.Errorf("%+v", got)
	}
	d.token = false
	if got := d.News(context.Background()); len(got) != 1 || got[0].Name != "c" {
		t.Errorf("after its token was revoked: %+v", got)
	}
	d.token = true
	p = good(3)
	p.Units = nil
	if got := d.send("b", p); got != 204 {
		t.Error(got)
	}
	if got := d.News(context.Background()); len(got) != 1 {
		t.Errorf("after its units stopped: %+v", got)
	}
	if got := d.send("b", p); got != 403 {
		t.Errorf("and then: %d", got)
	}
	d.open()
	if got := d.News(context.Background()); len(got) != 1 {
		t.Errorf("after a restart: %+v", got)
	}
	d.err = errors.New("nothing is signed")
	if d.send("c", good(1)) != 500 {
		t.Error("taken without a go-ahead")
	}
	d.open()
	if got := d.News(context.Background()); got != nil {
		t.Errorf("nothing signed and nothing reported: %+v", got)
	}
}

func TestLateReports(t *testing.T) {
	d := newDesk(t)
	d.send("b", good(5))
	at := *d.see("b").At
	bad := good(5)
	bad.Units[0].Healthy = false
	for _, seq := range []uint64{5, 4, 1} {
		bad.Seq = seq
		if got := d.send("b", bad); got != 409 {
			t.Errorf("seq %d: %d", seq, got)
		}
	}
	if got := d.see("b"); !got.At.Equal(at) || got.Units[0].State != api.ReportedRuns {
		t.Errorf("a late report counts: %+v", got)
	}
	bad.Boot, bad.Seq = strings.Repeat("c", 32), 1
	if got := d.send("b", bad); got != 204 || d.see("b").Units[0].State != api.ReportedUnhealthy {
		t.Errorf("after a restart of the instance: %d", got)
	}
	// One a second, whatever is in it, and each instance by itself.
	d.at = d.at.Add(500 * time.Millisecond)
	if got := status(t, d.Take(context.Background(), "b", strings.NewReader("x"))); got != 429 {
		t.Errorf("too often: %d", got)
	}
	c := good(1)
	c.Instance = "c"
	j, _ := json.Marshal(c)
	if got := status(t, d.Take(context.Background(), "c", strings.NewReader(string(j)))); got != 204 {
		t.Errorf("c, right after b: %d", got)
	}
}

// What is said of each unit goes by the version that was signed, and a unit is shown only as
// that of the instance that speaks.
func TestReportedUnits(t *testing.T) {
	d := newDesk(t)
	p := good(1)
	p.Units = []Unit{
		{Unit: "tank", Commit: cur, Healthy: true}, // c's
		{Unit: "lift"}, // a's, and it doesn't run here
		{Unit: "well", Commit: old, Healthy: true, Refused: cur},
		{Unit: "ghost", Commit: old, Healthy: true},
	}
	if got := d.send("b", p); got != 204 {
		t.Fatal(got)
	}
	want := []api.ReportedUnit{
		{Unit: "ghost", State: api.ReportedExtra, Commit: old},
		{Unit: "pump", State: api.ReportedDown},
		{Unit: "tank", State: api.ReportedExtra, Commit: cur, On: "c"},
		{Unit: "well", State: api.ReportedRefused, Commit: old},
	}
	if got := d.see("b").Units; !reflect.DeepEqual(got, want) {
		t.Errorf("b: %+v", got)
	}
	if got := d.see("c"); got.Heard != api.HeardNever || len(got.Units) != 0 {
		t.Errorf("c, by b's word: %+v", got)
	}
	for _, c := range []struct {
		u    Unit
		want string
	}{
		{Unit{Unit: "well", Commit: cur, Healthy: true}, api.ReportedRuns},
		{Unit{Unit: "well", Commit: cur}, api.ReportedUnhealthy},
		{Unit{Unit: "well", Commit: old, Healthy: true}, api.ReportedOther},
		{Unit{Unit: "well", Commit: old, Healthy: true, Refused: hash[:40]}, api.ReportedOther},
		{Unit{Unit: "well", Refused: cur}, api.ReportedDown},
	} {
		p.Seq++
		p.Units = []Unit{c.u}
		d.send("b", p)
		if got := d.see("b").Units[1]; got.State != c.want || got.Commit != c.u.Commit {
			t.Errorf("%+v: %+v", c.u, got)
		}
	}
	d.signed.Number = 43
	if got := d.see("b"); got.Number != 42 || got.Newest != 43 {
		t.Errorf("behind: %+v", got)
	}
}

func TestSilence(t *testing.T) {
	d := newDesk(t)
	if got := d.see("b"); got.Heard != api.HeardNever || got.At != nil {
		t.Errorf("before the first one: %+v", got)
	}
	d.send("b", good(1))
	sent := d.at
	for _, c := range []struct {
		name  string
		after time.Duration
		want  string
		at    bool
	}{
		{"in time", silentAfter - time.Second, api.HeardNow, true},
		{"silent", silentAfter, api.HeardOnce, true},
		{"the clock was set back", -time.Hour, api.HeardNow, false},
	} {
		d.at = sent.Add(c.after)
		if got := d.see("b"); got.Heard != c.want || (got.At != nil) != c.at || len(got.Units) != 2 {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	// A restart: nobody is heard, whatever the time.
	d.at = sent
	d.open()
	if got := d.see("b"); got.Heard != api.HeardOnce || got.At == nil || !got.At.Equal(sent) || got.Units[0].State != api.ReportedRuns {
		t.Errorf("after a restart: %+v", got)
	}
	d.at = sent.Add(-time.Hour)
	if got := d.see("b"); got.Heard != api.HeardOnce || got.At != nil {
		t.Errorf("saved in the future: %+v", got)
	}
	d.at = sent
	if got := d.send("b", good(1)); got != 409 {
		t.Errorf("the same report after a restart of the builder: %d", got)
	}
	if got := d.send("b", good(2)); got != 204 || d.see("b").Heard != api.HeardNow {
		t.Errorf("heard again: %d", got)
	}
}

// While what was approved can't be read, each instance is still there, with what it says by
// itself, and nobody is said to be out.
func TestNothingToCompareWith(t *testing.T) {
	d := newDesk(t)
	p := good(1)
	p.Units = append(p.Units, Unit{Unit: "tank", Commit: old}, Unit{Unit: "zero"})
	d.send("b", p)
	d.see("c") // so that c is known
	want := []api.ReportedUnit{{Unit: "pump", State: api.ReportedAlone, Commit: cur}, {Unit: "tank", State: api.ReportedAloneUnhealthy, Commit: old},
		{Unit: "well", State: api.ReportedAlone, Commit: cur}, {Unit: "zero", State: api.ReportedDown}}
	d.err = errors.New("git: no")
	if got := d.see("b"); !got.Unread || got.Out || got.Heard != api.HeardNow || !reflect.DeepEqual(got.Units, want) {
		t.Errorf("no go-ahead can be read: %+v", got)
	}
	if got := d.see("c"); !got.Unread || got.Out || got.Heard != api.HeardNever {
		t.Errorf("c: %+v", got)
	}
	d.open()
	if got := d.see("b"); !got.Unread || got.Out || !reflect.DeepEqual(got.Units, want) {
		t.Errorf("after a restart: %+v", got)
	}
	d.err, d.log = nil, nil
	d.Homes = func(context.Context, string) (map[string]string, error) { return nil, errors.New("bad yaml") }
	for range 3 {
		if got := d.see("b"); !got.Unread || !reflect.DeepEqual(got.Units, want) {
			t.Errorf("system.yaml can't be read: %+v", got)
		}
	}
	if len(d.log) != 1 || !strings.Contains(d.log[0], "bad yaml") {
		t.Errorf("%q", d.log)
	}
}

// gap takes the larger of the two clocks, and heardAt never gives a time to come.
func TestGap(t *testing.T) {
	now := time.Now()
	then := now.Add(-time.Hour)
	if g := gap(now, then); g != time.Hour {
		t.Error(g)
	}
	// The second word of a Time is its reading of the monotonic clock.
	for name, c := range map[string]struct{ wall, mono time.Duration }{
		"the machine slept": {time.Hour, time.Minute}, "the clock was set back": {-time.Hour, time.Minute},
	} {
		then := now.Add(-c.wall)
		(*[2]int64)(unsafe.Pointer(&then))[1] += int64(c.wall - c.mono)
		if g := now.Sub(then); g != c.mono {
			t.Fatalf("%s: a Time isn't made as this test thinks: %s", name, g)
		}
		if g := gap(now, then); g != max(c.wall, c.mono) {
			t.Errorf("%s: %s", name, g)
		}
		if g := now.Round(0).Sub(heardAt(now, then).Round(0)); g != max(c.wall, c.mono) {
			t.Errorf("%s: heard %s ago", name, g)
		}
	}
}

func TestBookFile(t *testing.T) {
	d := newDesk(t)
	path := filepath.Join(d.state, bookFile)
	d.send("b", good(1))
	read := func() string { b, _ := os.ReadFile(path); return string(b) }
	first := read()
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", fi, err)
	}
	d.send("b", good(2))
	if read() != first {
		t.Error("a report with nothing new is saved at once")
	}
	bad := good(3)
	bad.Units[0].Healthy = false
	d.send("b", bad)
	if read() == first {
		t.Error("a change isn't saved")
	}
	first = read()
	d.at = d.at.Add(saveEvery)
	bad.Seq++
	d.send("b", bad)
	if read() == first {
		t.Error("the time isn't saved after a minute")
	}
	whole := read()
	for name, s := range map[string]string{"cut off": whole[:len(whole)/2], "not JSON": "x", "another form": strings.Replace(whole, `{"v":1`, `{"v":2`, 1),
		"a bad report": strings.Replace(whole, `"state":"ok"`, `"state":"<b>"`, 1), "a wrong name": strings.Replace(whole, `"b":{`, `"c":{`, 1)} {
		if s == whole {
			t.Fatal(name)
		}
		os.WriteFile(path, []byte(s), 0o600)
		d.log = nil
		d.open()
		if got := d.see("b"); got.Heard != api.HeardNever || len(d.log) != 1 || !strings.Contains(d.log[0], "WARNING") || strings.Contains(d.log[0], "nil") {
			t.Errorf("%s: %+v %q", name, got, d.log)
		}
	}
	os.WriteFile(path, []byte(whole), 0o600)
	d.open()
	if got := d.see("b"); got.Units[0].State != api.ReportedUnhealthy {
		t.Errorf("whole: %+v", got)
	}
	// No room to save is no reason to refuse.
	d.path = filepath.Join(d.state, "none", bookFile)
	d.log = nil
	for i := range uint64(5) {
		p := good(9 + i)
		p.Units[0].Healthy = i%2 == 0 // each is to be saved
		if got := d.send("b", p); got != 204 || d.see("b").Heard != api.HeardNow {
			t.Error(got)
		}
	}
	if len(d.log) != 1 {
		t.Errorf("a full disk is logged each time: %q", d.log)
	}
}

// Refusals are logged once a minute, in Reef's own words.
func TestRefusalsTold(t *testing.T) {
	d := newDesk(t)
	for range 5 {
		d.send("b", `{"v":1,"state":"SECRET"}`)
	}
	if len(d.log) != 1 || strings.Contains(d.log[0], "SECRET") {
		t.Errorf("%q", d.log)
	}
	d.at = d.at.Add(time.Minute)
	d.send("b", "x")
	if len(d.log) != 2 {
		t.Errorf("%q", d.log)
	}
	if err := d.Take(context.Background(), "b", io.MultiReader()); status(t, err) != 429 || len(d.log) != 2 {
		t.Errorf("%v %q", err, d.log)
	}
}

// Whose units an instance may file for: those that the go-ahead gives it, and none for a name
// that it doesn't have.
func TestUnitsOf(t *testing.T) {
	d := newDesk(t)
	if got, err := d.UnitsOf(t.Context(), "b"); err != nil || len(got) != 2 || !got["well"] || !got["pump"] {
		t.Errorf("b: %v %v", got, err)
	}
	refused := func(name string) {
		t.Helper()
		if _, err := d.UnitsOf(t.Context(), name); err == nil || api.AsError(err).Code != api.CodeWrongInstance {
			t.Errorf("%s: %v", name, err)
		}
	}
	refused("a") // the builder itself
	refused("d")
	d.signed.Commits["b"] = ""
	if got, err := d.UnitsOf(t.Context(), "b"); err != nil || len(got) != 0 {
		t.Errorf("nothing signed for it: %v %v", got, err)
	}
	d.err = ErrNoneSigned
	if _, err := d.UnitsOf(t.Context(), "c"); err == nil || api.AsError(err).Code != api.CodeNoGoAhead {
		t.Errorf("none yet: %v", err)
	}
	d.err = errors.New("no go-ahead that can be read")
	if _, err := d.UnitsOf(t.Context(), "c"); err == nil || api.AsError(err).Code != api.CodeInternal {
		t.Errorf("no go-ahead: %v", err)
	}
	d.err = nil
	d.Homes = func(context.Context, string) (map[string]string, error) { return nil, errors.New("no version") }
	if _, err := d.UnitsOf(t.Context(), "c"); err == nil || api.AsError(err).Code != api.CodeInternal {
		t.Errorf("no version: %v", err)
	}
}

func TestTheBuilderSeesWhoHoldsAnInstance(t *testing.T) {
	d := newDesk(t)
	p := good(1)
	p.Held = &Held{"ann", time.Unix(1, 0).UTC(), cur}
	d.send("b", p)
	if r := d.see("b"); r.Held == nil || *r.Held != (api.ReportedHold{By: "ann", At: time.Unix(1, 0).UTC(), Left: cur}) || r.HoldUnread {
		t.Errorf("held: %+v", r)
	}
	p = good(2)
	p.HoldUnread = true
	d.send("b", p)
	if r := d.see("b"); r.Held != nil || !r.HoldUnread {
		t.Errorf("unread: %+v", r)
	}
}
