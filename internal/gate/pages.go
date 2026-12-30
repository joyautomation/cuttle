package gate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

// noPages is why the gate can't name a unit's pages, in words for a card. Any other
// error of unitPages is this machine's.
type noPages struct{ error }

// unitPages lists the pages of the unit's screens by the names that naut gives
// them, of naut's own app too when that is what it built. Which app that was, naut
// says itself: the gate could read the manifest another way than naut does. built
// is all that naut hmi build printed. No page of the unit's has run then, so it can
// be believed. hidden is as in ownPages: naut's own app has none.
func unitPages(udir, built string) (pages, hidden []string, err error) {
	src, _, _, ok := builtLine(built)
	if !ok {
		return nil, nil, noPages{errors.New("the gate can't tell which screens naut built for the unit")}
	}
	if src == mimicPages || src == plantPages {
		if pages, ok = builtPages(built); !ok {
			return nil, nil, noPages{errors.New("the gate can't tell which pages naut made for the unit")}
		}
		return pages, nil, nil
	}
	app, ok := strings.CutSuffix(src, "/")
	if !ok || !fs.ValidPath(app) || !isApp(udir, app) {
		return nil, nil, noPages{fmt.Errorf("naut built screens from %s, and the gate finds no app there", name(src))}
	}
	return ownPages(udir, app)
}

// What naut says that it built when it is an app of its own. One of the unit's is a
// folder, with a slash at the end.
const (
	mimicPages = "the project's mimics"
	plantPages = "the plant model's pages"
)

// nautsOwn are the pages that naut adds to those it makes from a unit's mimics, by
// internal/hmibuild/default.go of store.NautPin. A page that isn't here counts as the unit's.
var nautsOwn = []string{"/diagnostics", "/parameters", "/log", "/configuration", "/audit", "/alarms", "/checkout",
	"/assets", "/assets/[id]", "/areas/[id]", "/components"}

// stockPages says which of a unit's pages no file of the unit draws. built is as in unitPages.
// A mimic can take the name of a page of naut's, by the name of its file: then it is the
// unit's. So it is too when that can't be told.
func stockPages(udir, built string, pages []string) map[string]bool {
	src, _, _, _ := builtLine(built)
	if src != mimicPages && src != plantPages {
		return nil
	}
	taken := map[string]bool{}
	err := filepath.WalkDir(udir, func(p string, d fs.DirEntry, err error) error {
		if name, ok := strings.CutSuffix(filepath.Base(p), ".mimic.json"); ok {
			taken["/"+strings.Trim(notSlug.ReplaceAllString(strings.ToLower(name), "-"), "-")] = true
		}
		return err
	})
	if err != nil {
		return nil
	}
	stock := map[string]bool{}
	for _, p := range pages {
		// Without a mimic naut's list of the assets is the home page.
		first, _, _ := strings.Cut(strings.TrimPrefix(p, "/"), "/")
		stock[p] = src == plantPages && p == "/" || slices.Contains(nautsOwn, p) && !taken["/"+first]
	}
	return stock
}

var notSlug = regexp.MustCompile(`[^a-z0-9]+`)

// ownPages lists the pages of the unit's own app by the names that naut gives
// them, and which of them no browser opens, because a file answers at their
// address. naut fails such a unit itself, before it opens a page, also for a file
// that its build writes. This is a second look, at static/ only, by the unit's
// files alone. app is the app's folder in the unit.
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
		if at, ok := address(page); ok && fileAt(unit, path.Join(app, "static"), at) {
			hidden = append(hidden, page)
		}
		return nil
	})
	return pages, hidden, err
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
