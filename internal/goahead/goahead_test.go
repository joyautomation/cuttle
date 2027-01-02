package goahead

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newKey(t *testing.T, name, system string) *PrivateKey {
	t.Helper()
	k, err := NewKey(name, system)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

const (
	commitA = "1111111111111111111111111111111111111111"
	at      = "2026-01-02T03:04:05Z"
)

var filesA = strings.Repeat("a", 64)

func record(term, number uint64, prev string) Record {
	return Record{Term: term, Number: number, Prev: prev, At: at, Complete: true,
		Instances: []Instance{{"plc-1", commitA, filesA}, {"plc-2", commitA, filesA}}}
}

func sign(t *testing.T, k *PrivateKey, r Record) (data, sig []byte) {
	t.Helper()
	data, sig, err := k.Sign(r)
	if err != nil {
		t.Fatal(err)
	}
	return data, sig
}

// raw signs any bytes, as a builder with a fault, or a later version, would.
func raw(k *PrivateKey, data string) (record, sig []byte) {
	return []byte(data), []byte(base64.StdEncoding.EncodeToString(k.sign([]byte(signed+data))) + "\n")
}

func keysOf(t *testing.T, ks ...*PrivateKey) *Keys {
	t.Helper()
	var pub []PublicKey
	for _, k := range ks {
		pub = append(pub, k.Public())
	}
	out, err := NewKeys(pub...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func refusedFor(t *testing.T, err error, want string) {
	t.Helper()
	var r *Refused
	if !errors.As(err, &r) || !strings.Contains(r.Why, want) {
		t.Errorf("got %v, want a refusal with %q", err, want)
	}
}

func TestARecordIsObeyedOnce(t *testing.T) {
	a := newKey(t, "plc-1", "")
	keys := keysOf(t, a, newKey(t, "plc-2", a.System))
	d1, s1 := sign(t, a, record(1, 1, ""))
	r, st, err := keys.Verify(State{}, d1, s1)
	if err != nil {
		t.Fatal(err)
	}
	if i, ok := r.For("plc-2"); !ok || i.Commit != commitA || i.Files != filesA {
		t.Errorf("for plc-2: %+v %v", i, ok)
	}
	if _, ok := r.For("plc-3"); ok {
		t.Error("plc-3 isn't in it")
	}
	if st.Term != 1 || st.Number != 1 || st.Hash != Hash(d1) || st.Terms[1] != a.ID() {
		t.Errorf("state %+v", st)
	}
	if _, again, err := keys.Verify(st, d1, s1); err != nil || again.Number != 1 {
		t.Errorf("the same one again: %+v %v", again, err)
	}
	d2, s2 := sign(t, a, record(1, 2, Hash(d1)))
	_, st2, err := keys.Verify(st, d2, s2)
	if err != nil || st2.Number != 2 {
		t.Fatalf("%+v %v", st2, err)
	}
	if st.Number != 1 || len(st.Terms) != 1 {
		t.Errorf("the state before was changed: %+v", st)
	}
	// One that was missed in between is no reason to refuse.
	d9, s9 := sign(t, a, record(1, 9, strings.Repeat("b", 64)))
	if _, _, err := keys.Verify(st2, d9, s9); err != nil {
		t.Error(err)
	}
	// The state goes to the disk and back.
	b, _ := json.Marshal(st2)
	var back State
	if err := json.Unmarshal(b, &back); err != nil || back.Terms[1] != a.ID() || back.Hash != st2.Hash {
		t.Errorf("%s: %+v %v", b, back, err)
	}
}

func TestWhatIsNotNewer(t *testing.T) {
	a := newKey(t, "plc-1", "")
	b := newKey(t, "plc-2", a.System)
	keys := keysOf(t, a, b)
	d5, s5 := sign(t, a, record(2, 5, ""))
	_, st, err := keys.Verify(State{Terms: map[uint64]string{1: b.ID()}, Term: 1, Number: 1}, d5, s5)
	if err != nil {
		t.Fatal(err)
	}
	other := record(2, 5, "")
	other.At = "2026-01-02T03:04:06Z"
	for _, tc := range []struct {
		name string
		by   *PrivateKey
		r    Record
		want string
	}{
		{"an older number", a, record(2, 4, ""), "is older than 5"},
		{"an older number in a newer term", b, record(3, 4, ""), "is older than 5"},
		{"a lower term", b, record(1, 6, ""), "term 1 is over"},
		{"the same number, other contents", a, other, "two different ones"},
		{"the same number, another term", b, record(3, 5, ""), "two different ones"},
		{"the next one, on something else", a, record(2, 6, strings.Repeat("c", 64)), "doesn't follow number 5"},
		{"the term with the other key", b, record(2, 6, Hash(d5)), "belongs to another builder's key"},
		{"an old term with the other key", a, record(1, 6, Hash(d5)), "term 1 belongs to another builder's key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, s := sign(t, tc.by, tc.r)
			_, after, err := keys.Verify(st, d, s)
			refusedFor(t, err, tc.want)
			if after.Number != 5 || after.Term != 2 {
				t.Errorf("the state moved: %+v", after)
			}
		})
	}
	d, s := sign(t, b, record(3, 6, Hash(d5)))
	if _, st, err := keys.Verify(st, d, s); err != nil || st.Term != 3 || st.Terms[2] != a.ID() || st.Terms[3] != b.ID() {
		t.Errorf("a new term: %+v %v", st, err)
	}
}

func TestWhatNoKeyHeldSigned(t *testing.T) {
	a := newKey(t, "plc-1", "")
	keys := keysOf(t, a)
	d, s := sign(t, a, record(1, 1, ""))
	const unsigned = "no key held here signed it"
	for i := range d {
		bad := bytes.Clone(d)
		bad[i] ^= 1
		if _, err := keys.Open(bad, s); err == nil {
			t.Fatalf("byte %d of the record was changed, and it is taken", i)
		} else if i%50 == 0 {
			refusedFor(t, err, unsigned)
		}
	}
	for i := range s {
		bad := bytes.Clone(s)
		bad[i] ^= 1
		if _, err := keys.Open(d, bad); err == nil {
			t.Fatalf("byte %d of the signature was changed, and it is taken", i)
		}
	}
	d2, s2 := sign(t, newKey(t, "plc-1", a.System), record(1, 1, ""))
	_, err := keys.Open(d2, s2)
	refusedFor(t, err, unsigned)
	// A signature over the bare bytes is one that the key made for something else.
	_, err = keys.Open(d, []byte(base64.StdEncoding.EncodeToString(a.sign(d))))
	refusedFor(t, err, unsigned)
	_, err = keys.Open(d, nil)
	refusedFor(t, err, "signature can't be read")
	_, err = keys.Open(nil, s)
	refusedFor(t, err, unsigned)
	big, bs := raw(a, strings.Repeat(" ", MaxRecord+1))
	_, err = keys.Open(big, bs)
	refusedFor(t, err, "too large")
	_, err = keys.Open(d, bytes.Repeat([]byte("A"), MaxSignature+1))
	refusedFor(t, err, "too large")
}

func TestTheFormOfARecord(t *testing.T) {
	a := newKey(t, "plc-1", "")
	b := newKey(t, "plc-2", a.System)
	keys := keysOf(t, a, b)
	data, _ := sign(t, a, record(1, 1, ""))
	good := string(data)
	if _, err := keys.Open(raw(a, good)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, new, want string }{
		{"an unknown field", `"v":1,`, `"v":1,"force":true,`, "unknown field"},
		{"an unknown field of an instance", `{"name":"plc-1",`, `{"name":"plc-1","hold":true,`, "unknown field"},
		{"a field twice", `"number":1,`, `"number":1,"number":1,`, "written as Reef writes it"},
		{"a field in capitals", `"at":`, `"At":`, "written as Reef writes it"},
		{"a missing field", `,"moves":[]`, ``, "written as Reef writes it"},
		{"no moves, as null", `"moves":[]`, `"moves":null`, "written as Reef writes it"},
		{"a space", `"v":1,`, `"v": 1,`, "written as Reef writes it"},
		{"something after the end", "}\n", "}\n{}\n", "after its end"},
		{"no line end", "}\n", "}", "written as Reef writes it"},
		{"not JSON", good, "go", "can't be read"},
		{"another version", `"v":1,`, `"v":2,`, "version 2"},
		{"not complete", `"complete":true`, `"complete":false`, "doesn't name every instance"},
		{"a move", `"moves":[]`, `"moves":[{"unit":"lift","from":"plc-1","to":"plc-2"}]`, "the state in its move of lift from plc-1"},
		{"another system", a.System, strings.Repeat("0", 32), "it is for system 0"},
		{"a system id that isn't one", a.System, "x", "system id"},
		{"no term", `"term":1`, `"term":0`, "term 0"},
		{"no number", `"number":1`, `"number":0`, "number 0"},
		{"a number past 2^53", `"number":1`, `"number":9007199254740993`, "is not valid"},
		{"a negative number", `"number":1`, `"number":-1`, "can't be read"},
		{"another builder's name", `"builder":"plc-1"`, `"builder":"plc-2"`, "another key than the one that signed it"},
		{"another builder's key", a.ID(), b.ID(), "another key than the one that signed it"},
		{"a builder without a name", `"builder":"plc-1"`, `"builder":""`, "builder's name"},
		{"a key id that isn't one", a.ID(), "k", "key id"},
		{"a bad hash before", `"prev":""`, `"prev":"x"`, "record before it"},
		{"a time that isn't one", at, "today", "its time"},
		{"a time of another zone", at, "2026-01-02T03:04:05+01:00", "its time"},
		{"a bad commit", commitA, "main", "commit for plc-1"},
		{"a bad hash of the files", filesA, "aa", "files' hash for plc-1"},
		{"an instance twice", `"plc-2"`, `"plc-1"`, "there twice"},
		{"instances out of order", `"name":"plc-1"`, `"name":"plc-3"`, "not in order"},
		{"a bad instance name", `"name":"plc-1"`, `"name":"../x"`, "instance's name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(good, tc.old) {
				t.Fatalf("%q isn't in %s", tc.old, good)
			}
			_, err := keys.Open(raw(a, strings.Replace(good, tc.old, tc.new, 1)))
			refusedFor(t, err, tc.want)
		})
	}
	i := strings.Index(good, `"instances":[`) + len(`"instances":[`)
	none := good[:i] + good[strings.Index(good, `],"moves"`):]
	_, err := keys.Open(raw(a, none))
	refusedFor(t, err, "names no instance")
	r := record(1, 1, "")
	r.Complete = false
	if _, _, err := a.Sign(r); err == nil {
		t.Error("a record that can't be obeyed was signed")
	}
}

func TestNewKeysRefuses(t *testing.T) {
	a := newKey(t, "plc-1", "")
	same := a.Public()
	same.Builder = "plc-2"
	for name, tc := range map[string]struct {
		keys []PublicKey
		want string
	}{
		"none":             {nil, "no builder's key"},
		"another system":   {[]PublicKey{a.Public(), newKey(t, "plc-2", "").Public()}, "is for system"},
		"the same key":     {[]PublicKey{a.Public(), same}, "given twice"},
		"two for one name": {[]PublicKey{a.Public(), newKey(t, "plc-1", a.System).Public()}, "two different keys"},
	} {
		if _, err := NewKeys(tc.keys...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestKeyFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "plc-1.key")
	a := newKey(t, "plc-1", "")
	if err := a.Write(p); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	got, err := ReadPrivate(p)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ReadPublic(p + ".pub")
	if err != nil || pub.ID() != a.ID() || pub.System != a.System || pub.Builder != "plc-1" {
		t.Fatalf("%+v %v", pub, err)
	}
	keys, _ := NewKeys(pub)
	if _, err := keys.Open(sign(t, got, record(1, 1, ""))); err != nil {
		t.Errorf("signed with the key that was read: %v", err)
	}
	if b, _ := os.ReadFile(p + ".pub"); bytes.Contains(b, []byte("private")) {
		t.Errorf("the public file speaks of a private key: %s", b)
	}
	os.Rename(p+".pub", p+".away")
	if err := a.Write(p); err == nil {
		t.Error("a key was written over another")
	}
	os.Rename(p+".away", p+".pub")
	os.Remove(p)
	if err := a.Write(p); err == nil {
		t.Error("a key was written beside another's .pub")
	}
	if _, err := os.Stat(p); err == nil {
		t.Error("and it left its private part")
	}

	seed := base64.StdEncoding.EncodeToString(a.seed())
	put := func(name string, mode os.FileMode, edit func(*keyFile)) string {
		f := a.file(kindPrivate)
		f.Private = seed
		if edit != nil {
			edit(&f)
		}
		b, _ := json.Marshal(f)
		q := filepath.Join(dir, name)
		if err := os.WriteFile(q, b, mode); err != nil {
			t.Fatal(err)
		}
		os.Chmod(q, mode)
		return q
	}
	whole := put("whole", 0o600, nil)
	if _, err := ReadPrivate(whole); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	os.Symlink(whole, link)
	long := filepath.Join(dir, "long")
	os.WriteFile(long, bytes.Repeat([]byte(" "), maxKeyFile+1), 0o600)
	other := newKey(t, "plc-1", a.System)
	for name, tc := range map[string]struct{ path, want string }{
		"others can read it":    {put("open", 0o640, nil), "mode 0600"},
		"a symlink":             {link, "symlink"},
		"a folder":              {dir, "regular file"},
		"the public one":        {put("pub", 0o600, func(f *keyFile) { f.Kind, f.Private = kindPublic, "" }), "this needs the private one"},
		"no key file":           {put("kind", 0o600, func(f *keyFile) { f.Kind = "x" }), "not a builder's key file"},
		"too long":              {long, "not a builder's key file"},
		"another key's private": {put("mix", 0o600, func(f *keyFile) { f.Private = base64.StdEncoding.EncodeToString(other.seed()) }), "don't belong together"},
		"another key's id":      {put("id", 0o600, func(f *keyFile) { f.KeyID = other.ID() }), "damaged"},
		"half a private":        {put("half", 0o600, func(f *keyFile) { f.Private = f.Private[:20] }), "not a whole key file"},
		"no system":             {put("sys", 0o600, func(f *keyFile) { f.System = "" }), "not a whole key file"},
	} {
		_, err := ReadPrivate(tc.path)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && strings.Contains(err.Error(), seed) {
			t.Errorf("%s: the error has the key", name)
		}
	}
	if _, err := ReadPublic(whole); err == nil || !strings.Contains(err.Error(), "is the private key") {
		t.Errorf("a private key as a public one: %v", err)
	}
	if _, err := NewKey("../x", ""); err == nil {
		t.Error("a bad name")
	}
	if _, err := NewKey("plc-1", "x"); err == nil {
		t.Error("a bad system id")
	}
}

func TestThePrivateKeyIsNeverPrinted(t *testing.T) {
	k := newKey(t, "plc-1", "")
	full := append(k.seed(), k.PublicKey.key...)
	type holder struct {
		K *PrivateKey
		V PrivateKey
		v PrivateKey
	}
	h := holder{k, *k, *k}
	var out strings.Builder
	for _, x := range []any{k, *k, h, &h, []*PrivateKey{k}, map[string]PrivateKey{"a": *k}} {
		for _, v := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%b"} {
			fmt.Fprintf(&out, v+"\n", x)
		}
		b, _ := json.Marshal(x)
		out.Write(b)
		slog.New(slog.NewJSONHandler(&out, nil)).Info("x", "k", x)
		slog.New(slog.NewTextHandler(&out, nil)).Info("x", "k", x)
	}
	got := out.String()
	if !strings.Contains(got, hidden) {
		t.Fatal("nothing was printed")
	}
	seed := full[:ed25519.SeedSize]
	dec := strings.Trim(fmt.Sprint(seed[:8]), "[]")
	for _, s := range []string{string(seed), hex.EncodeToString(seed), strings.ToUpper(hex.EncodeToString(seed)), base64.StdEncoding.EncodeToString(seed)[:40], dec, strings.ReplaceAll(dec, " ", ", ")} {
		if strings.Contains(got, s) {
			t.Errorf("the key is in what was printed")
		}
	}
}

func TestFilesHash(t *testing.T) {
	type f struct {
		p    string
		x    bool
		data string
	}
	sum := func(fs ...f) string {
		h := NewFiles(len(fs))
		for _, x := range fs {
			if err := h.Add(x.p, x.x, []byte(x.data)); err != nil {
				t.Fatal(err)
			}
		}
		s, err := h.Sum()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// Fixed: an instance of another version must find the same.
	if got, want := sum(f{"a", false, "1"}, f{"b/c", true, ""}), knownSum; got != want {
		t.Errorf("the hash's form has changed: %s", got)
	}
	seen := map[string]int{}
	for i, s := range []string{
		sum(), sum(f{"a", false, "1"}), sum(f{"a", true, "1"}), sum(f{"a", false, "2"}), sum(f{"b", false, "1"}),
		sum(f{"a", false, ""}, f{"b", false, "1"}), sum(f{"a", false, "1"}, f{"b", false, ""}), sum(f{"ab", false, "1"}), sum(f{"a", false, "b1"}),
	} {
		if j, ok := seen[s]; ok {
			t.Errorf("%d and %d have one hash", i, j)
		}
		seen[s] = i
	}
	for name, bad := range map[string]func(*Files) error{
		"twice":        func(h *Files) error { h.Add("a", false, nil); return h.Add("a", false, nil) },
		"out of order": func(h *Files) error { h.Add("b", false, nil); return h.Add("a", false, nil) },
		"too many":     func(h *Files) error { h.Add("a", false, nil); h.Add("b", false, nil); return h.Add("c", false, nil) },
		"too few":      func(h *Files) error { h.Add("a", false, nil); return nil },
		"no name":      func(h *Files) error { return h.Add("", false, nil) },
	} {
		h := NewFiles(2)
		err := bad(h)
		if name != "too few" && err == nil {
			t.Errorf("%s: taken", name)
		}
		if _, err := h.Sum(); err == nil {
			t.Errorf("%s: it has a hash", name)
		}
	}

	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "b"), 0o755)
	os.WriteFile(filepath.Join(dir, "a"), []byte("1"), 0o644)
	os.WriteFile(filepath.Join(dir, "b", "c"), nil, 0o755)
	if got, err := SumDir(dir); err != nil || got != knownSum {
		t.Errorf("the folder's: %s %v", got, err)
	}
	// By path, not by folder: "b.x" comes before "b/c".
	os.WriteFile(filepath.Join(dir, "b.x"), nil, 0o644)
	if got, err := SumDir(dir); err != nil || got != sum(f{"a", false, "1"}, f{"b.x", false, ""}, f{"b/c", true, ""}) {
		t.Errorf("the folder's: %s %v", got, err)
	}
	os.Symlink("a", filepath.Join(dir, "l"))
	if _, err := SumDir(dir); err == nil {
		t.Error("a folder with a symlink has a hash")
	}
}

const knownSum = "75ca44b35e7bb17f2d0b5f856664009715df7d8108adefd570b103b3eab821b7"

func TestMayRun(t *testing.T) {
	dir := t.TempDir()
	put := func(data string) string {
		if err := os.WriteFile(filepath.Join(dir, "a"), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
		s, err := SumDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	good := put("1")
	r := Record{Instances: []Instance{{"plc-1", commitA, good}}}
	if err := r.MayRun("plc-1", commitA, good); err != nil {
		t.Error(err)
	}
	refusedFor(t, r.MayRun("plc-1", commitA, put("2")), "aren't the ones that were signed")
	refusedFor(t, r.MayRun("plc-1", strings.Repeat("2", 40), good), "not 2222")
	refusedFor(t, r.MayRun("plc-2", commitA, good), "doesn't name plc-2")
}
