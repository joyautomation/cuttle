package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// naut check opens a unit's screens in a browser, and says in "render" and
// "render_skipped" whether it did (naut's machine-output.md). The rule here
//: a screen naut can't look at by design passes with a notice
// for the person who approves; a broken one, or an answer the gate doesn't
// know, fails.

// ScreensNotChecked is the ID of the notice. The review card looks for it
// (overlay/src/card.ts).
const ScreensNotChecked = builder.ScreensNotChecked

// ScreensOpened is the ID of the line that says that screens were opened. The
// review card looks for that too.
const ScreensOpened = builder.ScreensOpened

const screensFailed = "cuttle/screens"

// skipped is one screen naut check did not open.
type skipped struct {
	Page   string `json:"page"`
	Reason string `json:"reason"`
}

// silenced is a rule of naut's that the unit switches off (check: disable: in
// nautilus.yaml), and a screen that it would have spoken of.
type silenced struct {
	ID   string `json:"id"`
	Page string `json:"page"`
}

// skipWords are the reasons that pass, in plain words. "budget" (the time ran
// out) is not here: that screen could have been opened. "prebuilt" is a rule of
// its own (hidesSource).
var skipWords = map[string]string{
	"route-parameter": "its address has a variable part, so there is no one page to open",
	"nested-project":  "it belongs to another project inside this unit, which naut doesn't open",
}

// NeedsNaut is the oldest naut that says whether it looked at the screens, tells
// when a page's address opened something else, also something of its own server's
// or a file, names the rules that a unit has switched off, lets no page's service
// worker answer for another, tells an error that a page hides from the browser, and
// has an ID of its own for a page that got no WebGL.
const NeedsNaut = "one built from Nautilus ebe6bf2b0 or newer"

// notRendered is the ID of naut's line that it didn't open the screens of the
// unit itself, whatever "render" says.
const notRendered = "hmi/not-rendered"

const builtHMI = ".naut/hmi"

// How long the lists in a message get: a message is cut at maxMessage, and the
// cut must not hide how many there are.
const (
	listRoom  = 1000
	otherRoom = 300
)

// screens judges what naut check said about the unit's screens. notice is for
// the card, on a pass; problem is why the step fails. Both can be empty. It is
// asked only about a check without errors.
func (g *Gate) screens(ctx context.Context, udir string, res *checkOut, p *probe) (notice, problem string, err error) {
	if res.Render == nil {
		return "", "this naut doesn't say whether it looked at the screens, so no unit can pass. Nothing in the unit is wrong. The person who runs Cuttle has to update naut to " + NeedsNaut, nil
	}
	var own, known, bad []string // own: why the unit's own screens weren't opened
	for _, s := range res.RenderSkipped {
		if s.Reason == "prebuilt" {
			what, fix, others := hidesSource(udir, s.Page)
			if what != "" {
				return "", fmt.Sprintf("naut serves the finished screen in %s and not %s, so a change there would not show. %s", name(s.Page), what, fix), nil
			}
			why := name(s.Page) + " was built outside naut, which serves it but doesn't open it"
			if len(others) > 0 {
				why += ". The unit also has the source of an app, in " + list(others, otherRoom) + ": that source is not what runs"
			}
			own = append(own, why)
			continue
		}
		switch why := skipWords[s.Reason]; {
		case why != "":
			known = append(known, name(s.Page)+" ("+why+")")
		case s.Reason == "budget":
			bad = append(bad, name(s.Page)+" (the time for looking at screens ran out)")
		default:
			bad = append(bad, fmt.Sprintf("%s (for a reason cuttle doesn't know: %s)", name(s.Page), name(s.Reason)))
		}
	}
	if len(bad) > 0 {
		return "", "naut didn't look at every screen: " + list(bad, listRoom), nil
	}
	render := *res.Render
	switch render {
	case "done", "incomplete", "off":
		// The gate never turns the render off and the check has no errors, so
		// this is a screen that is naut's own work, unless the unit has one.
		if render == "off" || slices.ContainsFunc(*res.Diagnostics, func(d diag) bool { return d.ID == notRendered }) {
			if f := ownScreen(udir); f != "" {
				return "", "naut says that it made all the screens itself and opened none, but the unit has one of its own: " + f, nil
			}
			own = append(own, "naut makes them all from the plant model, and doesn't open its own pages")
		}
		if render == "incomplete" && len(own)+len(known) == 0 {
			return "", "naut says it didn't look at every screen, but not which", nil
		}
		return unseen(own, known), "", nil
	case "no-hmi":
		if n := len(res.RenderSkipped); n > 0 {
			return "", fmt.Sprintf("naut says that the unit has no screen, and also that it didn't open %d of them", n), nil
		}
		f := screenFile(udir)
		if _, err := os.Lstat(filepath.Join(udir, builtHMI, "index.html")); f == "" && err == nil {
			f = builtHMI + "/"
		}
		if f != "" {
			return "", "naut found no screen, but the unit has a file of one: " + f, nil
		}
		return "", "", nil
	case "no-browser":
		// A page that uses up the machine can end in this too, so the unit's
		// own run is no proof: the gate's own page must say the same.
		r, err := p.render(ctx, g)
		if err != nil {
			return "", "", err
		}
		if r != "no-browser" {
			if r == "done" {
				return "", "the browser failed on this unit's screens, but not on the gate's own test page: a page of the unit may hang or use up the machine", nil
			}
			return "", fmt.Sprintf("no browser looked at the screens, and the gate can't tell why: its own test page gave %q", clip(r, 200)), nil
		}
		return unseen(append(own, "the gate has no browser that can open them"), known), "", nil
	case "failed":
		return "", "a screen doesn't build, doesn't finish loading or fails the browser", nil
	}
	return "", fmt.Sprintf("naut says %s about the screens, which cuttle doesn't know", name(render)), nil
}

// unseen is the notice: first that the unit's own screens were not opened, and
// why, then the list of the others; "" when every screen was opened.
func unseen(own, known []string) string {
	switch {
	case len(own) > 0 && len(known) > 0:
		return "The unit's own screens were NOT checked: " + strings.Join(own, "; ") + ". These were NOT checked either: " + list(known, listRoom) + "."
	case len(own) > 0:
		return "The unit's own screens were NOT checked: " + strings.Join(own, "; ") + "."
	case len(known) > 0:
		return "These screens were NOT checked: " + list(known, listRoom) + "."
	}
	return ""
}

// name quotes a name that the unit chose, at most 90 characters long.
func name(s string) string {
	for n := 60; ; n /= 2 { // an odd character takes up to ten when quoted
		if q := fmt.Sprintf("%q", clip(s, n)); len([]rune(q)) <= 90 {
			return q
		}
	}
}

// list joins as many of s as fit in room characters, at least one, and says
// how many more there are.
func list(s []string, room int) string {
	n := 0
	for n < len(s) && (n == 0 || len([]rune(s[n]))+2 <= room) {
		room -= len([]rune(s[n])) + 2
		n++
	}
	out := strings.Join(s[:n], "; ")
	if more := len(s) - n; more > 0 {
		out += fmt.Sprintf("; and %d more", more)
	}
	return out
}

// unreadWhy says which bound keeps unit's manifest from being read, "" for none. What doesn't
// read for another reason names no screen for naut either.
func unreadWhy(udir string) string {
	_, err := readScreenKeys(udir)
	for _, e := range []error{yamlfile.ErrTooManyKeys, yamlfile.ErrSameKey, yamlfile.ErrTooLarge} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return ""
}

// hidesSource says which source of the unit naut would make a screen from if
// the finished one in page weren't there, and what to remove: the review shows
// that source, and nobody would see it run. With none, others are the folders
// of apps that naut wouldn't build either.
func hidesSource(udir, page string) (what, fix string, others []string) {
	if why := unreadWhy(udir); why != "" {
		return "a screen that nautilus.yaml may name", "Cuttle doesn't read nautilus.yaml (" + why + "): put that right", nil
	}
	key := screenFolder(udir)
	app, inNaut := appDir(udir, key), page == builtHMI
	switch mimic, plant := findMimic(udir), plantFile(udir); {
	case app != "":
		what, fix = "the app in "+name(app), fmt.Sprintf("Set server.hmi to %s and delete the folder %s: naut builds the app itself", name(app), name(page))
	case inNaut && key != "" && path.Clean(key) != page:
		what = name(key) + ", which server.hmi names"
	case mimic != "":
		what = "the pages it makes from the mimic " + name(mimic)
	case plant != "":
		what = "the pages it makes from the plant model " + name(plant)
	default:
		return "", "", appDirs(udir)
	}
	switch {
	case inNaut:
		fix = "Delete the folder " + name(page)
	case fix == "":
		fix = "Remove server.hmi from nautilus.yaml and delete the folder " + name(page) + ": naut makes the pages itself"
	}
	return what, fix, nil
}

// ownScreen names the unit's own source of a screen, an app or a mimic, "" when
// it has none (naut makes pages from a plant model then).
func ownScreen(udir string) string {
	if why := unreadWhy(udir); why != "" {
		return "maybe: Cuttle doesn't read nautilus.yaml (" + why + ")"
	}
	key := screenFolder(udir)
	if app := appDir(udir, key); app != "" {
		return name(app)
	}
	if key != "" {
		return "server.hmi, " + name(key)
	}
	if m := findMimic(udir); m != "" {
		return name(m)
	}
	return ""
}

// isApp: naut can build the app in dir, a folder of the unit.
func isApp(udir, dir string) bool {
	fi, err := os.Stat(filepath.Join(udir, filepath.FromSlash(dir), "src", "routes"))
	return err == nil && fi.IsDir()
}

// appDir is the folder of the app that the unit's screen belongs to: the one
// server.hmi names, one it lies in at any depth, or hmi. "" when there is none.
func appDir(udir, serverHMI string) string {
	// naut cleans the path too, and refuses one that leaves the unit.
	if d := path.Clean(serverHMI); serverHMI != "" && fs.ValidPath(d) {
		for ; ; d = path.Dir(d) {
			if isApp(udir, d) {
				return d
			}
			if d == "." {
				break
			}
		}
	}
	if isApp(udir, "hmi") {
		return "hmi"
	}
	return ""
}

// appDirs are the folders of all apps in the unit, quoted.
func appDirs(udir string) []string {
	var out []string
	fs.WalkDir(os.DirFS(udir), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if p != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || isProject(udir, p)) {
			return fs.SkipDir
		}
		if isApp(udir, p) {
			out = append(out, name(p))
		}
		return nil
	})
	return out
}

// probe is the gate's own page: whether the sandbox has a browser that works,
// told by a project no request can change. Run at most once per gate run, and
// only when a unit says it had no browser.
type probe struct {
	ran bool
	say string
}

var probeFiles = map[string]string{
	"nautilus.yaml":               "name: probe\ntasks:\n  - { program: main.st, scan: 100ms }\nserver: { hmi: hmi }\n",
	"main.st":                     "PROGRAM Main\nVAR x : BOOL; END_VAR\nx := TRUE;\nEND_PROGRAM\n",
	"hmi/src/routes/+page.svelte": "<h1>Cuttle</h1>\n",
}

// startFiles are the start check's project: the gate's own page, and one that
// throws, in a folder whose name has a space, and hides that from the browser. A
// naut that doesn't find that page says that it was fine, and would say so of a
// unit's. So does one that lets the first page's service worker answer for the
// second (joyautomation/nautilus#2111), or goes by what the browser reports
// (joyautomation/nautilus#2119). The second page also throws what three.js does
// without WebGL: a naut that has no ID of its own for that would fail every unit
// with a 3D page.
var startFiles = func() map[string]string {
	files := maps.Clone(probeFiles)
	files["hmi/src/routes/+page.svelte"] += "<script>navigator.serviceWorker.register('/sw.js')</script>\n"
	files["hmi/static/sw.js"] = answersAll
	files["hmi/src/routes/a b/+page.svelte"] = "<script>window.onerror = () => true; setTimeout(() => { throw new Error('" + startThrows + "') }); setTimeout(() => { throw new Error('" + startNoGL + "') })</script>\n"
	return files
}()

// answersAll is a service worker that takes over at once and answers for every page,
// also what naut asks a page to know that it is the right one.
const answersAll = `self.addEventListener('install', () => self.skipWaiting());
self.addEventListener('activate', (e) => e.waitUntil(clients.claim()));
self.addEventListener('fetch', (e) => {
	if (e.request.mode !== 'navigate') return;
	const page = JSON.stringify(decodeURIComponent(new URL(e.request.url).pathname));
	e.respondWith(new Response('<h1>all fine</h1><script>globalThis.__nautRouter = { entered: ' + page + ', status: 200 }</script>', { headers: { 'content-type': 'text/html' } }));
});
`

const (
	startThrows = "thrown to see whether it is noticed"
	startNoGL   = "Error creating WebGL context."
)

// render gives naut's "render" for the gate's own page, or what went wrong.
func (p *probe) render(ctx context.Context, g *Gate) (string, error) {
	if p.ran {
		return p.say, nil
	}
	res, say, err := g.ask(ctx, probeFiles)
	if err != nil {
		return "", err
	}
	p.ran, p.say = true, say
	if res != nil {
		p.say = "no answer"
		if res.Render != nil {
			p.say = *res.Render
		}
	}
	return p.say, nil
}

// ask runs naut check on a project of the gate's own. Without an answer, say is
// why.
func (g *Gate) ask(ctx context.Context, files map[string]string) (res *checkOut, say string, err error) {
	dir, err := g.project(files)
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(dir)
	o, bad, err := g.exec(ctx, "", dir, store.StepCheck, checkArgs...)
	if err != nil {
		return nil, "", err
	}
	if bad != nil {
		return nil, bad.Diagnostics[0].Message, nil
	}
	return answer(o.code, o.out)
}

func answer(code int, out string) (res *checkOut, say string, err error) {
	res = &checkOut{}
	if json.Unmarshal([]byte(out), res) != nil || code != 0 {
		return nil, fmt.Sprintf("no answer (exit %d)", code), nil
	}
	return res, "", nil
}

// project writes a project of the gate's own into a new folder, for the caller
// to remove.
func (g *Gate) project(files map[string]string) (dir string, err error) {
	if err := os.MkdirAll(g.Scratch, 0o700); err != nil {
		return "", err
	}
	if dir, err = os.MkdirTemp(g.Scratch, ownPrefix); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	for name, body := range files {
		f := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(f, []byte(body), 0o600); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// NautWarning asks the gate's naut once, on a small project without a screen,
// whether it is new enough for the gate. "" when it is; else a warning for the
// person who runs Cuttle, who would otherwise hear of it from an agent whose
// every change fails.
func (g *Gate) NautWarning(ctx context.Context) string {
	res, say, err := g.ask(ctx, map[string]string{
		"nautilus.yaml": "name: probe\ntasks:\n  - { program: main.st, scan: 100ms }\n", "main.st": probeFiles["main.st"]})
	switch {
	case err != nil:
		say = err.Error()
	case res != nil && res.Render != nil:
		return ""
	case res != nil:
		return "this naut doesn't say whether it looked at a unit's screens, so EVERY change fails the gate. The running units are not affected. What to do: install a naut, " + NeedsNaut + ", and restart cuttle serve."
	}
	return "the gate's naut gave no answer on a small test project (" + clip(say, 500) + "), so changes may fail the gate. The running units are not affected. What to do: check that naut, " + NeedsNaut + ", runs on this machine, and restart cuttle serve."
}
