package follow

import (
	"crypto/rand"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/goahead"
)

const mb = 1 << 20

// junk is a commit that no builder made, with a file of 1 MB that doesn't compress.
func (b *box) junk() string {
	b.t.Helper()
	p := filepath.Join(b.t.TempDir(), "junk")
	data := make([]byte, mb)
	rand.Read(data)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		b.t.Fatal(err)
	}
	blob := b.git(b.src, "hash-object", "-w", p)
	c := exec.Command("git", "mktree")
	c.Env = []string{"PATH=/usr/bin:/bin", "GIT_DIR=" + b.src, "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1"}
	c.Stdin = strings.NewReader("100644 blob " + blob + "\tjunk\n")
	tree, err := c.Output()
	if err != nil {
		b.t.Fatal(err)
	}
	return b.git(b.src, "commit-tree", strings.TrimSpace(string(tree)), "-m", "junk")
}

// wrapped puts the signed files on the server in a commit of its own, on top of 1 MB of junk.
func (b *box) wrapped(rec, sig []byte) string {
	b.t.Helper()
	return b.put(rec, sig, b.lastC, b.junk(), b.main)
}

// size is what the box's copy of the system repo takes on the disk.
func (b *box) size() (n int64) {
	b.t.Helper()
	if err := filepath.WalkDir(OpenDir(b.state).Repo(), func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		st, err := d.Info()
		if err == nil {
			n += st.Size()
		}
		return err
	}); err != nil {
		b.t.Fatal(err)
	}
	return n
}

// refusedOne is a signed go-ahead that is refused only once all of it is here.
func (b *box) refusedOne() (rec, sig []byte) {
	b.t.Helper()
	r := b.record()
	for i := range r.Instances {
		r.Instances[i].Files = strings.Repeat("0", 64)
	}
	rec, sig, err := b.key.Sign(r)
	if err != nil {
		b.t.Fatal(err)
	}
	return rec, sig
}

// The two files of a go-ahead are signed, and not the commit around them. So a server can give one
// go-ahead again and again, each time with something else below it. None of that stays here.
func TestWhatIsNotObeyedTakesNoDisk(t *testing.T) {
	t.Parallel()
	const refused, behind = "is refused", "the fetch gives another one than the look"
	for _, how := range []string{refused, behind, "fetched", "checked"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			b := newBox(t)
			f := b.start()
			c1 := b.main
			was := b.size()
			b.version(map[string]string{"units/tank/x.st": "2"})
			rec, sig := b.refusedOne()
			if how == "checked" {
				var err error
				if rec, sig, err = b.key.Sign(b.record()); err != nil {
					t.Fatal(err)
				}
			}
			for range 4 {
				switch how {
				case refused:
					b.wrapped(rec, sig)
					b.turn(f)
					b.refused(f, "aren't the ones that were signed")
				case behind:
					tip := b.wrapped(rec, sig)
					b.behind, b.named = &given{tip, rec, sig}, tip
					b.wrapped(rec, sig)
					b.turn(f)
					if n := f.News(); !strings.Contains(n.Trouble, "gives another") {
						t.Fatalf("the page: %+v", n)
					}
				default: // the process dies there
					b.wrapped(rec, sig)
					b.kill = how
					if !b.turn(f) {
						t.Fatal("that step didn't come")
					}
					b.down = true
					f = b.start()
					b.down = false
				}
				if now := b.size(); now > was+mb/2 {
					t.Fatalf("it takes %d bytes, and took %d before", now, was)
				}
				b.runs("tank=" + c1)
			}
			b.behind, b.named = nil, ""
			b.sign(nil)
			b.turn(f)
			b.runs("tank=" + b.main)
			b.down = true
			b.plant.runs = map[string]string{}
			b.start()
			b.runs("tank=" + b.main)
		})
	}
}

// What a unit needs stays, also when the commit of the go-ahead that is obeyed doesn't lead to it.
func TestWhatTheUnitsRunStays(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	c1 := b.main
	f := b.start()
	c2 := b.version(map[string]string{"units/tank/x.st": "2"})
	r := b.record()
	rec, sig, err := b.key.Sign(r)
	if err != nil {
		t.Fatal(err)
	}
	b.plant.bad[c2] = true // the unit stays on the version before
	b.lastC = b.put(rec, sig, c2)
	b.last, b.prev = r, goahead.Hash(rec)
	b.turn(f)
	b.runs("tank=" + c1)
	// The same version once more, and nothing below it at all.
	r = b.record()
	if rec, sig, err = b.key.Sign(r); err != nil {
		t.Fatal(err)
	}
	b.lastC = b.put(rec, sig, []string{}...)
	b.last, b.prev = r, goahead.Hash(rec)
	b.turn(f)
	if n := b.saved().Seen.Number; n != 3 {
		t.Fatalf("it obeys number %d: %+v", n, f.News())
	}
	rec, sig = b.refusedOne()
	b.wrapped(rec, sig)
	b.turn(f)
	b.refused(f, "aren't the ones that were signed")
	b.down = true
	b.plant.runs = map[string]string{}
	b.start()
	b.runs("tank=" + c1)
}

// Once something was refused, the wait is for whatever the server names next, or a new commit around
// the same go-ahead would have it fetched at each question. A right one still gets through.
func TestAServerWithARefusedGoAheadWaits(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	first := given{b.lastC, f.st.Record, f.st.Signature}
	b.version(map[string]string{"units/tank/x.st": "2"})
	rec, sig := b.refusedOne()
	f.Poll, b.fetches = 10*time.Second, 0
	var gaps []time.Duration
	for i := range 8 {
		b.wrapped(rec, sig)
		f.due = time.Time{}
		at := time.Now()
		f.turn(ctx)
		b.refused(f, "aren't the ones that were signed")
		gaps = append(gaps, f.due.Sub(at).Round(10*time.Second))
		b.wrapped(rec, sig)
		f.turn(ctx)
		// Neither the go-ahead that is obeyed nor a new commit around it ends the wait.
		b.serve(first.commit)
		f.turn(ctx)
		b.put(first.rec, first.sig, b.junk())
		f.turn(ctx)
		b.wrapped(rec, sig)
		f.turn(ctx)
		if b.fetches != i+1 {
			t.Fatalf("fetched %d times in %d tries", b.fetches, i+1)
		}
	}
	s := time.Second
	if want := []time.Duration{10 * s, 20 * s, 40 * s, 80 * s, 160 * s, longest, longest, longest}; !slices.Equal(gaps, want) {
		t.Errorf("the waits are %v, want %v", gaps, want)
	}
	// A commit around the obeyed one that is looked at doesn't start the waits anew.
	b.put(first.rec, first.sig, b.junk())
	f.due = time.Time{}
	f.turn(ctx)
	b.wrapped(rec, sig)
	at := time.Now()
	f.turn(ctx)
	if got := f.due.Sub(at).Round(10 * time.Second); got != longest {
		t.Errorf("after the obeyed one the wait is %v, want %v", got, longest)
	}

	b.sign(nil)
	f.turn(ctx)
	if n := f.News(); n.Number != 1 {
		t.Errorf("it didn't wait: %+v", n)
	}
	f.due = time.Now() // the wait is over
	f.turn(ctx)
	b.runs("tank=" + b.main)
	if n := f.News(); n.Number != 2 || n.Refused != "" {
		t.Errorf("the page: %+v", n)
	}
	// All is well again: the next one is taken at once.
	b.version(map[string]string{"units/tank/x.st": "3"})
	b.sign(nil)
	f.turn(ctx)
	b.runs("tank=" + b.main)
	// And the waits begin anew.
	c3 := b.main
	b.version(map[string]string{"units/tank/x.st": "4"})
	b.wrapped(b.refusedOne())
	at = time.Now()
	f.turn(ctx)
	b.refused(f, "aren't the ones that were signed")
	if got := f.due.Sub(at).Round(10 * time.Second); got != 10*time.Second {
		t.Errorf("the first wait after one that was obeyed is %v", got)
	}
	b.runs("tank=" + c3)
}

// A fetch that breaks off can have cost as much as a whole one.
func TestAfterABrokenFetchANewCommitWaitsToo(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	b.version(map[string]string{"units/tank/x.st": "2"})
	b.sign(nil)
	f.Poll, f.due, b.fetches, b.cut = 10*time.Second, time.Time{}, 0, 2
	for i := range 2 {
		f.due = time.Time{}
		at := time.Now()
		f.turn(ctx)
		if got, want := f.due.Sub(at).Round(10*time.Second), 10*time.Second<<i; got != want {
			t.Errorf("the wait is %v, want %v", got, want)
		}
		b.put(b.signed())
		f.turn(ctx)
		if b.fetches != i+1 {
			t.Fatalf("fetched %d times in %d tries", b.fetches, i+1)
		}
	}
	b.turn(f)
	b.runs("tank=" + b.main)
}

// signed is the newest go-ahead's two files.
func (b *box) signed() (rec, sig []byte) {
	b.t.Helper()
	rec, sig, err := b.repo.ReadGoAhead(ctx, b.lastC)
	if err != nil {
		b.t.Fatal(err)
	}
	return rec, sig
}

// Nor does a refusal by the look alone, before any fetch, let a new commit be tried at once.
func TestAfterARefusedLookANewCommitWaitsToo(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	f.Poll, b.looks = 10*time.Second, 0
	b.put([]byte("x"), []byte("y"))
	f.turn(ctx)
	b.refused(f, "signature can't be read")
	b.put([]byte("x"), []byte("z"))
	f.turn(ctx)
	if b.looks != 1 || b.fetches != 1 { // the one fetch is that of the start
		t.Errorf("looked %d times, fetched %d times", b.looks, b.fetches)
	}
}

// A right go-ahead can have junk around it too. It is obeyed, and only the version stays, also when the process
// dies between the keeping and the save.
func TestJunkAroundWhatIsObeyedTakesNoDisk(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	was := b.size()
	small := func() {
		t.Helper()
		if now := b.size(); now > was+mb/2 {
			t.Fatalf("it takes %d bytes, and took %d before", now, was)
		}
	}
	for i := range 3 {
		b.version(map[string]string{"units/tank/x.st": strconv.Itoa(i)})
		b.sign(nil)
		rec, sig := b.signed()
		for range 2 {
			b.wrapped(rec, sig)
			b.kill = "kept"
			if !b.turn(f) {
				t.Fatal("that step didn't come")
			}
			b.down = true
			f = b.start()
			b.down = false
			small()
		}
		b.wrapped(rec, sig)
		b.turn(f)
		b.runs("tank=" + b.main)
		small()
	}
	b.down = true
	b.plant.runs = map[string]string{}
	b.start()
	b.runs("tank=" + b.main)
}

// The page says until when nothing is fetched, also when the refused one is no longer there.
func TestThePageSaysWhenItTriesAgain(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	first := given{b.lastC, f.st.Record, f.st.Signature}
	if n := f.News(); n.NextTry != nil {
		t.Errorf("all is well: %v", n.NextTry)
	}
	b.version(map[string]string{"units/tank/x.st": "2"})
	b.wrapped(b.refusedOne())
	f.Poll = time.Minute
	at := time.Now()
	b.turn(f)
	next := f.News().NextTry
	if next == nil || next.Sub(at).Round(10*time.Second) != time.Minute {
		t.Fatalf("after a refusal: %v", next)
	}
	b.serve(first.commit)
	f.turn(ctx)
	if n := f.News(); n.Refused != "" || n.NextTry == nil {
		t.Errorf("the server is back at the one that is obeyed: %+v", n)
	}
	past := time.Now().Add(-time.Second)
	f.tell(func(n *api.Follows) { n.NextTry = &past })
	if n := f.News(); n.NextTry != nil {
		t.Errorf("a time that is over: %v", n.NextTry)
	}
	f.tell(func(n *api.Follows) { n.NextTry = next })
	b.sign(nil)
	b.turn(f)
	b.runs("tank=" + b.main)
	if n := f.News(); n.NextTry != nil {
		t.Errorf("after one that was obeyed: %v", n.NextTry)
	}
}

// Once one was obeyed, a look that fails holds up only what it was about, as before any refusal.
func TestAfterAnObeyedOneOnlyTheSameTipWaits(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	f := b.start()
	b.version(map[string]string{"units/tank/x.st": "2"})
	b.wrapped(b.refusedOne())
	b.turn(f)
	b.refused(f, "aren't the ones that were signed")
	b.sign(nil)
	b.turn(f)
	c2 := b.main
	b.runs("tank=" + c2)
	first := given{b.lastC, f.st.Record, f.st.Signature}
	b.version(map[string]string{"units/tank/x.st": "3"})
	b.sign(nil)
	f.Poll, b.behind = 10*time.Second, &first
	f.turn(ctx)
	b.runs("tank=" + c2)
	b.behind = nil
	f.turn(ctx)
	b.runs("tank=" + c2) // it waits for that one
	b.version(map[string]string{"units/tank/x.st": "4"})
	b.sign(nil)
	f.turn(ctx)
	b.runs("tank=" + b.main)
}
