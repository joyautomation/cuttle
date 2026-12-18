package runnertoken

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

func TestLabels(t *testing.T) {
	state := t.TempDir()
	p := filepath.Join(state, FileName)
	add := func(name string, labels ...string) (string, error) {
		out := filepath.Join(t.TempDir(), "tok")
		_, err := Add(state, Spec{Name: name, Auth: runnerapi.AuthAPIKey, Labels: labels}, out, t0)
		b, rerr := os.ReadFile(out)
		if err != nil && rerr == nil {
			t.Errorf("%s: --out left behind", name)
		}
		return strings.TrimSpace(string(b)), err
	}
	tok, err := add("box", "strong-model", "in-plant", "strong-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := add("plain"); err != nil {
		t.Fatal(err)
	}
	reg := OpenRegistry(state)
	has := func(want ...string) {
		t.Helper()
		got, err := reg.Lookup(tok)
		if err != nil || !slices.Equal(got.Caller().Labels, want) {
			t.Errorf("lookup: %v %v, want %v", got.Labels, err, want)
		}
		for _, c := range reg.Callers() {
			if c.Name == "box" && !slices.Equal(c.Labels, want) || c.Name == "plain" && c.Labels != nil {
				t.Errorf("callers: %+v, want %v", c, want)
			}
		}
	}
	has("in-plant", "strong-model")

	// A change replaces them all, on the same token.
	if err := SetLabels(state, "box", []string{"vendor-ide"}); err != nil {
		t.Fatal(err)
	}
	has("vendor-ide")

	many := make([]string, runnerapi.MaxRunnerLabels+1)
	for i := range many {
		many[i] = "l" + strings.Repeat("x", i)
	}
	for _, bad := range [][]string{{""}, {"Strong"}, {"a b"}, {"-a"}, {"a,b"}, {strings.Repeat("a", 64)}, many} {
		if err := SetLabels(state, "box", bad); err == nil {
			t.Errorf("labels %q set", bad)
		}
		if _, err := add("bad", bad...); err == nil {
			t.Errorf("a token with labels %q issued", bad)
		}
	}
	if err := SetLabels(state, "box", many[1:]); err != nil {
		t.Errorf("%d labels: %v", runnerapi.MaxRunnerLabels, err)
	}
	if err := SetLabels(state, "nobody", []string{"a"}); err == nil {
		t.Error("a label on no token")
	}

	// Cleared, the file holds no trace of labels: a cuttle from before
	// them, which refuses the whole file for an unknown key, reads it.
	if err := SetLabels(state, "box", nil); err != nil {
		t.Fatal(err)
	}
	has()
	if raw, _ := os.ReadFile(p); strings.Contains(string(raw), "labels") {
		t.Errorf("cleared, but runners.json still says labels:\n%s", raw)
	}

	// A revoked token isn't labelled, nor listed as live.
	if err := Revoke(state, "box", t0); err != nil {
		t.Fatal(err)
	}
	if err := SetLabels(state, "box", []string{"a"}); err == nil {
		t.Error("a revoked token labelled")
	}
	reg.Check()
	if cs := reg.Callers(); len(cs) != 1 || cs[0].Name != "plain" {
		t.Errorf("live callers %+v", cs)
	}

	// A hand-edited bad label fails the whole file closed; the in-memory
	// token stays.
	if _, err := reg.AddMemory("dev", "cuttle_rt_x", runnerapi.AuthAPIKey, t0); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(p)
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	f.Tokens[1].Labels = []string{"Bad Label"}
	b, _ := json.Marshal(f)
	os.WriteFile(p, b, 0o600)
	if reg.Check() == nil {
		t.Error("a bad label in runners.json loaded")
	}
	if cs := reg.Callers(); len(cs) != 1 || cs[0].Name != "dev" {
		t.Errorf("callers of a broken file: %+v", cs)
	}
}

// A service token has no labels: an entry with one fails services.json.
func TestServiceTokenHasNoLabels(t *testing.T) {
	state := t.TempDir()
	if _, err := AddService(state, "reef", filepath.Join(t.TempDir(), "s"), t0); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(state, ServiceFileName)
	raw, _ := os.ReadFile(p)
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	f.Tokens[0].Labels = []string{"a"}
	b, _ := json.Marshal(f)
	os.WriteFile(p, b, 0o600)
	if _, err := ListServices(state); err == nil {
		t.Error("a service token with a label loaded")
	}
}
