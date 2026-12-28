package goahead

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// PublicKey is one builder's: what every instance holds.
type PublicKey struct {
	System  string // the system's id
	Builder string // the instance that signs with it
	key     ed25519.PublicKey
}

// ID names the key: the SHA-256 of its public part.
func (p PublicKey) ID() string {
	h := sha256.Sum256(p.key)
	return hex.EncodeToString(h[:])
}

// PrivateKey signs go-aheads. It never prints its key: every way to format or to encode
// it gives hidden, and the key is in no field, where fmt would find it inside another
// struct too.
type PrivateKey struct {
	PublicKey
	sign func(msg []byte) []byte
	seed func() []byte
}

func newPrivate(p PublicKey, key ed25519.PrivateKey) *PrivateKey {
	return &PrivateKey{PublicKey: p,
		sign: func(msg []byte) []byte { return ed25519.Sign(key, msg) },
		seed: func() []byte { return key.Seed() }}
}

const hidden = "[private key]"

func (PrivateKey) String() string               { return hidden }
func (PrivateKey) GoString() string             { return hidden }
func (PrivateKey) Format(f fmt.State, _ rune)   { io.WriteString(f, hidden) }
func (PrivateKey) MarshalJSON() ([]byte, error) { return []byte(`"` + hidden + `"`), nil }
func (PrivateKey) MarshalText() ([]byte, error) { return []byte(hidden), nil }

// Public is the part that others may have.
func (k *PrivateKey) Public() PublicKey { return k.PublicKey }

const (
	kindPrivate = "cuttle builder key, private"
	kindPublic  = "cuttle builder key, public"
	maxKeyFile  = 4096
)

// keyFile is both files' form.
type keyFile struct {
	Kind    string `json:"kind"`
	System  string `json:"system"`
	Builder string `json:"builder"`
	KeyID   string `json:"key_id"`
	Public  string `json:"public"`
	Private string `json:"private,omitempty"`
}

// NewKey makes a builder's key. system "" makes a new system's id.
func NewKey(builder, system string) (*PrivateKey, error) {
	if system == "" {
		var b [16]byte
		rand.Read(b[:])
		system = hex.EncodeToString(b[:])
	}
	if !nameRe.MatchString(builder) || !systemRe.MatchString(system) {
		return nil, errors.New("the builder's name or the system id is not valid")
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return newPrivate(PublicKey{System: system, Builder: builder, key: pub}, key), nil
}

func (p PublicKey) file(kind string) keyFile {
	return keyFile{Kind: kind, System: p.System, Builder: p.Builder, KeyID: p.ID(), Public: base64.StdEncoding.EncodeToString(p.key)}
}

// EncodePublic is p's .pub file, on one line.
func EncodePublic(p PublicKey) (json.RawMessage, error) { return json.Marshal(p.file(kindPublic)) }

// DecodePublic reads what EncodePublic or a .pub file holds.
func DecodePublic(b []byte) (PublicKey, error) {
	k, pub, why := parseKey(b, kindPublic)
	if why != "" {
		return PublicKey{}, errors.New("a builder's key in it " + why)
	}
	return PublicKey{System: k.System, Builder: k.Builder, key: pub}, nil
}

// Write puts the private key in the new file path, mode 0600, and the public one in
// path.pub. It replaces nothing.
func (k *PrivateKey) Write(path string) error {
	f := k.file(kindPrivate)
	f.Private = base64.StdEncoding.EncodeToString(k.seed())
	if _, err := os.Lstat(path + ".pub"); !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%s.pub is there already", path)
	}
	if err := writeNew(path, f, 0o600); err != nil {
		return err
	}
	if err := writeNew(path+".pub", k.file(kindPublic), 0o644); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func writeNew(path string, k keyFile, mode os.FileMode) error {
	b, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = syncDir(filepath.Dir(path))
	}
	if err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// readKey reads a key file. Its errors never hold what is in it. ours: it must be this
// user's, with no rights for others.
func readKey(path, kind string, ours bool) (keyFile, ed25519.PublicKey, error) {
	bad := func(why string) (keyFile, ed25519.PublicKey, error) {
		return keyFile{}, nil, fmt.Errorf("%s %s", path, why)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return bad("is a symlink: name the file itself")
	}
	if err != nil {
		return keyFile{}, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return keyFile{}, nil, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok {
		return bad("is not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, maxKeyFile+1))
	if err != nil {
		return keyFile{}, nil, err
	}
	k, pub, why := parseKey(b, kind)
	if why != "" {
		return bad(why)
	}
	if ours && (int(st.Uid) != os.Getuid() || fi.Mode().Perm()&0o077 != 0) {
		return bad("must belong to this user, with no rights for others (mode 0600)")
	}
	return k, pub, nil
}

// parseKey reads the bytes of a key file. why is what is wrong with them, "" for nothing.
func parseKey(b []byte, kind string) (k keyFile, pub ed25519.PublicKey, why string) {
	bad := func(why string) (keyFile, ed25519.PublicKey, string) { return keyFile{}, nil, why }
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if len(b) > maxKeyFile || d.Decode(&k) != nil {
		return bad("is not a builder's key file")
	}
	if k.Kind != kind {
		if k.Kind == kindPrivate {
			return bad("is the private key: give the .pub file, and keep this one on its builder")
		}
		if k.Kind == kindPublic {
			return bad("is the public key: this needs the private one")
		}
		return bad("is not a builder's key file")
	}
	pub, err := base64.StdEncoding.Strict().DecodeString(k.Public)
	if err != nil || len(pub) != ed25519.PublicKeySize || !systemRe.MatchString(k.System) || !nameRe.MatchString(k.Builder) {
		return bad("is not a whole key file")
	}
	if (PublicKey{key: pub}).ID() != k.KeyID {
		return bad("is damaged: its key id is not that of its key")
	}
	return k, pub, ""
}

// ReadPublic reads a builder's .pub file.
func ReadPublic(path string) (PublicKey, error) {
	k, pub, err := readKey(path, kindPublic, false)
	if err != nil {
		return PublicKey{}, fmt.Errorf("builder's key: %w", err)
	}
	return PublicKey{System: k.System, Builder: k.Builder, key: pub}, nil
}

// ReadPrivate reads a builder's private key file: ours, and nobody else can read it.
func ReadPrivate(path string) (*PrivateKey, error) { return readPrivate(path, true) }

// CheckPrivate reads a copy of a private key file, wherever it is, and gives its public
// part when it is whole. A USB stick often knows no owner and no mode: tooOpen is why
// ReadPrivate would refuse this copy, nil when it wouldn't.
func CheckPrivate(path string) (pub PublicKey, tooOpen, err error) {
	k, err := readPrivate(path, false)
	if err != nil {
		return PublicKey{}, nil, err
	}
	_, tooOpen = readPrivate(path, true)
	return k.Public(), tooOpen, nil
}

func readPrivate(path string, ours bool) (*PrivateKey, error) {
	k, pub, err := readKey(path, kindPrivate, ours)
	if err != nil {
		return nil, fmt.Errorf("signing key: %w", err)
	}
	seed, err := base64.StdEncoding.Strict().DecodeString(k.Private)
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("signing key: %s is not a whole key file", path)
	}
	key := ed25519.NewKeyFromSeed(seed)
	if !bytes.Equal(key.Public().(ed25519.PublicKey), pub) {
		return nil, fmt.Errorf("signing key: %s is damaged: its two parts don't belong together", path)
	}
	return newPrivate(PublicKey{System: k.System, Builder: k.Builder, key: pub}, key), nil
}
