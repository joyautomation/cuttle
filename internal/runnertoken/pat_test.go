package runnertoken

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// addPAT issues a personal access token and returns its entry and string.
func addPAT(t *testing.T, state, name string, days int, now time.Time) (Token, string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "pat")
	e, err := AddPAT(state, name, "", days, out, now)
	if err != nil {
		t.Fatal(err)
	}
	return e, readToken(t, out)
}

// The three kinds live apart: each registry takes its own kind's token and
// refuses the other two, and the same 32 bytes behind its own prefix.
func TestThreeKindsApart(t *testing.T) {
	state, dir := t.TempDir(), t.TempDir()
	now := time.Now()
	if _, err := Add(state, Spec{Name: "x", Auth: runnerapi.AuthAPIKey}, filepath.Join(dir, "rt"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := AddService(state, "x", filepath.Join(dir, "svc"), now); err != nil {
		t.Fatal(err)
	}
	entry, pat := addPAT(t, state, "x", 90, now)
	toks := map[string]string{runnerapi.TokenPrefix: readToken(t, filepath.Join(dir, "rt")),
		ServiceTokenPrefix: readToken(t, filepath.Join(dir, "svc")), PATPrefix: pat}
	regs := map[string]*Registry{runnerapi.TokenPrefix: OpenRegistry(state),
		ServiceTokenPrefix: OpenServiceRegistry(state), PATPrefix: OpenPATRegistry(state)}
	for rp, reg := range regs {
		for tp, tok := range toks {
			if _, err := reg.Lookup(tok); (err == nil) != (rp == tp) {
				t.Errorf("the %s registry and a %s token: %v", rp, tp, err)
			}
			if rp != tp {
				if _, err := reg.Lookup(rp + strings.TrimPrefix(tok, tp)); err == nil {
					t.Errorf("a %s token's body under %s accepted", tp, rp)
				}
			}
		}
	}
	if len(pat) != len(PATPrefix)+43 || !strings.HasPrefix(entry.ID, "pt-") || entry.Owner != Owner || entry.ExpiresAt == nil {
		t.Errorf("entry %+v, token of %d characters", entry, len(pat))
	}
	raw, err := os.ReadFile(filepath.Join(state, PATFileName))
	if err != nil || strings.Contains(string(raw), pat) || !strings.Contains(string(raw), Hash(pat)) {
		t.Errorf("pats.json holds the token, or not its hash (%v)", err)
	}
	if fi, _ := os.Stat(filepath.Join(state, PATFileName)); fi.Mode().Perm() != 0o600 {
		t.Errorf("pats.json mode %v", fi.Mode())
	}
	for _, f := range []string{FileName, ServiceFileName} {
		if raw, _ := os.ReadFile(filepath.Join(state, f)); strings.Contains(string(raw), "expires_at") {
			t.Errorf("%s has an expiry: an older cuttle refuses the whole file", f)
		}
	}
	if _, err := regs[PATPrefix].AddMemory("x", PATPrefix+"abc", "", now); err == nil {
		t.Error("an in-memory personal access token")
	}
	if err := RevokePAT(state, "x", now); err != nil {
		t.Fatal(err)
	}
	if _, err := regs[PATPrefix].Lookup(pat); err == nil {
		t.Error("a revoked personal access token accepted")
	}
	if _, err := regs[runnerapi.TokenPrefix].Lookup(toks[runnerapi.TokenPrefix]); err != nil {
		t.Errorf("revoking x's personal token revoked the runner x: %v", err)
	}
	if err := RevokePAT(state, "x", now); err == nil {
		t.Error("revoked twice")
	}
}

// A token expires while its file doesn't change, at the second it says.
func TestPATExpires(t *testing.T) {
	state := t.TempDir()
	e, tok := addPAT(t, state, "laptop", 1, t0)
	if want := t0.AddDate(0, 0, 1); !e.ExpiresAt.Equal(want) {
		t.Fatalf("expires %v, want %v", e.ExpiresAt, want)
	}
	reg := OpenPATRegistry(state)
	now := t0
	reg.now = func() time.Time { return now }
	for _, c := range []struct {
		after time.Duration
		ok    bool
	}{{0, true}, {24*time.Hour - time.Second, true}, {24 * time.Hour, false}, {25 * time.Hour, false}} {
		now = t0.Add(c.after)
		if _, err := reg.Lookup(tok); (err == nil) != c.ok {
			t.Errorf("after %v: %v", c.after, err)
		}
		if reg.Live(e.ID) != c.ok {
			t.Errorf("after %v: live %v", c.after, !c.ok)
		}
	}
}

// A token whose owner is no user any more is refused, and only that one.
func TestPATOwnerGone(t *testing.T) {
	old := knownUser
	t.Cleanup(func() { knownUser = old })
	knownUser = func(n string) bool { return n == Owner || n == "bob" }
	state, dir := t.TempDir(), t.TempDir()
	if _, err := AddPAT(state, "bobs", "bob", 30, filepath.Join(dir, "b"), time.Now()); err != nil {
		t.Fatal(err)
	}
	_, mine := addPAT(t, state, "mine", 30, time.Now())
	reg, bobs := OpenPATRegistry(state), readToken(t, filepath.Join(dir, "b"))
	if got, err := reg.Lookup(bobs); err != nil || got.Owner != "bob" {
		t.Fatalf("bob, known: %+v %v", got, err)
	}
	knownUser = old
	if _, err := reg.Lookup(bobs); err == nil {
		t.Error("a token of nobody accepted")
	}
	if _, err := reg.Lookup(mine); err != nil {
		t.Errorf("the other token: %v", err)
	}
}

func TestAddPATRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		name, owner string
		days        int
		ok          bool
	}{
		"good":          {"laptop", "admin", 365, true},
		"no expiry":     {"laptop", "", 0, false},
		"negative days": {"laptop", "", -1, false},
		"over a year":   {"laptop", "", 366, false},
		"unknown owner": {"laptop", "mallory", 90, false},
		"bad owner":     {"laptop", "Admin Two", 90, false},
		"bad name":      {"my laptop", "", 90, false},
		"trailer name":  {"a\nCuttle-By: x", "", 90, false},
		"no name":       {"", "", 90, false},
	} {
		state, out := t.TempDir(), filepath.Join(t.TempDir(), "pat")
		_, err := AddPAT(state, c.name, c.owner, c.days, out, time.Now())
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
		if _, serr := os.Stat(out); (serr == nil) != c.ok {
			t.Errorf("%s: --out left there, or missing: %v", name, serr)
		}
	}
}

// A hand-edited pats.json with one bad entry fails closed, whole.
func TestPATFileRefusesBadEntries(t *testing.T) {
	good := map[string]any{"id": "pt-0011223344556677", "name": "laptop", "owner": "admin", "auth": "",
		"sha256": Hash("x"), "created_at": "2026-12-14T00:00:00Z", "expires_at": "2027-03-14T00:00:00Z"}
	for name, c := range map[string]struct {
		key string
		val any
		ok  bool
	}{
		"good":             {"name", "laptop", true},
		"no expiry":        {"expires_at", nil, false},
		"over a year":      {"expires_at", "2036-12-14T00:00:00Z", false},
		"ends at its make": {"expires_at", "2026-12-14T00:00:00Z", false},
		"no owner":         {"owner", "", false},
		"a login mode":     {"auth", "api-key", false},
		"a scope":          {"scope", "pool", false},
		"labels":           {"labels", []string{"in-plant"}, false},
		"a runner's id":    {"id", "rt-0011223344556677", false},
		"an unknown field": {"admin", true, false},
	} {
		e := map[string]any{}
		for k, v := range good {
			e[k] = v
		}
		e[c.key] = c.val
		b, _ := json.Marshal(map[string]any{"tokens": []any{e}})
		state := t.TempDir()
		if err := os.WriteFile(filepath.Join(state, PATFileName), b, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ListPATs(state); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
		if err := OpenPATRegistry(state).Check(); (err == nil) != c.ok {
			t.Errorf("%s: the registry: %v", name, err)
		}
		// The same entry in the other files is no token of theirs.
		for _, f := range []string{FileName, ServiceFileName} {
			os.WriteFile(filepath.Join(state, f), b, 0o600)
		}
		if _, err := List(state); err == nil {
			t.Errorf("%s: read as a runner token", name)
		}
		if _, err := ListServices(state); err == nil {
			t.Errorf("%s: read as a service token", name)
		}
	}
}

// An expiry on a runner or service entry fails its file: it would read as a
// limit that nothing there promises.
func TestExpiryIsAPATsOnly(t *testing.T) {
	for file, body := range map[string]string{
		FileName:        `"id":"rt-0011223344556677","name":"a","owner":"admin","auth":"api-key"`,
		ServiceFileName: `"id":"st-0011223344556677","name":"a","owner":"","auth":""`,
	} {
		for exp, ok := range map[string]bool{"": true, `,"expires_at":"2027-01-01T00:00:00Z"`: false} {
			state := t.TempDir()
			b := `{"tokens":[{` + body + `,"sha256":"` + Hash("x") + `","created_at":"2026-12-14T00:00:00Z"` + exp + `}]}`
			os.WriteFile(filepath.Join(state, file), []byte(b), 0o600)
			_, err := List(state)
			if file == ServiceFileName {
				_, err = ListServices(state)
			}
			if (err == nil) != ok {
				t.Errorf("%s with %q: %v", file, exp, err)
			}
		}
	}
}
