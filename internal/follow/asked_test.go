package follow

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
)

func someBuilds(at time.Time) Builds {
	return Builds{By: "ann", At: at.UTC().Truncate(time.Second), SigningKey: "/k/b.key", Remote: "https://git.example.com/p.git", TokenFile: "/k/t", Checks: []string{"test"}}
}

func TestAskingAServeThatRuns(t *testing.T) {
	t.Parallel()
	b := newPromoBox(t)
	b.start()
	d, now := OpenDir(b.state), time.Now()
	logs := 0
	logf := func(string, ...any) { logs++ }
	if _, ok := d.TakeAsk(now, logf); ok || logs != 0 {
		t.Fatal("nobody asked", logs)
	}
	ask := Ask{Seen: b.prev, Builds: someBuilds(now)}
	id, err := d.Ask(ask)
	b.must(err)
	if st, err := os.Stat(d.file(askFile)); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", st, err)
	}
	if _, err := d.Ask(ask); !errors.Is(err, errAsked) {
		t.Errorf("a second one beside it: %v", err)
	}
	if a, err := d.Answered(id); a != nil || err != nil {
		t.Errorf("before it is taken: %+v %v", a, err)
	}
	got, ok := d.TakeAsk(now, logf)
	if !ok || got.ID != id || got.Seen != ask.Seen || got.Builds.By != "ann" || got.Builds.Checks[0] != "test" {
		t.Fatalf("%v %+v", ok, got)
	}
	if _, ok := d.TakeAsk(now, logf); ok {
		t.Error("taken twice")
	}
	if d.TakeBack(id) {
		t.Error("taken back from a serve that has it")
	}
	if _, err := d.Ask(ask); !errors.Is(err, errAsked) {
		t.Errorf("a second one while serve is at it: %v", err)
	}
	if a, err := d.Answered(id); a != nil || err != nil {
		t.Errorf("while serve is at it: %+v %v", a, err)
	}
	b.must(d.Answer(Answer{ID: id, Done: true, Text: "b is the builder"}))
	a, err := d.Answered(id)
	if err != nil || a == nil || !a.Done || a.Text != "b is the builder" {
		t.Errorf("%+v %v", a, err)
	}
	if _, err := d.Answered(id); !errors.Is(err, ErrNotTaken) {
		t.Errorf("answered twice: %v", err)
	}

	id, err = d.Ask(ask)
	b.must(err)
	if !d.TakeBack(id) {
		t.Error("not taken back")
	}
	if _, ok := d.TakeAsk(now, logf); ok {
		t.Error("one that was taken back is taken up")
	}
	left := 0
	d.each("promote", func(string) { left++ })
	if left != 0 || logs != 0 {
		t.Errorf("%d files are left, %d lines logged", left, logs)
	}
}

// What a serve that ended was asked is nothing to the next one, also when it had begun.
func TestAnAskIsNotForTheNextStart(t *testing.T) {
	t.Parallel()
	for _, taken := range []bool{false, true} {
		b := newPromoBox(t)
		b.start()
		d := OpenDir(b.state)
		id, err := d.Ask(Ask{Seen: b.prev, Builds: someBuilds(time.Now())})
		b.must(err)
		if taken {
			if _, ok := d.TakeAsk(time.Now(), t.Logf); !ok {
				t.Fatal("not taken")
			}
		}
		b.must(d.DropAsks())
		if _, ok := d.TakeAsk(time.Now(), t.Logf); ok {
			t.Error("taken up by the next start")
		}
		if _, err := d.Answered(id); !errors.Is(err, ErrNotTaken) {
			t.Errorf("the command isn't told: %v", err)
		}
	}
}

func TestAnAskThatIsNotHeeded(t *testing.T) {
	t.Parallel()
	b := newPromoBox(t)
	b.start()
	d, now := OpenDir(b.state), time.Now()
	for name, at := range map[string]time.Time{"too old": now.Add(-AskFor - 2*time.Second), "from tomorrow": now.Add(24 * time.Hour)} {
		id, err := d.Ask(Ask{Seen: b.prev, Builds: someBuilds(at)})
		b.must(err)
		said := ""
		if _, ok := d.TakeAsk(now, func(f string, a ...any) { said = f }); ok || said == "" {
			t.Errorf("%s: taken, or nothing is logged", name)
		}
		if _, err := d.Answered(id); !errors.Is(err, ErrNotTaken) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, s := range []string{"", "{", `{"v": 1, "joined": "x"}`} {
		b.must(os.WriteFile(d.file(askFile), []byte(s), 0o600))
		if _, ok := d.TakeAsk(now, t.Logf); ok {
			t.Errorf("%q is taken up", s)
		}
		if _, err := os.Lstat(d.file(takenFile)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%q is left: %v", s, err)
		}
	}
	for name, change := range map[string]func(x *Builds){
		"no name": func(x *Builds) { x.By = "" }, "two lines": func(x *Builds) { x.By = "a\nb" }, "no key": func(x *Builds) { x.SigningKey = "" },
		"neither CI nor none": func(x *Builds) { x.Checks = nil }, "both": func(x *Builds) { x.NoCI = true },
		"none, and an API": func(x *Builds) { x.Checks, x.NoCI, x.CIAPI = nil, true, "https://ci" },
	} {
		x := someBuilds(now)
		change(&x)
		if _, err := d.Ask(Ask{Seen: b.prev, Builds: x}); err == nil {
			t.Errorf("%s: asked", name)
		}
		if err := d.SaveBuilds(x); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
}

func TestWhatItBuildsWithIsKept(t *testing.T) {
	t.Parallel()
	b := newPromoBox(t)
	b.start()
	d := OpenDir(b.state)
	if _, err := d.Builds(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("none yet: %v", err)
	}
	want := someBuilds(time.Now())
	b.must(d.SaveBuilds(want))
	if got, err := d.Builds(); err != nil || got.By != want.By || !got.At.Equal(want.At) || got.SigningKey != want.SigningKey || got.Checks[0] != "test" {
		t.Errorf("%+v %v", got, err)
	}
	for _, s := range []string{"{", `{"v": 1, "joined": "x"}`} {
		b.must(os.WriteFile(d.file(buildsFile), []byte(s), 0o600))
		if _, err := d.Builds(); err == nil || !strings.Contains(err.Error(), buildsFile) {
			t.Errorf("%q: %v", s, err)
		}
	}
}

// A builder has no "Go back", so a hold isn't dropped without a word.
func TestAHeldInstanceDoesNotBecomeTheBuilder(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ file, want string }{
		"held":             {"", "ann holds units here on an older version"},
		"it can't be read": {"{", "can't be read"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newPromoBox(t)
			f := b.start()
			b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# two\n"})
			b.sign(nil)
			b.turn(f)
			b.must(b.goBack(f, b.main))
			if c.file != "" {
				b.must(os.WriteFile(f.Dir.file(backFile), []byte(c.file), 0o600))
			}
			before := b.git(b.server, "for-each-ref")
			if _, _, err, _ := b.promote(b.mine, func(goahead.Record) error { t.Error("a person was asked"); return nil }); err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "Let go first") {
				t.Errorf("%v", err)
			}
			if now := b.git(b.server, "for-each-ref"); now != before {
				t.Errorf("the server has %q, had %q", now, before)
			}
		})
	}
}
