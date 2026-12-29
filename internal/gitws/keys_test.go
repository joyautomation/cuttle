package gitws

import (
	"cmp"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// Aliases make a small manifest long, and a long key is in the path of all that is below it. Past
// the bound the change is refused, with a reason of its own, and what was read until then stays
// small.
func TestIngestIsBounded(t *testing.T) {
	const tooLarge = "a unit YAML file that is too large or too deep to check, counting what its aliases repeat: 2,000,000 nodes and 200 levels are the most, so write it shorter or without aliases"
	long := strings.Repeat("n", 100000)
	nest := "a0: &a0 { x: 1 }\n"
	for i := 1; i < 12; i++ {
		nest += fmt.Sprintf("a%d: &a%d [%s]\n", i, i, strings.Repeat(fmt.Sprintf("*a%d,", i-1), 10))
	}
	nested := "" // each of these keys takes the text of all that is below it
	for i := range 150 {
		nested += strings.Repeat(" ", i) + "user:\n"
	}
	nested += strings.Repeat(" ", 150)
	deep := strings.Repeat("[", 300) + strings.Repeat("]", 300)
	merges := "a0: &a0 { x: 1 }\n" // the ingest's own look doesn't count these lists
	for i := 1; i < 110; i++ {
		merges += fmt.Sprintf("a%d: &a%d { <<: [*a%d] }\n", i, i, i-1)
	}
	onlyHere := map[string]bool{ // the text of a secret and the path of a key are taken here alone
		"a long key above many": true, "a long value in secrets": true, "a long key in secrets": true,
	}
	const twice = "a unit YAML file that has the same key twice in one mapping"
	for name, c := range map[string]struct{ file, why string }{
		"a tag nothing decodes":       {"n: &n !<" + long + "> x\ntags: [" + strings.Repeat("*n,", 5000) + "]\n", tooLarge},
		"a long tag in short":         {"%TAG !e! tag:" + strings.Repeat(long, 5) + "\n---\ntags: [" + strings.Repeat("!e!x a,", 2000) + "]\n", "a unit YAML file with more than 100 %TAG lines, or one over 100 bytes (in a comment or a text too): take them out"},
		"merges in merges":            {merges, tooLarge},
		"many merges of nothing":      {strings.Repeat("<<: {}\n", 5000) + "name: lift\n", twice},
		"a key twice":                 {"name: lift\nname: lift\n", twice},
		"a long file name many times": {"n: &n " + long + "\ntag-files: [" + strings.Repeat("*n,", 5000) + "]\n", tooLarge},
		"a long secret many times":    {"n: &n " + long + "\nm:\n" + strings.Repeat("  - password-file: *n\n", 5000), tooLarge},
		"a long tag many times":       {"n: &n !" + long + " x\nm:\n" + strings.Repeat("  - password-file: *n\n", 5000), tooLarge},
		"a long value many times":     {"n: &n " + long + "\nm: [" + strings.Repeat("*n,", 5000) + "]\n", tooLarge},
		"a long key many times":       {"n: &n " + long + "\nm:\n" + strings.Repeat("  - { *n : 1 }\n", 5000), tooLarge},
		"a long key in a secret":      {"n: &n " + long + "\nauth:\n" + strings.Repeat("  - { *n : 1 }\n", 5000), tooLarge},
		"a long key above many":       {"? " + long + "\n:\n" + strings.Repeat("  - { user: x }\n", 5000), tooLarge},
		"a long value in secrets":     {nested + "\"" + strings.Repeat(long, 20) + "\"\n", tooLarge},
		"a long key in secrets":       {nested + "{ ? \"" + strings.Repeat(long, 9) + "\" : 1 }\n", tooLarge},
		"nested":                      {nest, tooLarge},
		"too deep":                    {"x: " + deep + "\n", tooLarge},
		"broken":                      {"x: [\n", "a unit YAML file that doesn't parse"},
		"a big file, and no bomb":     {"tags:\n" + strings.Repeat("  - { name: P, role: state, type: BOOL }\n", 150000), ""},
		"many small rows":             {"m:\n" + strings.Repeat("  - {a: 1, b: 2, c: 3}\n", 320000), ""},
		"a few aliases": {"p: &p { scan: 1, deadband: 2 }\nl: &l [a.yaml, b.txt]\ntag-files: *l\ntags:\n" +
			strings.Repeat("  - { <<: *p, name: P }\n", 5000), ""},
	} {
		t.Run(name, func(t *testing.T) {
			const p = "units/lift/nautilus.yaml"
			r, main := newRepo(t, map[string]string{p: "name: lift\n"})
			dir := export(t, r, main)
			if err := os.WriteFile(filepath.Join(dir, p), []byte(c.file), 0o644); err != nil {
				t.Fatal(err)
			}
			var a, b runtime.MemStats
			runtime.ReadMemStats(&a)
			got, err := r.Ingest(ctx, id1, main, dir, nil)
			runtime.ReadMemStats(&b)
			if err != nil {
				t.Fatal(err)
			}
			mb := (b.TotalAlloc - a.TotalAlloc) >> 20
			t.Logf("%d MB allocated in all", mb)
			limit := uint64(1024)
			if c.why == "" {
				limit = 2048 // an ordinary file of 7 MB is parsed twice
			}
			if mb > limit {
				t.Errorf("%d MB allocated for a file of %d KB", mb, len(c.file)>>10)
			}
			if c.why == "" {
				// What reads the file later mustn't take it for a broken one.
				if err := yamlfile.Check([]byte(c.file)); err != nil {
					t.Errorf("the other readers: %v", err)
				}
				if len(got.Refused) != 0 || !slices.Equal(got.Changed, []string{p}) {
					t.Errorf("changed %v, refused %v", got.Changed, got.Refused)
				}
				return
			}
			if err := yamlfile.Check([]byte(c.file)); err == nil && !onlyHere[name] {
				t.Error("the other readers take it")
			}
			if want := (builder.Refusal{Path: p, Why: c.why}); !slices.Equal(got.Refused, []builder.Refusal{want}) || got.Commit != main {
				t.Errorf("commit %s (main %s), refused %v, want %v", got.Commit, main, got.Refused, want)
			}
		})
	}
}

// One that is on main already, or comes with a rebase, is flagged with that reason too.
func TestManifestKeysTooLarge(t *testing.T) {
	const p = "units/lift/nautilus.yaml"
	r, main := newRepo(t, map[string]string{p: "name: lift\n"})
	c := seed(t, r, main, map[string]string{p: "x: " + strings.Repeat("[", 300) + strings.Repeat("]", 300) + "\n"}, nil)
	want := []builder.KeyChange{{Path: p, Why: "the manifest is too large or too deep to check, counting what its aliases repeat"}}
	if got, err := r.ManifestKeys(ctx, main, c); err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %v", got, err)
	}
}

// sensitive reads what is on main too, where no ingest looked first, so it counts for itself.
func TestSensitiveIsBounded(t *testing.T) {
	long := strings.Repeat("n", 100000)
	bin := base64.StdEncoding.EncodeToString([]byte(long[:75000] + ".yaml"))
	nested := ""
	for i := range 150 {
		nested += strings.Repeat(" ", i) + "user:\n"
	}
	nested += strings.Repeat(" ", 150)
	for name, file := range map[string]string{
		"listed files":             "n: &n !!binary " + bin + "\ntag-files: [" + strings.Repeat("*n,", 20000) + "]\n",
		"a secret":                 "n: &n " + long + "\nm:\n" + strings.Repeat("  - password-file: *n\n", 5000),
		"a tag":                    "n: &n !" + long + " x\nm:\n" + strings.Repeat("  - password-file: *n\n", 5000),
		"a value":                  "n: &n " + long + "\nm: [" + strings.Repeat("*n,", 5000) + "]\n",
		"a key in a secret":        "n: &n " + long + "\nauth:\n" + strings.Repeat("  - { *n : 1 }\n", 5000),
		"a key above many":         "? " + long + "\n:\n" + strings.Repeat("  - { user: x }\n", 5000),
		"a value in nested ones":   nested + "\"" + strings.Repeat(long, 20) + "\"\n",
		"a key in nested ones":     nested + "{ ? \"" + strings.Repeat(long, 9) + "\" : 1 }\n",
		"a long tag line, on main": "%TAG !e! tag:" + strings.Repeat(long, 5) + "\n---\nl: [" + strings.Repeat("!e!x a,", 2000) + "]\n",
	} {
		t.Run(name, func(t *testing.T) {
			var a, b runtime.MemStats
			runtime.ReadMemStats(&a)
			_, err := sensitive([]byte(file))
			runtime.ReadMemStats(&b)
			mb := (b.TotalAlloc - a.TotalAlloc) >> 20
			t.Logf("%d MB allocated in all", mb)
			if !errors.Is(err, errYAML) || mb > 700 {
				t.Errorf("%v, %d MB allocated for a file of %d KB", err, mb, len(file)>>10)
			}
		})
	}
}

// A unit that gets an empty retain: keeps its values from then on, and loses none: a line of its
// own and no red flag. Anything else about the key has the flag.
func TestAUnitStartsToKeepItsValues(t *testing.T) {
	const p, red = "units/lift/nautilus.yaml", "changed: retain"
	const noTags = "from this change on, the unit keeps over a restart its setpoints and what its programs mark RETAIN; no tag is marked"
	for name, c := range map[string]struct {
		path, before, after string // before "": the unit is new
		others              map[string]string
		why                 string // "": the line
	}{
		"no key before":              {before: "name: l\n", after: "name: l\nretain: {}\n"},
		"nothing after the key":      {before: "name: l\nretain:\n", after: "name: l\nretain: {}\n"},
		"a new unit":                 {after: "name: l\nretain: {}\n"},
		"another unit has values":    {before: "name: l\n", after: "name: l\nretain: {}\n", others: map[string]string{"units/tank/retain.json": "{}"}},
		"a null that is written":     {before: "retain: null\n", after: "retain: {}\n", why: red + placeUnknown.words()},
		"an anchor before":           {before: "retain: &a\n", after: "retain: {}\n", why: red + placeUnknown.words()},
		"a tag before":               {before: "retain: !!null\n", after: "retain: {}\n", why: red + placeUnknown.words()},
		"a file before":              {before: "retain: { file: x }\n", after: "retain: {}\n", why: red + placeBefore.words()},
		"a path before":              {before: "retain: { path: x }\n", after: "retain: {}\n", why: red + placeBefore.words()},
		"by a merge before":          {before: "b: &b { retain: { file: x } }\n<<: *b\n", after: "b: &b { x: 1 }\n<<: *b\nretain: {}\n", why: red + placeUnknown.words()},
		"the section goes":           {before: "retain: {}\n", after: "name: l\n", why: red},
		"a file after":               {before: "name: l\n", after: "retain: { file: x }\n", why: red},
		"the default file, by name":  {before: "name: l\n", after: "retain: { file: retain.json }\n", why: red},
		"spelled another way before": {before: "Retain: { file: x }\n", after: "retain: {}\n", why: red + placeUnknown.words()},
		"nothing after it, now":      {before: "name: l\n", after: "retain:\n", why: red},
		"an anchor after":            {before: "name: l\n", after: "retain: &a {}\n", why: red},
		"a tag after":                {before: "name: l\n", after: "retain: !x {}\n", why: red},
		"an alias after":             {before: "x: &a {}\n", after: "x: &a {}\nretain: *a\n", why: red},
		"by a merge after":           {before: "b: &b { x: 1 }\n<<: *b\n", after: "b: &b { retain: {} }\n<<: *b\n", why: red},
		"a merge inside it":          {before: "x: &a {}\n", after: "x: &a {}\nretain: { <<: *a }\n", why: red},
		"a list":                     {before: "name: l\n", after: "retain: []\n", why: red},
		"spelled another way":        {before: "name: l\n", after: "Retain: {}\n", why: red},
		"further down":               {before: "name: l\n", after: "server: { retain: {} }\n", why: red},
		"in a second document":       {before: "name: l\n", after: "name: l\n---\nretain: {}\n", why: red},
		"before a second document":   {before: "name: l\n", after: "retain: {}\n---\nname: l\n", why: red},
		"another file":               {path: "units/lift/field.yaml", before: "name: l\n", after: "retain: {}\n", why: red},
		"a folder of the unit":       {path: "units/lift/old/nautilus.yaml", before: "name: l\n", after: "retain: {}\n", why: red},
		"values in the repo":         {before: "name: l\n", after: "retain: {}\n", others: map[string]string{"units/lift/retain.json": "{}"}, why: red},
		"values on a Mac's disk":     {before: "name: l\n", after: "retain: {}\n", others: map[string]string{"units/lift/Retain.JSON": "{}"}, why: red},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			at := cmp.Or(c.path, p)
			first := map[string]string{"system.yaml": "version: 1\n"}
			maps.Copy(first, c.others)
			if c.before != "" {
				first[at] = c.before
			}
			r, main := newRepo(t, first)
			got, err := r.ManifestKeys(ctx, main, seed(t, r, main, map[string]string{at: c.after}, nil))
			want := []builder.KeyChange{{Path: at, Why: c.why}}
			if c.why == "" {
				want[0].Keeps = noTags
			}
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("%v %+v, want %+v", err, got, want)
			}
		})
	}
	// What else changed keeps its flag.
	r, main := newRepo(t, map[string]string{p: "name: l\n"})
	got, err := r.ManifestKeys(ctx, main, seed(t, r, main, map[string]string{p: "retain: {}\nstate-dir: x\n"}, nil))
	if want := []builder.KeyChange{{Path: p, Keeps: noTags}, {Path: p, Why: "changed: state-dir"}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%v %+v", err, got)
	}
}

// A change can't bring the values that naut would start with, not under a name either that only
// a Mac or a Windows disk takes for theirs.
func TestAChangeBringsNoSavedValues(t *testing.T) {
	r, main := newRepo(t, map[string]string{"units/lift/nautilus.yaml": "name: lift\nretain: {}\n", "units/tank/retain.json": "{}\n", "units/tank/nautilus.yaml": "name: tank\n"})
	dir := export(t, r, main)
	const values = "{\"tags\":{\"SP\":99}}\n"
	refused := []string{"units/lift/Retain.json", "units/lift/retain.JSON", "units/lift/rEtAiN.jSoN", "units/lift/RETAIN.JSON", "units/lift/retain.json.", "units/lift/retain.j\u017fon", "units/new/Retain.json"}
	taken := []string{"units/lift/lib/Retain.json", "units/lift/retain.json.md"}
	for _, p := range append(append([]string{"units/lift/retain.json", "units/tank/retain.json"}, refused...), taken...) {
		write(t, dir, p, values)
	}
	ing, err := r.Ingest(ctx, id1, main, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	why := refusedPaths(ing)
	for _, p := range refused {
		if !strings.Contains(why[p], "a unit's saved values") {
			t.Errorf("%s: %q", p, why[p])
		}
	}
	slices.Sort(ing.Changed)
	if len(why) != len(refused) || !slices.Equal(ing.Changed, taken) {
		t.Errorf("changed %v, refused %v", ing.Changed, why)
	}
	after := export(t, r, ing.Commit)
	if b, err := os.ReadFile(filepath.Join(after, "units/tank/retain.json")); err != nil || string(b) != "{}\n" {
		t.Errorf("main's own: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(after, "units/lift/retain.json")); !os.IsNotExist(err) {
		t.Errorf("the change's own is there: %v", err)
	}
}

// A tag that is newly marked with a plain true, in a unit that saves, is named on a line of its
// own in place of the red flag. Any doubt, and any other change of a mark, and the flag stays.
func TestATagStartsToBeKept(t *testing.T) {
	const p, more = "units/lift/nautilus.yaml", "units/lift/tags/more.yaml"
	const place, files = "name: l\nretain: {}\n", "name: l\nretain: {}\ntag-files: [tags/more.yaml]\n"
	const tags, a, am, b, bm = "tags:\n", "  - { name: A, role: state }\n", "  - { name: A, role: state, retain: true }\n", "  - { name: B, role: state }\n", "  - { name: B, role: state, retain: true }\n"
	const also, all = "from this change on, the unit also keeps these tags over a restart: ", "from this change on, the unit keeps over a restart its setpoints, what its programs mark RETAIN, and these tags: "
	many := ""
	for i := range 14 {
		many += fmt.Sprintf("  - { name: T%02d, retain: true }\n", i)
	}
	one := func(tag string) map[string]string { return map[string]string{p: place + tags + "  - " + tag + "\n"} }
	type m = map[string]string
	for name, c := range map[string]struct {
		before, after m
		line          string // "": red
		quiet         bool   // neither: no mark changed
	}{
		"the usual change":                 {before: m{p: "name: l\n" + tags + a}, after: m{p: "name: l\n" + tags + a + bm + "retain: {}\n"}, line: all + "B"},
		"the section, marks before":        {before: m{p: "name: l\n" + tags + am}, after: m{p: place + tags + am}, line: all + "A"},
		"a new tag":                        {before: m{p: place + tags + a}, after: m{p: place + tags + a + bm}, line: also + "B"},
		"a tag without the key":            {before: m{p: place + tags + a}, after: m{p: place + tags + am}, line: also + "A"},
		"a new unit":                       {before: m{"units/x/nautilus.yaml": "name: x\n"}, after: m{p: place + tags + am}, line: all + "A"},
		"above another":                    {before: m{p: place + tags + am}, after: m{p: place + tags + bm + am}, line: also + "B"},
		"only moved down":                  {before: m{p: place + tags + am}, after: m{p: place + tags + b + am}, quiet: true},
		"the file by its name":             {before: m{p: "retain: { file: ./retain.json }\n" + tags + a}, after: m{p: "retain: { file: ./retain.json }\n" + tags + am}, line: also + "A"},
		"many":                             {before: m{p: place}, after: m{p: place + tags + many}, line: also + "T00, T01, T02, T03, T04, T05, T06, T07, T08, T09, T10, T11 and 2 more"},
		"in a tag file":                    {before: m{p: files, more: a}, after: m{p: files, more: am}, line: also + "A"},
		"in a tag file with a key":         {before: m{p: files, more: tags + a}, after: m{p: files, more: tags + am}, line: also + "A"},
		"in a new tag file":                {before: m{p: place}, after: m{p: files, more: am}, line: also + "A"},
		"a file that is named now":         {before: m{p: place, more: am}, after: m{p: files, more: am}, line: also + "A"},
		"false before":                     {before: one("{ name: A, retain: false }"), after: one("{ name: A, retain: true }")},
		"true goes":                        {before: one("{ name: A, retain: true }"), after: one("{ name: A }")},
		"true becomes false":               {before: one("{ name: A, retain: true }"), after: one("{ name: A, retain: false }")},
		"false comes":                      {before: one("{ name: A }"), after: one("{ name: A, retain: false }")},
		"a marked tag goes":                {before: m{p: place + tags + am + b}, after: m{p: place + tags + b}},
		"a marked tag is renamed":          {before: m{p: place + tags + am}, after: m{p: place + tags + bm}},
		"renamed, by an alias":             {before: m{p: "x: &x true\n" + place + tags + "  - { name: A, retain: *x }\n"}, after: m{p: "x: &x true\n" + place + tags + "  - { name: B, retain: *x }\n"}},
		"false, renamed in case":           {before: one("{ name: a, retain: false }"), after: one("{ name: A, retain: true }")},
		"one is, and one isn't":            {before: m{p: place + tags + am + b}, after: m{p: place + tags + a + bm}},
		"one in each file":                 {before: m{p: files + tags + a, more: "- { name: B, retain: false }\n"}, after: m{p: files + tags + am, more: "- { name: B, retain: true }\n"}},
		"quotes":                           {before: one("{ name: A }"), after: one("{ name: A, retain: \"true\" }")},
		"yes":                              {before: one("{ name: A }"), after: one("{ name: A, retain: yes }")},
		"True":                             {before: one("{ name: A }"), after: one("{ name: A, retain: True }")},
		"an anchor":                        {before: one("{ name: A }"), after: one("{ name: A, retain: &x true }")},
		"a YAML tag":                       {before: one("{ name: A }"), after: one("{ name: A, retain: !!bool true }")},
		"an alias":                         {before: m{p: "x: &x true\n" + place + tags + a}, after: m{p: "x: &x true\n" + place + tags + "  - { name: A, retain: *x }\n"}},
		"a merge":                          {before: m{p: "x: &x { retain: true }\n" + place + tags + a}, after: m{p: "x: &x { retain: true }\n" + place + tags + "  - { <<: *x, name: A }\n"}},
		"a tag with an anchor":             {before: m{p: place + tags + a}, after: m{p: place + tags + "  - &x { name: A, retain: true }\n"}},
		"a key spelled another way":        {before: one("{ name: A }"), after: one("{ name: A, Retain: true }")},
		"tags spelled another way":         {before: m{p: place}, after: m{p: place + "Tags:\n" + am}},
		"further down in a tag":            {before: one("{ name: A }"), after: one("{ name: A, x: { retain: true } }")},
		"not on a tag":                     {before: m{p: place}, after: m{p: place + "x:\n" + am}},
		"no name":                          {before: m{p: place}, after: one("{ role: state, retain: true }")},
		"a name for the reader":            {before: m{p: place}, after: one("{ name: \"A. Checked by James\", retain: true }")},
		"renamed in case only":             {before: m{p: place + tags + am}, after: one("{ name: a, role: state, retain: true }")},
		"renamed in case only, no place":   {before: m{p: "name: l\n" + tags + am}, after: m{p: "name: l\n" + tags + "  - { name: a, role: state, retain: true }\n"}},
		"one name twice":                   {before: m{p: place + tags + a}, after: m{p: place + tags + a + am}},
		"one name in two files":            {before: m{p: files + tags + a, more: b}, after: m{p: files + tags + a, more: b + am}},
		"from one file to another":         {before: m{p: files + tags + "  - { name: A, retain: false }\n", more: b}, after: m{p: files, more: b + am}},
		"no place":                         {before: m{p: "name: l\n" + tags + a}, after: m{p: "name: l\n" + tags + am}},
		"another file as its place":        {before: m{p: "retain: { file: x.json }\n" + tags + a}, after: m{p: "retain: { file: x.json }\n" + tags + am}},
		"the place gets a name":            {before: m{p: place + tags + a}, after: m{p: "name: l\nretain: { file: retain.json }\n" + tags + am}},
		"a place that was elsewhere":       {before: m{p: "retain: { file: x.json }\n" + tags + a}, after: m{p: "retain: {}\n" + tags + am}},
		"a file nobody names":              {before: m{p: place, more: a}, after: m{p: place, more: am}},
		"a file that isn't there":          {before: m{p: "tag-files: [x.yaml]\n" + place + tags + a}, after: m{p: "tag-files: [x.yaml]\n" + place + tags + am}},
		"a base that can't be read":        {before: m{p: files, more: "- [\n"}, after: m{p: files + tags + bm, more: "- [\n"}},
		"a base that can be read now":      {before: m{p: files, more: b + "  - [x]\n"}, after: m{p: files, more: bm}},
		"values in the repo":               {before: m{p: place + tags + a, "units/lift/Retain.json": "{}"}, after: m{p: place + tags + am}},
		"nothing after the key, before":    {before: one("{ name: A, retain: }"), after: one("{ name: A, retain: true }")},
		"an anchor that is called true":    {before: m{p: "x: &true true\n" + place + tags + a}, after: m{p: "x: &true true\n" + place + tags + "  - { name: A, retain: *true }\n"}},
		"false in a file that is let go":   {before: m{p: files, more: "- { name: A, retain: false }\n"}, after: m{p: place + tags + am, more: "- { name: A, retain: false }\n"}},
		"new in two files":                 {before: m{p: files, more: b}, after: m{p: files + tags + am, more: b + a}},
		"one name in two spellings":        {before: m{p: place + tags + "  - { name: a }\n"}, after: m{p: place + tags + "  - { name: a }\n" + am}},
		"a base that names a file too few": {before: m{p: "tag-files: [x.yaml]\n" + place + tags + a}, after: m{p: place + tags + am}},
		"a file with marks is let go":      {before: m{p: files + tags + b, more: am}, after: m{p: place + tags + bm}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, main := newRepo(t, c.before)
			got, err := r.ManifestKeys(ctx, main, seed(t, r, main, c.after, nil))
			if err != nil {
				t.Fatal(err)
			}
			line, red := "", false
			for _, k := range got {
				if k.Keeps != "" {
					line = k.Keeps
				} else {
					red = red || strings.Contains(k.Why, "retain")
				}
			}
			if line != c.line || red != (c.line == "" && !c.quiet) || line != "" && len(got) != 1 {
				t.Errorf("%+v", got)
			}
		})
	}
}
