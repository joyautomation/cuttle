package pin_test

import (
	"crypto/sha256"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/pin"
	"github.com/joyautomation/reef/internal/pin/pintest"
)

func TestParse(t *testing.T) {
	sum := sha256.Sum256([]byte("a key"))
	b64 := base64.StdEncoding.EncodeToString(sum[:])
	good := "sha256//" + b64
	if p, err := pin.Parse(good); err != nil || p != pin.Pin(sum) || p.String() != good {
		t.Errorf("%v %v", p, err)
	}
	// 32 bytes end in a character with two bits that say nothing: only the one with zeros is taken.
	last := strings.IndexByte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/", b64[42])
	other := b64[:42] + string("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"[last+1]) + "="
	for name, s := range map[string]string{"empty": "", "no prefix": b64, "one slash": "sha256/" + b64, "capitals": "SHA256//" + b64, "another hash": "sha1//" + b64,
		"two": good + ";" + good, "a list of one": good + ";", "a space before": " " + good, "a line end": good + "\n", "a line end inside": good[:20] + "\n" + good[20:],
		"no padding": strings.TrimSuffix(good, "="), "more padding": good + "=", "not canonical": "sha256//" + other, "url letters": "sha256//" + strings.Repeat("-_", 21) + "A=",
		"short": "sha256//" + base64.StdEncoding.EncodeToString(sum[:31]), "long": "sha256//" + base64.StdEncoding.EncodeToString(append(sum[:], 1)),
		"hex": "sha256//" + strings.Repeat("0a", 32), "a file": "/etc/key.pem", "prefix alone": "sha256//"} {
		if p, err := pin.Parse(s); err == nil || p != (pin.Pin{}) {
			t.Errorf("%s is taken: %v", name, p)
		} else if len(s) > 8 && strings.Contains(err.Error(), s) {
			t.Errorf("%s: the error quotes it", name)
		}
	}
}

// The command in docs/Git-server.md gives the same pin.
func TestThePinIsOpensslsToo(t *testing.T) {
	doc, err := os.ReadFile("../../docs/Git-server.md")
	if err != nil {
		t.Fatal(err)
	}
	const from = "openssl x509 -in server.crt"
	_, line, ok := strings.Cut(string(doc), "\n"+from)
	line, _, _ = strings.Cut(line, "\n")
	if !ok {
		t.Fatal("the docs have no such command")
	}
	k, ca := pintest.NewKey(t), pintest.NewCA(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "server.crt"), ca.PEM(), 0o600); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", from+line)
	c.Dir = dir
	out, err := c.Output()
	if want := pin.Of(ca.Cert).String(); err != nil || "sha256//"+strings.TrimSpace(string(out)) != want {
		t.Errorf("%s %v, want %s", out, err, want)
	}
	if k.Pin(t) == pin.Of(ca.Cert) {
		t.Error("two keys have one pin")
	}
}
