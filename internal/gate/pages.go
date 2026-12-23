package gate

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
)

// unitPages lists the pages of the unit's screens by the names that naut gives
// them, of naut's own app too when the unit has none: that one's are only in what
// naut hmi build printed. No page of the unit's has run then, so that can be
// believed. built is all of it.
// hidden is as in ownPages: naut's own app has none.
func unitPages(udir, built string) (pages, hidden []string, err error) {
	hmi, err := serverHMI(udir)
	if err != nil {
		return nil, nil, err
	}
	key, _ := hmi.(string)
	if app := appDir(udir, key); app != "" {
		return ownPages(udir, app)
	}
	pages, ok := builtPages(built)
	if !ok {
		return nil, nil, errors.New("the gate can't tell which pages naut made for the unit")
	}
	return pages, nil, nil
}

// ownPages lists the pages of the unit's own app by the names that naut gives
// them, and which of them no browser opens, because a file answers at their
// address. naut tells that by what the file says of itself, and the file is the
// unit's own: it can say that it is the page. app is the app's folder in the
// unit, as appDir has it.
func ownPages(udir, app string) (pages, hidden []string, err error) {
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
		if at, ok := address(page); ok && (strings.HasPrefix(at, builtFiles) || fileAt(unit, path.Join(app, "static"), at)) {
			hidden = append(hidden, page)
		}
		return nil
	})
	return pages, hidden, err
}

// builtFiles is where naut's build puts what the app imports, under names that
// the content decides: whoever writes the content knows the name.
const builtFiles = "/_app/"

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

// fileAt says whether the app has a file at the address, which is served then.
// One that can't be looked at counts as there. index.html is the app itself, whose
// build writes over the unit's file.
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
