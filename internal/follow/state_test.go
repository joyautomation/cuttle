package follow

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/goahead"
	"golang.org/x/sys/unix"
)

// onExt4 answers for a file system that keeps everything, with the file's real inode number.
func onExt4(p string) marker {
	m := marker{Name: filepath.Base(p), FS: unix.EXT4_SUPER_MAGIC, Machine: "m1"}
	var st unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, p, 0, unix.STATX_INO|unix.STATX_BTIME, &st) == nil {
		m.Inode, m.Born = st.Ino, time.Unix(st.Btime.Sec, int64(st.Btime.Nsec)).String()
	}
	return m
}

func copyTree(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o700)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(filepath.Join(to, rel))
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestACopyWaitsForAPerson(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.look = onExt4
	b.fresh()
	b.start()
	keep := t.TempDir()
	copyTree(t, b.state, keep)
	old := b.main
	b.version(map[string]string{"units/tank/x.st": "new"})
	b.sign(nil)
	b.turn(b.start())
	// Somebody puts the older copy back.
	os.RemoveAll(b.state)
	copyTree(t, keep, b.state)
	b.plant.runs = map[string]string{}
	b.down = true
	f := b.start()
	b.runs()
	if w := f.News().Waiting; !strings.Contains(w, "from a copy") || !strings.Contains(w, "reef instance confirm") {
		t.Fatalf("waiting: %q", w)
	}
	b.turn(f)
	b.runs()
	d := OpenDir(b.state)
	d.look = onExt4
	if c, err := d.Copy(); err != nil || c.Why == "" || c.Number != 1 || c.Commit != old {
		t.Fatalf("what a person is shown: %+v, %v", c, err)
	}
	if err := d.Confirm(); err != nil {
		t.Fatal(err)
	}
	b.turn(f)
	b.runs("tank=" + old)
	if _, err := os.Stat(d.file(confirmFile)); err == nil {
		t.Error("the confirmation is still there")
	}
	b.plant.runs = map[string]string{}
	b.start()
	b.runs("tank=" + old)
	b.down = false
	b.turn(b.start())
	b.runs("tank=" + b.main)

	// A copy that is taken with a confirmation in it is noticed all the same.
	if err := d.Confirm(); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "s")
	copyTree(t, b.state, other)
	b.state, b.plant.runs = other, map[string]string{}
	b.start()
	b.runs()
}

func TestWhatIsNoSignOfACopy(t *testing.T) {
	t.Parallel()
	full := marker{Name: "marker-1", FS: 1, Inode: 5, Born: "7", Machine: "m"}
	for name, change := range map[string]func(m *marker){
		"all the same":         func(m *marker) {},
		"no inode number now":  func(m *marker) { m.Inode = 0 },
		"no time of birth now": func(m *marker) { m.Born = "" },
		"no machine id now":    func(m *marker) { m.Machine = "" },
		"no file system now":   func(m *marker) { m.FS = 0 },
	} {
		now := full
		change(&now)
		if full.copied(now) != "" || now.copied(full) != "" {
			t.Errorf("%s: taken for a copy", name)
		}
	}
	for name, change := range map[string]func(m *marker){
		"another inode number":  func(m *marker) { m.Inode++ },
		"another time of birth": func(m *marker) { m.Born = "8" },
		"another machine":       func(m *marker) { m.Machine = "n" },
		"another file system":   func(m *marker) { m.FS++ },
	} {
		now := full
		change(&now)
		if full.copied(now) == "" {
			t.Errorf("%s: not noticed", name)
		}
	}
	// The real one, twice, on whatever this test runs on.
	p := filepath.Join(t.TempDir(), "marker-1")
	os.WriteFile(p, nil, 0o600)
	if look(p).copied(look(p)) != "" {
		t.Error("the same file is taken for a copy")
	}
}

func TestMachineID(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]string{
		"0123456789abcdef0123456789abcdef\n": "0123456789abcdef0123456789abcdef",
		"uninitialized\n":                    "", "": "", "0123\n": "",
	} {
		d := t.TempDir()
		os.WriteFile(filepath.Join(d, "machine-id"), []byte(v), 0o644)
		if got := machineID(d); got != want {
			t.Errorf("%q: %q", v, got)
		}
	}
	if machineID(t.TempDir()) != "" {
		t.Error("a missing file has an id")
	}
}

// A state that is damaged or gone starts no unit, and only a join helps.
func TestAStateThatCanNotBeUsed(t *testing.T) {
	t.Parallel()
	for name, harm := range map[string]func(b *box, file string){
		"gone":      func(b *box, f string) { os.Remove(f) },
		"empty":     func(b *box, f string) { os.WriteFile(f, nil, 0o600) },
		"cut short": func(b *box, f string) { d, _ := os.ReadFile(f); os.WriteFile(f, d[:len(d)/2], 0o600) },
		"more after it": func(b *box, f string) {
			d, _ := os.ReadFile(f)
			os.WriteFile(f, append(d, '{', '}'), 0o600)
		},
		"another version": func(b *box, f string) {
			d, _ := os.ReadFile(f)
			os.WriteFile(f, []byte(strings.Replace(string(d), `"v": 1`, `"v": 2`, 1)), 0o600)
		},
		"a lower number written in": func(b *box, f string) {
			d, _ := os.ReadFile(f)
			os.WriteFile(f, []byte(strings.Replace(string(d), b.prev, strings.Repeat("0", 64), 1)), 0o600)
		},
		"a hash that isn't signed": func(b *box, f string) {
			d, _ := os.ReadFile(f)
			os.WriteFile(f, []byte(strings.Replace(string(d), b.last.Instances[1].Files, strings.Repeat("0", 64), 1)), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBox(t)
			b.start()
			b.plant.runs, b.plant.ended = map[string]string{}, 0
			harm(b, filepath.Join(b.state, "follow", stateFile))
			f := b.start()
			b.turn(f)
			b.runs()
			if w := f.News().Waiting; !strings.Contains(w, "reef instance join") || b.plant.ended != 0 {
				t.Errorf("waiting: %q", w)
			}
			if _, err := OpenDir(b.state).Join(b.join(), JoinOpts{Now: time.Now()}); !errors.Is(err, ErrDoubt) {
				t.Fatalf("who has lost the state can have moved: %v", err)
			}
			if _, err := OpenDir(b.state).Join(b.join(), JoinOpts{Now: time.Now(), Answered: Doubt{Taken: true}}); err != nil {
				t.Fatal(err)
			}
			b.start()
			b.runs("tank=" + b.main)
		})
	}
}

func TestJoinAgain(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	early := b.join()
	b.version(map[string]string{"units/tank/x.st": "new"})
	b.sign(nil)
	c2 := b.main
	b.start()
	d := OpenDir(b.state)
	// An older file never lowers the number, and an old one is fine: what is saved is newer.
	early.Made = time.Now().Add(-3 * OldFile)
	j, err := d.Join(early, JoinOpts{Now: time.Now()})
	if err != nil || !j.Kept || !j.Again || j.Number != 2 {
		t.Fatalf("%+v, %v", j, err)
	}
	b.down, b.plant.runs = true, map[string]string{}
	b.start()
	b.runs("tank=" + c2)

	// A newer file: the units keep what they have, and nothing older than it is obeyed.
	c3 := b.version(map[string]string{"units/tank/x.st": "3"})
	b.sign(nil)
	second := b.lastC
	b.version(map[string]string{"units/tank/x.st": "4"})
	b.sign(nil)
	if j, err = d.Join(b.join(), JoinOpts{Now: time.Now()}); err != nil || j.Kept || j.Number != 4 {
		t.Fatalf("%+v, %v", j, err)
	}
	b.plant.runs = map[string]string{}
	f := b.start()
	b.runs("tank=" + c2)
	fourth := b.lastC
	b.down = false
	b.serve(second)
	b.turn(f)
	b.refused(f, "older than 4")
	b.runs("tank=" + c2)
	b.serve(fourth)
	b.turn(f)
	b.runs("tank=" + b.main)
	if b.saved().Floor != nil || c3 == b.main {
		t.Error("the floor stayed")
	}

	// Other keys need a word, and take nothing that the old ones signed.
	jo := b.join()
	jo.Builders = []goahead.PublicKey{b.other.Public()}
	jo.Last = Last{1, 1, strings.Repeat("5", 64), b.other.ID()}
	if _, err := d.Join(jo, JoinOpts{Now: time.Now()}); !errors.Is(err, ErrNewKeys) {
		t.Fatalf("other keys: %v", err)
	}
	if j, err := d.Join(jo, JoinOpts{Now: time.Now(), NewKeys: true}); err != nil || j.Number != 1 {
		t.Fatalf("%+v, %v", j, err)
	}
	b.plant.runs = map[string]string{}
	b.start()
	b.runs()
	jo.Instance = "c"
	if _, err := d.Join(jo, JoinOpts{Now: time.Now(), NewKeys: true}); err == nil {
		t.Error("the folder of b was given to c")
	}
}

// Each builder writes its own key first in a join file. That makes no other keys of them.
func TestTheOrderOfTheKeysDoesNotMatter(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	d := OpenDir(filepath.Join(t.TempDir(), "s"))
	jo := b.join()
	second, err := goahead.NewKey("plc-2", b.key.System)
	if err != nil {
		t.Fatal(err)
	}
	one, two := b.key.Public(), second.Public()
	jo.Builders = []goahead.PublicKey{one, two}
	if _, err := d.Join(jo, JoinOpts{Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	jo.Builders = []goahead.PublicKey{two, one}
	if j, err := d.Join(jo, JoinOpts{Now: time.Now()}); err != nil || !j.Again {
		t.Errorf("the same keys in another order: %+v, %v", j, err)
	}
	jo.Builders = []goahead.PublicKey{two}
	if _, err := d.Join(jo, JoinOpts{Now: time.Now()}); !errors.Is(err, ErrNewKeys) {
		t.Errorf("one key fewer: %v", err)
	}
}

func TestAnOldFileNeedsAWord(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	j := b.join()
	j.Made = time.Now().Add(-OldFile - time.Minute)
	d := OpenDir(filepath.Join(t.TempDir(), "s"))
	if _, err := d.Join(j, JoinOpts{Now: time.Now()}); !errors.Is(err, ErrOldFile) {
		t.Fatalf("an old file: %v", err)
	}
	// Also the first file for its name: it may have been used elsewhere meanwhile.
	if _, err := d.Join(j, JoinOpts{Now: time.Now(), OldFile: true}); !errors.Is(err, ErrDoubt) {
		t.Fatalf("an old first file: %v", err)
	}
	if _, err := d.Join(j, JoinOpts{Now: time.Now(), OldFile: true, Answered: Doubt{Taken: true}}); err != nil {
		t.Fatal(err)
	}
}

// A join that is cut off at any step is done by running it again, and no start before that
// runs a unit on the wrong keys.
func TestJoinDiesAtEachStep(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"marker written", "marker synced", "follow.json written", "follow.json renamed", "state synced", "old marker removed", "instance.json written", "instance.json renamed"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			b := newBox(t)
			b.start()
			both := b.join()
			both.Builders = append(both.Builders, mustKey(t, "c", b.key.System).Public())
			d := OpenDir(b.state)
			d.step = func(s string) {
				if s == at {
					panic(died{s})
				}
			}
			o := JoinOpts{Now: time.Now(), NewKeys: true}
			if !b.dies(func() { d.Join(both, o) }) {
				t.Fatal("that step didn't come")
			}
			if _, err := OpenDir(b.state).Join(both, o); err != nil {
				t.Fatal(err)
			}
			b.down = true
			b.start()
			b.runs("tank=" + b.main) // the saved version was kept
		})
	}
}

func mustKey(t *testing.T, name, system string) *goahead.PrivateKey {
	k, err := goahead.NewKey(name, system)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestJoinFile(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	want := b.join()
	data, err := want.Encode()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "b.json")
	os.WriteFile(p, data, 0o644)
	got, err := ReadJoin(p)
	if err != nil || got.Instance != "b" || got.Last != want.Last || len(got.Builders) != 1 || got.Builders[0].ID() != b.key.ID() || time.Since(got.Made) > time.Minute {
		t.Fatalf("%+v, %v", got, err)
	}
	if strings.Contains(string(data), "rivate") {
		t.Error("the file speaks of a private key")
	}
	for name, bad := range map[string]string{
		"cut short":       string(data[:len(data)/2]),
		"another kind":    strings.Replace(string(data), kindJoin, kindIdentity, 1),
		"another version": strings.Replace(string(data), `"v": 1`, `"v": 2`, 1),
		"another system":  strings.Replace(string(data), b.key.System, strings.Repeat("0", 32), 1),
		"no last":         `{"kind":"` + kindJoin + `","v":1,"system":"` + b.key.System + `","instance":"b","builders":[]}`,
		"twice":           string(data) + string(data),
		"a new field":     strings.Replace(string(data), `"v": 1`, `"v": 1, "x": 1`, 1),
	} {
		os.WriteFile(p, []byte(bad), 0o644)
		if _, err := ReadJoin(p); err == nil {
			t.Errorf("%s: read", name)
		}
	}
	os.Remove(p)
	os.Symlink("/etc/hostname", p)
	if _, err := ReadJoin(p); err == nil {
		t.Error("a link was followed")
	}
}
