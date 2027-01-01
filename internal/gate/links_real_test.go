package gate

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/links"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

const (
	linkTypes = "TYPE\n  Pump : STRUCT\n    Run : BOOL;\n    Hz : LREAL;\n  END_STRUCT;\nEND_TYPE\n"
	linkWell  = "PROGRAM Main\nVAR_EXTERNAL\n Level : LREAL; P1 : Pump; Count : INT;\nEND_VAR\nLevel := 42.5; Count := 7; P1.Run := TRUE;\nEND_PROGRAM\n"
	linkReads = "reads:\n  - from: well\n    prefix: W\n    tags: [{ tag: Level, type: LREAL }, { tag: Count, type: INT }, { tag: P1, type: Pump }]\ntypes:\n  - name: Pump\n    fields: [{ name: Run, type: BOOL }, { name: Hz, type: LREAL }]\n"
)

// linkedTree is a repo in which scada reads well, with more in place of its files, and the files
// that naut makes from its links.yaml.
func linkedTree(t *testing.T, naut, dir string, more map[string]string) string {
	t.Helper()
	fs := map[string]string{
		"system.yaml":              "version: 1\ninstances: [{ name: a }]\nassign:\n  - { unit: well, on: a }\n  - { unit: scada, on: a }\n",
		"units/well/nautilus.yaml": "name: well\ntasks:\n  - { program: main.st, scan: 50ms }\ntags:\n  - { name: Level, role: state, init: 0.0 }\n  - { name: Count, role: state, init: 0 }\n  - { name: P1, role: state, type: Pump }\ndriver: { type: memory }\n",
		"units/well/types.st":      linkTypes, "units/well/main.st": linkWell,
		"units/scada/nautilus.yaml": "name: scada\ntasks:\n  - { program: main.st, scan: 50ms }\ntag-files: [tags/links.yaml]\ntags:\n  - { name: Shown, role: state, init: false }\ndriver: { type: memory }\n",
		"units/scada/main.st":       "PROGRAM Main\nVAR_EXTERNAL\n W__Online : BOOL; Shown : BOOL;\nEND_VAR\nShown := W__Online;\nEND_PROGRAM\n",
		"units/scada/links.yaml":    linkReads,
	}
	maps.Copy(fs, more)
	for p, b := range fs {
		p = filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for p, b := range fs {
		if filepath.Base(p) != links.Name {
			continue
		}
		f, err := links.Parse([]byte(b))
		if err != nil {
			t.Fatal(err)
		}
		tmp := t.TempDir()
		made, err := f.Make(tmp, func() error {
			c := exec.Command(naut, links.ImportArgs...)
			c.Dir = tmp
			if out, err := c.CombinedOutput(); err != nil {
				return fmt.Errorf("%w: %s", err, out)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := links.Write(filepath.Join(dir, filepath.Dir(p)), made); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// The gate on links, with the real naut in the real sandbox.
func TestRealLinksInTheGate(t *testing.T) {
	naut := os.Getenv("CUTTLE_TEST_NAUT")
	if naut == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT is not set")
		}
		t.Skip("CUTTLE_TEST_NAUT is not set")
	}
	well := func(old, new string) map[string]string {
		return map[string]string{"units/well/main.st": strings.Replace(linkWell, old, new, 1)}
	}
	pump := func(old, new string) map[string]string {
		return map[string]string{"units/well/types.st": strings.Replace(linkTypes, old, new, 1), "units/well/main.st": strings.Replace(linkWell, " P1.Run := TRUE;", "", 1)}
	}
	reads := func(old, new string) map[string]string {
		return map[string]string{"units/scada/links.yaml": strings.Replace(linkReads, old, new, 1)}
	}
	noCount := reads("{ tag: Count, type: INT }, ", "")
	dint := well("Count : INT", "Count : DINT")
	note := reads("reads:", "# start again\nreads:")
	noted := maps.Clone(dint)
	maps.Copy(noted, note)
	both := maps.Clone(dint)
	maps.Copy(both, reads("tag: Count, type: INT", "tag: Count, type: DINT"))
	// far reads scada, which reads well itself.
	chain := func(typ string) map[string]string {
		return map[string]string{
			"system.yaml":             "version: 1\ninstances: [{ name: a }]\nassign:\n  - { unit: well, on: a }\n  - { unit: scada, on: a }\n  - { unit: far, on: a }\n",
			"units/far/nautilus.yaml": "name: far\ntasks:\n  - { program: main.st, scan: 50ms }\ntag-files: [tags/links.yaml]\ntags:\n  - { name: Seen, role: state, init: false }\ndriver: { type: memory }\n",
			"units/far/main.st":       "PROGRAM Main\nVAR_EXTERNAL\n S__Online : BOOL; Seen : BOOL;\nEND_VAR\nSeen := S__Online;\nEND_PROGRAM\n",
			"units/far/links.yaml":    "reads:\n  - from: scada\n    prefix: S\n    tags: [{ tag: Shown, type: " + typ + " }]\n",
		}
	}
	// A tag of every type that a link takes.
	types := []string{"BOOL", "SINT", "INT", "DINT", "LINT", "USINT", "UINT", "UDINT", "ULINT", "REAL", "LREAL", "STRING"}
	every := map[string]string{"units/well/nautilus.yaml": "name: well\ntasks:\n  - { program: main.st, scan: 50ms }\ntags:\n", "units/well/main.st": "PROGRAM Main\nVAR_EXTERNAL\n", "units/scada/links.yaml": "reads:\n  - from: well\n    prefix: W\n    tags:\n"}
	for _, typ := range types {
		every["units/well/nautilus.yaml"] += "  - { name: T" + typ + ", role: state, type: " + typ + " }\n"
		every["units/well/main.st"] += " T" + typ + " : " + typ + ";\n"
		every["units/scada/links.yaml"] += "      - { tag: T" + typ + ", type: " + typ + " }\n"
	}
	every["units/well/nautilus.yaml"] += "driver: { type: memory }\n"
	every["units/well/main.st"] += "END_VAR\nTINT := TINT + 1;\nEND_PROGRAM\n"
	for name, c := range map[string]struct {
		before, after map[string]string
		edit          string // a made file that somebody edits
		edited        string // what main has of that edit, "" for none
		revert        bool
		units         []string // none: both
		want          []string // "id: part"
	}{
		"sound":                     {},
		"every type":                {before: every, after: every},
		"a chain":                   {before: chain("BOOL"), after: chain("BOOL"), units: []string{"far", "scada", "well"}},
		"a chain of another":        {before: chain("BOOL"), after: chain("INT"), units: []string{"far"}, want: []string{system.IDLinks + ": it reads Shown of scada as INT, and there it is BOOL"}},
		"with a sign-in":            {after: map[string]string{"units/well/nautilus.yaml": "name: well\ntasks:\n  - { program: main.st, scan: 50ms }\ntags:\n  - { name: Level, role: state, init: 0.0 }\n  - { name: Count, role: state, init: 0 }\n  - { name: P1, role: state, type: Pump }\nserver: { auth: { token: { env: NOPE } } }\n"}},
		"an edited file":            {edit: links.TagsFile, want: []string{system.IDLinks + ": tags/links.yaml in units/scada: not what `cuttle links` makes"}},
		"edited, not touched":       {edit: links.TagsFile, units: []string{"well"}},
		"a level as a flag":         {after: reads("tag: Level, type: LREAL", "tag: Level, type: BOOL"), units: []string{"scada"}, want: []string{system.IDLinks + ": it reads Level of well as BOOL, and there it is LREAL"}},
		"another width":             {after: reads("tag: Count, type: INT", "tag: Count, type: DINT"), units: []string{"scada"}, want: []string{system.IDLinks + ": it reads Count of well as DINT, and there it is INT"}},
		"a field more":              {after: pump("Run : BOOL;", "Run : BOOL; More : INT;")},
		"a field less":              {after: pump("Hz : LREAL;", "Hzz : LREAL;"), want: []string{system.IDLinksLater + ": the unit scada reads P1 of well as Pump, and with this change Pump has no field Hz"}},
		"a field's case":            {after: pump("Hz : LREAL;", "hz : LREAL;"), want: []string{system.IDLinksLater + ": the unit scada reads P1 of well as Pump, and with this change Pump has the field Hz as hz: a link tells upper from lower case"}},
		"a comment":                 {after: note, units: []string{"scada"}},
		"a comment on a broken one": {before: dint, after: noted, units: []string{"scada"}, want: []string{system.IDLinksBroken + ": units/scada: it reads Count of well as INT, and there it is DINT"}},
		"a field of another":        {after: pump("Run : BOOL;", "Run : INT;"), want: []string{system.IDLinksLater + ": the unit scada reads P1 of well as Pump, and with this change Pump has no field Run that is BOOL"}},
		"retyped under a reader":    {after: dint, units: []string{"well"}, want: []string{system.IDLinksLater + ": the unit scada reads Count of well as INT, and with this change it is DINT"}},
		"both ends at once":         {after: both, want: []string{system.IDLinksLater + ": the unit scada reads Count of well as INT, and with this change it is DINT"}},
		"retyped and first read":    {before: noCount, after: both, want: []string{system.IDLinksLater + ": it reads Count of well as DINT, which it becomes only with this change: before it it is INT"}},
		"a revert does both":        {after: both, revert: true},
		"a revert has to fit":       {after: dint, revert: true, want: []string{system.IDLinksCut + ": units/scada: it reads Count of well as INT, and there it is DINT"}},
		"broken on main":            {before: dint, after: dint, want: []string{system.IDLinksBroken + ": units/scada: it reads Count of well as INT, and there it is DINT"}},
		"broken in another way":     {before: dint, after: well("Count : INT", "Count : LINT"), want: []string{system.IDLinksLater + ": the unit scada reads Count of well as INT, and with this change it is LINT"}},
		"a revert, as on main":      {before: dint, after: dint, revert: true, want: []string{system.IDLinksBroken + ": units/scada: it reads Count of well as INT, and there it is DINT"}},
		"a revert, worse":           {before: dint, after: well("Count : INT", "Count : LINT"), revert: true, want: []string{system.IDLinksCut + ": units/scada: it reads Count of well as INT, and there it is LINT"}},
		"edited on main":            {edit: links.TagsFile, edited: "\n# mine\n", want: []string{system.IDLinksBroken + ": units/scada: tags/links.yaml in units/scada: not what"}},
		"a revert, edited there":    {edit: links.TagsFile, edited: "\n# mine\n", revert: true, want: []string{system.IDLinksBroken + ": units/scada: tags/links.yaml in units/scada: not what"}},
		"edited further":            {edit: links.TagsFile, edited: "\n# other\n", want: []string{system.IDLinks + ": tags/links.yaml in units/scada: not what"}},
		"a revert, edited file":     {edit: links.TagsFile, revert: true, want: []string{system.IDLinksCut + ": units/scada: tags/links.yaml in units/scada: not what"}},
		"the owner is broken":       {after: well("Level := 42.5;", "Level := ;"), units: []string{"well"}, want: []string{system.IDLinks + ": other units read tags of well, and whether those have the types that the readers say can't be found out: naut doesn't run it: naut run: main.st"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			base, dir := linkedTree(t, naut, filepath.Join(root, "base"), c.before), linkedTree(t, naut, filepath.Join(root, "export"), c.after)
			for at, add := range map[string]string{dir: "\n# mine\n", base: c.edited} {
				if c.edit == "" {
					break
				}
				p := filepath.Join(at, "units/scada", c.edit)
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, append(b, add...), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			was, err := system.LinksOf(base)
			if err != nil {
				t.Fatal(err)
			}
			g := &Gate{Naut: naut, Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}, Scratch: filepath.Join(root, "scratch"), Timeout: time.Minute, Logf: t.Logf}
			spec := builder.GateSpec{Dir: dir, Units: c.units, Links: was, Base: base, Revert: c.revert}
			if spec.Units == nil {
				spec.Units = []string{"scada", "well"}
			}
			got, err := g.linksOf(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range got {
				if (d.ID == system.IDLinksCut || d.ID == system.IDLinksBroken) != (d.Severity == store.SevWarning) {
					t.Errorf("%+v", d)
				}
				// A link whose owner doesn't fit has its two units by name. Files that were edited are no such thing.
				misfit := d.Severity == store.SevWarning && strings.Contains(d.Message, "it reads ")
				if (d.Link != nil) != misfit || misfit && *d.Link != (store.LinkPair{Reader: "scada", Owner: "well"}) {
					t.Errorf("its units: %+v of %+v", d.Link, d)
				}
			}
			for _, w := range c.want {
				id, part, _ := strings.Cut(w, ": ")
				if i := slices.IndexFunc(got, func(d store.Diagnostic) bool { return d.ID == id && strings.Contains(d.Message, part) }); i < 0 {
					t.Errorf("no %q in %+v", w, got)
				} else {
					got = slices.Delete(got, i, i+1)
				}
			}
			if len(got) > 0 {
				t.Errorf("more than wanted: %+v", got)
			}
			if left, _ := os.ReadDir(g.Scratch); len(left) > 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}
