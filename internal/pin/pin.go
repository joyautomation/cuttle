// Package pin is the one key that a server must have, named by its hash, in place of a CA and the server's name.
package pin

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
)

// Pin is the SHA-256 of a public key as a certificate holds it (SubjectPublicKeyInfo).
type Pin [sha256.Size]byte

const prefix = "sha256//"

// ErrOther is a server whose key isn't the pinned one.
var ErrOther = errors.New("the server's key isn't the pinned one")

// Parse reads the form that curl and git use, sha256// and 44 characters, and only one way to write each pin. Its error
// doesn't quote s, which could be a secret that was put in the wrong place.
func Parse(s string) (Pin, error) {
	var p Pin
	text, ok := strings.CutPrefix(s, prefix)
	b, err := base64.StdEncoding.Strict().DecodeString(text)
	if !ok || err != nil || len(b) != len(p) {
		return p, errors.New("must be one pin: sha256// and the 44 characters of the SHA-256 of the server's public key, in base64")
	}
	copy(p[:], b)
	if p.String() != s { // the decoder skips line ends
		return Pin{}, errors.New("must be one pin, with nothing before, in or after it")
	}
	return p, nil
}

func (p Pin) String() string { return prefix + base64.StdEncoding.EncodeToString(p[:]) }

// Of is the pin of c's key.
func Of(c *x509.Certificate) Pin { return sha256.Sum256(c.RawSubjectPublicKeyInfo) }

// TLS is the configuration of a client that talks to the server with this key and to no other. The certificate's CA, name
// and dates don't count. That the server holds the key, and not only a certificate with it, is part of every handshake.
func (p Pin) TLS(host string) *tls.Config {
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS13,
		InsecureSkipVerify: true, // VerifyConnection takes its place, and runs for each connection
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) == 0 || Of(s.PeerCertificates[0]) != p {
				return ErrOther
			}
			return nil
		}}
}
