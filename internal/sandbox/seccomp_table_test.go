package sandbox

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// What each architecture's seccomp_<arch>.go says, against that
// architecture's own table of calls. A name in sysAbsent gets no rule, so a
// call that the architecture does have must never be listed there.
func TestSeccompTables(t *testing.T) {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "golang.org/x/sys").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	sys := strings.TrimSpace(string(out))
	// Every name the filters ask for a number.
	asked := slices.Concat(deniedCommon, deniedENOSYS,
		[]string{"ioctl", "socket", "prlimit64", "setrlimit", "clone", "clone3", "unshare", "socketpair", "setsockopt", "getsockopt"})

	for arch := range auditArch {
		has := map[string]bool{}
		for _, d := range parse(t, filepath.Join(sys, "unix", "zsysnum_linux_"+arch+".go")).Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
				for _, s := range g.Specs {
					has[s.(*ast.ValueSpec).Names[0].Name] = true
				}
			}
		}
		if !has["SYS_READ"] {
			t.Fatalf("%s: no table of calls", arch)
		}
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
					numbered[unquote(t, kv.Key)] = kv.Value.(*ast.SelectorExpr).Sel.Name
				case "sysAbsent":
					absent = append(absent, unquote(t, e))
				}
			}
			return false
		})
		constant := func(name string) string { return "SYS_" + strings.ToUpper(name) }
		for name, c := range numbered {
			if c != constant(name) {
				t.Errorf("%s: %s has the number of %s", arch, name, c)
			}
		}
		for _, name := range absent {
			if has[constant(name)] {
				t.Errorf("%s: %s is listed as absent, and the architecture has it", arch, name)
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
