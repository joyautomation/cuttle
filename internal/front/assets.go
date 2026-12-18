package front

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

// hashed matches a build-hashed file name such as monaco-Ab3dEf90.js.
// A build hash is exactly 8 characters of base64url and has a digit or a
// capital in it, so "overlay-controller.js" is not taken for one.
var hashed = regexp.MustCompile(`-([0-9A-Za-z_]{8})\.[a-z0-9]+$`)

func isHashed(name string) bool {
	m := hashed.FindStringSubmatch(name)
	return m != nil && strings.ContainsAny(m[1], "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
}

// AssetHandler serves the files of fsys under /_cuttle/. Files with a hash
// in the name are immutable and cached for a year; the rest are revalidated.
// It lists no directories and serves no dotfiles.
func AssetHandler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// One name decides everything: the headers the caller chose by this
		// path, and the file served. A path that isn't already clean (a "." or
		// ".." segment, a "//", reached by an encoded slash that no browser
		// or mux cleans) is refused, never cleaned into another file.
		if !strings.HasPrefix(r.URL.Path, "/_cuttle/") || path.Clean(r.URL.Path) != r.URL.Path {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/_cuttle/")
		if name == "" || strings.HasPrefix(name, ".") || strings.Contains(name, "/.") {
			http.NotFound(w, r)
			return
		}
		fi, err := fs.Stat(fsys, name)
		if err != nil || !fi.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		fh, err := fsys.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer fh.Close()
		b, err := io.ReadAll(io.LimitReader(fh, 32<<20))
		if err != nil {
			http.Error(w, "unreadable", http.StatusInternalServerError)
			return
		}
		if isHashed(name) {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
	})
}
