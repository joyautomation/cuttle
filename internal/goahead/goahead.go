// Package goahead is the builder's signed word on what each instance may run.
//
// A go-ahead is one small JSON file and an Ed25519 signature over its exact bytes. The
// builder makes one for every push of main; an instance obeys only what a key that was
// given to it by hand signed. This package has no git and no network in it: who fetched
// the bytes doesn't matter.
package goahead

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"time"
)

const (
	// Format is the version of the record that this package makes and obeys.
	Format = 1
	// MaxRecord and MaxSignature are the most bytes that the two files may have.
	MaxRecord    = 256 << 10
	MaxSignature = 128

	// RecordFile and SignatureFile are the names of the two files.
	RecordFile    = "go.json"
	SignatureFile = "go.sig"

	// signed comes before the record's bytes in what is signed, so that a signature
	// made with this key for another purpose never fits a record.
	signed = "cuttle go-ahead v1\n"

	// maxCount is the largest term or number: what every JSON reader holds exactly.
	maxCount = 1 << 53
)

// Record is what the builder signs.
type Record struct {
	V       int    `json:"v"`
	System  string `json:"system"`  // the system's random id
	Term    uint64 `json:"term"`    // one term belongs to one key
	Number  uint64 `json:"number"`  // one up for every record made
	Builder string `json:"builder"` // the instance that signed
	Key     string `json:"key"`     // the id of the key that signed
	Prev    string `json:"prev"`    // Hash of the record before this one, "" for the first
	At      string `json:"at"`      // when, for people: no decision rests on it
	// Complete says that Instances names every instance of the system. This version makes
	// and obeys only such records.
	Complete  bool       `json:"complete"`
	Instances []Instance `json:"instances"` // by name
	// Moves are the units that go from one instance to another. This version obeys no
	// record that has one.
	Moves []Move `json:"moves"`
}

// Instance is what one instance may run.
type Instance struct {
	Name   string `json:"name"`
	Commit string `json:"commit"` // git's id
	Files  string `json:"files"`  // Files.Sum over what the commit exports
}

// Move is a unit that To starts only after From has stopped it.
type Move struct {
	Unit string `json:"unit"`
	From string `json:"from"`
	To   string `json:"to"`
}

// For is what the record says for the instance name.
func (r Record) For(name string) (Instance, bool) {
	for _, i := range r.Instances {
		if i.Name == name {
			return i, true
		}
	}
	return Instance{}, false
}

// MayRun refuses unless the record has the instance name run commit, whose files, as they
// were exported (SumDir), have the hash files.
func (r Record) MayRun(name, commit, files string) error {
	i, ok := r.For(name)
	switch {
	case !ok:
		return refuse("it doesn't name %s", name)
	case i.Commit != commit:
		return refuse("it has %s run %s, not %s", name, i.Commit, commit)
	case i.Files != files:
		return refuse("the files of %s aren't the ones that were signed", commit)
	}
	return nil
}

var (
	hexRe    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	systemRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	commitRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	nameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// check is every rule on the record by itself.
func (r Record) check() error {
	if r.V != Format {
		return fmt.Errorf("its format is version %d, and this Cuttle knows version %d", r.V, Format)
	}
	if !systemRe.MatchString(r.System) {
		return errors.New("its system id is not valid")
	}
	if r.Term < 1 || r.Term > maxCount || r.Number < 1 || r.Number > maxCount {
		return fmt.Errorf("its term %d or number %d is not valid", r.Term, r.Number)
	}
	if !nameRe.MatchString(r.Builder) {
		return errors.New("its builder's name is not valid")
	}
	if !hexRe.MatchString(r.Key) {
		return errors.New("its key id is not valid")
	}
	if r.Prev != "" && !hexRe.MatchString(r.Prev) {
		return errors.New("its hash of the record before it is not valid")
	}
	if at, err := time.Parse(time.RFC3339, r.At); err != nil || at.UTC().Format(time.RFC3339) != r.At {
		return errors.New("its time is not valid")
	}
	if !r.Complete {
		return errors.New("it says that it doesn't name every instance, which this Cuttle can't obey")
	}
	if len(r.Moves) > 0 {
		return errors.New("it moves a unit to another instance, which this Cuttle can't do")
	}
	if len(r.Instances) == 0 {
		return errors.New("it names no instance")
	}
	last := ""
	for _, i := range r.Instances {
		switch {
		case !nameRe.MatchString(i.Name):
			return errors.New("an instance's name is not valid")
		case i.Name <= last:
			return errors.New("its instances are not in order, or one is there twice")
		case !commitRe.MatchString(i.Commit):
			return fmt.Errorf("the commit for %s is not valid", i.Name)
		case !hexRe.MatchString(i.Files):
			return fmt.Errorf("the files' hash for %s is not valid", i.Name)
		}
		last = i.Name
	}
	return nil
}

// encode is the one way to write r.
func (r Record) encode() ([]byte, error) {
	if r.Instances == nil {
		r.Instances = []Instance{}
	}
	if r.Moves == nil {
		r.Moves = []Move{}
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Hash is what the next record's Prev says of the one with these bytes.
func Hash(record []byte) string {
	h := sha256.Sum256(record)
	return hex.EncodeToString(h[:])
}

// Sign fills in what the key says (format, system, builder, key id) and gives the
// record's two files.
func (k *PrivateKey) Sign(r Record) (record, signature []byte, err error) {
	r.V, r.System, r.Builder, r.Key = Format, k.System, k.Builder, k.ID()
	if err := r.check(); err != nil {
		return nil, nil, fmt.Errorf("go-ahead: not signed: %w", err)
	}
	if record, err = r.encode(); err != nil {
		return nil, nil, err
	}
	if len(record) > MaxRecord {
		return nil, nil, errors.New("go-ahead: not signed: it is too large")
	}
	sig := k.sign(append([]byte(signed), record...))
	return record, []byte(base64.StdEncoding.EncodeToString(sig) + "\n"), nil
}

// Refused is a record that must not be obeyed, whoever sent it.
type Refused struct{ Why string }

func (e *Refused) Error() string { return "the go-ahead is refused: " + e.Why }

func refuse(format string, a ...any) error { return &Refused{fmt.Sprintf(format, a...)} }

// Keys are the public keys held for one system, one per builder.
type Keys struct {
	system string
	byID   map[string]PublicKey
}

// NewKeys refuses keys of different systems, and two with one name or one key.
func NewKeys(keys ...PublicKey) (*Keys, error) {
	if len(keys) == 0 {
		return nil, errors.New("go-ahead: no builder's key is given")
	}
	k := &Keys{system: keys[0].System, byID: map[string]PublicKey{}}
	names := map[string]bool{}
	for _, p := range keys {
		if p.System != k.system {
			return nil, fmt.Errorf("go-ahead: the key of %s is for system %s and that of %s for system %s", keys[0].Builder, k.system, p.Builder, p.System)
		}
		if _, ok := k.byID[p.ID()]; ok {
			return nil, fmt.Errorf("go-ahead: the key of %s is given twice", p.Builder)
		}
		if names[p.Builder] {
			return nil, fmt.Errorf("go-ahead: two different keys are given for %s", p.Builder)
		}
		k.byID[p.ID()], names[p.Builder] = p, true
	}
	return k, nil
}

// Open reads a record: it is signed by a key held here, whole, and for this system. It
// doesn't say that the record is new: that is State.Next. Nothing of the record is
// looked at before its signature holds.
func (k *Keys) Open(record, signature []byte) (Record, error) {
	if len(record) > MaxRecord || len(signature) > MaxSignature {
		return Record{}, refuse("it is too large")
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(string(bytes.TrimSuffix(signature, []byte("\n"))))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return Record{}, refuse("its signature can't be read")
	}
	msg := append([]byte(signed), record...)
	var by PublicKey
	for _, p := range k.byID {
		if ed25519.Verify(p.key, msg, sig) {
			by = p
		}
	}
	if by.key == nil {
		return Record{}, refuse("no key held here signed it, or it was changed")
	}
	var r Record
	d := json.NewDecoder(bytes.NewReader(record))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		return Record{}, refuse("it can't be read: %v", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return Record{}, refuse("there is something after its end")
	}
	if err := r.check(); err != nil {
		return Record{}, refuse("%v", err)
	}
	// The decoder takes a field twice, in capitals, or not at all.
	if again, err := r.encode(); err != nil || !bytes.Equal(again, record) {
		return Record{}, refuse("it isn't written as Cuttle writes it: a field is missing, there twice or spelled otherwise")
	}
	if r.System != k.system {
		return Record{}, refuse("it is for system %s, and this one is %s", r.System, k.system)
	}
	if r.Key != by.ID() || r.Builder != by.Builder {
		return Record{}, refuse("it names %s and another key than the one that signed it, which is that of %s", r.Builder, by.Builder)
	}
	return r, nil
}

// State is what a reader of go-aheads saves: the newest one it has verified. The zero
// State has seen none.
type State struct {
	Term   uint64            `json:"term"`
	Number uint64            `json:"number"`
	Hash   string            `json:"hash"`
	Terms  map[uint64]string `json:"terms"` // the key of each term seen
}

// Next is the state after the record r with the hash hash, which Open has let through.
// It refuses one that isn't newer. The record that s is about already gives s again.
func (s State) Next(r Record, hash string) (State, error) {
	if key, ok := s.Terms[r.Term]; ok && key != r.Key {
		return s, refuse("term %d belongs to another builder's key", r.Term)
	}
	switch {
	case r.Term < s.Term:
		return s, refuse("its term %d is over, the newest one is %d", r.Term, s.Term)
	case r.Number < s.Number:
		return s, refuse("its number %d is older than %d, the newest one", r.Number, s.Number)
	case r.Number == s.Number && hash != s.Hash:
		return s, refuse("there are two different ones with the number %d", r.Number)
	case r.Number == s.Number:
		return s, nil
	case r.Term == s.Term && r.Number == s.Number+1 && r.Prev != s.Hash:
		return s, refuse("it doesn't follow number %d, the newest one", s.Number)
	}
	terms := maps.Clone(s.Terms)
	if terms == nil {
		terms = map[uint64]string{}
	}
	terms[r.Term] = r.Key
	return State{Term: r.Term, Number: r.Number, Hash: hash, Terms: terms}, nil
}

// Verify is Open and Next.
func (k *Keys) Verify(s State, record, signature []byte) (Record, State, error) {
	r, err := k.Open(record, signature)
	if err != nil {
		return Record{}, s, err
	}
	next, err := s.Next(r, Hash(record))
	if err != nil {
		return Record{}, s, err
	}
	return r, next, nil
}
