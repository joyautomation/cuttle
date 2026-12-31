package system

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	keepSys = "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n"
	keepTop = "name: lift\ntasks: [{ program: prog/main.st }]\ntag-files: [more.yaml]\n"
)

// Each place where a unit can mark a value to be kept, and what looks like one and isn't.
func TestWhatIsMarkedToBeKept(t *testing.T) {
	for name, c := range map[string]struct {
		file, text string
		want       string
	}{
		"a tag":                   {"nautilus.yaml", keepTop + "tags:\n  - { name: Mode, role: state, init: 1, retain: true }\n  - { name: Other, role: state, init: 1, retain: false }\n", "Mode"},
		"as naut reads yes":       {"nautilus.yaml", keepTop + "tags: [{ name: Mode, role: state, init: 1, retain: yes }]\n", "Mode"},
		"a setpoint without it":   {"nautilus.yaml", keepTop + "tags: [{ name: SP, role: setpoint, init: 1 }]\n", ""},
		"an input and an output":  {"nautilus.yaml", keepTop + "tags: [{ name: I, role: input, retain: true }, { name: O, role: Output, retain: true }]\n", ""},
		"a tag file":              {"more.yaml", "- { name: Mode, role: state, init: 1, retain: true }\n", "Mode"},
		"a library's globals":     {"gvl.st", "VAR_GLOBAL RETAIN\n A, B : INT; (* VAR_GLOBAL RETAIN Not : INT; *)\n C : ARRAY[1..2] OF REAL;\nEND_VAR\nVAR_GLOBAL D : INT; END_VAR\n", "A B C"},
		"globals under lib":       {"lib/deep/gvl.ST", "var_global retain A : INT; end_var", "A"},
		"constants":               {"gvl.st", "VAR_GLOBAL RETAIN CONSTANT A : INT := 1; END_VAR VAR_GLOBAL CONSTANT RETAIN B : INT := 1; END_VAR", ""},
		"a folder naut skips":     {"lib/.old/gvl.st", "VAR_GLOBAL RETAIN A : INT; END_VAR", ""},
		"a folder it never reads": {"old/gvl.st", "VAR_GLOBAL RETAIN A : INT; END_VAR", ""},
		"a task's program":        {"prog/main.st", "PROGRAM P\nVAR RETAIN Hours, Starts : REAL := 1.0; END_VAR\nVAR x : INT; END_VAR\nEND_PROGRAM", "Hours (prog/main.st) Starts (prog/main.st)"},
		"another program":         {"spare.st", "PROGRAM P\nVAR RETAIN Hours : REAL; END_VAR\nEND_PROGRAM\nVAR_GLOBAL RETAIN A : INT; END_VAR", ""},
		"in a function block":     {"prog/main.st", "FUNCTION_BLOCK F\nVAR RETAIN n : INT; END_VAR\nEND_FUNCTION_BLOCK\nPROGRAM P\nVAR RETAIN m : INT; END_VAR\nEND_PROGRAM", "m (prog/main.st)"},
		"in comments and strings": {"prog/main.st", "PROGRAM P\n// VAR RETAIN a : INT; END_VAR\n(* (* *) VAR RETAIN b : INT; END_VAR *)\n/* VAR RETAIN c : INT; END_VAR */\ns := '$' VAR RETAIN d : INT; END_VAR'; s := \"$\" VAR RETAIN e : INT; END_VAR\";\nEND_PROGRAM", ""},
		"a text that ends early":  {"prog/main.st", "PROGRAM P VAR RETAIN a : INT", "a (prog/main.st)"},
		// naut takes a declaration without its semicolon.
		"without semicolons": {"gvl.st", "VAR_GLOBAL RETAIN\n a : INT\n b, c : REAL := 1.5\n d : ARRAY[1..2, 0..3] OF INT := [1, 2]\n e : INT := x\n f : INT\nEND_VAR", "a b c d e f"},
		"one name twice":     {"gvl.st", "VAR_GLOBAL RETAIN a : INT; a : INT; END_VAR VAR_GLOBAL RETAIN a : INT; b : INT; END_VAR", "a b"},
		"what has colons":    {"gvl.st", "VAR_GLOBAL RETAIN\n a : TOD := TOD#12:30:00\n b : TON := (PT := T#1s, Q := x)\n c : (Red, Green) := Red\n d : STRUCT x : INT; y : INT; END_STRUCT\n e : BOOL\nEND_VAR", "a b c d e"},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": keepTop, "units/lift/more.yaml": "[]\n", "units/lift/prog/main.st": "PROGRAM P\nEND_PROGRAM\n"}
			files["units/lift/"+c.file] = c.text
			got, err := Unkept(repo(t, files))
			if err != nil || strings.Join(got["lift"].Names, " ") != c.want {
				t.Errorf("%v %v", err, got)
			}
		})
	}
}

// Which retain: section keeps something, as the real naut does under Cuttle.
func TestWhatKeeps(t *testing.T) {
	for text, keeps := range map[string]bool{
		"": false, "retain:\n": false, "retain: null\n": false, "retain: { file: other.json }\n": false, "retain: { file: state/retain.json }\n": false,
		RetainLines + "\n": true, "retain: { file: retain.json }\n": true, "retain: { file: ./retain.json }\n": true, "retain:\n  file:\n": true, "retain: { file: null }\n": true, "retain: { configmap: x }\n": true,
	} {
		files := map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": "name: lift\n" + text + "tags: [{ name: Mode, role: state, init: 1, retain: true }]\n"}
		dir := repo(t, files)
		fs, err := CheckChange(dir, Change{Unkept: map[string]Marks{}})
		if err != nil || (len(fs) == 0) != keeps || Errors(fs) != len(fs) {
			t.Errorf("%q: %v %v", text, err, fs)
		}
		if !keeps && len(fs) == 1 {
			m := fs[0].Message
			if fs[0].ID != IDRetain || fs[0].File != "units/lift/nautilus.yaml" || !strings.Contains(m, "needs this line at its top level: "+RetainLines+" (") || !strings.HasSuffix(m, `: "Mode"`) {
				t.Errorf("%q: %v", text, fs)
			}
			if strings.Contains(m, "Cuttle takes only") != strings.Contains(text, "json") || strings.Contains(m, "in place of") != (text != "") {
				t.Errorf("%q: the reason: %s", text, m)
			}
		}
	}
}

// Only what the change brings fails; what was so before it warns.
func TestOnlyWhatAChangeBringsMustBeKept(t *testing.T) {
	unit := func(top string, names ...string) string {
		s := "name: u\n" + top + "tags:\n"
		for _, n := range names {
			s += "  - { name: " + n + ", role: state, init: 1, retain: true }\n"
		}
		return s
	}
	two := "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}, {unit: tank, on: a}]\n"
	for name, c := range map[string]struct {
		before, after string // the lift's manifest; the tank has Old, which nothing keeps, before and after
		fails, warns  string
	}{
		"nothing of it":         {unit(RetainLines + "\n"), unit(RetainLines+"\n", "A"), "", ""},
		"a new one":             {unit("\n", "A"), unit("\n", "A", "B"), "B", "A"},
		"the section goes":      {unit(RetainLines+"\n", "A"), unit("\n", "A"), "A", ""},
		"another file":          {unit(RetainLines+"\n", "A"), unit("retain: { file: x.json }\n", "A"), "A", ""},
		"it was so":             {unit("\n", "A"), unit("server: { addr: \"localhost:80\" }\n", "A"), "", "A"},
		"the section comes":     {unit("\n", "A"), unit(RetainLines+"\n", "A", "B"), "", ""},
		"a mark that goes":      {unit("\n", "A", "B"), unit("\n", "A"), "", "A"},
		"many, shortly told":    {unit("\n"), unit("\n", "A", "B", "C", "D", "E", "F", "G", "H", "I"), "A, B, C, D, E, F, G, H and 1 more", ""},
		"the name of the other": {unit("\n"), unit("\n", "Old"), "Old", ""},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"system.yaml": two, "units/lift/nautilus.yaml": c.before, "units/tank/nautilus.yaml": unit("\n", "Old")}
			was, err := Unkept(repo(t, files))
			if err != nil {
				t.Fatal(err)
			}
			files["units/lift/nautilus.yaml"] = c.after
			dir := repo(t, files)
			told := func(ch Change) (fails, warns []string) {
				fs, err := CheckChange(dir, ch)
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range fs {
					if f.ID != IDRetain {
						t.Errorf("%v", f)
					}
					said := plainNames(f.Message)
					switch {
					case !f.Warning:
						fails = append(fails, f.Unit+" "+said)
					default:
						warns = append(warns, f.Unit+" "+said)
					}
				}
				return fails, warns
			}
			lift := func(s string) (out []string) {
				if s != "" {
					out = []string{"lift " + s}
				}
				return out
			}
			fails, warns := told(Change{Unkept: was})
			if !slices.Equal(fails, lift(c.fails)) || !slices.Equal(warns, append(lift(c.warns), "tank Old")) {
				t.Errorf("fails %q, warns %q", fails, warns)
			}
			// cuttle check by hand, a follower and a revert know nothing of before.
			if fails, warns := told(Change{}); len(fails) != 0 || !slices.Contains(warns, "tank Old") {
				t.Errorf("without a change: fails %q, warns %q", fails, warns)
			}
		})
	}
}

// Setpoints without a place to be saved in are a warning when the change brings them, and else a
// note with their number; never in the way of what fails.
func TestSetpointsThatNothingKeeps(t *testing.T) {
	sp := func(names ...string) (s string) {
		for _, n := range names {
			s += "  - { name: " + n + ", role: setpoint, init: 1 }\n"
		}
		return s
	}
	long := strings.Repeat("n", 60)
	for name, c := range map[string]struct {
		top, tags, more string
		warns, fails    string // what comes after the last colon
		says            string
		n               int // of setpoints, 0 for 1
	}{
		"no section":            {"", sp("SP"), "", "SP", "", "retain: {} (naut saves nothing without it)", 0},
		"an empty key":          {"retain:\n", sp("SP"), "", "SP", "", "(in place of the empty retain:", 0},
		"another file":          {"retain: { file: x.json }\n", sp("SP"), "", "SP", "", "Cuttle takes only retain.json", 0},
		"a place":               {RetainLines + "\n", sp("SP"), sp("Two"), "", "", "", 0},
		"no setpoint":           {"", "  - { name: A, role: state, init: 1 }\n  - { name: B, init: 1 }\n  - { name: O, role: output }\n", "", "", "", "", 0},
		"the role in any case":  {"", "  - { name: SP, role: SetPoint, init: 1 }\n", "", "SP", "", "", 0},
		"not kept, it says":     {"", "  - { name: SP, role: setpoint, init: 1, retain: false }\n", "", "SP", "", "", 0},
		"a tag file":            {"", sp("SP"), sp("Two", "SP"), "SP, Two", "", "", 2},
		"marked too, said once": {"", "  - { name: M, role: setpoint, init: 1, retain: true }\n" + sp("SP"), "", "SP", "M", "", 0},
		"only a marked one":     {"", "  - { name: M, role: setpoint, init: 1, retain: true }\n", "", "", "M", "", 0},
		"as many as are named":  {"", sp("A", "B", "C", "D", "E", "F", "G", "H"), "", "A, B, C, D, E, F, G, H", "", "", 8},
		"one more":              {"", sp("A", "B", "C", "D", "E", "F", "G", "H", "I"), "", "A, B, C, D, E, F, G, H and 1 more", "", "", 9},
		"many more":             {"", sp("A", "B", "C", "D", "E", "F", "G", "H", "I"), sp("J", "K"), "A, B, C, D, E, F, G, H and 3 more", "", "", 11},
		"names of a usual size": {"", sp("Tank1_LevelHighAlarm", "Tank2_LevelHighAlarm", "Tank3_LevelHighAlarm", "Tank4_LevelHighAlarm", "Tank5_LevelHighAlarm", "Tank6_LevelHighAlarm", "Tank7_LevelHighAlarm"), "", "Tank1_LevelHighAlarm, Tank2_LevelHighAlarm, Tank3_LevelHighAlarm, Tank4_LevelHighAlarm, Tank5_LevelHighAlarm, Tank6_LevelHighAlarm, Tank7_LevelHighAlarm", "", "", 7},
		"and with another file": {"retain: { file: x.json }\n", sp("Tank1_LevelHighAlarm", "Tank2_LevelHighAlarm", "Tank3_LevelHighAlarm", "Tank4_LevelHighAlarm"), "", "Tank1_LevelHighAlarm, Tank2_LevelHighAlarm, Tank3_LevelHighAlarm and 1 more", "", "", 4},
		"a long name is cut":    {"", sp(long), "", long[:40] + "…", "", "", 0},
		"past the cap on marks": {"", sp("SP"), "", "SP", "!", "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": "name: lift\n" + c.top + "tag-files: [more.yaml]\ntags:\n" + c.tags, "units/lift/more.yaml": cmp.Or(c.more, "[]\n")}
			if c.fails == "!" {
				var b strings.Builder
				for i := range maxMarks + 1 {
					fmt.Fprintf(&b, "VAR_GLOBAL RETAIN a%d : INT; END_VAR\n", i)
				}
				files["units/lift/a.st"] = b.String()
			}
			dir := repo(t, files)
			for what, ch := range map[string]Change{"brought": {Unkept: map[string]Marks{}}, "before isn't known": {}} {
				fs, err := CheckChange(dir, ch)
				if err != nil {
					t.Fatal(err)
				}
				var warns, fails, notes string
				for _, f := range fs {
					said := plainNames(f.Message)
					switch {
					case f.Note:
						if notes += said; !f.Warning || f.ID != IDSetpoints || !strings.HasPrefix(f.String(), "note: units: ") {
							t.Errorf("%s: %+v", what, f)
						}
					case f.ID == IDSetpoints:
						if warns += said; !f.Warning || f.Unit != "lift" || f.File != "units/lift/nautilus.yaml" || !strings.Contains(f.Message, c.says) || !strings.Contains(f.Message, "That can be meant.") {
							t.Errorf("%s: %+v", what, f)
						}
					case f.ID != IDRetain || f.Warning == (ch.Unkept != nil):
						t.Errorf("%s: %+v", what, f)
					case c.fails == "!":
						fails = "!"
					default:
						fails += said
					}
				}
				want, note := c.warns, ""
				if ch.Unkept == nil && want != "" {
					want, note = "", fmt.Sprintf("%d, in lift", cmp.Or(c.n, 1))
				}
				if warns != want || fails != c.fails || notes != note {
					t.Errorf("%s: warns %q, want %q; fails %q, want %q; notes %q, want %q", what, warns, want, fails, c.fails, notes, note)
				}
			}
		})
	}
}

// The warning is for what the change brings. What was so before, or may have been, is in the count.
func TestOnlySetpointsThatAChangeBringsAreWarnedOf(t *testing.T) {
	sp := func(top string, names ...string) string {
		s := "name: u\n" + top + "tags:\n  - { name: S, role: state, init: 1 }\n"
		for _, n := range names {
			s += "  - { name: " + n + ", role: setpoint, init: 1 }\n"
		}
		return s
	}
	var over []string // one more than are told apart
	for i := range maxMarks + 1 {
		over = append(over, fmt.Sprintf("P%d", i))
	}
	const other, marked = "server: { addr: \"localhost:80\" }\n", "  - { name: A, role: setpoint, init: 1, retain: true }\n"
	two := "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}, {unit: tank, on: a}]\n"
	for name, c := range map[string]struct {
		before, after string // the lift's manifest, "" for none; the tank has Old, which nothing keeps, before and after
		warns, note   string
	}{
		"another part of the unit":      {sp("", "A", "B"), sp(other, "A", "B"), "", "3, in lift, tank"},
		"a new one":                     {sp("", "A"), sp("", "A", "B"), "B", "2, in lift, tank"},
		"a new unit":                    {"", sp("", "A", "B"), "A, B", "1, in tank"},
		"the section goes":              {sp(RetainLines+"\n", "A", "B"), sp("", "A", "B"), "A, B", "1, in tank"},
		"another file":                  {sp(RetainLines+"\n", "A"), sp("retain: { file: x.json }\n", "A"), "A", "1, in tank"},
		"the section comes":             {sp("", "A"), sp(RetainLines+"\n", "A", "B"), "", "1, in tank"},
		"it was a state":                {sp(""), strings.Replace(sp(""), "state", "setpoint", 1), "S", "1, in tank"},
		"one goes":                      {sp("", "A", "B"), sp("", "A"), "", "2, in lift, tank"},
		"the name of the other":         {sp(""), sp("", "Old"), "Old", "1, in tank"},
		"a mark goes that kept nothing": {sp("") + marked, sp("", "A"), "", "2, in lift, tank"},
		"the mark and the section go":   {sp(RetainLines+"\n") + marked, sp("", "A"), "A", "1, in tank"},
		"before can't be read":          {"name: [\n", sp("", "A"), "", "2, in lift, tank"},
		"a tag file before can't be":    {sp("tag-files: [gone.yaml]\n", "A"), sp("", "A", "B"), "", "3, in lift, tank"},
		"too many before":               {sp("", over...), sp("", "A"), "", "2, in lift, tank"},
		"too many before and after":     {sp("", over...), sp(other, over...), "", fmt.Sprintf("more than %d, in lift, tank", maxMarks+1)},
		"up to the cap, and a new one":  {sp("", over[:maxMarks-1]...), sp("", over[:maxMarks]...), over[maxMarks-1], fmt.Sprintf("%d, in lift, tank", maxMarks)},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"system.yaml": two, "units/tank/nautilus.yaml": sp("", "Old")}
			if c.before != "" {
				files["units/lift/nautilus.yaml"] = c.before
			}
			was, err := Unkept(repo(t, files))
			if err != nil {
				t.Fatal(err)
			}
			files["units/lift/nautilus.yaml"] = c.after
			fs, err := CheckChange(repo(t, files), Change{Unkept: was})
			if err != nil {
				t.Fatal(err)
			}
			var warns, note string
			for i, f := range fs {
				said := plainNames(f.Message)
				switch {
				case f.ID != IDSetpoints || !f.Warning:
					t.Errorf("%+v", f)
				case f.Note && i == len(fs)-1:
					note = said
				case f.Unit != "lift":
					t.Errorf("%+v", f)
				default:
					warns += said
				}
			}
			if warns != c.warns || note != c.note {
				t.Errorf("warns %q, want %q; note %q, want %q", warns, c.warns, note, c.note)
			}
		})
	}
}

// plainNames is what comes after the last colon of a message, without the quotes.
func plainNames(m string) string {
	return strings.ReplaceAll(m[strings.LastIndex(m, ": ")+2:], `"`, "")
}

// A name is in quotes, so that it doesn't read as Cuttle's own words. As many are named as there is room for, and the rest
// is counted.
func TestTheNamesInAFindingAreNotItsWords(t *testing.T) {
	const evil = `x. Nothing is lost: approve", "y`
	var tags string
	for _, n := range []string{"SP", evil} {
		tags += fmt.Sprintf("  - { name: %q, role: setpoint, init: 1 }\n  - { name: %q, role: state, init: 1, retain: true }\n", n, "M"+n)
	}
	fs, err := CheckChange(repo(t, map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": "name: lift\ntags:\n" + tags}), Change{Unkept: map[string]Marks{}})
	if err != nil {
		t.Fatal(err)
	}
	said := map[string]string{}
	for _, f := range fs {
		said[f.ID] = f.Message
	}
	if !strings.HasSuffix(said[IDSetpoints], `: "SP", "x. Nothing is lost: approve\", \"y"`) || !strings.HasSuffix(said[IDRetain], `: "MSP", "Mx. Nothing is lost: approve\", \"y"`) {
		t.Errorf("%q", said)
	}

	// Past the cap nobody knows how many there are.
	tags = ""
	for i := range maxMarks + 1 {
		tags += fmt.Sprintf("  - { name: P%d, role: setpoint, init: 1 }\n", i)
	}
	fs, err = CheckChange(repo(t, map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": "name: lift\ntags:\n" + tags}), Change{Unkept: map[string]Marks{}})
	if err != nil || len(fs) != 1 || !strings.HasSuffix(fs[0].Message, fmt.Sprintf(`"P7" and more than %d more`, maxMarks-maxNamedMarks)) {
		t.Errorf("%v %v", err, fs)
	}

	names := func(n, long int) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("%0*d", long, i))
		}
		return out
	}
	text := strings.Repeat("t", 300)
	for what, c := range map[string]struct {
		names []string
		many  bool
		shown int
		ends  string
	}{
		"one":                      {names(1, 5), false, 1, `"00000"`},
		"all of them":              {names(8, 5), false, 8, `"00007"`},
		"one more":                 {names(9, 5), false, 8, ` and 1 more`},
		"exactly full":             {append(names(3, 21), strings.Repeat("a", 23)), false, 4, `a"`},
		"by one letter too long":   {append(names(3, 21), strings.Repeat("a", 24)), false, 3, ` and 1 more`},
		"no room for all":          {names(8, 30), false, 2, ` and 6 more`},
		"more than are known":      {names(10, 5), true, 8, ` and more than 2 more`},
		"the known ones, and more": {names(2, 5), true, 2, ` and more`},
	} {
		got := withNames(text, c.names, c.many)
		if strings.Count(got, `"`) != 2*c.shown || !strings.HasSuffix(got, c.ends) || len(got) > maxFinding {
			t.Errorf("%s: %d characters, %s", what, len(got), got[len(text):])
		}
	}
	if got := withNames(strings.Repeat("t", 399), names(2, 5), false); strings.Count(got, `"`) != 2 {
		t.Errorf("one is always named: %q", got)
	}
}

// A library can mark a setpoint too. It is named once, where the mark is.
func TestASetpointThatALibraryMarksIsNamedOnce(t *testing.T) {
	const two = "name: lift\ntags: [{ name: SP, role: setpoint, init: 1 }, { name: Two, role: setpoint, init: 1 }]\n"
	var many strings.Builder
	for i := range maxMarks {
		fmt.Fprintf(&many, "VAR_GLOBAL RETAIN a%d : INT; END_VAR\n", i)
	}
	for name, c := range map[string]struct{ manifest, warned, more string }{
		"beside another": {two, "Two", ""},
		"alone":          {strings.Replace(two, ", { name: Two, role: setpoint, init: 1 }", "", 1), "", ""},
		// Then no mark is named.
		"too many marks": {two, "SP, Two", many.String()},
	} {
		fs, err := CheckChange(repo(t, map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": c.manifest,
			"units/lift/lib.st": "VAR_GLOBAL RETAIN Sp : REAL; END_VAR\n" + c.more}), Change{Unkept: map[string]Marks{}})
		if err != nil {
			t.Fatal(err)
		}
		said := map[string]string{}
		for _, f := range fs {
			said[f.ID] += plainNames(f.Message)
		}
		if (len(said[IDRetain]) != 2) != (c.more != "") || said[IDSetpoints] != c.warned {
			t.Errorf("%s: %q", name, fs)
		}
	}
}

// A folder without a manifest is no unit yet: what comes with the manifest is new.
func TestAUnitsFolderWithoutAManifestKeptNothing(t *testing.T) {
	files := map[string]string{"system.yaml": keepSys, "units/lift/README.md": "soon\n"}
	was, err := Unkept(repo(t, files))
	if err != nil || len(was) != 0 {
		t.Fatalf("%v %v", was, err)
	}
	files["units/lift/nautilus.yaml"] = "name: lift\ntags: [{ name: SP, role: setpoint, init: 1 }]\n"
	fs, err := CheckChange(repo(t, files), Change{Unkept: was})
	if err != nil || len(fs) != 1 || fs[0].ID != IDSetpoints || fs[0].Note {
		t.Errorf("%+v %v", fs, err)
	}
}

// A source that can't be read is said, and fails nothing.
func TestASourceTooLargeToReadIsSaid(t *testing.T) {
	files := map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": "name: lift\n", "units/lift/big.st": strings.Repeat("x", maxFile+1)}
	fs, err := CheckChange(repo(t, files), Change{Unkept: map[string]Marks{}})
	if err != nil || len(fs) != 1 || !fs[0].Warning || fs[0].ID != IDRetain || !strings.Contains(fs[0].Message, "units/lift/big.st is larger than") {
		t.Errorf("%v %v", err, fs)
	}
}

func FuzzRetained(f *testing.F) {
	for _, s := range []string{"(*", "'$", "/*", "VAR RETAIN", "VAR_GLOBAL RETAIN a : INT; END_VAR", "\"$\"", "(* (* *)"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) { retained(s) })
}

// Many marks take no long time, and past the cap the change that brings them is refused, since
// it can't be told which ones are new. Where it was so before, it is a warning.
func TestTooManyMarks(t *testing.T) {
	many := func(n int) string {
		var b strings.Builder
		b.WriteString("VAR_GLOBAL RETAIN a0")
		for i := 1; i < n; i++ {
			fmt.Fprintf(&b, ",a%d", i)
		}
		return b.String() + " : INT; END_VAR"
	}
	files := func(top string, n int) map[string]string {
		return map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": "name: lift\n" + top, "units/lift/a.st": many(n)}
	}
	full, big := files("", maxMarks), files("", 100000)
	for i := range 8 { // as many again in each
		big[fmt.Sprintf("units/lift/b%d.st", i)] = strings.ReplaceAll(many(100000), "a", fmt.Sprintf("b%d_", i))
	}
	source := files("", 1)
	for i := range maxSource/maxFile + 1 {
		source[fmt.Sprintf("units/lift/b%02d.st", i)] = strings.Repeat(" ", maxFile)
	}
	kept := files(RetainLines+"\n", 100000)
	for name, c := range map[string]struct {
		before, after map[string]string
		fails, warns  int
	}{
		"up to the cap, new":       {files("", 1), full, 1, 1},
		"up to the cap, as before": {full, full, 0, 1},
		"brought":                  {full, big, 1, 0},
		"it was so":                {big, big, 0, 1},
		"fewer than before":        {big, full, 0, 1},
		"kept":                     {files("", 1), kept, 0, 0},
		"the section goes":         {kept, files("", 100000), 1, 0},
		"too much source":          {files("", 1), source, 1, 0},
		"as much as before":        {source, source, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			before, after := repo(t, c.before), repo(t, c.after)
			start := time.Now()
			was, err := Unkept(before)
			if err != nil {
				t.Fatal(err)
			}
			fs, err := CheckChange(after, Change{Unkept: was})
			if d := time.Since(start); d > 20*time.Second { // by pairs it was minutes
				t.Errorf("it took %v", d)
			}
			if err != nil || Errors(fs) != c.fails || len(fs)-Errors(fs) != c.warns {
				t.Fatalf("%v %v", err, fs)
			}
			for _, f := range fs {
				if f.ID != IDRetain || !strings.Contains(f.Message, "top level: "+RetainLines+" (") {
					t.Errorf("%v", f)
				}
			}
		})
	}
}

// One unit's sources don't use up what is read of the next one's.
func TestTheSourceCapIsPerUnit(t *testing.T) {
	files := map[string]string{"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: [{unit: a, on: a}, {unit: b, on: a}]\n",
		"units/a/nautilus.yaml": "name: a\n", "units/b/nautilus.yaml": "name: b\n", "units/b/gvl.st": "VAR_GLOBAL RETAIN Mode : INT; END_VAR"}
	for i := range maxSource / maxFile {
		files[fmt.Sprintf("units/a/x%02d.st", i)] = strings.Repeat(" ", maxFile)
	}
	fs, err := CheckChange(repo(t, files), Change{Unkept: map[string]Marks{}})
	if err != nil || len(fs) != 1 || fs[0].Warning || fs[0].Unit != "b" {
		t.Errorf("%v %v", err, fs)
	}
}

// What was marked before isn't known when something of the unit couldn't be read: the change
// that repairs it isn't refused for the marks that were there.
func TestABaseThatCantBeReadBlocksNothing(t *testing.T) {
	good := map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": keepTop + "tags: [{ name: Mode, role: state, init: 1, retain: true }]\n",
		"units/lift/more.yaml": "- { name: More, role: state, init: 1, retain: true }\n", "units/lift/prog/main.st": "PROGRAM P\nVAR RETAIN n : INT; END_VAR\nEND_PROGRAM\n"}
	for name, c := range map[string]struct {
		file, text string
		fails      bool
	}{
		"the manifest":              {"nautilus.yaml", "name: [\n", false},
		"a tag file":                {"more.yaml", "- {\n", false},
		"a tag file without a list": {"more.yaml", "x: 1\n", false},
		"a program":                 {"prog/main.st", strings.Repeat("x", maxFile+1), false},
		"all can be read":           {"more.yaml", "[]\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			before := maps.Clone(good)
			before["units/lift/"+c.file] = c.text
			was, err := Unkept(repo(t, before))
			if err != nil {
				t.Fatal(err)
			}
			fs, err := CheckChange(repo(t, good), Change{Unkept: was})
			if err != nil || len(fs) == 0 || (Errors(fs) > 0) != c.fails {
				t.Errorf("%v %v", err, fs)
			}
		})
	}
	// A unit that kept everything before had nothing unkept, whatever else was wrong with it.
	before := maps.Clone(good)
	before["units/lift/nautilus.yaml"] += RetainLines + "\n"
	before["units/lift/more.yaml"] = "- {\n"
	was, _ := Unkept(repo(t, before))
	if fs, err := CheckChange(repo(t, good), Change{Unkept: was}); err != nil || Errors(fs) != 1 {
		t.Errorf("%v %v", err, fs)
	}
}

// By hand, and on an instance that follows another, nothing of it fails.
func TestCheckOnlyWarnsOfWhatIsNotKept(t *testing.T) {
	fs, err := Check(repo(t, map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": "name: lift\ntags: [{ name: Mode, role: state, init: 1, retain: true }]\n"}))
	if err != nil || len(fs) != 1 || !fs[0].Warning || fs[0].ID != IDRetain {
		t.Errorf("%v %v", err, fs)
	}
}

// However many warnings there are, an error is told, and the check fails.
func TestWarningsHideNoError(t *testing.T) {
	var b strings.Builder
	b.WriteString("name: lift\ntags:\n")
	for i := range maxFindings + 50 {
		fmt.Fprintf(&b, "  - { name: I%d, role: input }\n", i)
	}
	b.WriteString("  - { name: Mode, role: state, init: 1, retain: true }\n")
	fs, err := CheckChange(repo(t, map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": b.String()}), Change{Unkept: map[string]Marks{}})
	var cut, told int
	for _, f := range fs {
		if f.ID == "cuttle/truncated" && f.Warning {
			cut++
		}
		if f.ID == IDRetain && !f.Warning {
			told++
		}
	}
	if err != nil || Errors(fs) != 1 || told != 1 || cut != 1 || len(fs) != maxFindings+2 {
		t.Errorf("%v, %d findings, %d errors, told %d, cut %d", err, len(fs), Errors(fs), told, cut)
	}
}
