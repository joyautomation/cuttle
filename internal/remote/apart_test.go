package remote

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// oldServer is an https server of the old kind, that knows WebDAV and nothing of git. Its main is an object that only
// it has, which asked tells the requests for.
func oldServer(t *testing.T) (url string, asked func() []string) {
	t.Helper()
	raw := []byte("blob 6\x00theirs")
	sum := sha1.Sum(raw)
	oid := hex.EncodeToString(sum[:])
	var loose bytes.Buffer
	z := zlib.NewWriter(&loose)
	z.Write(raw)
	z.Close()

	// And a pack of its own.
	dir := t.TempDir()
	git(t, dir, "init", "-q", "--bare", ".")
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("theirs too"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("git", "pack-objects", "-q", filepath.Join(dir, "pack"))
	c.Dir, c.Stdin = dir, strings.NewReader(git(t, dir, "hash-object", "-w", "f")+"\n")
	out, err := c.Output()
	if err != nil {
		t.Fatal(err)
	}
	pack := "pack-" + strings.TrimSpace(string(out))

	var mu sync.Mutex
	var gets []string
	const multi = `<?xml version="1.0" encoding="utf-8"?><D:multistatus xmlns:D="DAV:">`
	entry := func(p, kind string) string {
		return "<D:response><D:href>/o/r" + p + "</D:href><D:propstat><D:prop><D:resourcetype>" + kind +
			"</D:resourcetype></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>"
	}
	const folder = "<D:collection/>"
	const locks = `<D:response><D:href>/o/r/</D:href><D:propstat><D:prop><D:supportedlock><D:lockentry><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockentry></D:supportedlock></D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat></D:response>`
	const locked = `<?xml version="1.0" encoding="utf-8"?><D:prop xmlns:D="DAV:"><D:lockdiscovery><D:activelock><D:locktype><D:write/></D:locktype><D:lockscope><D:exclusive/></D:lockscope><D:depth>0</D:depth><D:owner>x</D:owner><D:timeout>Second-600</D:timeout><D:locktoken><D:href>opaquelocktoken:0123</D:href></D:locktoken></D:activelock></D:lockdiscovery></D:prop>`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		p := strings.TrimPrefix(q.URL.Path, "/o/r")
		if q.Method == http.MethodGet {
			mu.Lock()
			gets = append(gets, p)
			mu.Unlock()
		}
		xml := func(code int, s string) {
			w.Header().Set("Content-Type", "text/xml; charset=utf-8")
			w.WriteHeader(code)
			w.Write([]byte(s))
		}
		switch {
		case q.Method == "PROPFIND" && p == "/":
			xml(207, multi+locks+"</D:multistatus>")
		case q.Method == "PROPFIND" && p == "/refs/":
			xml(207, multi+entry("/refs/", folder)+entry("/refs/heads/", folder)+"</D:multistatus>")
		case q.Method == "PROPFIND" && p == "/refs/heads/":
			xml(207, multi+entry("/refs/heads/", folder)+entry("/refs/heads/main", "")+"</D:multistatus>")
		case q.Method == "MKCOL":
			w.WriteHeader(201)
		case q.Method == "LOCK":
			xml(200, locked)
		case q.Method == "UNLOCK":
			w.WriteHeader(204)
		case p == "/info/refs":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "%s\trefs/heads/main\n", oid)
		case p == "/refs/heads/main":
			fmt.Fprintln(w, oid)
		case p == "/HEAD":
			fmt.Fprintln(w, "ref: refs/heads/main")
		case p == "/objects/info/packs":
			fmt.Fprintf(w, "P %s.pack\n\n", pack)
		case strings.HasPrefix(p, "/objects/pack/"+pack+"."):
			http.ServeFile(w, q, filepath.Join(dir, filepath.Base(p)))
		case p == "/objects/"+oid[:2]+"/"+oid[2:]:
			w.Write(loose.Bytes())
		default:
			http.Error(w, "no", http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/o/r", func() (own []string) {
		mu.Lock()
		defer mu.Unlock()
		for _, p := range gets {
			if p == "/objects/"+oid[:2]+"/"+oid[2:] || strings.HasPrefix(p, "/objects/pack/") {
				own = append(own, p)
			}
		}
		gets = nil
		return own
	}
}

// files is every file and folder below dir, with its size.
func files(t *testing.T, dir string) (all []string) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err == nil {
			all = append(all, fmt.Sprintf("%s %d", p, fi.Size()))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return all
}

// The system repo holds what Cuttle put there, whatever server a push goes to.
func TestAPushBringsNothingIntoTheSystemRepo(t *testing.T) {
	t.Parallel()
	url, asked := oldServer(t)
	g := newGoFixture(t, oneInstance)
	g.r.cfg.URL = url
	g.open()
	wrap := filepath.Join(t.TempDir(), "git")
	writeScript(t, wrap, "exec "+g.r.git+" -c http.sslVerify=false \"$@\"\n")
	g.r.git = wrap
	sized := 0
	g.r.trace = func(argv, _ []string) {
		if slices.Contains(argv, "push") && strings.Contains(strings.Join(argv, " "), fmt.Sprintf("&& ulimit -f %d;", lookBlocks)) {
			sized++
		}
	}
	before := files(t, g.sys)
	pushes := map[string]func() error{
		"of a branch":     func() error { return g.r.PushBranch(ctx, "r-20260101-0001", g.main) },
		"of a kept one":   func() error { return g.r.KeepBranch(ctx, "r-20260101-0002", g.main) },
		"that removes it": func() error { return g.r.DeleteBranch(ctx, "r-20260101-0002") },
		"that only asks": func() error {
			_, err := g.r.runPush(ctx, "--dry-run", url, "+"+g.main+":refs/heads/x")
			return err
		},
		"that asks for atomic push": func() error { return g.r.atomic(ctx, g.main) },
		"of main":                   func() error { return g.r.push(ctx, "+"+g.main+":"+mainRef) },
	}
	for name, push := range pushes {
		err := push() // what comes of it is the server's affair
		got := asked()
		t.Logf("%s: %q, %.300v", name, got, err)
		// The server has no go-ahead, so git ends the last one before it takes anything.
		if packs := slices.ContainsFunc(got, func(p string) bool { return strings.HasPrefix(p, "/objects/pack/") }); name != "that asks for atomic push" && (!packs || len(got) < 2) {
			t.Errorf("a push %s: git took only %q of the server's, so this shows too little", name, got)
		}
		if after := files(t, g.sys); !slices.Equal(after, before) {
			t.Errorf("a push %s: the system repo has\n%s\nand had\n%s", name, strings.Join(after, "\n"), strings.Join(before, "\n"))
			before = after
		}
		if left, _ := filepath.Glob(filepath.Join(g.r.cfg.Scratch, "push-*")); len(left) > 0 {
			t.Errorf("a push %s: left behind: %v", name, left)
		}
	}
	if sized != len(pushes) {
		t.Errorf("%d of %d pushes have a limit on the size of a file", sized, len(pushes))
	}
}
