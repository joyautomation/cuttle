package sandbox

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// What each architecture's seccomp_<arch>.go says, against that
// architecture's own table of calls (x/sys's zsysnum file, read as text, for
// both architectures on whichever machine this runs). A name in sysAbsent gets
// no rule, so a call that the architecture has must never be listed there, and
// one that no architecture has must not be either. Each name in sysnum must
// carry the constant of its own name, and the number of that constant is the
// number the filter gets.
//
// The limit: a call newer than x/sys's table can't be checked here. Update
// x/sys before listing a new call as absent.
func TestSeccompTables(t *testing.T) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "golang.org/x/sys").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	sys := strings.TrimSpace(string(out))
	// Every name the filters ask for a number.
	asked := slices.Concat(deniedCommon, deniedENOSYS, argCalls, renderRuleCalls, []string{renderClone3}, coreLockCalls,
		unitDenied, unitArgCalls, []string{unitClone3})

	tables := map[string]map[string]uint32{} // arch: SYS_ constant: number
	for arch := range auditArch {
		tables[arch] = map[string]uint32{}
		for _, d := range parse(t, filepath.Join(sys, "unix", "zsysnum_linux_"+arch+".go")).Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
				for _, s := range g.Specs {
					v := s.(*ast.ValueSpec)
					if n, err := strconv.ParseUint(v.Values[0].(*ast.BasicLit).Value, 0, 32); err == nil {
						tables[arch][v.Names[0].Name] = uint32(n)
					}
				}
			}
		}
		if _, ok := tables[arch]["SYS_READ"]; !ok {
			t.Fatalf("%s: no table of calls", arch)
		}
	}
	constant := func(name string) string { return "SYS_" + strings.ToUpper(name) }

	for arch, table := range tables {
		numbered, absent := map[string]string{}, []string{}
		ast.Inspect(parse(t, "seccomp_"+arch+".go"), func(n ast.Node) bool {
			v, ok := n.(*ast.ValueSpec)
			if !ok || len(v.Values) == 0 {
				return true
			}
			for _, e := range v.Values[0].(*ast.CompositeLit).Elts {
				switch v.Names[0].Name {
				case "sysnum":
					kv := e.(*ast.KeyValueExpr)
					name := unquote(t, kv.Key)
					sel, ok := kv.Value.(*ast.SelectorExpr)
					if !ok {
						t.Errorf("%s: %s isn't an x/sys constant", arch, name)
						continue
					}
					numbered[name] = sel.Sel.Name
				case "sysAbsent":
					absent = append(absent, unquote(t, e))
				}
			}
			return false
		})
		for name, c := range numbered {
			if c != constant(name) {
				t.Errorf("%s: %s has the number of %s", arch, name, c)
			}
			if _, ok := table[c]; !ok {
				t.Errorf("%s: %s: the table has no %s", arch, name, c)
			}
			// The running architecture's own build must agree with its table.
			if arch == runtime.GOARCH && sysnum[name] != table[c] {
				t.Errorf("%s: %s is %d, the table says %d", arch, name, sysnum[name], table[c])
			}
		}
		for _, name := range absent {
			if _, ok := table[constant(name)]; ok {
				t.Errorf("%s: %s is listed as absent, and the architecture has it", arch, name)
			}
			// A name that no architecture has is a misspelling, not an absence.
			elsewhere := false
			for other, t2 := range tables {
				if _, ok := t2[constant(name)]; ok && other != arch {
					elsewhere = true
				}
			}
			if !elsewhere {
				t.Errorf("%s: %s is listed as absent, and no other architecture has it", arch, name)
			}
		}
		for _, name := range asked {
			if _, ok := numbered[name]; !ok && !slices.Contains(absent, name) {
				t.Errorf("%s: %s has no number and isn't listed as absent", arch, name)
			}
		}
	}
}

func parse(t *testing.T, path string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func unquote(t *testing.T, e ast.Expr) string {
	t.Helper()
	s, err := strconv.Unquote(e.(*ast.BasicLit).Value)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
