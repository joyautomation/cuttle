// Package boxserve is reef box-serve: the one address on the builder's machine that the boxes of a site reach. It hands
// out the git copy that the builder pushes to, to be read only, and passes an instance's report on to serve. It decides
// nothing, and keeps nothing that counts.
//
// It faces the network, so it runs as a user of its own, who can't change anything: not its settings, not the git copy,
// not the list of tokens.
package boxserve

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/reef/internal/pin"
)

// Settings is the settings file. Serve reads it too. There is no secret in it, only the paths of two.
type Settings struct {
	Listen     string `json:"listen"`      // the IP and port that other machines use
	Pin        string `json:"pin"`         // of Key: what every box checks
	Key        string `json:"key"`         // the file of the TLS key
	Repo       string `json:"repo"`        // the bare repo that the builder pushes to
	GitTokens  string `json:"git_tokens"`  // the folder with git-tokens.json, which serve's user writes
	RunnerAddr string `json:"runner_addr"` // serve's --runner-addr
	Secret     string `json:"secret"`      // the file of the secret that box-serve and serve share (package vouch)
}

const maxSettings = 64 << 10

// Root is who must own the settings: everybody else, box-serve first, could put another address or key into what a new
// box is told.
const Root = 0

// ReadSettings reads the settings file, which owner has: Root, but in a test. It refuses one that anybody else could
// change or put another one in the place of.
func ReadSettings(path string, owner int) (Settings, error) {
	b, err := readOwned(path, owner)
	if err != nil {
		return Settings{}, fmt.Errorf("the settings: %w", err)
	}
	var s Settings
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return Settings{}, fmt.Errorf("the settings %s don't parse: %w", path, err)
	}
	if _, err := d.Token(); err != io.EOF {
		return Settings{}, fmt.Errorf("the settings %s have something after their end", path)
	}
	if err := s.check(); err != nil {
		return Settings{}, fmt.Errorf("the settings %s: %w", path, err)
	}
	if owner == Root && s.at().Port() == 0 {
		return Settings{}, fmt.Errorf(`the settings %s: "listen" needs a port`, path)
	}
	return s, nil
}

// at is Listen.
func (s Settings) at() netip.AddrPort { a, _ := netip.ParseAddrPort(s.Listen); return a }

func (s Settings) check() error {
	at, err := netip.ParseAddrPort(s.Listen)
	if err != nil || at.Addr().IsUnspecified() || at.Addr().Zone() != "" || at.String() != s.Listen {
		return errors.New(`"listen" must be one address of this machine and a port, such as 192.0.2.5:8444`)
	}
	to, err := netip.ParseAddrPort(s.RunnerAddr)
	if err != nil || !to.Addr().IsLoopback() || to.Port() == 0 || to.String() != s.RunnerAddr {
		return errors.New(`"runner_addr" must be reef serve's --runner-addr, a loopback address and a port, such as 127.0.0.1:8081`)
	}
	if _, err := pin.Parse(s.Pin); err != nil {
		return fmt.Errorf(`"pin" %w`, err)
	}
	for name, p := range map[string]string{"key": s.Key, "repo": s.Repo, "git_tokens": s.GitTokens, "secret": s.Secret} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("%q must be a whole path, from / on", name)
		}
	}
	return nil
}

// readOwned reads a file that owner alone can change: it is owner's, nobody else can write it, and nobody else can
// put another one in its place: for root's, each folder above it is root's too. There is no link on the way.
func readOwned(path string, owner int) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, fmt.Errorf("%s must be a whole path, from / on", path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if real != path {
		return nil, fmt.Errorf("%s has a link on the way: give %s", path, real)
	}
	who := "root"
	if owner != Root {
		who = fmt.Sprintf("user %d", owner)
	}
	for d := filepath.Dir(path); ; d = filepath.Dir(d) {
		var st unix.Stat_t
		if err := unix.Lstat(d, &st); err != nil {
			return nil, &os.PathError{Op: "stat", Path: d, Err: err}
		}
		// In a folder with the sticky bit, as /tmp, nobody moves what isn't theirs. Whose the folders are counts for
		// root's settings only: a test doesn't choose where its own folder is.
		open := st.Mode&0o022 != 0 && st.Mode&unix.S_ISVTX == 0
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || open || owner == Root && st.Uid != Root {
			return nil, fmt.Errorf("the folder %s, on the way to %s, can be changed by another user than %s", d, path, who)
		}
		if d == "/" {
			break
		}
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return nil, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || int(st.Uid) != owner || st.Mode&0o022 != 0 {
		return nil, fmt.Errorf("%s must be a regular file that is owned by %s, and that nobody else can write (mode 0644)", path, who)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSettings+1))
	if err == nil && len(b) > maxSettings {
		err = fmt.Errorf("%s is too large", path)
	}
	return b, err
}

// NewKey makes the TLS key in the new file path (0600) and gives its pin.
func NewKey(path string) (pin.Pin, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return pin.Pin{}, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return pin.Pin{}, err
	}
	_, p, err := certOf(k)
	if err != nil {
		return pin.Pin{}, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return pin.Pin{}, err
	}
	err = pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return pin.Pin{}, errors.Join(err, os.Remove(path))
	}
	return p, nil
}

// ReadKey reads the TLS key and gives a certificate for it, and its pin. The key is owner's or this user's, and nobody
// else reads it but the group of a file of owner's.
func ReadKey(path string, owner int) (tls.Certificate, pin.Pin, error) {
	fail := func(err error) (tls.Certificate, pin.Pin, error) {
		return tls.Certificate{}, pin.Pin{}, fmt.Errorf("the key: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return fail(err)
	}
	defer f.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fail(err)
	}
	m, uid := st.Mode&0o777, int(st.Uid)
	if st.Mode&unix.S_IFMT != unix.S_IFREG || m&0o037 != 0 || uid != owner && (uid != os.Geteuid() || m&0o077 != 0) {
		return fail(fmt.Errorf("%s must be a regular file, either root's with mode 0640 and the group of box-serve's user, or that user's own with mode 0600", path))
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSettings))
	if err != nil {
		return fail(err)
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return fail(fmt.Errorf("%s is no key in PEM form", path))
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	s, ok := k.(crypto.Signer)
	if err != nil || !ok {
		return fail(fmt.Errorf("%s has no private key that Reef can use: make one with reef box-serve key", path)) // err could quote it
	}
	c, p, err := certOf(s)
	if err != nil {
		return fail(err)
	}
	return c, p, nil
}

// certOf is a certificate for k that it signed itself. A box checks the key alone, so it says nothing else, holds for ever,
// and is made anew at each start.
func certOf(k crypto.Signer) (tls.Certificate, pin.Pin, error) {
	t := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Unix(0, 0), NotAfter: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, t, t, k.Public(), k)
	if err != nil {
		return tls.Certificate{}, pin.Pin{}, err
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, pin.Pin{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, pin.Of(c), nil
}

// door is a listener that takes so many connections at once, and so many of them from one sender. One too many is closed.
type door struct {
	net.Listener
	all, each int
	in        *counter
}

func (d *door) Accept() (net.Conn, error) {
	for {
		c, err := d.Listener.Accept()
		if err != nil {
			return nil, err
		}
		leave, ok := d.in.enter(senderOf(c.RemoteAddr().String()).String(), d.each, d.all)
		if !ok {
			c.Close()
			continue
		}
		return &visitor{Conn: c, leave: leave}, nil
	}
}

type visitor struct {
	net.Conn
	leave func()
}

func (v *visitor) Close() error {
	v.leave()
	return v.Conn.Close()
}
