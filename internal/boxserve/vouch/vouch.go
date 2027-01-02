// Package vouch is how reef box-serve tells serve from which address a call came that it passes on, so that serve can
// tell its word from anybody else's. Any user of the machine reaches the address that box-serve passes calls on to.
//
// The two share a secret, a file that only their two users can read. It never travels: a call has a code that is made
// with it, over the address and all that the call says. Whoever sees the call can't put another address on it, and can't
// put its address on another call.
package vouch

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	addrHeader = "Reef-Sender-Address"
	codeHeader = "Reef-Sender-Code"

	minSecret, maxSecret = 32, 1024
)

// Secret is the secret. The zero value vouches for nothing, and believes nobody.
type Secret struct{ key []byte }

// Read reads the secret's file: one line of 32 characters or more, in a file that no user can read but its owner and its
// group, and that only its owner can write. No error quotes what is in it.
func Read(path string) (Secret, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return Secret{}, fmt.Errorf("the secret: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return Secret{}, fmt.Errorf("the secret: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o027 != 0 {
		return Secret{}, fmt.Errorf("the secret %s must be a regular file that only its owner can write, and only its owner and its group can read (mode 0640 or less)", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSecret+1))
	if err != nil {
		return Secret{}, fmt.Errorf("the secret: %w", err)
	}
	b = bytes.TrimSuffix(b, []byte("\n"))
	if len(b) < minSecret || len(b) > maxSecret || bytes.ContainsAny(b, " \t\r\n\x00") {
		return Secret{}, fmt.Errorf("the secret %s must be one line of %d to %d characters, without a space", path, minSecret, maxSecret)
	}
	return Secret{b}, nil
}

// Set reports whether there is a secret.
func (s Secret) Set() bool { return len(s.key) > 0 }

// code is over what was asked, by whom, with which token and with what in it. Each part has a length that nobody can
// move: a hash, or text without a line end.
func (s Secret) code(r *http.Request, addr string, body []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	token, in := sha256.Sum256([]byte(r.Header.Get("Authorization"))), sha256.Sum256(body)
	fmt.Fprintf(m, "reef sender v1\n%s\n%q\n%s\n%x\n%x\n", r.Method, r.URL.Path, addr, token, in)
	return m.Sum(nil)
}

// Sign says on r, which has its token already and body in it, that it came from addr.
func (s Secret) Sign(r *http.Request, addr netip.Addr, body []byte) error {
	if !s.Set() || !addr.IsValid() {
		return errors.New("vouch: no secret, or no address")
	}
	a := plain(addr).String()
	r.Header.Set(addrHeader, a)
	r.Header.Set(codeHeader, hex.EncodeToString(s.code(r, a, body)))
	return nil
}

// Sender is the address that r, with body in it, came from, when it is box-serve that says so. Otherwise it is the zero
// Addr: not known.
func (s Secret) Sender(r *http.Request, body []byte) netip.Addr {
	a, c := r.Header.Values(addrHeader), r.Header.Values(codeHeader)
	if !s.Set() || len(a) != 1 || len(c) != 1 || len(r.Header.Values("Authorization")) != 1 {
		return netip.Addr{}
	}
	got, err := hex.DecodeString(c[0])
	if err != nil || subtle.ConstantTimeCompare(got, s.code(r, a[0], body)) != 1 {
		return netip.Addr{}
	}
	addr, err := netip.ParseAddr(a[0])
	if err != nil || plain(addr) != addr || addr.String() != a[0] || strings.Contains(a[0], "%") {
		return netip.Addr{}
	}
	return addr
}

// Claims reports whether r says from where it came, whoever wrote that.
func Claims(r *http.Request) bool { return len(r.Header.Values(addrHeader)) > 0 }

// plain is the one form of an address: an IPv4 one is never written as IPv6, and there is no zone.
func plain(a netip.Addr) netip.Addr { return a.Unmap().WithZone("") }
