package builder

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// gitDiff is git's own diff of two versions of a file, with its hunks and
// what it writes after "@@".
func gitDiff(t *testing.T, before, after string) string {
	t.Helper()
	dir := t.TempDir()
	for n, s := range map[string]string{"a": before, "b": after} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("git", "diff", "--no-index", "--no-color", "a", "b")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	if x := (*exec.ExitError)(nil); err != nil && (!errors.As(err, &x) || x.ExitCode() != 1) {
		t.Fatal(err)
	}
	return string(out)
}

// keyFile is a file with a key of 40 lines between lines of program, each
// line its own. Lines of a key start with SECRET.
func keyFile(begin, end string) []string {
	var ls []string
	for i := range 30 {
		ls = append(ls, fmt.Sprintf("before%d := 1;", i))
	}
	ls = append(ls, begin)
	for i := range 40 {
		ls = append(ls, fmt.Sprintf("SECRET%02dAAAABBBBCCCCDDDDEEEEFFFFGGGGHHHH", i))
	}
	ls = append(ls, end)
	for i := range 30 {
		ls = append(ls, fmt.Sprintf("after%d := 1;", i))
	}
	return ls
}

// wideLine is start made n characters wide, and wide is ls with each line of
// its key made so.
func wideLine(start string, n int) string { return start + strings.Repeat("A", n-len(start)) }

func wide(ls []string, n int) []string {
	out := append([]string(nil), ls...)
	for i, l := range out {
		if strings.HasPrefix(l, "SECRET") {
			out[i] = wideLine(l, n)
		}
	}
	return out
}

const pemB, pemE = "-----BEGIN RSA PRIVATE KEY-----", "-----END RSA PRIVATE KEY-----"

// hidden is redactChange, which must not fail.
func hidden(t *testing.T, unified, before, after string) string {
	t.Helper()
	red, err := redactChange(t.Context(), unified, before, after)
	if err != nil {
		t.Fatal(err)
	}
	return red
}

func file(ls []string) string { return strings.Join(ls, "\n") + "\n" }

// edit is ls with line i changed.
func edit(ls []string, i int, to string) []string {
	out := append([]string(nil), ls...)
	out[i] = to
	return out
}

// A hunk that starts inside a PEM block, or lies wholly in one, has no BEGIN
// line: its lines are known by their numbers in the whole file. Every other
// line is shown, and no line is lost.
func TestRedactChangeInsideAPEMBlock(t *testing.T) {
	old := keyFile(pemB, pemE)
	const changed = "SECRETnewAAAABBBBCCCCDDDDEEEEFFFF"
	for name, c := range map[string]struct {
		before, after []string
		shown         []string
	}{
		"in the middle of the block":                {old, edit(old, 50, changed), nil},
		"two hunks in one block":                    {old, edit(edit(old, 35, changed), 60, changed), nil},
		"at its end":                                {old, edit(old, 70, changed), []string{" after0 := 1;", " after1 := 1;"}},
		"just after it":                             {old, edit(old, 73, "after1 := 2;"), []string{"-after1 := 1;", "+after1 := 2;", " after0 := 1;"}},
		"far after it":                              {old, edit(old, 90, "after18 := 2;"), []string{"-after18 := 1;", "+after18 := 2;"}},
		"at its start":                              {old, edit(old, 31, changed), []string{" before29 := 1;"}},
		"lines before it moved":                     {old, append([]string{"new := 1;", "new := 2;"}, edit(old, 50, changed)...), []string{"+new := 1;"}},
		"a line taken out of it":                    {old, append(append([]string(nil), old[:50]...), old[51:]...), nil},
		"the block is new":                          {append(append([]string(nil), old[:30]...), old[72:]...), old, []string{" after0 := 1;"}},
		"the block is gone":                         {old, append(append([]string(nil), old[:30]...), old[72:]...), []string{" after0 := 1;"}},
		"the new one has no BEGIN":                  {old, edit(edit(old, 30, "x := 1;"), 50, changed), nil},
		"neither has a BEGIN":                       {edit(old, 30, "x := 1;"), edit(edit(old, 30, "x := 1;"), 50, changed), nil},
		"a key after the END":                       {edit(old, 71, "SECRETtail"+pemE+" "+fakeKeys["anthropic"]), edit(edit(old, 71, "SECRETtail"+pemE+" "+fakeKeys["anthropic"]), 69, changed), nil},
		"no END":                                    {append(append([]string(nil), old[:71]...), old[72:]...), append(append([]string(nil), edit(old, 60, changed)[:71]...), edit(old, 90, "after18 := 2;")[72:]...), []string{"-after18 := 1;", "+after18 := 2;"}},
		"BEGIN and END taken off it":                {old, edit(edit(edit(old, 30, "x := 1;"), 71, "y := 1;"), 50, changed), nil},
		"BEGIN and END put on it":                   {edit(edit(edit(old, 30, "x := 1;"), 71, "y := 1;"), 50, changed), old, nil},
		"BEGIN and END put on, first line edited":   {slices.Concat(old[:30], old[31:71], old[72:]), edit(old, 31, changed), nil},
		"BEGIN and END taken off, last line edited": {old, slices.Concat(old[:30], edit(old, 70, changed)[31:71], old[72:]), nil},
		"another body, without BEGIN and END":       {old, slices.Concat(old[:30], slices.Repeat([]string{changed}, 40), old[72:]), []string{" after0 := 1;"}},
		"headers":                                   {slices.Concat(old[:31], []string{"Proc-Type: 4,ENCRYPTED", "DEK-Info: AES-128-CBC,AB", ""}, old[31:]), slices.Concat(old[:31], []string{"Proc-Type: 4,ENCRYPTED", "DEK-Info: AES-128-CBC,AB", ""}, edit(old, 50, changed)[31:]), nil},
		"a short last line and a checksum":          {slices.Concat(old[:30], old[31:71], []string{"SECRET1=", "=abcd"}, old[71:]), slices.Concat(old[:30], edit(old, 70, changed)[31:71], []string{"SECRET2=", "=abcd"}, old[71:]), nil},
		"headers and no END":                        {slices.Concat(old[:31], []string{"DEK-Info: AES-128-CBC,AB", ""}, old[31:71], old[72:]), slices.Concat(old[:31], []string{"DEK-Info: AES-128-CBC,AB", ""}, edit(old, 50, changed)[31:71], old[72:]), nil},
		"BEGIN put on, first line taken out":        {slices.Concat(old[:30], old[31:71], old[72:]), slices.Concat(old[:31], old[32:]), nil},
		"a character in both":                       {keyFile("-----BEGIN\u200b PRIVATE KEY-----", "-----END\u200b PRIVATE KEY-----"), edit(keyFile("-----BEGIN\u200b PRIVATE KEY-----", "-----END\u200b PRIVATE KEY-----"), 50, changed), nil},
		"a BEGIN with a character in it":            {keyFile("-----BEGIN\u200b RSA PRIVATE KEY-----", pemE), edit(keyFile("-----BEGIN\u200b RSA PRIVATE KEY-----", pemE), 50, changed), nil},
		"lines of 77":                               {wide(old, 77), edit(wide(old, 77), 50, wideLine("SECRETnew", 77)), []string{}},
		"lines of 100":                              {wide(old, 100), edit(wide(old, 100), 50, wideLine("SECRETnew", 100)), nil},
		"lines of 4000":                             {wide(old, 4000), edit(wide(old, 4000), 50, wideLine("SECRETnew", 4000)), nil},
		"lines of 100, no END":                      {edit(wide(old, 100), 71, "x := 1;"), edit(edit(wide(old, 100), 71, "x := 1;"), 50, wideLine("SECRETnew", 100)), nil},
		"lines of 100, BEGIN and END taken off":     {wide(old, 100), edit(edit(edit(wide(old, 100), 30, "x := 1;"), 71, "y := 1;"), 50, wideLine("SECRETnew", 100)), nil},
		"lines of 100, BEGIN and END put on":        {edit(edit(edit(wide(old, 100), 30, "x := 1;"), 71, "y := 1;"), 50, wideLine("SECRETnew", 100)), wide(old, 100), nil},
	} {
		t.Run(name, func(t *testing.T) {
			u := gitDiff(t, file(c.before), file(c.after))
			red := hidden(t, u, file(c.before), file(c.after))
			// What get_diff sends is made from the card's.
			for who, s := range map[string]string{"the card": red, "an agent": Words(red, true)} {
				if strings.Contains(s, "SECRET") || strings.Contains(s, "sk-ant") {
					t.Errorf("%s is shown a key:\n%s", who, s)
				}
				if strings.Count(s, "\n") != strings.Count(u, "\n") {
					t.Errorf("%s: %d lines of %d", who, strings.Count(s, "\n"), strings.Count(u, "\n"))
				}
				for _, w := range c.shown {
					if !strings.Contains(s, "\n"+w+"\n") {
						t.Errorf("%s isn't shown %q:\n%s", who, w, s)
					}
				}
			}
			for i, ln := range strings.Split(red, "\n") {
				if was := strings.Split(u, "\n")[i]; ln != was && was != "" && !strings.Contains(was, "SECRET") && !strings.Contains(was, "PRIVATE KEY") && !strings.HasSuffix(was, "=abcd") && !strings.HasPrefix(was, "@@") && !strings.HasSuffix(was, "x := 1;") && !strings.HasSuffix(was, "y := 1;") {
					t.Errorf("hidden and no key's: %q", was)
				}
			}
		})
	}
	// A file with no key keeps every byte, what git says after @@ too.
	plain := strings.Split(strings.Repeat("a\nb\nFUNCTION f : INT\nc\nd\ne\ng\nh\n", 5), "\n")
	u := gitDiff(t, file(plain), file(edit(plain, 22, "changed")))
	if got := hidden(t, u, file(plain), file(edit(plain, 22, "changed"))); got != u || !strings.Contains(u, "@@ FUNCTION") {
		t.Errorf("changed:\n%s", got)
	}
}

// A BEGIN in a comment, with no END, hides no line of program after it.
func TestABeginWithNoEndHidesNoProgram(t *testing.T) {
	ls := keyFile("(* "+pemB+" *)", "x := 1;")
	for i := 31; i < 71; i++ {
		ls[i] = fmt.Sprintf("speed%d := speed%d + 1;", i, i)
	}
	after := edit(ls, 50, "speed50 := 0;")
	if red := hidden(t, gitDiff(t, file(ls), file(after)), file(ls), file(after)); !strings.Contains(red, "\n+speed50 := 0;\n") {
		t.Errorf("a change is hidden from its approver:\n%s", red)
	}
}

// changeWS is a workspace whose diff is git's own.
type changeWS struct {
	*memWS
	t        *testing.T
	versions map[string]string // by commit
	before   []string
	after    []string
}

func (w *changeWS) Diff(_ context.Context, from, to string) ([]api.FileDiff, error) {
	old, after := file(w.before), file(w.after)
	w.versions = map[string]string{from: old, to: after}
	return []api.FileDiff{{Path: "units/lift/programs/main.st", Change: api.Modified, Unified: gitDiff(w.t, old, after)}}, nil
}

func (w *changeWS) File(_ context.Context, commit, _ string, _ int64) ([]byte, error) {
	return []byte(w.versions[commit]), nil
}

type unreadable struct{ *changeWS }

func (unreadable) File(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotFile
}

// The card, for a person and for their agent: a change inside a PEM block. A
// file that can't be read whole shows no line of its diff.
func TestTheCardHidesAChangeInsideAKey(t *testing.T) {
	e, s := svcSetup(t, editLift)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(res.ID, store.Review)
	const changed = "SECRETnewAAAABBBBCCCCDDDD"
	old := keyFile(pemB, pemE)
	bare := edit(edit(edit(old, 30, "x := 1;"), 71, "y := 1;"), 50, changed) // the key without its BEGIN and END
	moved := append(slices.Repeat([]string{"new := 1;"}, 45), edit(old, 50, changed)...)
	for name, w := range map[string]Workspace{
		"moved":         &changeWS{memWS: e.ws, t: t, before: old, after: moved},
		"a key in old":  &changeWS{memWS: e.ws, t: t, before: old, after: bare},
		"a key in new":  &changeWS{memWS: e.ws, t: t, before: bare, after: old},
		"can't be read": unreadable{&changeWS{memWS: e.ws, t: t, before: old, after: moved}},
	} {
		e.b.WS = w
		for _, c := range []api.Caller{front, agent} {
			d, err := s.Get(e.ctx, c, res.ID)
			if err != nil || len(d.Diff.Logic) != 1 {
				t.Fatalf("%s, %s: %v", name, c.From, err)
			}
			if u := d.Diff.Logic[0].Unified; strings.Contains(u, "SECRET") || !strings.Contains(u, "\n+"+KeyRedacted) {
				t.Errorf("%s, %s: %s", name, c.From, u)
			}
		}
	}
}

// aReview is a request in review, whose card is then read from another
// workspace.
func aReview(t *testing.T) (*env, func(Workspace, api.Caller) (api.Detail, error)) {
	t.Helper()
	e, s := svcSetup(t, editLift)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "x"})
	if err != nil {
		t.Fatal(err)
	}
	e.step()
	e.want(res.ID, store.Review)
	return e, func(w Workspace, c api.Caller) (api.Detail, error) {
		e.b.WS = w
		return s.Get(e.ctx, c, res.ID)
	}
}

// keyFlags are the key-shaped flags of a card.
func keyFlags(d api.Detail) (fl []store.Flag) {
	for _, f := range d.Flags {
		if f.Kind == store.FlagKeyShaped {
			fl = append(fl, f)
		}
	}
	return fl
}

// A file that only names the markers hides no ordinary change from the person
// who approves it, nor from their agent (get_diff sends Words of the card's).
func TestTheCardShowsAChangeNearMarkers(t *testing.T) {
	var program, tags []string
	for i := range 300 {
		program = append(program, fmt.Sprintf("speed%d := speed%d + 1;", i, i))
	}
	for i := range 60 {
		tags = append(tags, fmt.Sprintf("tag%d: %d", i, i))
	}
	mention := edit(edit(program, 5, "(* not "+pemB+" *)"), 290, "(* nor "+pemE+" *)")
	notes := append([]string{"# reject anything with " + pemB + " in it"}, tags...)
	below := append(append([]string(nil), tags...), "# or with "+pemE)
	wordy := append(append([]string(nil), tags...), "ELSE", "(* "+pemE+" *)")
	long := append([]string{"(* " + pemB + " *)"}, tags...)
	for i := range long[1:] {
		long[i+1] = fmt.Sprintf("total%d := %stotal0;", i, strings.Repeat("total1 + ", 12)) // over 76 wide
	}
	long = append(long, "(* "+pemE+" *)")
	e, get := aReview(t)
	for name, c := range map[string]struct {
		before, after []string
		shown         []string
		flags         int
	}{
		"both markers far off":        {mention, edit(mention, 150, "speed150 := 0;"), []string{"-speed150 := speed150 + 1;", "+speed150 := 0;", " speed149 := speed149 + 1;"}, 0},
		"a BEGIN over YAML":           {notes, edit(notes, 40, "tag39: 999"), []string{"-tag39: 39", "+tag39: 999"}, 0},
		"an END under YAML":           {below, edit(below, 20, "tag20: 999"), []string{"-tag20: 20", "+tag20: 999"}, 0},
		"wide lines between both":     {long, edit(long, 30, "total29 := 0;"), []string{"+total29 := 0;", "-" + long[30], " " + long[29]}, 0},
		"a short word over an END":    {wordy, edit(wordy, 60, "OTHER"), []string{"-ELSE", "+OTHER"}, 0},
		"the change adds the markers": {program, edit(mention, 150, "speed150 := 0;"), []string{"-speed150 := speed150 + 1;", "+speed150 := 0;"}, 1},
	} {
		w := &changeWS{memWS: e.ws, t: t, before: c.before, after: c.after}
		for _, who := range []api.Caller{front, agent} {
			d, err := get(w, who)
			if err != nil || len(d.Diff.Logic) != 1 {
				t.Fatalf("%s, %s: %v", name, who.From, err)
			}
			u := d.Diff.Logic[0].Unified
			for _, want := range c.shown {
				for _, s := range []string{u, Words(u, true)} {
					if !strings.Contains(s, "\n"+want+"\n") {
						t.Errorf("%s, %s: %q isn't shown:\n%s", name, who.From, want, s)
					}
				}
			}
			if fl := keyFlags(d); len(fl) != c.flags {
				t.Errorf("%s, %s: flags %+v", name, who.From, fl)
			}
		}
	}
}

// Whatever changed line the card hides, a red flag on that card names the
// file, though the markers are on main already. It names each file once.
func TestAHiddenChangeIsFlagged(t *testing.T) {
	const p = "units/lift/programs/main.st"
	key := keyFile(pemB, pemE)
	lone := edit(keyFile("(* "+pemB+" *)", "x := 1;"), 32, "speed := 1;")
	e, get := aReview(t)
	for name, c := range map[string]struct {
		w    Workspace
		want int
	}{
		"a line of a key":         {&changeWS{memWS: e.ws, t: t, before: key, after: edit(key, 50, "SECRETnewAAAABBBBCCCCDDDD")}, 1},
		"a line of a wide key":    {&changeWS{memWS: e.ws, t: t, before: wide(key, 100), after: edit(wide(key, 100), 50, wideLine("SECRETnew", 100))}, 1},
		"a line taken out":        {&changeWS{memWS: e.ws, t: t, before: key, after: slices.Concat(key[:50], key[51:])}, 1},
		"two lines under a BEGIN": {&changeWS{memWS: e.ws, t: t, before: lone, after: edit(lone, 32, "speed := 0;")}, 1},
		"only context is hidden":  {&changeWS{memWS: e.ws, t: t, before: key, after: edit(key, 73, "after1 := 2;")}, 0},
		"a version can't be read": {unreadable{&changeWS{memWS: e.ws, t: t, before: key[:20], after: edit(key[:20], 9, "x")}}, 1},
	} {
		d, err := get(c.w, front)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		fl := keyFlags(d)
		if len(fl) != c.want || c.want == 1 && (fl[0].Severity != store.Red || !slices.Equal(fl[0].Paths, []string{p})) {
			t.Errorf("%s: flags %+v\n%s", name, fl, d.Diff.Logic[0].Unified)
		}
	}
	has := []store.Flag{{Kind: store.FlagKeyShaped, Paths: []string{"a"}}, {Kind: store.FlagUnshown, Paths: []string{"b"}}}
	if f := hiddenFlag(has, []string{"a"}); f != nil {
		t.Errorf("flagged twice: %+v", f)
	}
	if f := hiddenFlag(has, []string{"a", "b"}); f == nil || !slices.Equal(f.Paths, []string{"b"}) {
		t.Errorf("another kind's flag counts: %+v", f)
	}
}

type failing struct {
	*changeWS
	err error
}

func (w failing) File(context.Context, string, string, int64) ([]byte, error) { return nil, w.err }

// No card without its whole diff: a read that failed fails it, as Diff does.
func TestAFailedReadFailsTheCard(t *testing.T) {
	key := keyFile(pemB, pemE)
	e, get := aReview(t)
	for _, want := range []error{errors.New("git broke"), context.Canceled} {
		if _, err := get(failing{&changeWS{memWS: e.ws, t: t, before: key, after: edit(key, 50, "x")}, want}, front); !errors.Is(err, want) {
			t.Errorf("%v: %v", want, err)
		}
	}
}

type oneSided struct {
	*changeWS
	change api.Change
}

func (w oneSided) Diff(ctx context.Context, from, to string) ([]api.FileDiff, error) {
	fs, err := w.changeWS.Diff(ctx, from, to)
	fs[0].Change = w.change
	return fs, err
}

func (w oneSided) File(ctx context.Context, commit, p string, max int64) ([]byte, error) {
	if b, _ := w.changeWS.File(ctx, commit, p, max); len(b) > 1 {
		return b, nil
	}
	return nil, errors.New("the version that isn't there was read")
}

// An added or deleted file with an END and no BEGIN.
func TestAWholeFileWithNoBegin(t *testing.T) {
	ls := append(keyFile("x := 1;", pemE), "last := 1;")
	e, get := aReview(t)
	for name, w := range map[string]*changeWS{"+": {memWS: e.ws, t: t, after: ls}, "-": {memWS: e.ws, t: t, before: ls}} {
		c := oneSided{w, api.Added}
		if name == "-" {
			c.change = api.Deleted
		}
		d, err := get(c, front)
		if err != nil {
			t.Fatal(err)
		}
		if u := d.Diff.Logic[0].Unified; strings.Contains(u, "SECRET") || !strings.Contains(u, "\n"+name+"last := 1;\n") || !strings.Contains(u, "\n"+name+"before29 := 1;\n") {
			t.Errorf("%s: %s", name, u)
		}
	}
}

// Many markers cost one pass, and the pass ends with ctx. Two passes for
// each would take minutes.
func TestManyMarkersCostOnePass(t *testing.T) {
	for _, text := range []string{strings.Repeat(pemB+"x\n", 50_000), strings.Repeat(pemE+"\n", 50_000), strings.Repeat(pemB+"\na: b\n\n", 50_000), strings.Repeat("\n"+pemE, 50_000),
		// Fewer of the wide ones: the race detector makes 12 MB of them take
		// as long as the limit below.
		strings.Repeat(pemB+"\n"+strings.Repeat("A", 200)+"\n", 10_000), pemB + "\n" + strings.Repeat(strings.Repeat("A", 100)+"\n", 20_000) + strings.Repeat(pemE+"\n", 10_000)} {
		start := time.Now()
		if _, err := pemLines(t.Context(), text); err != nil {
			t.Fatal(err)
		}
		// Two passes per marker take minutes; one pass took over 10 s under
		// -race on a busy CI runner.
		if d := time.Since(start); d > 30*time.Second {
			t.Errorf("%.40q...: %v", text, d)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := redactChange(ctx, "@@ -1 +1 @@\n-a\n+b", text, ""); !errors.Is(err, context.Canceled) {
			t.Errorf("went on after its caller left: %v", err)
		}
	}
}
