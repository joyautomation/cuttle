package contextb

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/unitread"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tree(t *testing.T) string {
	root := t.TempDir()
	write(t, root, "system.yaml", "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: lift, on: dev-1 }\n  - { unit: well, on: dev-1 }\n")
	write(t, root, "units/lift/nautilus.yaml", `name: lift
tag-files: [tags/station.yaml]
requirements: requirements.yaml
tasks:
  - program: sequence.sfc
  - program: permissives.ld
tags:
  - { name: InflowGpm, role: setpoint, init: 1 }
  - { name: Level, role: state, unit: "%" }
`)
	write(t, root, "units/lift/tags/station.yaml", "- { name: LeadOnLevel, role: setpoint, init: 60.0 }\n- { name: Level, role: state }\n")
	write(t, root, "units/lift/requirements.yaml", `requirements:
  - { id: R1, title: Sequencing }
  - { id: R1.1, title: Lead pump, text: "an interlock on LeadOnLevel", tags: [LeadOnLevel] }
  - { id: R7, title: Overflow trip }
`)
	write(t, root, "units/lift/lift_test.yaml", "tests:\n  - name: R1.1 lead starts\n    given: { Level: 65 }\n    steps:\n      - expect: { LeadOnLevel: 60 }\n")
	write(t, root, "units/lift/lift.mimic.json", "{}")
	write(t, root, "units/lift/hmi/src/routes/diagnostics/+page.svelte", "")
	write(t, root, "units/well/nautilus.yaml", "name: well\nauth:\n  users: x\ntags:\n  - { name: Level, role: state }\n")
	return root
}

func TestContextHasTheChecklist(t *testing.T) {
	root, dir := tree(t), t.TempDir()
	r := store.Request{ID: "r-20261212-0001", Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/", Element: "pump1"}}
	b := &Builder{Live: func(_ context.Context, u string) (Live, error) {
		return Live{State: unitread.State{Tags: map[string]any{"LeadOnLevel": 60.0, "Level": 41.5}}, QualityKnown: true}, nil
	}}
	if err := b.Build(context.Background(), r, root, dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "context.md"))
	s := string(got)
	for _, want := range []string{
		"unit: `lift`", "element: `pump1`", "instance `dev-1` runs: `lift`, `well`",
		"authentication: off", "authentication: on", "`sequence.sfc`, `permissives.ld`", "`diagnostics`", "`lift.mimic.json`",
		"| `LeadOnLevel` | `setpoint` | yes |", "| `Level` | `state` | no | `%` | `well` |",
		"Next free top-level requirement ID: R8",
		"R1.1` (`lift`): `Lead pump`", "`R7` (`lift`): `Overflow trip`",
		"`R1.1 lead starts`: `LeadOnLevel`, `Level`",
		"`LeadOnLevel` = `60`", "`Level` = `41.5`",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}

func TestNoUnitNamedAndLiveFailure(t *testing.T) {
	root, dir := tree(t), t.TempDir()
	if err := (&Builder{}).Build(context.Background(), store.Request{ID: "r-20261212-0002"}, root, dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "context.md"))
	if !strings.Contains(string(got), "`Level`: `lift`, `well`") {
		t.Fatalf("no cross-unit tag list:\n%s", got)
	}
	dir2 := t.TempDir()
	b := &Builder{Live: func(context.Context, string) (Live, error) { return Live{}, errors.New("down") }}
	if err := b.Build(context.Background(), store.Request{ID: "r-20261212-0003", Where: store.Where{Unit: "lift"}}, root, dir2); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(filepath.Join(dir2, "context.md"))
	if !strings.Contains(string(got), "No live values: `down`") {
		t.Fatalf("%s", got)
	}
}

func TestTreeTextIsCleanedAndSymlinksNotFollowed(t *testing.T) {
	root, dir := tree(t), t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret.yaml")
	os.WriteFile(secret, []byte("tags:\n  - { name: LEAKED, role: state }\n"), 0o644)
	os.Remove(filepath.Join(root, "units/lift/requirements.yaml"))
	os.Symlink(secret, filepath.Join(root, "units/lift/requirements.yaml"))
	write(t, root, "units/lift/tags/evil.yaml", "- { name: \"bad\\nname## Injected\\u202e\", role: setpoint }\n")
	m := filepath.Join(root, "units/lift/nautilus.yaml")
	b, _ := os.ReadFile(m)
	os.WriteFile(m, append(b, []byte("tag-files: [tags/evil.yaml, ../../../../etc/passwd]\n")...), 0o644)
	if err := (&Builder{}).Build(context.Background(), store.Request{ID: "r-20261212-0004", Where: store.Where{Unit: "lift"}}, root, dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "context.md"))
	s := string(got)
	if strings.Contains(s, "LEAKED") || strings.Contains(s, "‮") || strings.Contains(s, "\n## Injected") {
		t.Fatalf("unsafe text in context:\n%s", s)
	}
}

func TestRefusesToWriteThroughASymlink(t *testing.T) {
	root, dir := tree(t), t.TempDir()
	target := filepath.Join(t.TempDir(), "victim")
	os.Symlink(target, filepath.Join(dir, "context.md"))
	if err := (&Builder{}).Build(context.Background(), store.Request{ID: "r-20261212-0005"}, root, dir); err == nil {
		t.Fatal("wrote through a symlink")
	}
	if _, err := os.Lstat(target); err == nil {
		t.Fatal("victim created")
	}
}

func build(t *testing.T, root string, r store.Request) string {
	t.Helper()
	dir := t.TempDir()
	if err := (&Builder{}).Build(context.Background(), r, root, dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "context.md"))
	return string(got)
}

func TestSymlinkedDirectoriesAreNotFollowed(t *testing.T) {
	root := tree(t)
	outside := t.TempDir()
	write(t, outside, "x.yaml", "- { name: SecretTag, role: setpoint }\n")
	write(t, outside, "routes/hidden/+page.svelte", "")
	os.Symlink(outside, filepath.Join(root, "units/lift/sub"))
	os.RemoveAll(filepath.Join(root, "units/lift/hmi/src/routes"))
	os.Symlink(filepath.Join(outside, "routes"), filepath.Join(root, "units/lift/hmi/src/routes"))
	m := filepath.Join(root, "units/lift/nautilus.yaml")
	b, _ := os.ReadFile(m)
	os.WriteFile(m, append(b, []byte("extra: 1\n")...), 0o644)
	// tag-files is already set in the manifest: point a second unit at the link.
	write(t, root, "units/via/nautilus.yaml", "tag-files: [sub/x.yaml]\n")
	os.Symlink(outside, filepath.Join(root, "units/via/sub"))
	s := build(t, root, store.Request{ID: "r-20261212-0006", Where: store.Where{Unit: "via"}})
	if strings.Contains(s, "SecretTag") || strings.Contains(s, "hidden") {
		t.Fatalf("followed a symlinked directory:\n%s", s)
	}
	// A unit directory that is itself a link is not a unit.
	os.Symlink(outside, filepath.Join(root, "units/linked"))
	if s := build(t, root, store.Request{ID: "r-20261212-0007"}); strings.Contains(s, "`linked`") {
		t.Fatalf("a symlinked unit listed:\n%s", s)
	}
}

func TestIOListTagsAndUnreadableInputsAreSaid(t *testing.T) {
	root := t.TempDir()
	write(t, root, "system.yaml", "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: u, on: dev-1 }\n")
	write(t, root, "units/u/nautilus.yaml", "io-list: { file: io.yaml, bind: false }\nrequirements: missing.yaml\n")
	write(t, root, "units/u/io.yaml", "signals:\n  - { signal: WetWell.Level, tag: LIT101_Level, unit: \"%\" }\n  - { signal: P101.SealFail }\n  - { at: RIO.DI6, spare: true }\n")
	s := build(t, root, store.Request{ID: "r-20261212-0008"})
	for _, want := range []string{"| `LIT101_Level` | `io-list` |", "| `P101_SealFail` | `io-list` |", "could not be read for `u`: do not guess the next ID"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "Next free top-level requirement ID: R") {
		t.Errorf("guessed an ID:\n%s", s)
	}
	write(t, root, "units/u/nautilus.yaml", "tasks: [unclosed\n")
	if s := build(t, root, store.Request{ID: "r-20261212-0009"}); !strings.Contains(s, "authentication: unknown") {
		t.Errorf("a manifest that does not parse reported auth off:\n%s", s)
	}
}

func TestPartialTagsAndBadSecondUnitDir(t *testing.T) {
	root := t.TempDir()
	write(t, root, "system.yaml", "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: u, on: dev-1 }\n")
	write(t, root, "units/u/nautilus.yaml", "io-list: { file: gone.yaml }\ntag-files: [tags/a.yaml, tags/missing.yaml]\n")
	write(t, root, "units/u/tags/a.yaml", "- { name: A, role: state }\n")
	s := build(t, root, store.Request{ID: "r-20261212-0010"})
	for _, want := range []string{"| `A` |", "This table is partial:", "`gone.yaml`", "`tags/missing.yaml`"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	// A second directory with an invalid name means "more than one unit": no default.
	write(t, root, "units/Bad Name/nautilus.yaml", "x: 1\n")
	if s := build(t, root, store.Request{ID: "r-20261212-0011"}); strings.Contains(s, "## Tags of") {
		t.Errorf("defaulted to a unit with another directory present:\n%s", s)
	}
}

// With two instances an agent is told what this one can't know of the other's units.
func TestContextOfAUnitOnAnotherInstance(t *testing.T) {
	root := tree(t)
	write(t, root, "system.yaml", "version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: a}, {unit: well, on: b}]\nroles: [{role: builder, on: a}]\n")
	s := build(t, root, store.Request{ID: "r-20261212-0004", Where: store.Where{Unit: "well"}})
	for _, want := range []string{"instance `a` is assigned: `lift`", "instance `b` is assigned: `well`",
		"This Cuttle is on `a`", "don't call it applied", "Not read: the unit is assigned to instance `b`."} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}

func TestATagFileNamedAgainIsReadOnce(t *testing.T) {
	root := t.TempDir()
	write(t, root, "system.yaml", "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: u, on: dev-1 }\n")
	write(t, root, "units/u/nautilus.yaml", "tag-files: [a.yaml, ./a.yaml, gone.yaml, x/../gone.yaml]\n")
	write(t, root, "units/u/a.yaml", "- { name: OnlyOnce, role: state }\n")
	f := (&rd{root: root}).readUnit(root, "u")
	if len(f.tags) != 1 || len(f.partial) != 1 {
		t.Errorf("tags %v, not read %v", f.tags, f.partial)
	}
}
