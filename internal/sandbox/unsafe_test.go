package sandbox

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnsafeRefusesWithoutEnv(t *testing.T) {
	t.Setenv(UnsafeEnv, "")
	u := &Unsafe{Allow: []Profile{Agent}}
	if _, err := u.Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/bin/true"}}); !errors.Is(err, ErrUnsafeOff) {
		t.Fatalf("got %v", err)
	}
	t.Setenv(UnsafeEnv, "1")
	if _, err := u.Start(context.Background(), Spec{Profile: Twin, Argv: []string{"/bin/true"}}); err == nil {
		t.Fatal("started a profile not in Allow")
	}
}

func TestUnsafeEnvAndBinds(t *testing.T) {
	t.Setenv(UnsafeEnv, "1")
	t.Setenv("CUTTLE_SECRET_TEST", "leak")
	tree, ctxDir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(ctxDir, "context.md"), []byte("ctx"), 0o600)
	var out bytes.Buffer
	u := &Unsafe{Allow: []Profile{Agent}}
	h, err := u.Start(context.Background(), Spec{
		Profile:   Agent,
		Argv:      []string{"/bin/sh", "-c", `env | sort; pwd; cat "$CTX/context.md"; echo hi > made`},
		Env:       map[string]string{"CTX": "/cuttle", "ROUND": "2"},
		ReadWrite: []Bind{{Src: tree, Dst: "/work"}},
		ReadOnly:  []Bind{{Src: ctxDir, Dst: "/cuttle"}},
		Dir:       "/work",
		Stdout:    &out,
		Stderr:    &out,
	})
	if err != nil {
		t.Fatal(err)
	}
	if code, err := h.Wait(); code != 0 || err != nil {
		t.Fatalf("exit %d %v: %s", code, err, out.String())
	}
	s := out.String()
	if strings.Contains(s, "CUTTLE_SECRET_TEST") || strings.Contains(s, "HOME=") {
		t.Errorf("environment inherited:\n%s", s)
	}
	if !strings.Contains(s, "ROUND=2") || !strings.Contains(s, "\n"+tree+"\n") || !strings.Contains(s, "ctx") {
		t.Errorf("binds or env not applied:\n%s", s)
	}
	if b, _ := os.ReadFile(filepath.Join(tree, "made")); string(b) != "hi\n" {
		t.Errorf("not run in the tree")
	}
}

func TestUnsafeRefusesABrowser(t *testing.T) {
	t.Setenv(UnsafeEnv, "1")
	start := func(env map[string]string) (string, error) {
		var out bytes.Buffer
		h, err := (&Unsafe{Allow: []Profile{Agent}}).Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/usr/bin/env"}, Env: env, Stdout: &out})
		if err != nil {
			return "", err
		}
		h.Wait()
		return out.String(), nil
	}
	for _, v := range []string{"", "/usr/bin/chromium"} {
		if _, err := start(map[string]string{"NAUT_BROWSER": v}); err == nil || !strings.Contains(err.Error(), "NAUT_BROWSER") {
			t.Errorf("NAUT_BROWSER=%q: %v", v, err)
		}
	}
	for _, env := range []map[string]string{nil, {"NAUT_BROWSER": "none"}} {
		if out, err := start(env); err != nil || strings.Count(out, "NAUT_BROWSER=") != 1 || !strings.Contains(out, "NAUT_BROWSER=none\n") {
			t.Errorf("%v: want NAUT_BROWSER=none once: %v\n%s", env, err, out)
		}
	}
}

func TestUnsafeStopKillsTheGroup(t *testing.T) {
	t.Setenv(UnsafeEnv, "1")
	u := &Unsafe{Allow: []Profile{Agent}}
	// The shell ignores TERM, so Stop must fall through to KILL.
	h, err := u.Start(context.Background(), Spec{Profile: Agent, Argv: []string{"/bin/sh", "-c", "trap '' TERM; sleep 30 & wait"}})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	start := time.Now()
	h.Stop(200 * time.Millisecond)
	if code, _ := h.Wait(); code != 128+9 {
		t.Errorf("exit %d, want SIGKILL", code)
	}
	if time.Since(start) > 5*time.Second {
		t.Error("Stop took too long")
	}
}

func TestUnsafeContextCancelStops(t *testing.T) {
	t.Setenv(UnsafeEnv, "1")
	ctx, cancel := context.WithCancel(context.Background())
	u := &Unsafe{Allow: []Profile{Agent}}
	h, err := u.Start(ctx, Spec{Profile: Agent, Argv: []string{"/bin/sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	done := make(chan int)
	go func() { c, _ := h.Wait(); done <- c }()
	select {
	case c := <-done:
		if c == 0 {
			t.Error("exit 0 after cancel")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("not stopped")
	}
}

func TestUnsafeInForward(t *testing.T) {
	t.Setenv(UnsafeEnv, "1")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err == nil {
			io.WriteString(c, "pong")
			c.Close()
		}
	}()
	sock := filepath.Join(t.TempDir(), "twin.sock")
	u := &Unsafe{Allow: []Profile{Twin}}
	h, err := u.Start(context.Background(), Spec{Profile: Twin, Argv: []string{"/bin/sleep", "5"},
		Forwards: []Forward{{Dir: In, Port: l.Addr().(*net.TCPAddr).Port, Socket: sock}}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Stop(time.Second)
	// The socket exists as soon as Start returns.
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(c)
	if string(b) != "pong" {
		t.Errorf("got %q", b)
	}
}

// Only a test may let naut use the host's browser. In the module's other code
// the field is declared once and otherwise only read, as !x.AnyBrowserForTests,
// so no flag, variable or setting can reach it. An Unsafe literal without field
// names would set it unnamed.
func TestUnsafeBrowserIsForTestsOnly(t *testing.T) {
	const field = "AnyBrowserForTests"
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	files, declared, read := 0, 0, 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); path != root && (strings.HasPrefix(n, ".") || n == "node_modules" || n == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		fine := map[*ast.Ident]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Field:
				for _, id := range n.Names {
					if id.Name == field {
						fine[id] = true
						declared++
						if n.Tag != nil {
							t.Errorf("%s: %s has a tag", fset.Position(id.Pos()), field)
						}
					}
				}
			case *ast.UnaryExpr:
				if s, ok := n.X.(*ast.SelectorExpr); ok && n.Op == token.NOT && s.Sel.Name == field {
					fine[s.Sel] = true
					read++
				}
			case *ast.CompositeLit:
				name := ""
				switch typ := n.Type.(type) {
				case *ast.Ident:
					name = typ.Name
				case *ast.SelectorExpr:
					name = typ.Sel.Name
				}
				if name == "Unsafe" && len(n.Elts) > 0 {
					if _, ok := n.Elts[0].(*ast.KeyValueExpr); !ok {
						t.Errorf("%s: an Unsafe without field names", fset.Position(n.Pos()))
					}
				}
			case *ast.Ident:
				if n.Name == field && !fine[n] {
					t.Errorf("%s: %s is for tests only", fset.Position(n.Pos()), field)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The scan saw the code it is about.
	if files < 20 || declared != 1 || read != 2 {
		t.Errorf("%d files, declared %d times, read %d times", files, declared, read)
	}
}
