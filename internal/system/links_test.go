package system

import (
	"cmp"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const (
	linkSys  = "version: 1\ninstances: [{ name: a }, { name: b }]\nroles: [{ role: builder, on: a }]\nassign:\n  - { unit: well, on: a }\n  - { unit: scada, on: a }\n"
	linkWell = "name: well\ntags:\n  - { name: Level, role: state }\n  - { name: Pump1, role: state }\n"
	linkFile = `reads:
  - from: well
    prefix: W
    tags:
      - { tag: Level, type: LREAL }
`
	linkScada = "name: scada\ntag-files: [tags/links.yaml]\ntags:\n  - { name: Shown, role: state }\ntasks:\n  - { name: main, program: main.st, scan: 100ms }\n"
	linkProg  = "PROGRAM p\nVAR_EXTERNAL W_Level : LREAL; W__Online : BOOL; Shown : LREAL; END_VAR\nIF W__Online THEN Shown := W_Level; END_IF;\nEND_PROGRAM\n"
)

// linked is a repo in which scada reads well, with more in place of its files; "" takes one away.
func linked(more map[string]string) map[string]string {
	fs := map[string]string{
		"system.yaml": linkSys, "units/well/nautilus.yaml": linkWell, "units/scada/nautilus.yaml": linkScada,
		"units/scada/links.yaml": linkFile, "units/scada/main.st": linkProg, "units/scada/links_manifest.yaml": "group: cuttle\n",
		"units/scada/tags/links.yaml": "- { name: W_Level, role: input }\n- { name: W__Online, role: input }\n",
	}
	maps.Copy(fs, more)
	maps.DeleteFunc(fs, func(_, v string) bool { return v == "" })
	return fs
}

func TestLinks(t *testing.T) {
	typed := strings.Replace(linkFile, "LREAL }", "Pump }", 1) + "types:\n  - { name: Pump, fields: [{ name: Run, type: BOOL }] }\n"
	for name, c := range map[string]struct {
		more map[string]string
		want []string // "id: part of the message", none for a sound repo
	}{
		"sound":              {nil, nil},
		"it doesn't parse":   {map[string]string{"units/scada/links.yaml": "reads: 3\n"}, []string{IDLinks + ": links.yaml", IDUnownedInput + ": W_Level", IDUnownedInput + ": W__Online"}},
		"no such unit":       {map[string]string{"units/scada/links.yaml": strings.Replace(linkFile, "from: well", "from: tank", 1)}, []string{IDLinks + ": it reads tank, and there is no such unit"}},
		"itself":             {map[string]string{"units/scada/links.yaml": strings.NewReplacer("from: well", "from: scada", "Level,", "Shown,").Replace(linkFile), "units/scada/main.st": strings.ReplaceAll(linkProg, "W_Level", "W_Shown")}, []string{IDLinks + ": scada reads its own tags"}},
		"not assigned":       {map[string]string{"system.yaml": strings.Replace(linkSys, "  - { unit: well, on: a }\n", "", 1)}, []string{IDLinks + ": it reads well, which system.yaml assigns to no instance"}},
		"another instance":   {map[string]string{"system.yaml": strings.Replace(linkSys, "well, on: a", "well, on: b", 1)}, []string{IDLinks + ": it reads well, which runs on the instance b, and scada runs on a"}},
		"neither runs":       {map[string]string{"system.yaml": "version: 1\ninstances: [{ name: a }]\nassign: []\n"}, nil},
		"a node of its own":  {map[string]string{"units/well/nautilus.yaml": linkWell + "sparkplug: { broker: \"tcp://127.0.0.1:1883\", group-id: g }\n"}, []string{IDLinks + ": it reads well, whose nautilus.yaml has a sparkplug: section"}},
		"that of the field":  {map[string]string{"units/well/field.yaml": linkWell + "sparkplug: { broker: \"tcp://10.0.0.1:1883\", group-id: g }\n"}, nil},
		"as another unit":    {map[string]string{"units/tank/nautilus.yaml": "name: tank\nsparkplug: { broker: \"tcp://127.0.0.1:9\", group_id: cuttle, edge-node: well }\n"}, []string{IDLinks + ": its sparkplug: section has the group-id cuttle"}},
		"and in the field":   {map[string]string{"units/tank/nautilus.yaml": "name: tank\n", "units/tank/field.yaml": "name: tank\nsparkplug: { broker: \"tcp://10.0.0.1:1883\", group-id: cuttle }\n"}, []string{IDLinks + ": its sparkplug: section has the group-id cuttle"}},
		"in another group":   {map[string]string{"units/tank/nautilus.yaml": "name: tank\nsparkplug: { broker: \"tcp://127.0.0.1:9\", group-id: Cuttle }\n"}, nil},
		"no such tag":        {map[string]string{"units/scada/links.yaml": strings.Replace(linkFile, "Level,", "level,", 1)}, []string{IDLinks + `: neither nautilus.yaml nor a tag file of well declares these tags: "level"`}},
		"declared again":     {map[string]string{"units/scada/nautilus.yaml": strings.Replace(linkScada, "name: Shown", "name: w_level", 1)}, []string{IDLinks + `: these come over the link from well, so nothing else in the unit may declare them. Take them out of nautilus.yaml and the other tag files, or give the link another prefix: "W_Level"`}},
		"kept":               {map[string]string{"units/scada/nautilus.yaml": linkScada + "retain: {}\n", "units/scada/tags/links.yaml": "- { name: W_Level, role: state, retain: true }\n- { name: W__Online, role: input }\n"}, []string{IDLinks + `: a value that comes over a link is never kept over a restart. Take the mark away from: "W_Level"`}},
		"not listed":         {map[string]string{"units/scada/nautilus.yaml": strings.Replace(linkScada, "tag-files: [tags/links.yaml]\n", "", 1)}, []string{IDLinks + ": nautilus.yaml has to list tags/links.yaml"}},
		"not made":           {map[string]string{"units/scada/links_manifest.yaml": ""}, []string{IDLinks + ": links_manifest.yaml isn't there: `cuttle links` makes it"}},
		"its types not made": {map[string]string{"units/scada/links.yaml": typed}, []string{IDLinks + ": links_types.st isn't there"}},
		"with types":         {map[string]string{"units/scada/links.yaml": typed, "units/scada/links_types.st": "TYPE Pump : STRUCT Run : BOOL; END_STRUCT END_TYPE\n"}, nil},

		"only declared":          {map[string]string{"units/scada/main.st": strings.Replace(linkProg, "IF W__Online THEN Shown := W_Level; END_IF;", "Shown := W_Level;", 1)}, []string{IDLinksOnline + ": nothing in scada looks at W__Online"}},
		"only in a comment":      {map[string]string{"units/scada/main.st": strings.Replace(linkProg, "IF W__Online THEN Shown := W_Level; END_IF;", "Shown := W_Level; (* W__Online *)", 1)}, []string{IDLinksOnline + ": nothing"}},
		"a screen isn't enough":  {map[string]string{"units/scada/main.st": strings.Replace(linkProg, "IF W__Online THEN Shown := W_Level; END_IF;", "Shown := W_Level;", 1), "units/scada/over.mimic.json": `{"canvas":{"width":160,"height":90},"tag":"W__Online"}`}, []string{IDLinksOnline + ": nothing"}},
		"a screen for screens":   {map[string]string{"units/scada/main.st": "PROGRAM p\nEND_PROGRAM\n", "units/scada/over.mimic.json": `{"canvas":{"width":160,"height":90},"tag":"W__Online"}`}, nil},
		"nothing looks at all":   {map[string]string{"units/scada/main.st": "PROGRAM p\nEND_PROGRAM\n"}, []string{IDLinksOnline + ": nothing"}},
		"another writing of it":  {map[string]string{"units/scada/main.st": strings.Replace(linkProg, "IF W__Online", "IF w__ONLINE", 1)}, nil},
		"a test isn't the logic": {map[string]string{"units/scada/main.st": "PROGRAM p\nEND_PROGRAM\n", "units/scada/x_test.yaml": "- W__Online\n"}, []string{IDLinksOnline + ": nothing"}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := repo(t, linked(c.more))
			fs, err := CheckChange(dir, Change{Unkept: map[string]Marks{}})
			if err != nil {
				t.Fatal(err)
			}
			holds(t, fs, c.want)
		})
	}
}

// holds is whether fs are the findings of want, each once.
func holds(t *testing.T, fs []Finding, want []string) {
	t.Helper()
	var got []string
	for _, f := range fs {
		if f.ID == IDLinksRead {
			if !f.Note {
				t.Errorf("no note: %v", f)
			}
			continue // TestLinksOnTheCard
		}
		got = append(got, f.ID+": "+f.Message)
		if f.Warning != (f.ID == IDLinksOnline || f.ID == IDUnownedInput || f.ID == IDLinksCut || f.ID == IDLinksBroken) {
			t.Errorf("a warning, or none: %v", f)
		}
	}
	left := slices.Clone(got)
	for _, w := range want {
		id, part, _ := strings.Cut(w, ": ")
		i := slices.IndexFunc(left, func(g string) bool { return strings.HasPrefix(g, id+": ") && strings.Contains(g, part) })
		if i < 0 {
			t.Errorf("no %q in %q", w, got)
			continue
		}
		left = slices.Delete(left, i, i+1)
	}
	if len(left) > 0 {
		t.Errorf("more than wanted: %q", left)
	}
}

// Both ends of a link in one change: the units restart one after another.
func TestLinksGoInTwoRequests(t *testing.T) {
	const noRead = "units/scada/links.yaml"
	bare := map[string]string{noRead: "", "units/scada/links_manifest.yaml": "", "units/scada/tags/links.yaml": "",
		"units/scada/nautilus.yaml": strings.Replace(linkScada, "tag-files: [tags/links.yaml]\n", "", 1), "units/scada/main.st": "PROGRAM p\nEND_PROGRAM\n"}
	with := func(a map[string]string, k, v string) map[string]string {
		out := maps.Clone(a)
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
		return out
	}
	noLevel := strings.Replace(linkWell, "  - { name: Level, role: state }\n", "", 1)
	const later = IDLinksLater + `: these tags of well are new with this change. First a request that adds them to well, and once that one is applied, another one that reads them: "Level"`
	const sooner = IDLinksLater + ": the unit scada reads tags of well that this change takes away. First a request that takes them out of units/scada/links.yaml, and once that one is applied, another one that takes the tags away: \"Level\""
	for name, c := range map[string]struct {
		before, after map[string]string
		want          []string
	}{
		"a tag that was there":         {bare, nil, nil},
		"a tag that is new":            {with(bare, "units/well/nautilus.yaml", noLevel), nil, []string{later}},
		"a unit that is new":           {with(bare, "units/well/nautilus.yaml", ""), nil, []string{later}},
		"a unit that couldn't be read": {with(bare, "units/well/nautilus.yaml", "a: b\na: c\n"), nil, nil},
		"the read goes":                {nil, bare, nil},
		"the tag goes under it":        {nil, with(nil, "units/well/nautilus.yaml", noLevel), []string{sooner}},
		"both go at once":              {nil, with(bare, "units/well/nautilus.yaml", noLevel), []string{sooner}},
		"the tag goes after the read":  {bare, with(bare, "units/well/nautilus.yaml", noLevel), nil},
	} {
		t.Run(name, func(t *testing.T) {
			was, err := LinksOf(repo(t, linked(c.before)))
			if err != nil {
				t.Fatal(err)
			}
			after := repo(t, linked(c.after))
			fs, err := CheckChange(after, Change{Unkept: map[string]Marks{}, Links: was})
			if err != nil {
				t.Fatal(err)
			}
			holds(t, fs, c.want)
			fs, err = CheckChange(after, Change{Unkept: map[string]Marks{}}) // a revert, say
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range fs {
				if f.ID == IDLinksLater {
					t.Errorf("what was before isn't known: %v", f)
				}
			}
		})
	}
	// The owner's folder goes, and the links.yaml with it.
	was, err := LinksOf(repo(t, linked(nil)))
	if err != nil {
		t.Fatal(err)
	}
	fs, err := CheckChange(repo(t, linked(with(with(bare, "units/well/nautilus.yaml", ""), "system.yaml", strings.Replace(linkSys, "  - { unit: well, on: a }\n", "", 1)))), Change{Unkept: map[string]Marks{}, Links: was})
	if err != nil {
		t.Fatal(err)
	}
	holds(t, fs, []string{sooner})
}

func TestALinkedTagIsReadWhereItIs(t *testing.T) {
	dir := repo(t, linked(map[string]string{
		"system.yaml":               linkSys + "  - { unit: far, on: a }\n",
		"units/far/nautilus.yaml":   "name: far\ntag-files: [tags/links.yaml]\n",
		"units/far/links.yaml":      strings.NewReplacer("from: well", "from: scada", "prefix: W", "prefix: S", "Level,", "W_Level,").Replace(linkFile),
		"units/far/tags/links.yaml": "[]\n", "units/far/links_manifest.yaml": "group: cuttle\n", "units/far/a.mimic.json": `{"canvas":{"width":160,"height":90},"tag":"S__Online"}`,
	}))
	fs, err := CheckChange(dir, Change{Unkept: map[string]Marks{}})
	if err != nil {
		t.Fatal(err)
	}
	holds(t, fs, []string{IDLinks + `: scada itself reads these over a link. Read them from the unit that has them: "W_Level"`})
	if got, sure, err := Readers(dir, "well"); err != nil || !sure || !slices.Equal(got, []string{"scada"}) {
		t.Errorf("readers %v, %v, %v", got, sure, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "units/far/links.yaml"), []byte("reads: 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, sure, _ := Readers(dir, "well"); sure {
		t.Error("a unit whose links.yaml can't be read may be a reader too")
	}
}

// What the person who approves gets to see: what the change makes a unit read, and that nothing
// looks whether the owner answers. Neither comes again with each later request.
func TestLinksOnTheCard(t *testing.T) {
	blind := map[string]string{"units/scada/main.st": "PROGRAM p\nEND_PROGRAM\n"}
	two := maps.Clone(blind)
	two["units/scada/links.yaml"] = linkFile + "      - { tag: Pump1, type: BOOL }\n"
	for name, c := range map[string]struct {
		before, after map[string]string
		read          string // part of the note, "" for none
		online        string // "warning", "note" or ""
	}{
		"new":              {map[string]string{"units/scada/links.yaml": ""}, blind, `with this change scada reads 1 tag of well over a link`, "warning"},
		"one more tag":     {blind, two, `scada reads 2 tags of well over a link. Any program on the machine can publish as well, so no logic that protects people or equipment may go by them. They are: "Level", "Pump1"`, "note"},
		"as it was":        {blind, blind, "", "note"},
		"the look is gone": {nil, blind, "", "warning"},
		"sound, as it was": {nil, nil, "", ""},
	} {
		was, err := LinksOf(repo(t, linked(c.before)))
		if err != nil {
			t.Fatal(err)
		}
		fs, err := CheckChange(repo(t, linked(c.after)), Change{Unkept: map[string]Marks{}, Links: was})
		if err != nil {
			t.Fatal(err)
		}
		read, online := "", ""
		for _, f := range fs {
			switch {
			case f.ID == IDLinksRead && f.Note:
				read = f.Message
			case f.ID == IDLinksOnline && f.Note:
				online = "note"
			case f.ID == IDLinksOnline && f.Warning:
				online = "warning"
			default:
				t.Errorf("%s: %v", name, f)
			}
		}
		if online != c.online || (read == "") != (c.read == "") || !strings.Contains(read, c.read) {
			t.Errorf("%s: %q, %q", name, online, read)
		}
	}
}

// The agent's `cuttle check` goes by the same facts as the gate.
func TestGivenHasTheLinks(t *testing.T) {
	dir := repo(t, linked(nil))
	g, err := GivenOf(dir, "v1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "given.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	back, err := ReadGiven(p)
	if err != nil {
		t.Fatal(err)
	}
	was, err := LinksOf(dir)
	if err != nil {
		t.Fatal(err)
	}
	if ch := back.Change(dir); !reflect.DeepEqual(ch.Links, was) || was.Files["scada"].Reads[0].Tags[0].Tag != "Level" || !slices.Equal(was.Tags["well"], []string{"Level", "Pump1"}) {
		t.Errorf("%+v, want %+v", ch.Links, was)
	}
}

// A revert that breaks a link has a warning that names reader, tag and owner. What it leaves holds
// up no later change, and nothing new hides behind it.
func TestABrokenLinkHoldsUpNoRevert(t *testing.T) {
	two := map[string]string{"units/scada/links.yaml": linkFile + "      - { tag: Pump1, type: BOOL }\n"}
	without := func(files map[string]string, names ...string) map[string]string {
		out, well := maps.Clone(files), linkWell
		for _, n := range names {
			out["units/well/nautilus.yaml"] = strings.Replace(well, "  - { name: "+n+", role: state }\n", "", 1)
			if out["units/well/nautilus.yaml"] == well {
				t.Fatalf("the well has no line for %s", n)
			}
			well = out["units/well/nautilus.yaml"]
		}
		return out
	}
	const none = "neither nautilus.yaml nor a tag file of well declares these tags: "
	cut := func(tag string) string { return IDLinksCut + ": units/scada: " + none + `"` + tag + `"` }
	look := func(dir string, ch Change, want ...string) {
		t.Helper()
		ch.Unkept = map[string]Marks{}
		fs, err := CheckChange(dir, ch)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fs {
			if (f.ID == IDLinksCut || f.ID == IDLinksBroken) != (f.Warning && !f.Note) {
				t.Errorf("%+v", f)
			}
			if pair := f.Warning && strings.Contains(f.Message, none); pair != (f.Warning && f.Reader == "scada" && f.Owner == "well") || !pair && f.Warning && f.Reader+f.Owner != "" {
				t.Errorf("its units: %q, %q of %+v", f.Reader, f.Owner, f)
			}
		}
		holds(t, fs, want)
	}
	broken := repo(t, linked(without(two, "Level")))
	old := func(tag string) string { return strings.Replace(cut(tag), IDLinksCut, IDLinksBroken, 1) }
	look(broken, Change{Revert: true}, cut("Level"))
	look(broken, Change{}, IDLinks+": "+none+`"Level"`)
	was, err := LinksOf(broken)
	if err != nil {
		t.Fatal(err)
	}
	look(broken, Change{Links: was}, old("Level"))
	// A later revert doesn't ask about what was so before it, only about what it breaks itself.
	both := repo(t, linked(without(two, "Level", "Pump1")))
	look(broken, Change{Links: was, Revert: true}, old("Level"))
	look(both, Change{Links: was, Revert: true}, old("Level"), cut("Pump1"))
	moved := maps.Clone(two)
	moved["units/well/nautilus.yaml"] = ""
	look(repo(t, linked(moved)), Change{Links: was, Revert: true}, IDLinksCut+": units/scada: it reads well, and there is no such unit", "cuttle/unit-missing: ")
	look(repo(t, linked(two)), Change{Links: was}) // the well has it again: that mends it
	look(repo(t, linked(without(two, "Level", "Pump1"))), Change{Links: was}, old("Level"), IDLinksLater+": the unit scada reads tags of well that this change takes away")
	if was, err = LinksOf(repo(t, linked(without(two, "Level", "Pump1")))); err != nil {
		t.Fatal(err)
	}
	look(broken, Change{Links: was}, old("Level")) // one of two is mended
	look(broken, Change{Links: was, Revert: true}, old("Level"))
	look(both, Change{Links: was}, old("Level"), old("Pump1"))
	// So it is with the other findings that name tags.
	again := func(names ...string) map[string]string {
		out := maps.Clone(two)
		for _, n := range names {
			out["units/scada/nautilus.yaml"] = cmp.Or(out["units/scada/nautilus.yaml"], linkScada)
			out["units/scada/nautilus.yaml"] = strings.Replace(out["units/scada/nautilus.yaml"], "tags:\n", "tags:\n  - { name: "+n+", role: state }\n", 1)
		}
		return out
	}
	if was, err = LinksOf(repo(t, linked(again("W_Level", "W_Pump1")))); err != nil {
		t.Fatal(err)
	}
	const twice = "these come over the link from well, so nothing else in the unit may declare them. Take them out of nautilus.yaml and the other tag files, or give the link another prefix: "
	look(repo(t, linked(again("W_Level"))), Change{Links: was, Revert: true}, IDLinksBroken+": units/scada: "+twice+`"W_Level"`)
}

// Of a links.yaml that can't be read nothing is known but its files: a change that touches one of
// them doesn't pass as the fault that was there.
func TestAnUnreadableLinksFileIsTheOldFaultOnlyUntouched(t *testing.T) {
	bad := strings.Replace(linkFile, "    tags:", "    wrong: 1\n    tags:", 1)
	before := map[string]string{"units/scada/links.yaml": bad}
	was, err := LinksOf(repo(t, linked(before)))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		file, text string
		old        bool
	}{
		"nothing":       {"units/scada/links.yaml", bad, true},
		"another unit":  {"units/well/nautilus.yaml", linkWell + "  - { name: More, role: state }\n", true},
		"the links":     {"units/scada/links.yaml", strings.Replace(bad, "prefix: W", "prefix: V", 1), false},
		"the manifest":  {"units/scada/links_manifest.yaml", "group: cuttle\nnodes: []\n", false},
		"none any more": {"units/scada/links_manifest.yaml", "", false},
		"the tags":      {"units/scada/tags/links.yaml", "- { name: W_Level, role: input }\n", false},
		"new types":     {"units/scada/links_types.st", "TYPE\nEND_TYPE\n", false},
	} {
		for _, revert := range []bool{false, true} {
			after := maps.Clone(before)
			after[c.file] = c.text
			fs, err := CheckChange(repo(t, linked(after)), Change{Unkept: map[string]Marks{}, Links: was, Revert: revert})
			if err != nil {
				t.Fatal(err)
			}
			want := IDLinks
			if revert {
				want = IDLinksCut
			}
			if c.old {
				want = IDLinksBroken
			}
			if !slices.ContainsFunc(fs, func(f Finding) bool { return f.ID == want && strings.Contains(f.Message, "wrong") }) {
				t.Errorf("%s, a revert %v: no %s in %v", name, revert, want, fs)
			}
			if n := len(slices.DeleteFunc(slices.Clone(fs), func(f Finding) bool { return !strings.Contains(f.Message, "wrong") })); n != 1 {
				t.Errorf("%s: said %d times", name, n)
			}
		}
	}
}

// The card of a revert says what a unit reads again with it.
func TestARevertSaysWhatIsReadAgain(t *testing.T) {
	was, err := LinksOf(repo(t, linked(map[string]string{"units/scada/links.yaml": ""})))
	if err != nil {
		t.Fatal(err)
	}
	fs, err := CheckChange(repo(t, linked(nil)), Change{Unkept: map[string]Marks{}, Links: was, Revert: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 1 || fs[0].ID != IDLinksRead || !fs[0].Note || !strings.Contains(fs[0].Message, "scada reads 1 tag of well") {
		t.Errorf("%+v", fs)
	}
}
