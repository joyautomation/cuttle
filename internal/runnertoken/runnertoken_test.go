package runnertoken

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

var t0 = time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)

func readToken(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestAddLookupRevoke(t *testing.T) {
	state := t.TempDir()
	out := filepath.Join(t.TempDir(), "tok")
	tk, err := Add(state, Spec{Name: "dev-box", Auth: runnerapi.AuthAPIKey}, out, t0)
	if err != nil {
		t.Fatal(err)
	}
	tok := readToken(t, out)
	if !runnerapi.ValidToken(tok) {
		t.Fatalf("token shape %q", tok)
	}
	if fi, _ := os.Stat(out); fi.Mode().Perm() != 0o600 {
		t.Errorf("--out mode %v", fi.Mode())
	}
	raw, _ := os.ReadFile(filepath.Join(state, FileName))
	if strings.Contains(string(raw), tok) || !strings.Contains(string(raw), Hash(tok)) {
		t.Error("runners.json holds the token, or not its hash")
	}
	if fi, _ := os.Stat(filepath.Join(state, FileName)); fi.Mode().Perm() != 0o600 {
		t.Errorf("runners.json mode %v", fi.Mode())
	}
	// --out is O_EXCL: never overwritten.
	if _, err := Add(state, Spec{Name: "other", Auth: runnerapi.AuthAPIKey}, out, t0); err == nil {
		t.Error("Add overwrote --out")
	}
	// Names are unique among unrevoked tokens, and follow the unit pattern.
	if _, err := Add(state, Spec{Name: "dev-box", Auth: runnerapi.AuthAPIKey}, filepath.Join(t.TempDir(), "t2"), t0); err == nil {
		t.Error("a second dev-box")
	}
	for _, bad := range []string{"", "Dev", "-x", "a_b", strings.Repeat("a", 64)} {
		if _, err := Add(state, Spec{Name: bad, Auth: runnerapi.AuthAPIKey}, filepath.Join(t.TempDir(), "t"), t0); err == nil {
			t.Errorf("name %q accepted", bad)
		}
	}
	if _, err := Add(state, Spec{Name: "x", Auth: "fake"}, filepath.Join(t.TempDir(), "t"), t0); err == nil {
		t.Error("auth fake accepted")
	}

	reg := OpenRegistry(state)
	got, err := reg.Lookup(tok)
	if err != nil || got.ID != tk.ID || got.Name != "dev-box" || got.Auth != runnerapi.AuthAPIKey || got.Owner != Owner {
		t.Fatalf("lookup %+v %v", got, err)
	}
	if _, err := reg.Lookup(tok + "x"); !errors.Is(err, ErrUnknown) {
		t.Errorf("a wrong bearer: %v", err)
	}
	if !reg.Live(tk.ID) {
		t.Error("not live")
	}

	// Revocation takes effect at the next call.
	if err := Revoke(state, "dev-box", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Lookup(tok); !errors.Is(err, ErrUnknown) {
		t.Errorf("a revoked token: %v", err)
	}
	if reg.Live(tk.ID) {
		t.Error("revoked but live")
	}
	if err := Revoke(state, "dev-box", t0); err == nil {
		t.Error("revoked twice")
	}
	// The name is free again, under a new id; the revoked entry stays.
	tk2, err := Add(state, Spec{Name: "dev-box", Auth: runnerapi.AuthSubscription}, filepath.Join(t.TempDir(), "t3"), t0)
	if err != nil || tk2.ID == tk.ID {
		t.Fatalf("re-add: %+v %v", tk2, err)
	}
	all, _ := List(state)
	if len(all) != 2 || !all[0].Revoked() || all[1].Revoked() {
		t.Errorf("list %+v", all)
	}
}

// A file that isn't ours, 0600 and regular, or doesn't parse, fails
// closed: every lookup is refused. Fixing it is seen at the next call.
func TestRegistryFailsClosed(t *testing.T) {
	state := t.TempDir()
	out := filepath.Join(t.TempDir(), "tok")
	if _, err := Add(state, Spec{Name: "a", Auth: runnerapi.AuthAPIKey}, out, t0); err != nil {
		t.Fatal(err)
	}
	tok := readToken(t, out)
	reg := OpenRegistry(state)
	var logged []string
	reg.Logf = func(f string, a ...any) { logged = append(logged, f) }
	dev, _ := reg.AddMemory("dev", "cuttle_rt_"+strings.Repeat("d", 43), runnerapi.AuthAPIKey, t0)
	p := filepath.Join(state, FileName)

	os.Chmod(p, 0o644)
	if _, err := reg.Lookup(tok); !errors.Is(err, ErrNotOurs) {
		t.Errorf("mode 0644: %v", err)
	}
	// The in-memory dev token is kept apart, and survives a bad file.
	if got, err := reg.Lookup("cuttle_rt_" + strings.Repeat("d", 43)); err != nil || got.ID != dev.ID || !reg.Live(dev.ID) {
		t.Errorf("dev token: %v", err)
	}
	os.Chmod(p, 0o600)
	if _, err := reg.Lookup(tok); err != nil {
		t.Errorf("fixed: %v", err)
	}
	// Another user's file: as if this process ran as
	// another uid.
	getuid = func() int { return os.Getuid() + 1 }
	_, err := OpenRegistry(state).Lookup(tok)
	getuid = os.Getuid
	if !errors.Is(err, ErrNotOurs) {
		t.Errorf("another owner: %v", err)
	}
	if _, err := reg.Lookup(tok); err != nil {
		t.Errorf("owner again: %v", err)
	}

	b, _ := os.ReadFile(p)
	os.WriteFile(p, []byte("{not json"), 0o600)
	if _, err := reg.Lookup(tok); err == nil || reg.Live("x") {
		t.Error("a broken file was read")
	}
	os.WriteFile(p, b, 0o600)
	if _, err := reg.Lookup(tok); err != nil {
		t.Errorf("restored: %v", err)
	}

	os.Remove(p)
	os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), p)
	if _, err := reg.Lookup(tok); err == nil {
		t.Error("a symlink was followed")
	}
	if len(logged) == 0 {
		t.Error("nothing logged")
	}
}

// A missing file is no tokens, not an error.
func TestRegistryNoFile(t *testing.T) {
	reg := OpenRegistry(t.TempDir())
	if _, err := reg.Lookup("cuttle_rt_x"); !errors.Is(err, ErrUnknown) {
		t.Errorf("%v", err)
	}
}

// A service token lives in services.json, with its own prefix: it is
// never a runner token, nor a runner token a service token, even under
// the same name.
func TestServiceTokensApart(t *testing.T) {
	state := t.TempDir()
	sout, rout := filepath.Join(t.TempDir(), "svc"), filepath.Join(t.TempDir(), "rt")
	st, err := AddService(state, "reef", sout, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Add(state, Spec{Name: "reef", Auth: runnerapi.AuthAPIKey}, rout, t0); err != nil {
		t.Fatal(err)
	}
	stok, rtok := readToken(t, sout), readToken(t, rout)
	if !strings.HasPrefix(stok, ServiceTokenPrefix) || runnerapi.ValidToken(stok) {
		t.Fatalf("service token shape %q", stok)
	}
	if !strings.HasPrefix(st.ID, "st-") || st.Owner != "" || st.Auth != "" {
		t.Errorf("service entry %+v", st)
	}
	if fi, _ := os.Stat(sout); fi.Mode().Perm() != 0o600 {
		t.Errorf("--out mode %v", fi.Mode())
	}
	raw, _ := os.ReadFile(filepath.Join(state, ServiceFileName))
	if strings.Contains(string(raw), stok) || !strings.Contains(string(raw), Hash(stok)) {
		t.Error("services.json holds the token, or not its hash")
	}
	if fi, _ := os.Stat(filepath.Join(state, ServiceFileName)); fi.Mode().Perm() != 0o600 {
		t.Errorf("services.json mode %v", fi.Mode())
	}
	if raw, _ := os.ReadFile(filepath.Join(state, FileName)); strings.Contains(string(raw), Hash(stok)) {
		t.Error("runners.json holds the service token's hash")
	}
	svc, run := OpenServiceRegistry(state), OpenRegistry(state)
	if got, err := svc.Lookup(stok); err != nil || got.ID != st.ID {
		t.Errorf("service lookup: %+v %v", got, err)
	}
	if _, err := svc.Lookup(rtok); err == nil {
		t.Error("a runner token is a service token")
	}
	if _, err := run.Lookup(stok); err == nil {
		t.Error("a service token is a runner token")
	}
	// The same 32 bytes behind the other prefix are refused too.
	if _, err := svc.Lookup(ServiceTokenPrefix + strings.TrimPrefix(rtok, runnerapi.TokenPrefix)); err == nil {
		t.Error("a runner token's body under the service prefix accepted")
	}
	if _, err := svc.AddMemory("x", ServiceTokenPrefix+"abc", "", t0); err == nil {
		t.Error("an in-memory service token")
	}
	if l, err := ListServices(state); err != nil || len(l) != 1 {
		t.Errorf("ListServices: %v %v", l, err)
	}
	if _, err := AddService(state, "reef", filepath.Join(t.TempDir(), "t2"), t0); err == nil {
		t.Error("a second reef")
	}
	if err := RevokeService(state, "reef", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Lookup(stok); err == nil {
		t.Error("a revoked service token accepted")
	}
	if _, err := run.Lookup(rtok); err != nil {
		t.Errorf("revoking the service revoked the runner: %v", err)
	}
	if err := RevokeService(state, "reef", t0); err == nil {
		t.Error("revoked twice")
	}
}

// A runner entry pasted into services.json (an owner, a login mode, an
// rt- id) fails the file closed.
func TestServiceFileRefusesRunnerEntries(t *testing.T) {
	state := t.TempDir()
	if _, err := Add(state, Spec{Name: "box", Auth: runnerapi.AuthAPIKey}, filepath.Join(t.TempDir(), "rt"), t0); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(state, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, ServiceFileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListServices(state); err == nil {
		t.Error("runners.json's entries read as services.json")
	}
	if err := OpenServiceRegistry(state).Check(); err == nil {
		t.Error("the service registry took runner entries")
	}
}

// A service entry with a login mode or an owner fails the file closed,
// even under a service id.
func TestServiceFileRefusesRunnerShapedEntry(t *testing.T) {
	for _, extra := range []string{`"auth": "api-key", "owner": ""`, `"auth": "", "owner": "admin"`} {
		state := t.TempDir()
		body := `{"tokens": [{"id": "st-0011223344556677", "name": "reef", ` + extra + `, "sha256": "` + Hash("x") + `", "created_at": "2026-12-14T00:00:00Z"}]}`
		if err := os.WriteFile(filepath.Join(state, ServiceFileName), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ListServices(state); err == nil {
			t.Errorf("%s: read", extra)
		}
	}
	// The same entry without them is good.
	state := t.TempDir()
	body := `{"tokens": [{"id": "st-0011223344556677", "name": "reef", "auth": "", "owner": "", "sha256": "` + Hash("x") + `", "created_at": "2026-12-14T00:00:00Z"}]}`
	os.WriteFile(filepath.Join(state, ServiceFileName), []byte(body), 0o600)
	if l, err := ListServices(state); err != nil || len(l) != 1 {
		t.Errorf("good entry: %v %v", l, err)
	}
}

// TestScopeAndOwner: a pool token on a
// subscription is refused at add, with no file left, and a runners.json
// holding one fails closed; a token from before scopes reads as its mode
// had it; the owner must be a user Cuttle knows.
func TestScopeAndOwner(t *testing.T) {
	state := t.TempDir()
	out := filepath.Join(t.TempDir(), "sub-pool")
	if _, err := Add(state, Spec{Name: "desk", Auth: runnerapi.AuthSubscription, Scope: runnerapi.ScopePool}, out, t0); err == nil {
		t.Fatal("a pool token on a subscription was issued")
	}
	if _, err := os.Lstat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("--out left behind: %v", err)
	}
	if ts, _ := List(state); len(ts) != 0 {
		t.Errorf("runners.json holds %+v", ts)
	}
	if _, err := Add(state, Spec{Name: "desk", Auth: runnerapi.AuthAPIKey, Scope: "team"}, filepath.Join(t.TempDir(), "t"), t0); err == nil || !strings.Contains(err.Error(), "--scope must be") {
		t.Errorf("scope team: %v", err)
	}
	// The defaults: what each mode took before scopes.
	for _, c := range []struct {
		name string
		s    Spec
		want runnerapi.Scope
	}{
		{"a", Spec{Auth: runnerapi.AuthAPIKey}, runnerapi.ScopePool},
		{"b", Spec{Auth: runnerapi.AuthSubscription}, runnerapi.ScopePersonal},
		{"c", Spec{Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePersonal}, runnerapi.ScopePersonal},
		{"d", Spec{Auth: runnerapi.AuthSubscription, Scope: runnerapi.ScopePersonal}, runnerapi.ScopePersonal},
	} {
		c.s.Name = c.name
		tk, err := Add(state, c.s, filepath.Join(t.TempDir(), "t"), t0)
		if err != nil || tk.Scope != c.want || tk.Owner != Owner {
			t.Errorf("%s: %+v %v, want scope %s", c.name, tk, err, c.want)
		}
	}
	// The owner: an existing user only.
	for _, bad := range []string{"bob", "Admin", "service:reef", "-"} {
		if _, err := Add(state, Spec{Name: "e", Auth: runnerapi.AuthAPIKey, Owner: bad}, filepath.Join(t.TempDir(), "t"), t0); err == nil {
			t.Errorf("owner %q accepted", bad)
		}
	}
	old := knownUser
	knownUser = func(n string) bool { return n == Owner || n == "bob" }
	tk, err := Add(state, Spec{Name: "bobs-desk", Auth: runnerapi.AuthSubscription, Owner: "bob"}, filepath.Join(t.TempDir(), "t"), t0)
	knownUser = old
	if err != nil || tk.Owner != "bob" {
		t.Errorf("bob's token: %+v %v", tk, err)
	}

	// A legacy entry (no scope) loads, and a pool subscription entry
	// fails the whole file closed.
	p := filepath.Join(state, FileName)
	raw, _ := os.ReadFile(p)
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	f.Tokens[0].Scope = ""
	write := func(f file) {
		b, _ := json.Marshal(f)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(f)
	ts, err := List(state)
	if err != nil || ts[0].Scope != "" || runnerapi.ScopeOf(ts[0].Scope, ts[0].Auth) != runnerapi.ScopePool {
		t.Errorf("legacy entry: %+v %v", ts, err)
	}
	reg := OpenRegistry(state)
	if reg.Check() != nil {
		t.Fatal("a good file refused")
	}
	for _, bad := range []func(*Token){
		func(t *Token) { t.Auth, t.Scope = runnerapi.AuthSubscription, runnerapi.ScopePool },
		func(t *Token) { t.Scope = "team" },
		func(t *Token) { t.Owner = "" },
	} {
		g := file{Tokens: append([]Token(nil), f.Tokens...)}
		bad(&g.Tokens[1])
		write(g)
		if _, err := List(state); err == nil {
			t.Errorf("a bad entry %+v loaded", g.Tokens[1])
		}
		if reg.Check() == nil {
			t.Errorf("the registry took a bad entry %+v", g.Tokens[1])
		}
	}
}

// A service token has no scope: an entry with one fails services.json.
func TestServiceTokenHasNoScope(t *testing.T) {
	state := t.TempDir()
	if _, err := AddService(state, "reef", filepath.Join(t.TempDir(), "s"), t0); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(state, ServiceFileName)
	raw, _ := os.ReadFile(p)
	var f file
	if err := json.Unmarshal(raw, &f); err != nil || len(f.Tokens) != 1 || f.Tokens[0].Scope != "" {
		t.Fatalf("services.json: %s %v", raw, err)
	}
	f.Tokens[0].Scope = runnerapi.ScopePool
	b, _ := json.Marshal(f)
	os.WriteFile(p, b, 0o600)
	if _, err := ListServices(state); err == nil {
		t.Error("a service token with a scope loaded")
	}
}

// The right to requests is an instance token's alone, and one without it is written as before it.
func TestTheRightToRequests(t *testing.T) {
	state, dir := t.TempDir(), t.TempDir()
	if _, err := AddInstance(state, "plc-2", false, filepath.Join(dir, "a"), t0); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(state, InstanceFileName)
	if raw, _ := os.ReadFile(p); strings.Contains(string(raw), "requests") {
		t.Errorf("an older cuttle refuses this file: %s", raw)
	}
	if _, err := AddInstance(state, "plc-3", true, filepath.Join(dir, "b"), t0); err != nil {
		t.Fatal(err)
	}
	reg := OpenInstanceRegistry(state)
	for f, want := range map[string]bool{"a": false, "b": true} {
		tok, _ := os.ReadFile(filepath.Join(dir, f))
		if got, err := reg.Lookup(strings.TrimSpace(string(tok))); err != nil || got.Requests != want {
			t.Errorf("%s: %+v %v", f, got, err)
		}
	}
	if _, err := Add(state, Spec{Name: "box", Auth: runnerapi.AuthAPIKey}, filepath.Join(dir, "r"), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := AddService(state, "reef", filepath.Join(dir, "s"), t0); err != nil {
		t.Fatal(err)
	}
	if _, err := AddPAT(state, "laptop", "", 30, filepath.Join(dir, "p"), t0); err != nil {
		t.Fatal(err)
	}
	for name, list := range map[string]func(string) ([]Token, error){FileName: List, ServiceFileName: ListServices, PATFileName: ListPATs} {
		p := filepath.Join(state, name)
		raw, _ := os.ReadFile(p)
		var f file
		if err := json.Unmarshal(raw, &f); err != nil || len(f.Tokens) != 1 {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := list(state); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		f.Tokens[0].Requests = true
		b, _ := json.Marshal(f)
		os.WriteFile(p, b, 0o600)
		if _, err := list(state); err == nil {
			t.Errorf("%s takes an entry with the right", name)
		}
	}
}
