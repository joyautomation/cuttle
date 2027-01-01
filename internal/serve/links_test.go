package serve

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/links"
	"github.com/joyautomation/cuttle/internal/reconcile"
)

// boundText is a ManifestFile that reads these: "owner: tag type, tag type". P is a structure.
func boundText(reads ...string) string {
	wire := map[string]string{"INT": "Int16", "DINT": "Int32", "P": "P"}
	nodes, tags := "", ""
	for _, r := range reads {
		owner, all, _ := strings.Cut(r, ": ")
		nodes += "  - edgenode: " + owner + "\n    prefix: " + owner + "\n    onlinetag: " + owner + links.OnlineSuffix + "\n"
		for _, t := range strings.Split(all, ", ") {
			n, typ, _ := strings.Cut(t, " ")
			tags += "  - node: " + owner + "\n    metric: " + n + "\n    type: " + wire[typ] + "\n"
		}
	}
	return "group: cuttle\ntypes:\n  - name: P\n    fields: [{ name: Run, type: Boolean }]\nnodes:\n" + nodes + "tags:\n" + tags
}

// plant is a system of fake units, by commit: what each has ("T INT, S P") and what it reads. A P has the field
// Run, and a "P/run" has it by that name.
type plant map[string]map[string]fakeUnit

type fakeUnit struct {
	has   string
	reads []string
	file  string // one more file in its folder, as "sick" or "slow" (fakeNaut)
}

func plantHost(t *testing.T, p plant) (*NautHost, *reconcile.Reconciler, context.Context) {
	h, ctx := fakeHost(t)
	h.LinkBroker = "tcp://127.0.0.1:1"
	h.CheckFields = func(context.Context, string, string, string) ([]byte, int, error) {
		return []byte(`{"diagnostics":[]}`), 0, nil
	}
	h.Export = func(_ context.Context, commit, dir string) error {
		sys := "version: 1\ninstances:\n  - name: dev-1\nassign:\n"
		if p[commit] == nil {
			return errors.New("no such commit: " + commit)
		}
		for _, u := range slices.Sorted(maps.Keys(p[commit])) {
			f := p[commit][u]
			sys += "  - { unit: " + u + ", on: dev-1 }\n"
			udir := filepath.Join(dir, "units", u)
			if err := os.MkdirAll(udir, 0o755); err != nil {
				return err
			}
			meta, state := map[string]map[string]map[string]string{"tags": {}}, map[string]map[string]any{"tags": {}}
			for _, x := range strings.Split(f.has, ", ") {
				if n, typ, ok := strings.Cut(x, " "); ok {
					typ, field, _ := strings.Cut(typ, "/")
					meta["tags"][n], state["tags"][n] = map[string]string{"type": typ}, 0
					if typ == "P" {
						state["tags"][n] = map[string]bool{cmp.Or(field, "Run"): true, "More": false}
					}
				}
			}
			b, _ := json.Marshal(meta)
			now, _ := json.Marshal(state)
			files := map[string]string{"nautilus.yaml": "name: " + u + "\n", "meta.json": string(b), "state.json": string(now)}
			if f.reads != nil {
				files[links.Name], files[links.ManifestFile] = "reads: []\n", boundText(f.reads...)
				if f.reads[0] == "junk" {
					files[links.ManifestFile] = "junk"
				}
			}
			if f.file != "" {
				files[f.file] = ""
			}
			for n, text := range files {
				if err := os.WriteFile(filepath.Join(udir, n), []byte(text), 0o644); err != nil {
					return err
				}
			}
		}
		return os.WriteFile(filepath.Join(dir, "system.yaml"), []byte(sys), 0o644)
	}
	return h, &reconcile.Reconciler{Host: h, Instance: "dev-1", HealthWait: 8 * time.Second,
		Changes: func(_ context.Context, from, to string) (map[string][]string, error) {
			out := map[string][]string{}
			for u, f := range p[to] {
				if !reflect.DeepEqual(f, p[from][u]) {
					out[u] = []string{"nautilus.yaml"}
				}
			}
			return out, nil
		}}, ctx
}

// cutOf are the owners that the files of the running unit have cut.
func (h *NautHost) cutOf(t *testing.T, unit string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.rootOf(unit), links.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		if _, o, ok := strings.Cut(l, "edgenode: cuttle_cut_"); ok {
			out = append(out, o)
		}
	}
	slices.Sort(out)
	return out
}

func startAll(t *testing.T, h *NautHost, ctx context.Context, commit string, units ...string) {
	t.Helper()
	for _, u := range units {
		if err := h.Start(ctx, u, commit); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(15 * time.Second); h.Port(u) == 0 || h.rootOf(u) == ""; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(u, "doesn't come up")
			}
		}
	}
}

func whys(fs []contract.LinkFault) string {
	out := []string{}
	for _, f := range fs {
		s := f.From + " " + f.Why
		if len(f.Tags) > 0 {
			s += " " + strings.Join(f.Tags, ",")
		}
		if f.More > 0 {
			s += fmt.Sprintf("+%d", f.More)
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

// What a reader's start does with each owner, and which reason a later look gives. The broker isn't there, so
// the page's own word is that, and the run's is looked at.
func TestAReaderIsComparedAtItsStart(t *testing.T) {
	many, have := []string{}, []string{}
	for i := range 13 {
		many, have = append(many, fmt.Sprintf("T%02d INT", i)), append(have, fmt.Sprintf("T%02d DINT", i))
	}
	for name, c := range map[string]struct {
		own, two fakeUnit
		reads    []string
		skip     bool // own doesn't run
		cut      []string
		tags     string
		dark     bool
	}{
		"all fits":          {own: fakeUnit{has: "T INT, More P"}, reads: []string{"own: T INT"}},
		"a tag is gone":     {own: fakeUnit{has: "X INT"}, reads: []string{"own: T INT"}, cut: []string{"own"}, tags: "[T]"},
		"another type":      {own: fakeUnit{has: "T DINT, X INT"}, reads: []string{"own: T INT, X INT"}, cut: []string{"own"}, tags: "[T]"},
		"many":              {own: fakeUnit{has: strings.Join(have, ", ")}, reads: []string{"own: " + strings.Join(many, ", ")}, cut: []string{"own"}, tags: "[T00 T01 T02 T03 T04 T05 T06 T07 T08 T09 T10 T11 T12]"},
		"beside a good one": {own: fakeUnit{has: "T DINT"}, two: fakeUnit{has: "T INT"}, reads: []string{"own: T INT", "two: T INT"}, cut: []string{"own"}, tags: "[T]"},
		"two of them":       {own: fakeUnit{has: "T DINT"}, two: fakeUnit{has: "X INT"}, reads: []string{"own: T INT", "two: T INT"}, cut: []string{"own", "two"}, tags: "[T]"},
		"it hangs":          {own: fakeUnit{has: "T INT", file: "slow"}, two: fakeUnit{has: "T INT"}, reads: []string{"own: T INT", "two: T INT"}, cut: []string{"own"}, tags: "[]", dark: true},
		"a structure":       {own: fakeUnit{has: "S P"}, reads: []string{"own: S P"}},
		"another spelling":  {own: fakeUnit{has: "S P/run, V P"}, reads: []string{"own: V P, S P"}, cut: []string{"own"}, tags: "[S]"},
		"a tag's spelling":  {own: fakeUnit{has: "t INT"}, reads: []string{"own: T INT"}, cut: []string{"own"}, tags: "[T]"},
		"names unsaid":      {own: fakeUnit{has: "S P", file: "mute"}, reads: []string{"own: S P"}, cut: []string{"own"}, tags: "[]", dark: true},
		"it doesn't run":    {own: fakeUnit{has: "X INT"}, reads: []string{"own: T INT"}, skip: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, _, ctx := plantHost(t, plant{"c1": {"own": c.own, "two": c.two, "rd": {reads: c.reads}}})
			startAll(t, h, ctx, "c1", "two")
			if !c.skip {
				startAll(t, h, ctx, "c1", "own")
			}
			began := time.Now()
			startAll(t, h, ctx, "c1", "rd")
			if took := time.Since(began); took > linkLimit+5*time.Second {
				t.Errorf("the start took %v", took)
			}
			if got := h.cutOf(t, "rd"); !slices.Equal(got, c.cut) {
				t.Errorf("cut: %q, want %q", got, c.cut)
			}
			h.mu.Lock()
			m, is := h.linked["rd"].cut["own"]
			h.mu.Unlock()
			if is != slices.Contains(c.cut, "own") || is && (fmt.Sprint(m.tags) != c.tags || m.dark != c.dark) {
				t.Errorf("%v %+v", is, m)
			}
			want := []string{}
			for _, r := range c.reads {
				if o, _, _ := strings.Cut(r, ":"); !slices.Contains(c.cut, o) {
					want = append(want, o)
				}
			}
			if got := h.Linked("rd"); !slices.Equal(got, want) && len(got)+len(want) > 0 {
				t.Errorf("linked: %q, want %q", got, want)
			}
		})
	}
}

// A unit whose made file says nothing runs, with nothing linked, and the page says so.
func TestAReaderWithAnUnreadableFile(t *testing.T) {
	h, _, ctx := plantHost(t, plant{"c1": {"own": {has: "T INT"}, "rd": {reads: []string{"junk"}}}})
	startAll(t, h, ctx, "c1", "own", "rd")
	b, _ := os.ReadFile(filepath.Join(h.rootOf("rd"), "nautilus.yaml"))
	if !strings.Contains(string(b), links.CutOff) || !strings.Contains(string(b), "edge-node: rd") {
		t.Errorf("%s", b)
	}
	if got := h.LinkFaults(ctx, "rd"); len(got) != 1 || got[0].Why != contract.LinkUnread || got[0].From != "" {
		t.Errorf("%+v", got)
	}
}

// A naut that is too old takes all links away from the run that starts from it, and from no other.
func TestAStartFromANautThatIsTooOld(t *testing.T) {
	h, _, ctx := plantHost(t, plant{"c1": {"own": {has: "T INT"}, "rd": {reads: []string{"own: T INT"}}}})
	var fits atomic.Bool
	h.LinksFit = func(context.Context, string) bool { return fits.Load() }
	startAll(t, h, ctx, "c1", "own", "rd")
	b, _ := os.ReadFile(filepath.Join(h.rootOf("rd"), "nautilus.yaml"))
	if !strings.Contains(string(b), links.CutOff) || strings.Contains(string(b), "edge-node") {
		t.Errorf("%s", b)
	}
	if got := h.LinkFaults(ctx, "rd"); whys(got) != "own "+contract.LinkOldNaut || got[0].Needs == "" {
		t.Errorf("%+v", got)
	}
	fits.Store(true)
	h.Stop("rd")
	startAll(t, h, ctx, "c1", "rd")
	if b, _ = os.ReadFile(filepath.Join(h.rootOf("rd"), "nautilus.yaml")); strings.Contains(string(b), links.CutOff) {
		t.Errorf("%s", b)
	}
}

// naut's file is read whole for its hash, so not where no link goes anywhere.
func TestNautIsHashedOnlyForLinks(t *testing.T) {
	for _, broker := range []string{"", "tcp://127.0.0.1:1"} {
		h, _, ctx := plantHost(t, plant{"c1": {"own": {has: "T INT"}}})
		h.LinkBroker = broker
		startAll(t, h, ctx, "c1", "own")
		h.sumMu.Lock()
		n := len(h.sums)
		h.sumMu.Unlock()
		if sum := h.runOf("own").naut.sum; (sum != "") != (broker != "") || (n > 0) != (broker != "") {
			t.Errorf("broker %q: the sum is %q, %d files were read", broker, sum, n)
		}
	}
}

// A controller that ends by itself is compared again at its next start.
func TestACrashedReaderIsComparedAgain(t *testing.T) {
	p := plant{"c1": {"own": {has: "T INT"}, "rd": {reads: []string{"own: T INT"}}}, "c2": {"own": {has: "T DINT"}}}
	h, _, ctx := plantHost(t, p)
	startAll(t, h, ctx, "c1", "own", "rd")
	if got := h.cutOf(t, "rd"); got != nil {
		t.Fatal(got)
	}
	h.Stop("own")
	startAll(t, h, ctx, "c2", "own")
	if got := h.cutOf(t, "rd"); got != nil {
		t.Error("the reader was touched while it ran:", got)
	}
	pids := controllers(h.lock("").Exports)["rd"] // of this test's own folder
	if len(pids) != 1 {
		t.Fatal(pids)
	}
	p1, err := os.FindProcess(pids[0])
	if err != nil {
		t.Fatal(err)
	}
	p1.Kill()
	for end := time.Now().Add(15 * time.Second); !slices.Equal(h.cutOf(t, "rd"), []string{"own"}); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not cut: ", h.cutOf(t, "rd"))
		}
	}
}

// What the page says of a link that works for the broker: by what the owner that runs now has.
func TestThePageComparesTheOwnerThatRuns(t *testing.T) {
	h, _, ctx := plantHost(t, plant{"c1": {"own": {has: "T INT"}, "rd": {reads: []string{"own: T INT"}}}, "c2": {"own": {has: "T DINT"}}})
	h.LinkBroker = ""
	at, _ := testBroker(t, "")
	h.LinkBroker = "tcp://" + at
	says := func(want string) {
		t.Helper()
		got := ""
		for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
			if got = whys(h.LinkFaults(ctx, "rd")); got == want {
				return
			}
		}
		t.Errorf("%q, want %q", got, want)
	}
	again := func(unit, commit string) {
		h.Stop(unit)
		startAll(t, h, ctx, commit, unit)
	}
	startAll(t, h, ctx, "c1", "own", "rd")
	says("own " + contract.LinkNotHeard) // the fakes publish nothing
	again("own", "c2")
	says("own " + contract.LinkUnfit + " T")
	again("own", "c1")
	if got := whys(h.LinkFaults(ctx, "rd")); strings.Contains(got, contract.LinkUnfit) {
		t.Errorf("it says of this run of the owner what the one before had: %q", got)
	}
	says("own " + contract.LinkNotHeard)
	again("own", "c2")
	says("own " + contract.LinkUnfit + " T")
	again("rd", "c1")
	says("own " + contract.LinkCut + " T")
	again("own", "c1")
	says("own " + contract.LinkCutFits)
	again("rd", "c1")
	says("own " + contract.LinkNotHeard)
	h.Stop("own")
	says("own " + contract.LinkNotRunning)
}

// An owner that runs and doesn't answer: the page says that it couldn't be compared, and not that it lacks tags.
func TestThePageSaysThatAnOwnerWasntCompared(t *testing.T) {
	t.Parallel()
	h, _, ctx := plantHost(t, plant{"c1": {"own": {has: "T INT", file: "slow"}, "rd": {reads: []string{"own: T INT"}}}})
	at, _ := testBroker(t, "")
	h.LinkBroker = "tcp://" + at
	startAll(t, h, ctx, "c1", "own", "rd")
	got := ""
	for end := time.Now().Add(12 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		got = whys(h.LinkFaults(ctx, "rd"))
		h.mu.Lock()
		w := h.watch
		h.mu.Unlock()
		if w.State() != links.Answers {
			continue // it may be on its way to the broker, which ends with the test
		}
		if got == "own "+contract.LinkUncompared {
			return
		}
	}
	t.Errorf("%q", got)
}

// A link that an apply holds cut is cut at the reader's start, also when its owner still fits, until it is let go.
func TestALinkIsHeldCut(t *testing.T) {
	h, _, ctx := plantHost(t, plant{"c1": {"own": {has: "T INT"}, "two": {has: "T INT"}, "rd": {reads: []string{"own: T INT", "two: T INT"}}}, "c2": {"two": {has: "T DINT"}}})
	startAll(t, h, ctx, "c1", "own", "two")
	h.HoldCut(map[string][]string{"rd": {"own"}})
	startAll(t, h, ctx, "c1", "rd")
	if got, on := h.cutOf(t, "rd"), h.Linked("rd"); !slices.Equal(got, []string{"own"}) || !slices.Equal(on, []string{"two"}) {
		t.Errorf("held: cut %q, linked %q", got, on)
	}
	h.HoldCut(nil)
	if !h.LinksMoved(ctx, "rd") {
		t.Error("let go, it would start as it is")
	}
	h.Stop("two")
	startAll(t, h, ctx, "c2", "two")
	h.Stop("rd")
	startAll(t, h, ctx, "c1", "rd")
	if got := h.cutOf(t, "rd"); !slices.Equal(got, []string{"two"}) || h.LinksMoved(ctx, "rd") {
		t.Errorf("one that is cut and still doesn't fit counts as moved, or isn't cut: %q", got)
	}
	h.Stop("two")
	startAll(t, h, ctx, "c1", "two")
	h.Stop("rd")
	startAll(t, h, ctx, "c1", "rd")
	if got := h.cutOf(t, "rd"); got != nil {
		t.Errorf("let go: cut %q", got)
	}
}

// What a unit reads now and no more at the commit: the order of an apply goes by it.
func TestWhatAReaderDrops(t *testing.T) {
	tags := func(typ string, tags ...string) links.Read {
		r := links.Read{From: "own"}
		for _, n := range tags {
			r.Tags = append(r.Tags, links.Tag{Tag: n, Type: typ})
		}
		return r
	}
	file := func(r links.Read, fields ...links.Field) *links.File {
		return &links.File{Reads: []links.Read{{From: "x"}, r}, Types: []links.Type{{Name: "P", Fields: fields}}}
	}
	run, hz, wide := links.Field{Name: "Run", Type: "BOOL"}, links.Field{Name: "Hz", Type: "INT"}, links.Field{Name: "Hz", Type: "DINT"}
	for name, c := range map[string]struct {
		was, now *links.File
		all      bool
	}{
		"the same":          {file(tags("INT", "T")), file(tags("INT", "T")), true},
		"one more":          {file(tags("INT", "T")), file(tags("INT", "U", "T")), true},
		"one less":          {file(tags("INT", "T", "U")), file(tags("INT", "T")), false},
		"another type":      {file(tags("INT", "T")), file(tags("DINT", "T")), false},
		"another owner":     {file(tags("INT", "T")), file(links.Read{From: "two", Tags: tags("INT", "T").Tags}), false},
		"nothing":           {file(tags("INT", "T")), nil, false},
		"the same fields":   {file(tags("P", "S"), run, hz), file(tags("P", "S"), hz, run), true},
		"one field more":    {file(tags("P", "S"), run), file(tags("P", "S"), run, hz), true},
		"one field less":    {file(tags("P", "S"), run, hz), file(tags("P", "S"), run), false},
		"a field's type":    {file(tags("P", "S"), run, hz), file(tags("P", "S"), run, wide), false},
		"no such structure": {file(tags("P", "S"), run), &links.File{Reads: []links.Read{tags("P", "S")}}, false},
	} {
		if got := readsAll(c.now, c.was.Reads[1], c.was); got != c.all {
			t.Errorf("%s: %v", name, got)
		}
	}
	p := plant{"c1": {"own": {has: "T INT"}, "two": {has: "T DINT"}, "rd": {reads: []string{"own: T INT", "two: T INT"}}}, "c2": {"own": {}, "two": {}, "rd": {}}}
	h, _, ctx := plantHost(t, p)
	startAll(t, h, ctx, "c1", "own", "two", "rd")
	for commit, want := range map[string]map[string][]string{"c1": {}, "c2": {"rd": {"own"}}} { // the link to two is cut
		if _, drops, err := h.Reads(ctx, commit); err != nil || !reflect.DeepEqual(drops, want) {
			t.Errorf("%s: drops %v %v, want %v", commit, drops, err, want)
		}
	}
	if reads, drops, err := h.Reads(ctx, "c9"); err == nil || reads != nil || drops != nil {
		t.Errorf("no such commit: %v %v %v", reads, drops, err)
	}
}

// The saved values are no part of a version, and every other file is.
func TestFilesSum(t *testing.T) {
	dir := t.TempDir()
	sum := func(name, text string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		s, err := filesSum(dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	one := sum("types.st", "a")
	if sum(retainFile, "{}") != one || sum(retainFile, "{1}") != one {
		t.Error("the saved values count")
	}
	if sum("types.st", "b") == one || sum("types.st", "a") != one || sum("more.st", "") == one {
		t.Error("the files don't count")
	}
}

// The fields of a structure are asked once for each version of the owner's files, also by a Cuttle that
// starts later, and an answer that didn't come isn't one.
func TestTheFieldsAreAskedOnce(t *testing.T) {
	p := plant{"c1": {"own": {has: "S P"}, "rd": {reads: []string{"own: S P"}}}, "c2": {"own": {has: "S P"}, "rd": {reads: []string{"own: S P"}}, "new": {}}, "c3": {"own": {has: "S P, T INT"}, "rd": {reads: []string{"own: S P"}}}}
	h, _, ctx := plantHost(t, p)
	var asked atomic.Int32
	var mu sync.Mutex
	say, fail := `{"diagnostics":[]}`, error(nil)
	h.CheckFields = func(_ context.Context, _, unit, dir string) ([]byte, int, error) {
		asked.Add(1)
		if b, err := os.ReadFile(filepath.Join(dir, links.FieldsFile(0))); unit != "own" || err != nil || !strings.Contains(string(b), "S.Run") {
			t.Errorf("%s: %s %v", unit, b, err)
		}
		if strings.HasPrefix(dir, h.StateDir) {
			t.Error("it is in the state folder:", dir)
		}
		mu.Lock()
		defer mu.Unlock()
		return []byte(say), 0, fail
	}
	now := func(s string, err error) { mu.Lock(); say, fail = s, err; mu.Unlock() }
	round := func(commit string, want int32, cut ...string) {
		t.Helper()
		asked.Store(0)
		h.Stop("rd")
		h.Stop("own")
		startAll(t, h, ctx, commit, "own", "rd")
		if got := h.cutOf(t, "rd"); !slices.Equal(got, cut) {
			t.Errorf("%s: cut %q, want %q", commit, got, cut)
		}
		if n := asked.Load(); n != want {
			t.Errorf("%s: asked %d times, want %d", commit, n, want)
		}
	}
	wrong := `{"diagnostics":[{"severity":"error","file":"` + links.FieldsFile(0) + `","line":2,"message":"no such field"}]}`
	round("c1", 1)
	round("c1", 0)
	round("c2", 0) // another commit, the same files
	now(wrong, nil)
	round("c3", 1, "own")
	round("c1", 0)
	round("c3", 0, "own")
	h.Stop("rd")
	os.RemoveAll(filepath.Join(h.StateDir, "links"))
	now("", errors.New("no sandbox today"))
	h.Stop("own")
	startAll(t, h, ctx, "c1", "own", "rd")
	if got := h.cutOf(t, "rd"); !slices.Equal(got, []string{"own"}) {
		t.Errorf("one that can't be told isn't cut: %q", got)
	}
	now(`{"diagnostics":[]}`, nil)
	h.Stop("rd")
	startAll(t, h, ctx, "c1", "rd")
	if got := h.cutOf(t, "rd"); got != nil {
		t.Errorf("the failure was kept: %q", got)
	}
}

// Without a sandbox naut runs plainly: with a clean environment, an empty home, nothing of the state folder,
// and it ends with what it started.
func TestThePlainCheck(t *testing.T) {
	t.Setenv("FOO_SECRET", "hunter2")
	h, ctx := fakeHost(t)
	dir, out := t.TempDir(), t.TempDir()
	script := func(s string) {
		if err := os.WriteFile(h.Naut, []byte("#!/bin/sh\n"+s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script("env >" + out + "/env; pwd >" + out + "/pwd; ls -A $HOME >" + out + "/home; echo \"$*\"; exit 3\n")
	b, code, err := h.checkPlainly(ctx, h.Naut, "u", dir)
	env, _ := os.ReadFile(out + "/env")
	pwd, _ := os.ReadFile(out + "/pwd")
	home, _ := os.ReadFile(out + "/home")
	if err != nil || code != 3 || strings.TrimSpace(string(b)) != strings.Join(links.FieldsArgs, " ") || strings.TrimSpace(string(pwd)) != dir || len(home) > 0 {
		t.Errorf("%q %d %v, in %s, home %q", b, code, err, pwd, home)
	}
	if strings.Contains(string(env), "FOO_SECRET") || strings.Contains(string(env), h.StateDir) {
		t.Errorf("%s", env)
	}
	// What it started has its own way to say that it lives. It ends when the time is over, and also when naut
	// itself is done before.
	for _, then := range []string{"sleep 60", "sleep 0.3; exit 0"} {
		os.Remove(out + "/beat")
		script("(while :; do echo x >>" + out + "/beat; sleep 0.05; done) >/dev/null 2>&1 & " + then + "\n")
		short, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		began := time.Now()
		if _, _, err := h.checkPlainly(short, h.Naut, "u", dir); (err == nil) != (then != "sleep 60") || time.Since(began) > 7*time.Second {
			t.Errorf("%s: %v after %v", then, err, time.Since(began))
		}
		time.Sleep(200 * time.Millisecond)
		one, _ := os.ReadFile(out + "/beat")
		time.Sleep(300 * time.Millisecond)
		if two, _ := os.ReadFile(out + "/beat"); len(one) == 0 || string(one) != string(two) {
			t.Errorf("%s: what it started goes on: %d, then %d", then, len(one), len(two))
		}
	}
}

// A whole apply of a revert that breaks a link: the reader starts first with the link cut, and never runs
// with it against an owner that doesn't fit.
func TestAnApplyThatBreaksALink(t *testing.T) {
	old, now := fakeUnit{has: "T INT"}, fakeUnit{has: "T DINT"}
	rd, two := fakeUnit{reads: []string{"own: T INT"}}, fakeUnit{has: "T INT, U INT"}
	ring := func(has string, reads string) fakeUnit { return fakeUnit{has: has, reads: []string{reads}} }
	for name, c := range map[string]struct {
		p    plant
		cuts map[string][]string
		cut  map[string][]string // afterwards
		runs map[string]string
		same []string // runs on untouched
		last string   // the unit that was started last, "" for either
		ok   bool
	}{
		"it goes well":        {p: plant{"c1": {"own": old, "rd": rd}, "c2": {"own": now, "rd": rd}}, cuts: map[string][]string{"rd": {"own"}}, cut: map[string][]string{"rd": {"own"}}, runs: map[string]string{"own": "c2", "rd": "c2"}, ok: true},
		"the owner goes back": {p: plant{"c1": {"own": old, "rd": rd}, "c2": {"own": {has: "T DINT", file: "sick"}, "rd": rd}}, cuts: map[string][]string{"rd": {"own"}}, cut: map[string][]string{"rd": nil}, runs: map[string]string{"own": "c1", "rd": "c2"}},
		"the reader does":     {p: plant{"c1": {"own": old, "rd": rd}, "c2": {"own": now, "rd": {reads: rd.reads, file: "sick"}}}, cuts: map[string][]string{"rd": {"own"}}, cut: map[string][]string{"rd": {"own"}}, runs: map[string]string{"own": "c2", "rd": "c1"}},
		"no word of it":       {p: plant{"c1": {"own": old, "rd": rd}, "c2": {"own": now, "rd": rd}}, cut: map[string][]string{"rd": nil}, runs: map[string]string{"own": "c2", "rd": "c2"}, same: []string{"rd"}, ok: true},
		"both take it away":   {p: plant{"c1": {"own": two, "rd": {reads: []string{"own: T INT, U INT"}}}, "c2": {"own": {has: "U INT"}, "rd": {reads: []string{"own: U INT"}}}}, cut: map[string][]string{"rd": nil}, runs: map[string]string{"own": "c2", "rd": "c2"}, last: "own", ok: true},
		"the last one":        {p: plant{"c1": {"own": two, "rd": rd}, "c2": {"own": {has: "U INT"}, "rd": {}}}, runs: map[string]string{"own": "c2", "rd": "c2"}, last: "own", ok: true},
		"another instead":     {p: plant{"c1": {"own": old, "rd": rd}, "c2": {"own": {has: "U INT"}, "rd": {reads: []string{"own: U INT"}}}}, cut: map[string][]string{"rd": nil}, runs: map[string]string{"own": "c2", "rd": "c2"}, last: "rd", ok: true},
		"it keeps the read":   {p: plant{"c1": {"own": two, "rd": {reads: []string{"own: T INT, U INT"}}}, "c2": {"own": {has: "U INT"}, "rd": {reads: []string{"own: U INT"}, file: "sick"}}}, cut: map[string][]string{"rd": {"own"}}, runs: map[string]string{"own": "c2", "rd": "c1"}, last: "rd"},
		"a ring, from cold":   {p: plant{"c2": {"a": ring("T INT", "b: T INT"), "b": ring("T INT", "a: T INT")}}, cut: map[string][]string{"a": nil, "b": nil}, runs: map[string]string{"a": "c2", "b": "c2"}, ok: true},
		"a ring, one wrong":   {p: plant{"c2": {"a": ring("T INT", "b: T INT"), "b": ring("T DINT", "a: T INT")}}, cut: map[string][]string{"a": {"b"}, "b": nil}, runs: map[string]string{"a": "c2", "b": "c2"}, ok: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h, r, ctx := plantHost(t, c.p)
			if c.p["c1"] != nil {
				if res, err := r.Apply(ctx, contract.ApplyRequest{Commit: "c1"}); err != nil || !res.OK {
					t.Fatalf("%+v %v", res, err)
				}
			}
			roots := map[string]string{}
			for u := range c.p["c2"] {
				roots[u] = h.rootOf(u)
			}
			r.Cuts = func(_ context.Context, from, to string) (map[string][]string, error) {
				if c.cuts == nil {
					return nil, errors.New("the history isn't here")
				}
				return c.cuts, nil
			}
			changed, _ := r.Changes(ctx, "c1", "c2")
			res, err := r.Apply(ctx, contract.ApplyRequest{Commit: "c2", Prev: "c1", Changed: changed})
			if err != nil || res.OK != c.ok {
				t.Errorf("%+v %v", res, err)
			}
			if got := h.Running(); !maps.Equal(got, c.runs) {
				t.Errorf("runs %v, want %v", got, c.runs)
			}
			for u, want := range c.cut {
				if got := h.cutOf(t, u); !slices.Equal(got, want) {
					t.Errorf("%s: cut %q, want %q", u, got, want)
				}
			}
			for u, was := range roots {
				if is := h.rootOf(u) == was; is != slices.Contains(c.same, u) && u != "own" {
					t.Errorf("%s wasn't touched: %v", u, is)
				}
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if c.last != "" {
				for u := range c.p["c2"] {
					if h.began[u].After(h.began[c.last]) {
						t.Errorf("%s was started after %s", u, c.last)
					}
				}
			}
			if h.holds != nil {
				t.Error("the links are still held cut")
			}
		})
	}
}

// An apply that takes just some units back to an older version, each to its own. A reader that isn't among them isn't
// touched, whatever its owner has now, and the page says so. One that is, is compared with what runs at its start.
func TestUnitsGoBackByThemselves(t *testing.T) {
	const fits = contract.LinkNotHeard // the fakes publish nothing
	rd := func(reads ...string) fakeUnit { return fakeUnit{reads: reads} }
	for name, c := range map[string]struct {
		old, now plant // of one version each: own, rd
		to       []string
		was, cut []string // rd's cut links before and after
		why      string   // what the page says of its link then
	}{
		"the owner lacks it then":     {old: plant{"": {"own": {has: "T DINT"}, "rd": rd("own: U INT")}}, now: plant{"": {"own": {has: "T INT"}, "rd": rd("own: T INT")}}, to: []string{"own"}, why: contract.LinkUnfit + " T"},
		"the owner has it again":      {old: plant{"": {"own": {has: "T INT"}, "rd": rd("own: U INT")}}, now: plant{"": {"own": {has: "T DINT"}, "rd": rd("own: T INT")}}, to: []string{"own"}, was: []string{"own"}, cut: []string{"own"}, why: contract.LinkCutFits},
		"the reader wants what went":  {old: plant{"": {"own": {has: "T INT"}, "rd": rd("own: T INT")}}, now: plant{"": {"own": {has: "U INT"}, "rd": rd("own: U INT")}}, to: []string{"rd"}, cut: []string{"own"}, why: contract.LinkCut + " T"},
		"the reader fits again":       {old: plant{"": {"own": {}, "rd": rd("own: T INT")}}, now: plant{"": {"own": {has: "T INT"}, "rd": rd("own: T DINT")}}, to: []string{"rd"}, was: []string{"own"}, why: fits},
		"both, and it reads another":  {old: plant{"": {"own": {has: "T INT"}, "rd": rd("own: T INT")}}, now: plant{"": {"own": {has: "U INT"}, "rd": rd("own: U INT")}}, to: []string{"own", "rd"}, why: fits},
		"both, and it reads the same": {old: plant{"": {"own": {has: "T INT"}, "rd": rd("own: T INT")}}, now: plant{"": {"own": {has: "T INT, U INT"}, "rd": {reads: []string{"own: T INT"}, file: "x"}}}, to: []string{"own", "rd"}, why: fits},
		"both, and it was cut before": {old: plant{"": {"own": {has: "T DINT"}, "rd": rd("own: T INT")}}, now: plant{"": {"own": {has: "T INT"}, "rd": {reads: []string{"own: T INT"}, file: "x"}}}, to: []string{"own", "rd"}, cut: []string{"own"}, why: contract.LinkCut + " T"},
	} {
		t.Run(name, func(t *testing.T) {
			p := plant{"c1": c.old[""], "c2": c.now[""]}
			p["c1"]["by"], p["c2"]["by"] = fakeUnit{}, fakeUnit{has: "X INT"} // it has an older version too, and nobody names it
			h, r, ctx := plantHost(t, p)
			h.LinkBroker = ""
			at, _ := testBroker(t, "")
			h.LinkBroker = "tcp://" + at
			startAll(t, h, ctx, "c2", "own", "rd", "by")
			if got := h.cutOf(t, "rd"); !slices.Equal(got, c.was) {
				t.Fatalf("before: cut %q, want %q", got, c.was)
			}
			roots, want, to := map[string]string{}, h.Running(), map[string]string{}
			for u := range want {
				roots[u] = h.rootOf(u)
			}
			for _, u := range c.to {
				to[u], want[u] = "c1", "c1"
			}
			res, err := r.Apply(ctx, contract.ApplyRequest{Commit: "c2", To: to})
			if err != nil || !res.OK || len(res.Units) != len(to) {
				t.Fatalf("%+v %v", res, err)
			}
			if got := h.Running(); !maps.Equal(got, want) {
				t.Errorf("runs %v, want %v", got, want)
			}
			for u, was := range roots {
				if (h.rootOf(u) == was) == slices.Contains(c.to, u) {
					t.Errorf("%s was touched: %v", u, h.rootOf(u) != was)
				}
			}
			if got := h.cutOf(t, "rd"); !slices.Equal(got, c.cut) {
				t.Errorf("cut %q, want %q", got, c.cut)
			}
			h.mu.Lock()
			if len(c.to) == 2 && h.began["rd"].Before(h.began["own"]) { // it may have been started before it too
				t.Error("the reader's run is from before its owner's")
			}
			h.mu.Unlock()
			got := ""
			for end := time.Now().Add(12 * time.Second); got != "own "+c.why && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
				got = whys(h.LinkFaults(ctx, "rd"))
			}
			if got != "own "+c.why {
				t.Errorf("the page says %q, want %q", got, c.why)
			}
		})
	}
}

func (h *NautHost) rootOf(unit string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.roots[unit]
}

// What a unit runs, by whether it has a links.yaml and the box a broker. The command line is the
// same each time: a controller that an earlier Cuttle left is known by it.
func TestTheManifestThatAUnitRuns(t *testing.T) {
	const own = "name: u # mine\nretain: {}\n"
	for _, c := range []struct {
		name, links, broker string
		has, not            []string
	}{
		{"nothing", "", "", []string{own}, []string{"sparkplug"}},
		{"a broker", "", "tcp://127.0.0.1:1", []string{"edge-node: u", "tcp://127.0.0.1:1", "retain: {}"}, []string{"sparkplug-host"}},
		{"links, no broker", "x", "", []string{"sparkplug-host", links.CutOff, "retain: {}"}, []string{"edge-node"}},
		{"links and a broker", "x", "tcp://127.0.0.1:1", []string{"sparkplug-host", "edge-node: u"}, []string{links.CutOff}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, ctx := fakeHost(t)
			h.LinkBroker = c.broker
			export := h.Export
			var given string // the export, as whoever checks it sees it
			h.Export = func(ctx context.Context, commit, dir string) error {
				if err := export(ctx, commit, dir); err != nil {
					return err
				}
				udir := filepath.Join(dir, "units", "u")
				if c.links != "" {
					os.WriteFile(filepath.Join(udir, links.Name), []byte(c.links), 0o644)
					os.WriteFile(filepath.Join(udir, links.ManifestFile), []byte(boundText("own: T INT")), 0o644)
				}
				err := os.WriteFile(filepath.Join(udir, "nautilus.yaml"), []byte(own), 0o644)
				b, _ := os.ReadFile(filepath.Join(udir, "nautilus.yaml"))
				given = string(b)
				return err
			}
			if err := h.Start(ctx, "u", "c1"); err != nil {
				t.Fatal(err)
			}
			root := h.rootOf("u")
			b, err := os.ReadFile(filepath.Join(root, "nautilus.yaml"))
			if err != nil || given != own {
				t.Fatal(err, given)
			}
			if c.links == "" && c.broker == "" && string(b) != own {
				t.Errorf("another manifest: %s", b)
			}
			for _, w := range c.has {
				if !strings.Contains(string(b), w) {
					t.Errorf("no %q in\n%s", w, b)
				}
			}
			for _, w := range c.not {
				if strings.Contains(string(b), w) {
					t.Errorf("%q in\n%s", w, b)
				}
			}
			if saves(root) != savesSome {
				t.Error("the unit doesn't count as one that saves any more")
			}
		})
	}
}

// A manifest that can't be made keeps a reader from starting, and costs any other unit only its
// publishing.
func TestAManifestThatCantBeMade(t *testing.T) {
	for _, reads := range []bool{false, true} {
		h, ctx := fakeHost(t)
		h.LinkBroker = "tcp://127.0.0.1:1"
		export := h.Export
		const own = "- no mapping\n"
		h.Export = func(ctx context.Context, commit, dir string) error {
			err := export(ctx, commit, dir)
			os.WriteFile(filepath.Join(dir, "units", "u", "nautilus.yaml"), []byte(own), 0o644)
			if reads {
				os.WriteFile(filepath.Join(dir, "units", "u", links.Name), nil, 0o644)
			}
			return err
		}
		err := h.Start(ctx, "u", "c1")
		if reads != (err != nil) {
			t.Fatalf("reads %v: %v", reads, err)
		}
		if reads {
			if ents, _ := os.ReadDir(filepath.Join(h.StateDir, "exports")); len(ents) > 0 {
				t.Error("the export of a unit that didn't start is left")
			}
			continue
		}
		if b, _ := os.ReadFile(filepath.Join(h.rootOf("u"), "nautilus.yaml")); string(b) != own {
			t.Errorf("%s", b)
		}
	}
}

// An owner that keeps ending has no process to ask. It counts as one that doesn't run, and keeps its link.
func TestAnOwnerThatKeepsEnding(t *testing.T) {
	h, ctx := fakeHost(t)
	h.mu.Lock()
	h.init()
	h.units["own"] = "c1" // it was started, and the supervisor waits to start it again
	h.mu.Unlock()
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	reads := &links.File{Reads: []links.Read{{From: "own", Tags: []links.Tag{{Tag: "T", Type: "INT"}}}}}
	if got := h.compare(short, reads); len(got) != 0 {
		t.Errorf("%+v", got)
	}
}

// fieldsPlant has an owner with three structures that rd reads, and counts the looks at their fields. look
// answers each.
func fieldsPlant(t *testing.T, look func(n int32, naut, dir string) string) (*NautHost, context.Context, *atomic.Int32) {
	t.Helper()
	own, rd := fakeUnit{has: "A P, B P, C P"}, fakeUnit{reads: []string{"own: A P, B P, C P"}}
	more := own
	more.has += ", T INT"
	h, _, ctx := plantHost(t, plant{"c1": {"own": own, "rd": rd}, "c2": {"own": more, "rd": rd}})
	var n atomic.Int32
	h.CheckFields = func(_ context.Context, naut, _, dir string) ([]byte, int, error) {
		return []byte(look(n.Add(1), naut, dir)), 0, nil
	}
	return h, ctx, &n
}

const fieldsFit = `{"diagnostics":[]}`

func wantABC() (all []links.Wanted, keys []string) {
	for _, tag := range []string{"A", "B", "C"} {
		w := links.Wanted{Tag: tag, Type: links.Type{Name: "P", Fields: []links.Field{{Name: "Run", Type: "BOOL"}}}}
		all, keys = append(all, w), append(keys, fieldsKey(w))
	}
	return all, keys
}

// All that is read of an owner is one look, and each has an answer of its own.
func TestAllFieldsAreOneLook(t *testing.T) {
	h, ctx, n := fieldsPlant(t, func(_ int32, _, dir string) string {
		for i := range 3 {
			if _, err := os.Stat(filepath.Join(dir, links.FieldsFile(i))); err != nil {
				return ""
			}
		}
		return `{"diagnostics":[{"severity":"error","file":"` + links.FieldsFile(1) + `","line":2,"message":"no"}]}`
	})
	startAll(t, h, ctx, "c1", "own")
	want, _ := wantABC()
	if got := h.fields(ctx, "own", want); len(got) != 3 || len(slices.DeleteFunc(slices.Collect(maps.Values(got)), func(wrong bool) bool { return !wrong })) != 1 {
		t.Errorf("%v", got)
	}
	startAll(t, h, ctx, "c1", "rd")
	if n.Load() != 1 {
		t.Errorf("%d looks", n.Load())
	}
	if got := h.cutOf(t, "rd"); !slices.Equal(got, []string{"own"}) {
		t.Errorf("cut %q", got)
	}
}

// A look that takes longer than who asks can wait goes on, and the next one who asks has its answer.
func TestALookAtFieldsGoesOn(t *testing.T) {
	gate := make(chan struct{})
	h, ctx, n := fieldsPlant(t, func(int32, string, string) string { <-gate; return fieldsFit })
	startAll(t, h, ctx, "c1", "own")
	want, _ := wantABC()
	short, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if got := h.fields(short, "own", want); len(got) != 0 {
		t.Errorf("%v before the answer", got)
	}
	close(gate)
	if got := h.fields(ctx, "own", want); len(got) != 3 || n.Load() != 1 {
		t.Errorf("%v after %d looks", got, n.Load())
	}
}

// An answer about a version that doesn't run any more isn't one about the version that does.
func TestAFieldsAnswerOfAnotherVersion(t *testing.T) {
	gate, asked := make(chan struct{}), make(chan struct{}, 9)
	h, ctx, _ := fieldsPlant(t, func(n int32, _, _ string) string {
		asked <- struct{}{}
		if n == 1 {
			<-gate
		}
		return fieldsFit
	})
	h.LinkBroker = "" // nobody else asks
	start := func(commit string) {
		startAll(t, h, ctx, commit, "own")
		sum := h.nautSum(h.Naut) // as with a broker, or nothing is asked at all
		h.mu.Lock()
		h.nauts["own"] = nautRun{h.Naut, sum}
		h.mu.Unlock()
	}
	start("c1")
	want, _ := wantABC()
	got := make(chan map[string]bool)
	go func() { got <- h.fields(ctx, "own", want) }()
	<-asked
	h.Stop("own")
	start("c2")
	close(gate)
	if g := <-got; len(g) != 0 {
		t.Errorf("%v", g)
	}
	if g := h.fields(ctx, "own", want); len(g) != 3 {
		t.Errorf("asked anew: %v", g)
	}
}

// The naut that the owner was started from looks, and its answers are no other's.
func TestTheFieldsGoByTheOwnersNaut(t *testing.T) {
	var mu sync.Mutex
	var by []string
	h, ctx, _ := fieldsPlant(t, func(_ int32, naut, _ string) string {
		mu.Lock()
		defer mu.Unlock()
		by = append(by, naut)
		return fieldsFit
	})
	other := filepath.Join(t.TempDir(), "naut")
	if err := os.WriteFile(other, []byte(fakeNaut+"# newer\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	first, now := h.Naut, h.Naut
	h.Pick = func(string) string { mu.Lock(); defer mu.Unlock(); return now }
	want, _ := wantABC()
	for _, naut := range []string{first, other, first} {
		mu.Lock()
		now = naut
		mu.Unlock()
		h.Stop("own")
		startAll(t, h, ctx, "c1", "own")
		if got := h.fields(ctx, "own", want); len(got) != 3 {
			t.Errorf("%s: %v", naut, got)
		}
	}
	// Another naut in place of the file that runs: what is kept is of the one that runs, and no more can be asked.
	if err := os.WriteFile(first, []byte(fakeNaut+"# newest\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	more := append(slices.Clone(want), links.Wanted{Tag: "B", Type: links.Type{Name: "P", Fields: []links.Field{{Name: "More", Type: "BOOL"}}}})
	if got := h.fields(ctx, "own", more); len(got) != 3 {
		t.Errorf("after another naut took its place: %v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(by, []string{first, other}) {
		t.Errorf("looked: %q", by)
	}
}

// A group gets no signal once its first process has been waited for: the number can be another one's then.
func TestAGroupIsSignalledWhileItIsOurs(t *testing.T) {
	out := filepath.Join(t.TempDir(), "beat")
	c := exec.Command("sh", "-c", "(while :; do echo x >>"+out+"; sleep 0.05; done) >/dev/null 2>&1 & sleep 0.3")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var g procGroup
	if err := g.signal(syscall.SIGKILL); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("before the start: %v", err)
	}
	if err := g.start(c); err != nil {
		t.Fatal(err)
	}
	if err := g.signal(0); err != nil {
		t.Errorf("while it runs: %v", err)
	}
	if err := g.wait(c); err != nil {
		t.Errorf("the end that it had: %v", err)
	}
	if err := g.signal(0); !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("afterwards: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	one, _ := os.ReadFile(out)
	time.Sleep(300 * time.Millisecond)
	if two, _ := os.ReadFile(out); len(one) == 0 || len(one) != len(two) {
		t.Errorf("what it started goes on: %d, then %d", len(one), len(two))
	}
}
