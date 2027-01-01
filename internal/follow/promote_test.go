package follow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/remote"
)

// promoBox is a box whose instance b has a key of its own, which every instance holds, and so has a third one, c.
type promoBox struct {
	*box
	mine, third *goahead.PrivateKey
	on          func(step string) // called at each step of a promote
}

func newPromoBox(t *testing.T) *promoBox {
	t.Helper()
	b := &promoBox{box: newBox(t)}
	b.mine, b.third = b.newKey("b"), b.newKey("c")
	b.also = []goahead.PublicKey{b.mine.Public(), b.third.Public()}
	b.fresh()
	return b
}

func (b *promoBox) newKey(name string) *goahead.PrivateKey {
	b.t.Helper()
	k, err := goahead.NewKey(name, b.key.System)
	if err != nil {
		b.t.Fatal(err)
	}
	return k
}

func yes(Found) error { return nil }

// promote is one run of the command. died: it was killed at b.kill.
func (b *promoBox) promote(key *goahead.PrivateKey, word func(Found) error) (r goahead.Record, already bool, err error, died bool) {
	b.t.Helper()
	f := b.open()
	token := filepath.Join(b.t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("not-used-by-a-file-url\n"), 0o600); err != nil {
		b.t.Fatal(err)
	}
	push, err := remote.New(remote.Config{NoCI: true, URL: "file://" + b.server, TokenFile: token, GitDir: f.Dir.Repo(), Scratch: filepath.Join(b.state, "remote")})
	if err != nil {
		b.t.Fatal(err)
	}
	if at := f.Dir.step; b.on != nil {
		f.Dir.step = func(s string) { b.on(s); at(s) }
	}
	died = b.dies(func() { r, already, err = f.Promote(ctx, key, f.Repo.(*repoSteps).Repo, push, word) })
	return r, already, err, died
}

// top is the go-ahead on the server, which must hold for every instance that saw the one before.
func (b *promoBox) top() (goahead.Record, string) {
	b.t.Helper()
	oid := b.git(b.server, "rev-parse", "refs/reef/go")
	keys, err := goahead.NewKeys(append([]goahead.PublicKey{b.key.Public()}, b.also...)...)
	if err != nil {
		b.t.Fatal(err)
	}
	rec := b.git(b.server, "cat-file", "blob", oid+":go.json") + "\n"
	r, err := keys.Open([]byte(rec), []byte(b.git(b.server, "cat-file", "blob", oid+":go.sig")+"\n"))
	if err != nil {
		b.t.Fatal(err)
	}
	return r, oid
}

// builds fails unless b is the builder, one term after was and with the same versions.
func (b *promoBox) builds(was goahead.Record, wasHash string) {
	b.t.Helper()
	r, oid := b.top()
	if r.Builder != "b" || r.Key != b.mine.ID() || r.Term != was.Term+1 || r.Number != was.Number+1 || r.Prev != wasHash || !slices.Equal(r.Instances, was.Instances) {
		b.t.Fatalf("%+v\nafter %+v", r, was)
	}
	if got := b.git(OpenDir(b.state).Repo(), "rev-parse", "refs/reef/go"); got != oid {
		b.t.Errorf("saved as the last one: %s, the server has %s", got, oid)
	}
	if s := b.saved(); s.rec.Number != r.Number || s.Seen.Terms[r.Term] != b.mine.ID() {
		b.t.Errorf("it obeys %+v", s.Seen)
	}
}

func TestAnInstanceBecomesTheBuilder(t *testing.T) {
	t.Parallel()
	b := newPromoBox(t)
	b.start()
	old := b.main
	b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# two\n"})
	// A change halfway: a has it, b doesn't.
	b.sign(func(r *goahead.Record) {
		r.Instances[1].Commit, r.Instances[1].Files = old, b.saved().rec.Instances[1].Files
	})
	main := b.git(b.server, "for-each-ref", "refs/heads")
	asked := 0
	word := func(f Found) error {
		if asked++; f.Record.Number != b.last.Number || f.Record.Builder != "a" || f.Hash != b.prev || f.Main != b.main {
			t.Errorf("asked about %+v", f)
		}
		return nil
	}
	was, hash := b.last, b.prev
	if _, already, err, _ := b.promote(b.mine, word); err != nil || already {
		t.Fatal(already, err)
	}
	b.builds(was, hash)
	if got := b.git(b.server, "for-each-ref", "refs/heads"); got != main {
		t.Errorf("main moved: %q, was %q", got, main)
	}
	// Once more changes nothing, and asks nobody.
	_, tip := b.top()
	if _, already, err, _ := b.promote(b.mine, word); err != nil || !already || asked != 1 {
		t.Errorf("%v %v, asked %d times", already, err, asked)
	}
	if _, now := b.top(); now != tip {
		t.Error("it signed again")
	}
	// Its own units run on what they ran.
	b.start()
	b.runs("tank=" + old)
	// Every version that the go-ahead names is here now, for the pushes to come.
	b.git(OpenDir(b.state).Repo(), "cat-file", "-e", b.main+"^{tree}")
	// An instance that is far behind gets there over the ones before.
	b.fresh()
	if f := b.start(); f.News().Builder != "b" {
		t.Errorf("%+v", f.News())
	}
}

// The same command after a kill at any step ends with one builder, one term further.
func TestAKillWhileAnInstanceBecomesTheBuilder(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"asked", "looked", "fetched", "checked", "kept", "save: marker written", "save: state synced", "save: kept", "save: signed", "save: pushed", "save: saved"} {
		for _, fresh := range []bool{true, false} { // with the newest go-ahead obeyed already, or not
			t.Run(step+map[bool]string{true: ", behind"}[fresh], func(t *testing.T) {
				t.Parallel()
				b := newPromoBox(t)
				b.start()
				if fresh {
					b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# two\n"})
					b.sign(nil)
				}
				was, hash := b.last, b.prev
				b.kill = step
				if _, _, err, died := b.promote(b.mine, yes); !died {
					t.Fatal("it wasn't killed: ", err)
				}
				if _, _, err, _ := b.promote(b.mine, yes); err != nil {
					t.Fatal(err)
				}
				b.builds(was, hash)
			})
		}
	}
}

// One lands, and the other is told who did.
func TestTwoBecomeTheBuilderAtOnce(t *testing.T) {
	t.Parallel()
	for name, k := range map[string]func(b *promoBox) *goahead.PrivateKey{
		"another one":     func(b *promoBox) *goahead.PrivateKey { return b.third },
		"the old builder": func(b *promoBox) *goahead.PrivateKey { return b.key },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newPromoBox(t)
			b.start()
			by := k(b)
			other := func() {
				now := b.last
				next := now
				next.Number, next.Prev = now.Number+1, b.prev
				if by != b.key {
					next.Term++
				}
				rec, sig, err := by.Sign(next)
				if err != nil {
					t.Fatal(err)
				}
				b.put(rec, sig)
			}
			b.on = func(s string) {
				if s == "signed" {
					other()
				}
			}
			_, _, err, _ := b.promote(b.mine, yes)
			if err == nil || !strings.Contains(err.Error(), "b is not the builder") || !strings.Contains(err.Error(), " of "+by.Builder+" ") {
				t.Errorf("%v", err)
			}
			if r, _ := b.top(); r.Key != by.ID() {
				t.Errorf("%+v", r)
			}
			if s := b.saved(); s.rec.Key != by.ID() {
				t.Errorf("it obeys %+v", s.rec)
			}
		})
	}
}

// Another one has signed while a person read what the server had: nothing is signed for what nobody saw.
func TestTheGoAheadMovesWhileAPersonReads(t *testing.T) {
	t.Parallel()
	b := newPromoBox(t)
	b.start()
	_, _, err, _ := b.promote(b.mine, func(Found) error {
		b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# two\n"})
		b.sign(nil)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "another go-ahead by now, and nothing was signed") {
		t.Errorf("%v", err)
	}
	if r, _ := b.top(); r.Key != b.key.ID() {
		t.Errorf("%+v", r)
	}
	was, hash := b.last, b.prev
	if _, _, err, _ := b.promote(b.mine, yes); err != nil {
		t.Fatal(err)
	}
	b.builds(was, hash)
}

// The answer to the push is lost, and the push isn't.
func TestALostAnswerToBecomingTheBuilder(t *testing.T) {
	t.Parallel()
	b := newPromoBox(t)
	b.start()
	was, hash := b.last, b.prev
	f := b.open()
	lost := pushFunc(func(_ context.Context, k, last string) error {
		b.git(b.server, "fetch", "-q", f.Dir.Repo(), k)
		b.git(b.server, "update-ref", "refs/reef/go", k, last)
		return errDown
	})
	if _, _, err := f.Promote(ctx, b.mine, f.Repo.(*repoSteps).Repo, lost, yes); err != nil {
		t.Fatal(err)
	}
	b.builds(was, hash)
}

type pushFunc func(ctx context.Context, k, last string) error

func (p pushFunc) PushOver(ctx context.Context, k, last string) error { return p(ctx, k, last) }

func TestWhoCannotBecomeTheBuilder(t *testing.T) {
	t.Parallel()
	no := errors.New("no")
	for name, c := range map[string]struct {
		do   func(b *promoBox)
		key  func(b *promoBox) *goahead.PrivateKey
		word func(Found) error
		want string
	}{
		"another instance's key": {key: func(b *promoBox) *goahead.PrivateKey { return b.third }, want: "the key is that of c, and this instance is b"},
		"another system's key": {key: func(b *promoBox) *goahead.PrivateKey {
			k, err := goahead.NewKey("b", "")
			if err != nil {
				t.Fatal(err)
			}
			return k
		}, want: "the key is for system"},
		"a key that nobody holds": {key: func(b *promoBox) *goahead.PrivateKey { return b.newKey("b") }, want: "doesn't hold the public key"},
		"a person says no":        {word: func(Found) error { return no }, want: "no"},
		"no git server":           {do: func(b *promoBox) { b.down = true }, want: errDown.Error()},
		"no go-ahead":             {do: func(b *promoBox) { b.git(b.server, "update-ref", "-d", "refs/reef/go") }, want: "the git server has no go-ahead"},
		"an older go-ahead": {do: func(b *promoBox) {
			first := b.lastC
			b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# two\n"})
			b.sign(nil)
			b.start()
			b.git(b.server, "update-ref", "refs/reef/go", first)
		}, want: "its number 1 is older than 2"},
		"a go-ahead of nobody's": {do: func(b *promoBox) {
			rec, sig, err := b.other.Sign(b.record())
			if err != nil {
				t.Fatal(err)
			}
			b.put(rec, sig)
		}, want: "no key held here signed it"},
		"one that doesn't follow": {do: func(b *promoBox) { b.prev = strings.Repeat("a", 64); b.sign(nil) }, want: "it doesn't follow number 1"},
		"it isn't in the system": {do: func(b *promoBox) {
			b.version(map[string]string{"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: [{unit: tank, on: a}]\nroles: [{role: builder, on: a}]\n"})
			b.sign(nil)
		}, want: "doesn't name b"},
		"a state from a copy": {do: func(b *promoBox) { os.Remove(OpenDir(b.state).file(b.saved().Marker.Name)) }, want: "the state folder is from a copy"},
		"no state":            {do: func(b *promoBox) { os.Remove(OpenDir(b.state).file(stateFile)) }, want: "the saved go-ahead can't be used"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newPromoBox(t)
			b.start()
			if c.do != nil {
				c.do(b)
			}
			key, word := b.mine, c.word
			if c.key != nil {
				key = c.key(b)
			}
			if word == nil {
				word = func(Found) error {
					if name != "another instance's key" {
						t.Error("a person was asked")
					}
					return nil
				}
			}
			before := b.git(b.server, "for-each-ref")
			if _, _, err, _ := b.promote(key, word); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v, want %q", err, c.want)
			}
			if now := b.git(b.server, "for-each-ref"); now != before {
				t.Errorf("the server has %q, had %q", now, before)
			}
			if got := b.git(OpenDir(b.state).Repo(), "for-each-ref", "refs/reef/go", "refs/reef/pending"); got != "" {
				t.Errorf("saved: %q", got)
			}
		})
	}
}

// A main can't be chosen among versions of which none has all the others: nothing is signed, and a person reads why.
func TestNobodyGoesOnFromVersionsThatParted(t *testing.T) {
	t.Parallel()
	b := newPromoBox(t)
	b.start()
	one := b.main
	two := b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# two\n"})
	twoFiles := b.record().Instances[0].Files
	b.main = one // the next one comes after it, beside two
	b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# three\n"})
	r := b.record()
	r.Instances[0].Commit, r.Instances[0].Files = two, twoFiles
	rec, sig, err := b.key.Sign(r)
	b.must(err)
	b.put(rec, sig, b.lastC, two, b.main)
	before := b.git(b.server, "for-each-ref")
	_, _, err, _ = b.promote(b.mine, func(Found) error { t.Error("a person was asked"); return nil })
	for _, want := range []string{"nothing was signed", "a may run " + two, "b may run " + b.main, "docs/Git-server.md"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
	if now := b.git(b.server, "for-each-ref"); now != before {
		t.Errorf("the server has %q, had %q", now, before)
	}
}

// One that was the builder before, and was replaced, is no longer so once it is the builder again.
func TestTheBuilderOnceMore(t *testing.T) {
	t.Parallel()
	b := newPromoBox(t)
	b.start()
	own := OpenDir(b.state).Repo()
	b.promote(b.mine, yes)
	b.git(own, "update-ref", "refs/reef/replaced-by", "refs/reef/go")
	if _, already, err, _ := b.promote(b.mine, yes); err != nil || !already {
		t.Fatal(already, err)
	}
	if got := b.git(own, "for-each-ref", "refs/reef/replaced-by"); got != "" {
		t.Errorf("it still says that another one builds: %s", got)
	}
}
