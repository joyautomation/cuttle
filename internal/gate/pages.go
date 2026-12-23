package gate

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"
)

// ownPages lists the pages of the unit's own app by the names that naut gives
// them, and those of them that naut can't open though it doesn't say so: its
// server answers at their address with something else. app is the app's folder
// in the unit, as appDir has it.
func ownPages(udir, app string) (pages, served []string, err error) {
	unit, err := os.OpenRoot(udir)
	if err != nil {
		return nil, nil, err
	}
	defer unit.Close()
	// Links aren't followed, by naut neither.
	routes := path.Join(app, "src", "routes")
	err = fs.WalkDir(unit.FS(), routes, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "+page.svelte" {
			return err
		}
		page := "/" + strings.TrimPrefix(strings.TrimPrefix(path.Dir(p), routes), "/")
		pages = append(pages, page)
		if at, ok := address(page); ok && (serverHas(at) || fileAt(unit, path.Join(app, "static"), at)) {
			served = append(served, page)
		}
		return nil
	})
	return pages, served, err
}

// address is where a page opens, decoded: a (group) is no part of it. One with
// a [parameter] has no one address, and naut says itself that it left it out.
func address(page string) (at string, ok bool) {
	for seg := range strings.SplitSeq(strings.Trim(page, "/"), "/") {
		if strings.HasPrefix(seg, "[") {
			return "", false
		}
		if seg != "" && !(strings.HasPrefix(seg, "(") && strings.HasSuffix(seg, ")")) {
			at += "/" + seg
		}
	}
	return at, true
}

// buildsOwn are the files that naut puts in every build beside the app's own.
// index.html isn't one of them: it is the app, which then opens the page.
var buildsOwn = []string{"/app.js", "/app.css", "/pwa.js", "/sw.js", "/manifest.webmanifest", "/icon-192.png", "/icon-512.png", "/apple-touch-icon.png"}

// serverHas says whether naut's server has an answer of its own at an address:
// its routes as they are at the pin (server.go and mounts_controller.go there),
// for a GET. TestRealNautServesItselfWithChrome notices when naut begins to tell by itself.
func serverHas(at string) bool {
	switch {
	case strings.HasPrefix(at, "/api/"), at == "/_nautilus", strings.HasPrefix(at, "/_nautilus/"),
		at == "/signin", at == "/auth/oidc/start", at == "/auth/oidc/callback", at == "/auth/oidc/elevated",
		slices.Contains(buildsOwn, at):
		return true
	}
	token, ok := strings.CutPrefix(at, "/alarm-ack/")
	return ok && !strings.Contains(token, "/")
}

// fileAt says whether the app has a file at the address, which is served then.
// One that can't be looked at counts as there.
func fileAt(unit *os.Root, static, at string) bool {
	if at == "" || at == "/index.html" {
		return false
	}
	fi, err := unit.Lstat(path.Join(static, at))
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR)
	}
	return !fi.IsDir()
}
