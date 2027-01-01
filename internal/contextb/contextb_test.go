package contextb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/unitread"
	"github.com/joyautomation/reef/internal/yamlfile"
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
	for _, want := range []string{"| `A` |", "This table is partial:", "`u/gone.yaml`", "`tags/missing.yaml`"} {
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
		"This Reef is on `a`", "don't call it applied", "Not read: the unit is assigned to instance `b`."} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	// After a promote the file still names the old builder.
	dir := t.TempDir()
	if err := (&Builder{Instance: "b"}).Build(t.Context(), store.Request{ID: "r-20261212-0004", Where: store.Where{Unit: "well"}}, root, dir); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "context.md"))
	if s := string(got); !strings.Contains(s, "This Reef is on `b`") || strings.Contains(s, "Not read: the unit is assigned") {
		t.Errorf("on b:\n%s", s)
	}
}

var ctx0 = context.Background()

func TestATagFileNamedAgainIsReadOnce(t *testing.T) {
	root := t.TempDir()
	write(t, root, "system.yaml", "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: u, on: dev-1 }\n")
	write(t, root, "units/u/nautilus.yaml", "tag-files: [a.yaml, ./a.yaml, gone.yaml, x/../gone.yaml]\n")
	write(t, root, "units/u/a.yaml", "- { name: OnlyOnce, role: state }\n")
	f := (&rd{root: root, alw: yamlfile.NewAllowance()}).readUnit(ctx0, root, "u")
	if len(f.tags) != 1 || len(f.partial) != 1 {
		t.Errorf("tags %v, not read %v", f.tags, f.partial)
	}
}

func TestTooMuchIsLeftOutAndSaid(t *testing.T) {
	root := t.TempDir()
	write(t, root, "system.yaml", "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: u, on: dev-1 }\n")
	var keys strings.Builder
	for i := range 10000 {
		fmt.Fprintf(&keys, "    k%d: 1\n", i)
	}
	big := "- name: a\n  init: &a\n" + keys.String() + "- {name: b, init: *a}\n"
	list := "tag-files:\n"
	for i := range 52 {
		list += fmt.Sprintf("- t%d.tags\n", i)
		text := "- {name: small}\n"
		if i < 8 {
			text = big
		}
		write(t, root, fmt.Sprintf("units/u/t%d.tags", i), text)
	}
	write(t, root, "units/u/nautilus.yaml", list)
	s := build(t, root, store.Request{ID: "r-20261212-0013"})
	_, left, ok := strings.Cut(s, "## Left out")
	for _, want := range []string{"t5.tags", "t50.tags", "t51.tags"} {
		if !ok || !strings.Contains(left, want) {
			t.Errorf("%s isn't said to be left out:\n%s", want, s)
		}
	}
	gone, cancel := context.WithCancel(ctx0)
	cancel()
	if err := (&Builder{}).Build(gone, store.Request{ID: "r-20261212-0014"}, root, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Errorf("a build that is called off: %v", err)
	}
}

// What naut keys by tag name is read.
func TestAManifestKeyedByTagIsRead(t *testing.T) {
	root := t.TempDir()
	var meta strings.Builder
	for i := range 2500 {
		fmt.Fprintf(&meta, "  k%d: { description: a pump }\n", i)
	}
	write(t, root, "units/u/nautilus.yaml", "tags: [{name: Seen}]\ntag-meta:\n"+meta.String())
	f := (&rd{root: root, alw: yamlfile.NewAllowance()}).readUnit(ctx0, root, "u")
	if len(f.tags) != 1 || len(f.partial) != 0 {
		t.Errorf("tags %v, not read %v", f.tags, f.partial)
	}
}

// The fifty-first tag file is left out, however small they all are.
func TestOnlyFiftyTagFilesAreRead(t *testing.T) {
	root := t.TempDir()
	list := "tag-files:\n"
	for i := range 51 {
		list += fmt.Sprintf("- t%d.yaml\n", i)
		write(t, root, fmt.Sprintf("units/u/t%d.yaml", i), fmt.Sprintf("- {name: N%d}\n", i))
	}
	write(t, root, "units/u/nautilus.yaml", list)
	x := &rd{root: root, alw: yamlfile.NewAllowance()}
	f := x.readUnit(ctx0, root, "u")
	if len(f.tags) != 50 || len(f.partial) != 1 || len(x.leftOut) != 1 {
		t.Errorf("%d tags, not read %v, left out %v", len(f.tags), f.partial, x.leftOut)
	}
}

// A site of 20 units with 20,000 tags and 2,500 described names each is read whole.
func TestALargeSiteIsReadWhole(t *testing.T) {
	root := t.TempDir()
	var tags, meta, sys strings.Builder
	for i := range 20000 {
		fmt.Fprintf(&tags, "- {name: PUMP_%05d, role: state, unit: rpm}\n", i)
	}
	for i := range 2500 {
		fmt.Fprintf(&meta, "  PUMP_%05d: { description: a pump }\n", i)
	}
	sys.WriteString("version: 1\ninstances:\n  - name: dev-1\nassign:\n")
	for i := range 20 {
		fmt.Fprintf(&sys, "  - { unit: u%d, on: dev-1 }\n", i)
		write(t, root, fmt.Sprintf("units/u%d/nautilus.yaml", i), "tag-files: [tags.yaml]\ntag-meta:\n"+meta.String())
		write(t, root, fmt.Sprintf("units/u%d/tags.yaml", i), tags.String())
	}
	write(t, root, "system.yaml", sys.String())
	s := build(t, root, store.Request{ID: "r-20261212-0015"})
	if strings.Contains(s, "## Left out") || !strings.Contains(s, "u19") {
		t.Errorf("not read whole: %.2000s", s[max(0, len(s)-2000):])
	}
}

// A file that can't be read is named with its unit, wherever it would have been used.
func TestAFileThatCannotBeReadIsNamed(t *testing.T) {
	var keys strings.Builder
	keys.WriteString("m:\n")
	for i := range 10001 {
		fmt.Fprintf(&keys, "  k%d: 1\n", i)
	}
	unit := func() string {
		root := t.TempDir()
		write(t, root, "system.yaml", "version: 1\ninstances:\n  - name: dev-1\nassign:\n  - { unit: u, on: dev-1 }\n")
		write(t, root, "units/u/nautilus.yaml", "io-list: { file: io.yaml }\nrequirements: r.yaml\n")
		for _, f := range []string{"a_test.yaml", "r.yaml", "io.yaml"} {
			write(t, root, "units/u/"+f, keys.String())
		}
		return root
	}
	s := build(t, unit(), store.Request{ID: "r-20261212-0016"})
	for _, want := range []string{
		"This table is partial: `u/io.yaml` could not be read or parsed.",
		"Could not be read or parsed: `u/r.yaml`.",
		"their tests aren't listed: `u/a_test.yaml`.",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "none found\n\nThese test files") {
		t.Errorf("said there are no tests:\n%s", s)
	}
	root := unit()
	x := &rd{root: root, alw: yamlfile.NewAllowance()}
	// Little is left of the allowance, and a tag file takes it, before the other three are read.
	for range 7 {
		var v any
		x.alw.Unmarshal([]byte("x: ["), &v)
	}
	write(t, root, "units/u/nautilus.yaml", "tag-files: [big.yaml]\nio-list: { file: io.yaml }\nrequirements: r.yaml\n")
	write(t, root, "units/u/big.yaml", "a: &a ["+strings.Repeat("x,", 1000)+"]\nl: ["+strings.Repeat("*a,", 1100)+"]\n")
	for _, f := range []string{"a_test.yaml", "r.yaml", "io.yaml"} {
		write(t, root, "units/u/"+f, "x: 1\n")
	}
	x.readUnit(ctx0, root, "u")
	for _, want := range []string{"u/io.yaml", "u/r.yaml", "u/a_test.yaml"} {
		if !slices.Contains(x.leftOut, want) {
			t.Errorf("%s isn't among what is left out: %v", want, x.leftOut)
		}
	}
}

func TestNoTagFileIsReadOnceTheBuildIsCalledOff(t *testing.T) {
	root := t.TempDir()
	write(t, root, "units/u/nautilus.yaml", "tag-files: [a.yaml]\n")
	write(t, root, "units/u/a.yaml", "- { name: A, role: state }\n")
	gone, cancel := context.WithCancel(ctx0)
	cancel()
	f := (&rd{root: root, alw: yamlfile.NewAllowance()}).readUnit(gone, root, "u")
	if len(f.tags) != 0 {
		t.Errorf("read %v", f.tags)
	}
}

// However long the lists of a tree are, what is told of them is short and says how many more.
func TestListsAreCut(t *testing.T) {
	root := t.TempDir()
	var sys, man, reqs, tests strings.Builder
	sys.WriteString("version: 1\nroles:\n  - { role: builder, on: dev-1 }\ninstances:\n  - name: dev-1\n")
	for i := range 130 {
		fmt.Fprintf(&sys, "  - name: i%03d\n", i)
	}
	sys.WriteString("assign:\n")
	man.WriteString("requirements: r.yaml\ntag-files:\n")
	reqs.WriteString("requirements:\n")
	tests.WriteString("tests:\n")
	var shared strings.Builder
	for i := range 150 {
		fmt.Fprintf(&shared, "{name: S%03d}, ", i)
	}
	for i := range 3000 {
		fmt.Fprintf(&man, "- none%04d.yaml\n", i)
		fmt.Fprintf(&reqs, "  - { id: R%d, title: an interlock }\n", i)
		fmt.Fprintf(&tests, "  - { name: t%d }\n", i)
		if i < 130 {
			fmt.Fprintf(&sys, "  - { unit: u%03d, on: dev-1 }\n", i)
			also := ""
			if i == 1 || i == 2 {
				also = shared.String()
			}
			write(t, root, fmt.Sprintf("units/u%03d/nautilus.yaml", i), "tags: ["+also+"{name: Shared}]\n")
		}
	}
	write(t, root, "system.yaml", sys.String())
	write(t, root, "units/u000/nautilus.yaml", man.String())
	write(t, root, "units/u000/r.yaml", reqs.String())
	write(t, root, "units/u000/a_test.yaml", tests.String())
	s := build(t, root, store.Request{ID: "r-20261212-0016"})
	for _, want := range []string{" and 30 more\n", "and 30 more units", " and 2850 more", "- and 2800 more\n", "- and 2900 more\n", "- and 31 more\n", "- and 51 more\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q", want)
		}
	}
	for _, cut := range []string{"none2999", "### `u129`", "instance `i129`"} {
		if strings.Contains(s, cut) {
			t.Errorf("%s is listed", cut)
		}
	}
	named := build(t, root, store.Request{ID: "r-20261212-0017", Where: store.Where{Unit: "u125"}})
	if !strings.Contains(named, "### `u125`\n") || !strings.Contains(named, "and 29 more units") {
		t.Error("the request's own unit is cut")
	}
	if len(s) > 100<<10 {
		t.Errorf("%d bytes", len(s))
	}
}
