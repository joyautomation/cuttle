package boxserve

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/pin"
)

func sample() Settings {
	return Settings{Listen: "192.0.2.5:8444", Pin: pin.Pin{}.String(), Key: "/etc/k", Repo: "/srv/r.git", GitTokens: "/var/t", RunnerAddr: "127.0.0.1:8081", Secret: "/etc/s"}
}

func TestSettings(t *testing.T) {
	d, me := folder(t), os.Getuid()
	p := filepath.Join(d, "settings.json")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		os.Chmod(p, 0o644)
	}
	text := func(s Settings) string { b, _ := json.Marshal(s); return string(b) }
	refused := func(what, word string) {
		t.Helper()
		if _, err := ReadSettings(p, me); err == nil || !strings.Contains(err.Error(), word) {
			t.Errorf("%s: %v", what, err)
		}
	}
	good := text(sample())
	write(good)
	if s, err := ReadSettings(p, me); err != nil || s != sample() {
		t.Fatalf("%+v %v", s, err)
	}

	// Who could change it.
	for _, m := range []os.FileMode{0o664, 0o646, 0o666} {
		os.Chmod(p, m)
		refused(m.String(), "nobody else can write")
	}
	os.Chmod(p, 0o644)
	for _, m := range []os.FileMode{0o775, 0o757} {
		os.Chmod(d, m)
		refused("a folder with "+m.String(), "can be changed by another user")
	}
	os.Chmod(d, 0o777|os.ModeSticky)
	if _, err := ReadSettings(p, me); err != nil {
		t.Errorf("a folder as /tmp: %v", err)
	}
	os.Chmod(d, 0o755)
	if _, err := ReadSettings(p, Root); err == nil || !strings.Contains(err.Error(), "root") {
		t.Errorf("this user's own file, where it has to be root's: %v", err)
	}
	if _, err := ReadSettings(p, me+1); err == nil || !strings.Contains(err.Error(), "owned by") {
		t.Errorf("another user's file: %v", err)
	}
	link := filepath.Join(d, "link")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{link, "settings.json", d + "/../" + filepath.Base(d) + "/settings.json", d} {
		if _, err := ReadSettings(x, me); err == nil {
			t.Errorf("%s was read", x)
		}
	}

	// What is in it.
	write(good + "{}")
	refused("two of them", "after their end")
	write(strings.Replace(good, `"repo"`, `"repos"`, 1))
	refused("an unknown name", "unknown field")
	write(strings.Repeat(" ", maxSettings) + good)
	refused("a large one", "too large")
	for what, edit := range map[string]func(s *Settings){
		`"listen"`:      func(s *Settings) { s.Listen = "0.0.0.0:8444" },
		`"listen" `:     func(s *Settings) { s.Listen = "box:8444" },
		`"runner_addr"`: func(s *Settings) { s.RunnerAddr = "192.0.2.5:8081" },
		`"pin"`:         func(s *Settings) { s.Pin = "" },
		`"key"`:         func(s *Settings) { s.Key = "key" },
		`"repo"`:        func(s *Settings) { s.Repo = "file:///srv/r.git" },
		`"git_tokens"`:  func(s *Settings) { s.GitTokens = "" },
		`"secret"`:      func(s *Settings) { s.Secret = "/etc/../s" },
	} {
		s := sample()
		edit(&s)
		write(text(s))
		refused(what, strings.TrimSpace(what))
	}
}

func TestKey(t *testing.T) {
	d, me := folder(t), os.Getuid()
	p := filepath.Join(d, "key")
	made, err := NewKey(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", fi.Mode(), err)
	}
	if _, err := NewKey(p); err == nil {
		t.Error("a key was written over")
	}
	for range 2 { // another certificate each time, for the same key
		if _, got, err := ReadKey(p, Root); err != nil || got != made {
			t.Errorf("box-serve's own, 0600: %v %v, made %v", got, err, made)
		}
	}
	for _, c := range []struct {
		mode  os.FileMode
		owner int
		ok    bool
	}{{0o640, me, true}, {0o640, Root, false}, {0o644, me, false}, {0o660, me, false}, {0o604, me, false}} {
		os.Chmod(p, c.mode)
		if _, _, err := ReadKey(p, c.owner); (err == nil) != c.ok {
			t.Errorf("mode %v, owner %d: %v", c.mode, c.owner, err)
		}
	}
	os.WriteFile(p, []byte("-----BEGIN PRIVATE KEY-----\nc2VjcmV0\n-----END PRIVATE KEY-----\n"), 0o600)
	os.Chmod(p, 0o600)
	if _, _, err := ReadKey(p, me); err == nil || strings.Contains(err.Error(), "c2Vj") {
		t.Errorf("a broken one: %v", err)
	}
}

// What box-serve refuses to start with.
func TestStartIsRefused(t *testing.T) {
	b := newBox(t, nil)
	start := func(edit func(s *Settings), env ...string) error {
		s := b.s
		edit(&s)
		_, err := New(context.Background(), s, Options{Owner: os.Getuid(), Logf: t.Logf, gitEnv: env})
		return err
	}
	if err := start(func(*Settings) {}); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(b.dir, "other")
	if _, err := NewKey(other); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(b.dir, "link.git")
	if err := os.Symlink(b.s.Repo, link); err != nil {
		t.Fatal(err)
	}
	for word, edit := range map[string]func(s *Settings){
		"every box would refuse it": func(s *Settings) { s.Key = other },
		"the secret":                func(s *Settings) { s.Secret = b.write("open", strings.Repeat("s", 44), 0o644) },
		"must be a bare repository": func(s *Settings) { s.Repo = filepath.Join(b.dir, "src") },
		"has a link on the way":     func(s *Settings) { s.Repo = link },
		"the git tokens":            func(s *Settings) { s.GitTokens = filepath.Join(b.dir, "none") },
	} {
		if err := start(edit); err == nil || !strings.Contains(err.Error(), word) {
			t.Errorf("%q: %v", word, err)
		}
	}
	// A user who can write what box-serve only reads isn't box-serve's.
	if _, err := openCopy(b.s.Repo, false); err == nil || !strings.Contains(err.Error(), "can write to") {
		t.Errorf("a copy that this user can write: %v", err)
	}
	// Git takes the copy for another user's, as it is for box-serve, and hands it out for this path all the same.
	const others = "GIT_TEST_ASSUME_DIFFERENT_OWNER=1"
	if err := start(func(*Settings) {}, others); err != nil {
		t.Errorf("another user's copy: %v", err)
	}
	g := &gitCopy{}
	*g = *b.srv.git
	g.more, g.before = []string{others}, append([]string{}, g.before...)
	args := g.args()
	for i, a := range args {
		if strings.HasPrefix(a, "safe.directory=") {
			args[i] = "safe.directory=/elsewhere"
		}
	}
	if out, err := runAs(g, args); err == nil || !strings.Contains(out, "dubious ownership") {
		t.Errorf("without its safe.directory git should refuse, or the try above shows nothing: %v %s", err, out)
	}
}
