package vouch

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func secret(t *testing.T, text string) Secret {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s")
	if err := os.WriteFile(p, []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Read(p)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func call(path, token string) *http.Request {
	r := httptest.NewRequest("POST", path, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func TestOnlyTheHolderOfTheSecretIsBelieved(t *testing.T) {
	s := secret(t, strings.Repeat("k", 44))
	from := netip.MustParseAddr("192.0.2.11")
	signed := func() *http.Request {
		r := call("/report", "a")
		if err := s.Sign(r, from, []byte("body")); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if got := s.Sender(signed(), []byte("body")); got != from || !Claims(signed()) {
		t.Errorf("box-serve's own word: %v", got)
	}
	for what, edit := range map[string]func(r *http.Request){
		"another address":  func(r *http.Request) { r.Header.Set(addrHeader, "192.0.2.12") },
		"another token":    func(r *http.Request) { r.Header.Set("Authorization", "Bearer b") },
		"a second token":   func(r *http.Request) { r.Header.Add("Authorization", "Bearer b") },
		"another path":     func(r *http.Request) { r.URL.Path = "/other" },
		"another method":   func(r *http.Request) { r.Method = "PUT" },
		"no code":          func(r *http.Request) { r.Header.Del(codeHeader) },
		"an empty code":    func(r *http.Request) { r.Header.Set(codeHeader, "") },
		"a second address": func(r *http.Request) { r.Header.Add(addrHeader, "192.0.2.12") },
		"a second code":    func(r *http.Request) { r.Header.Add(codeHeader, "00") },
	} {
		r := signed()
		edit(r)
		if got := s.Sender(r, []byte("body")); got.IsValid() {
			t.Errorf("%s: believed, %v", what, got)
		}
	}
	if got := s.Sender(signed(), []byte("other")); got.IsValid() {
		t.Errorf("another body: believed, %v", got)
	}
	if got := secret(t, strings.Repeat("x", 44)).Sender(signed(), []byte("body")); got.IsValid() {
		t.Errorf("another secret: believed, %v", got)
	}
	// Without a secret nobody is believed, also not one who signs with none.
	r := call("/report", "a")
	r.Header.Set(addrHeader, "192.0.2.11")
	r.Header.Set(codeHeader, string(Secret{}.code(r, "192.0.2.11", []byte("body"))))
	if got := (Secret{}).Sender(r, []byte("body")); got.IsValid() || (Secret{}).Sign(r, from, nil) == nil {
		t.Errorf("no secret: %v", got)
	}
}

func TestAddressHasOneForm(t *testing.T) {
	s := secret(t, strings.Repeat("k", 44))
	for in, want := range map[string]string{"::ffff:192.0.2.11": "192.0.2.11", "fe80::1%eth0": "fe80::1", "2001:DB8::1": "2001:db8::1"} {
		r := call("/report", "a")
		if err := s.Sign(r, netip.MustParseAddr(in), nil); err != nil {
			t.Fatal(err)
		}
		if got := s.Sender(r, nil); got.String() != want {
			t.Errorf("%s: %v", in, got)
		}
	}
}

func TestSecretFile(t *testing.T) {
	d := t.TempDir()
	write := func(text string, m os.FileMode) string {
		p := filepath.Join(d, "s")
		os.Remove(p)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chmod(p, m)
		return p
	}
	good := strings.Repeat("s", 44)
	for _, m := range []os.FileMode{0o400, 0o440, 0o640} {
		if _, err := Read(write(good+"\n", m)); err != nil {
			t.Errorf("mode %v: %v", m, err)
		}
	}
	for _, c := range []struct {
		text string
		mode os.FileMode
	}{{good, 0o644}, {good, 0o660}, {good[:31], 0o600}, {"", 0o600}, {good + "\n" + good, 0o600}, {good + " ", 0o600}, {strings.Repeat("s", 2000), 0o600}} {
		if _, err := Read(write(c.text, c.mode)); err == nil || strings.Contains(err.Error(), "sss") {
			t.Errorf("%d characters, mode %v: %v", len(c.text), c.mode, err)
		}
	}
	write(good, 0o600)
	if err := os.Symlink(filepath.Join(d, "s"), filepath.Join(d, "l")); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(filepath.Join(d, "l")); err == nil {
		t.Error("a link was followed")
	}
}
