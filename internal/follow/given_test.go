package follow

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGiven(t *testing.T) {
	t.Parallel()
	start := func(g Given, b Before) {
		t.Helper()
		if err := g.Start(func() (Before, error) { return b, nil }); err != nil {
			t.Fatal(err)
		}
	}
	give := func(g Given, name string, want bool) {
		t.Helper()
		if first, err := g.Give(name); err != nil || first != want {
			t.Errorf("%s: first %v, %v", name, first, err)
		}
	}
	names := []string{"a", "b"}

	g := OpenGiven(t.TempDir()) // the git server wasn't heard yet, or it has a go-ahead that this repo lacks
	start(g, Before{Named: names})
	give(g, "b", false)
	give(g, "c", false)
	if _, err := os.Lstat(filepath.Join(g.dir, givenFile)); err == nil {
		t.Error("a list before anybody knows who got a file")
	}

	g = OpenGiven(t.TempDir()) // a new system: the git server has no go-ahead, nor has this repo
	start(g, Before{Alone: true, Named: names})
	give(g, "b", true)
	give(g, "b", false)
	start(g, Before{}) // a later start changes nothing, whatever it says
	give(g, "b", false)
	give(g, "c", true)

	g = OpenGiven(t.TempDir()) // one from before the list
	give(g, "b", false)
	give(g, "b", false)
	start(g, Before{Signed: true, Named: names})
	give(g, "b", false)
	give(g, "c", true)

	g = OpenGiven(t.TempDir()) // a promoted builder: nobody here knows whom the old one gave files
	start(g, Before{Signed: true, Later: true, Named: names})
	give(g, "b", false)
	give(g, "new", false)

	// The list is damaged: nobody is first, and the next start that knows makes it with all names, also without a
	// go-ahead.
	for name, bad := range map[string]string{"cut short": `{"kind":`, "empty": "", "another kind": `{"kind":"x","v":1,"instances":[]}`,
		"a later format": `{"kind":"` + kindGiven + `","v":2,"instances":[]}`} {
		g = OpenGiven(t.TempDir())
		if err := os.WriteFile(filepath.Join(g.dir, givenFile), []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		give(g, "c", false)
		start(g, Before{Named: names})
		give(g, "d", false)
		start(g, Before{Alone: true, Named: names})
		if give(g, "b", false); t.Failed() {
			t.Fatal(name)
		}
		give(g, "e", true)
	}

	// It can't be made: an error, and no list that says less than it should.
	g = OpenGiven(t.TempDir())
	if err := g.Start(func() (Before, error) { return Before{Alone: true}, errors.New("git is broken") }); err == nil {
		t.Error("no error")
	}
	give(g, "b", false)
}

// Killed at any step: whoever got first once, never gets it again.
func TestGivenIsKilled(t *testing.T) {
	t.Parallel()
	for _, at := range []string{givenFile + " written", givenFile + " renamed"} {
		g := OpenGiven(t.TempDir())
		if err := g.Start(func() (Before, error) { return Before{Alone: true}, nil }); err != nil {
			t.Fatal(err)
		}
		cut := g
		cut.step = func(s string) {
			if s == at {
				panic(died{s})
			}
		}
		func() {
			defer func() {
				if _, ok := recover().(died); !ok {
					t.Errorf("%s: that step didn't come", at)
				}
			}()
			cut.Give("b")
		}()
		first, err := g.Give("b")
		if err != nil || first != strings.HasSuffix(at, "written") { // killed before the list had it: no file was made
			t.Errorf("%s: first %v, %v", at, first, err)
		}
		if first, err := g.Give("b"); err != nil || first {
			t.Errorf("%s, once more: first %v, %v", at, first, err)
		}
	}
}

// Of many at the same time only one is the first, and no name is lost.
func TestGivenAtTheSameTime(t *testing.T) {
	t.Parallel()
	g := OpenGiven(t.TempDir())
	if err := g.Start(func() (Before, error) { return Before{Alone: true}, nil }); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	firsts := map[string]int{}
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			name := string(rune('b' + i%4))
			first, err := g.Give(name)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			} else if first {
				firsts[name]++
			}
		}()
	}
	wg.Wait()
	for _, n := range []string{"b", "c", "d", "e"} {
		if firsts[n] != 1 {
			t.Errorf("%s was first %d times", n, firsts[n])
		}
	}
	if s, err := g.read(); err != nil || len(s.Instances) != 4 {
		t.Errorf("%+v %v", s, err)
	}
}

// When a join asks: whenever its state comes from the file alone, unless the file is the first one for a new folder, and
// whenever the state there is from a copy.
func TestJoinDoubts(t *testing.T) {
	t.Parallel()
	taken := Doubt{Taken: true}
	lose := func(b *box) { os.Remove(OpenDir(b.state).file(stateFile)) }
	gone := func(b *box) { os.RemoveAll(b.state) }
	// keep removes all in the follow folder but what keep says.
	keep := func(keep func(name string) bool) func(b *box) {
		return func(b *box) {
			d := OpenDir(b.state)
			ents, err := os.ReadDir(d.path)
			if err != nil {
				b.t.Fatal(err)
			}
			for _, e := range ents {
				if !keep(e.Name()) {
					os.RemoveAll(d.file(e.Name()))
				}
			}
		}
	}
	markers := keep(func(n string) bool { return strings.HasPrefix(n, markerPrefix) })
	repo := func(fetched bool, more ...string) func(b *box) {
		return func(b *box) {
			for _, args := range [][]string{{"fetch", "-q", b.src, "+refs/heads/main:refs/heads/main"}, more} {
				if !fetched || len(args) == 0 {
					continue
				}
				if out, err := exec.Command("git", append([]string{"--git-dir", OpenDir(b.state).Repo()}, args...)...).CombinedOutput(); err != nil {
					b.t.Fatalf("%v %s", err, out)
				}
			}
			keep(func(n string) bool { return n == "system.git" })(b)
		}
	}
	copied := func(b *box) { os.Remove(OpenDir(b.state).file(b.saved().Marker.Name)) }
	for name, c := range map[string]struct {
		do     func(b *box)
		second bool // the file isn't the first one
		o      JoinOpts
		want   Doubt // Copy: any sign
		keys   bool  // other keys
		old    bool  // the file is more than a day old, and --old-file is given
	}{
		"a new box":                            {do: gone},
		"a new box, an old file":               {do: gone, old: true, want: taken},
		"only the markers are left":            {do: markers, want: taken},
		"only the repo is left":                {do: repo(true), want: taken},
		"only the packed repo is left":         {do: repo(true, "pack-refs", "--all"), want: taken},
		"only a new repo is left":              {do: repo(false)}, // a join that was cut off before it saved
		"the state is lost, an old first file": {do: lose, old: true, want: taken},
		"a second file":                        {do: gone, second: true, want: taken},
		"again, sound":                         {second: true},
		"other keys, sound":                    {second: true, keys: true, o: JoinOpts{NewKeys: true}},
		"other keys, a copy":                   {second: true, keys: true, do: copied, o: JoinOpts{NewKeys: true}, want: Doubt{Copy: "x"}},
		"the state is lost":                    {do: lose, second: true, want: taken},
		"lost, the first file again":           {do: lose, want: taken},
		"the keys were moved away": {do: func(b *box) {
			os.Remove(OpenDir(b.state).file(identityFile))
			os.WriteFile(OpenDir(b.state).file(stateFile), []byte("{"), 0o600)
		}, want: taken},
		"it was the builder":          {do: gone, second: true, o: JoinOpts{WasBuilder: true}},
		"it was the builder, a copy":  {do: copied, second: true, o: JoinOpts{WasBuilder: true}, want: Doubt{Copy: "x"}},
		"a copy":                      {do: copied, second: true, want: Doubt{Copy: "x"}},
		"a copy, with the first file": {do: copied, want: Doubt{Copy: "x"}},
		"a copy, confirmed": {second: true, do: func(b *box) {
			copied(b)
			if err := OpenDir(b.state).Confirm(); err != nil {
				b.t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBox(t)
			if c.do != nil {
				c.do(b)
			}
			j := b.join()
			j.First = !c.second
			if c.keys {
				j.Builders = append(j.Builders, mustKey(t, "c", b.key.System).Public())
			}
			c.o.Now = time.Now()
			if c.old {
				j.Made, c.o.OldFile = c.o.Now.Add(-OldFile-time.Minute), true
			}
			d := OpenDir(b.state)
			before := tree(t, b.state)
			got, err := d.Doubts(j, c.o)
			if err != nil || got.Taken != c.want.Taken || (got.Copy != "") != (c.want.Copy != "") {
				t.Fatalf("%+v, %v", got, err)
			}
			if got != (Doubt{}) {
				for _, wrong := range []Doubt{{}, {Taken: !got.Taken, Copy: got.Copy}, {Taken: got.Taken, Copy: got.Copy + "."}} {
					c.o.Answered = wrong
					if _, err := d.Join(j, c.o); !errors.Is(err, ErrDoubt) {
						t.Errorf("answered %+v: %v", wrong, err)
					}
				}
			}
			if now := tree(t, b.state); now != before {
				t.Errorf("changed before the word:\n%s\nwas\n%s", now, before)
			}
			c.o.Answered = got
			if _, err := d.Join(j, c.o); err != nil {
				t.Fatal(err)
			}
			c.o.Answered = Doubt{}
			if again, err := d.Doubts(j, c.o); err != nil || again != (Doubt{}) {
				t.Errorf("asks again: %+v, %v", again, err)
			}
		})
	}
}

// tree is every file below dir with its hash, or that dir is none.
func tree(t *testing.T, dir string) string {
	t.Helper()
	if _, err := os.Lstat(dir); err != nil {
		return "none"
	}
	out, err := exec.Command("sh", "-c", `cd "$1" && find . -type d | sort && find . -type f -exec sha256sum {} + | sort`, "sh", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	return string(out)
}

// A file says whether it is the first one, and one from an older builder says nothing.
func TestJoinFileSaysFirst(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	for _, first := range []bool{true, false} {
		j := b.join()
		j.First = first
		data, err := j.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), `"first"`) != first {
			t.Errorf("first %v: %s", first, data)
		}
		p := filepath.Join(t.TempDir(), "b.join")
		os.WriteFile(p, data, 0o600)
		if got, err := ReadJoin(p); err != nil || got.First != first {
			t.Errorf("first %v: %+v %v", first, got, err)
		}
	}
}

// The list of a repo that was put back from a copy lacks who got a file since. Nobody is first by it, nor by the one that
// the next start makes of it, and nor after catch-up.
func TestGivenFromACopy(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "repo")
	os.Mkdir(dir, 0o700)
	g := OpenGiven(dir)
	sh := func(line string) {
		t.Helper()
		if out, err := exec.Command("sh", "-ec", line, "sh", dir).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	start := func() {
		t.Helper()
		if err := g.Start(func() (Before, error) { return Before{Signed: true, Named: []string{"a"}}, nil }); err != nil {
			t.Fatal(err)
		}
	}
	give := func(name string, want bool) {
		t.Helper()
		if first, err := g.Give(name); err != nil || first != want {
			t.Errorf("%s: first %v, %v", name, first, err)
		}
	}
	start()
	give("b", true)
	sh(`mv "$1" "$1.x"; mv "$1.x" "$1"`) // moved, it is the same one
	give("c", true)
	if !look(filepath.Join(dir, givenFile)).blind() {
		sh(`cp -a "$1" "$1.copy"`)
		give("d", true)
		sh(`rm -r "$1"; mv "$1.copy" "$1"`)
		give("d", false)
		give("e", false)
		start()
		give("d", false)
		give("e", false)
	} else {
		t.Log("NOT TESTED: this file system shows no copy")
	}

	// The same without a go-ahead here. While the git server is silent the copied list stays, and once it says that it has none
	// either, a new one is made by which nobody is first.
	dir = filepath.Join(t.TempDir(), "repo")
	os.Mkdir(dir, 0o700)
	g = OpenGiven(dir)
	start()
	sh(`cp "$1/joined.json" "$1/x"; rm "$1/joined.json"; : > "$1/other"; mv "$1/x" "$1/joined.json"`)
	if _, err := g.read(); errors.Is(err, errCopied) {
		old := tree(t, dir)
		for _, b := range []Before{{Named: []string{"a"}}, {Alone: true, Named: []string{"a"}}} {
			if err := g.Start(func() (Before, error) { return b, nil }); err != nil {
				t.Fatal(err)
			}
			if same := tree(t, dir) == old; same == b.Alone {
				t.Errorf("alone %v: the same list %v", b.Alone, same)
			}
			give("d", false)
		}
		if s, err := g.read(); err != nil || !s.Any {
			t.Errorf("%+v %v", s, err)
		}
	} else if !look(filepath.Join(dir, givenFile)).blind() {
		t.Errorf("a copied list isn't seen: %v", err)
	}

	g = OpenGiven(t.TempDir())
	start()
	if err := g.Doubt(); err != nil {
		t.Fatal(err)
	}
	give("d", false)
	start()
	give("e", false)
	g = OpenGiven(t.TempDir()) // without a list
	if err := g.Doubt(); err != nil {
		t.Fatal(err)
	}
	start()
	give("e", false)
}
