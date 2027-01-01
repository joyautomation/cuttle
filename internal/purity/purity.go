// Package purity is the shared test helper behind "this package is a pure function of its
// inputs": an AST import allowlist, a clock-call ban, a dot-import ban and a
// dependency check, plus a self-test that proves the rule bites. It is used from _test.go
// files only.
package purity

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Rule describes one package's purity.
type Rule struct {
	Allow      map[string]bool // import paths allowed besides SelfPrefix and below
	SelfPrefix string          // the package's own import path; it and its subpaths are allowed
	SkipDirs   []string        // directory names Check does not descend into (testdata is always skipped)
	DepsArg    string          // argument to `go list -deps`, e.g. "./..." or "."
}

var clockFuncs = map[string]bool{"Now": true, "Since": true, "Until": true, "Tick": true, "After": true,
	"NewTimer": true, "NewTicker": true, "AfterFunc": true}

// Violations reports what a source file does that the rule forbids: an import outside the
// allowlist, a dot import, or a clock call on the time package under any alias. src may be nil
// to read the file.
func (r Rule) Violations(name string, src any) []string {
	f, err := parser.ParseFile(token.NewFileSet(), name, src, 0)
	if err != nil {
		return []string{"parse: " + err.Error()}
	}
	var out []string
	timeNames := map[string]bool{}
	for _, imp := range f.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		if imp.Name != nil && imp.Name.Name == "." {
			out = append(out, "dot import of "+path)
		}
		if !r.Allow[path] && path != r.SelfPrefix && !strings.HasPrefix(path, r.SelfPrefix+"/") {
			out = append(out, "import "+path+" is not on the allowlist")
		}
		if path == "time" {
			n := "time"
			if imp.Name != nil {
				n = imp.Name.Name
			}
			timeNames[n] = true
		}
	}
	ast.Inspect(f, func(nd ast.Node) bool {
		if sel, ok := nd.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && timeNames[id.Name] && clockFuncs[sel.Sel.Name] {
				out = append(out, "calls time."+sel.Sel.Name)
			}
		}
		return true
	})
	return out
}

// SelfTest proves the rule bites on known-bad sources and does not flag a good one.
func (r Rule) SelfTest(t *testing.T) {
	t.Helper()
	bad := map[string]string{
		"reflect":     `package x; import "reflect"; var _ = reflect.TypeOf`,
		"log":         `package x; import "log"; var _ = log.Println`,
		"flag":        `package x; import "flag"; var _ = flag.Parse`,
		"os":          `package x; import "os"; var _ = os.Getenv`,
		"net":         `package x; import "net"; var _ = net.Dial`,
		"net/http":    `package x; import "net/http"; var _ = http.Get`,
		"exec":        `package x; import "os/exec"; var _ = exec.Command`,
		"dot time":    `package x; import . "time"; var _ = Now`,
		"dot strings": `package x; import . "strings"; var _ = ToLower`,
		"alias now":   `package x; import t "time"; var _ = t.Now`,
		"time since":  `package x; import "time"; var _ = time.Since`,
		"x/y":         `package x; import "golang.org/x/sys/unix"; var _ = unix.Getpid`,
	}
	for name, src := range bad {
		if len(r.Violations(name+".go", src)) == 0 {
			t.Errorf("%s not caught", name)
		}
	}
	good := `package x; import ("time"; "fmt"); var _ = time.Second; var _ = fmt.Sprint`
	if v := r.Violations("good.go", good); len(v) != 0 {
		t.Errorf("false positive: %v", v)
	}
}

// Check walks the current directory's non-test sources and fails on any violation, then
// fails if the package depends on net or os/exec.
func (r Rule) Check(t *testing.T) {
	t.Helper()
	var n int
	filepath.WalkDir(".", func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			for _, s := range r.SkipDirs {
				if d.Name() == s {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		n++
		for _, v := range r.Violations(p, nil) {
			t.Errorf("%s: %s", p, v)
		}
		return nil
	})
	if n == 0 {
		t.Fatal("no source files scanned")
	}
	out, err := exec.Command("go", "list", "-deps", r.DepsArg).Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, dep := range strings.Fields(string(out)) {
		if dep == "net" || dep == "os/exec" {
			t.Errorf("depends on %s", dep)
		}
	}
}
