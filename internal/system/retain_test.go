package system

import (
	"slices"
	"strings"
	"testing"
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
		"a text that ends early":  {"prog/main.st", "PROGRAM P VAR RETAIN a", "a (prog/main.st)"},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": keepTop, "units/lift/more.yaml": "[]\n", "units/lift/prog/main.st": "PROGRAM P\nEND_PROGRAM\n"}
			files["units/lift/"+c.file] = c.text
			got, err := Unkept(repo(t, files))
			if err != nil || strings.Join(got["lift"], " ") != c.want {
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
		fs, err := CheckChange(dir, Change{Unkept: map[string][]string{}})
		if err != nil || (len(fs) == 0) != keeps || Errors(fs) != len(fs) {
			t.Errorf("%q: %v %v", text, err, fs)
		}
		if !keeps && len(fs) == 1 {
			m := fs[0].Message
			if fs[0].ID != IDRetain || fs[0].File != "units/lift/nautilus.yaml" || !strings.Contains(m, "needs this line at its top level: "+RetainLines+" (") || !strings.HasSuffix(m, ": Mode") {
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
		"many, shortly told":    {unit("\n"), unit("\n", "A", "B", "C", "D", "E", "F", "G", "H", "I"), "A, B, C, D, E, F, G, H and more", ""},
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
					said := f.Message[strings.LastIndex(f.Message, ": ")+2:]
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

// A source that can't be read is said, and fails nothing.
func TestASourceTooLargeToReadIsSaid(t *testing.T) {
	files := map[string]string{"system.yaml": keepSys, "units/lift/nautilus.yaml": "name: lift\n", "units/lift/big.st": strings.Repeat("x", maxFile+1)}
	fs, err := CheckChange(repo(t, files), Change{Unkept: map[string][]string{}})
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
