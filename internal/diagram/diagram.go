// Package diagram reads the drawable model of a changed .ld, .fbd or .sfc
// file at two commits, for the review card.
//
// The files come from an agent, so naut diagram model runs in the gate's
// sandbox on a read-only export of each commit's unit (--at finds the
// project's library blocks on disk next to the file), with a time limit and
// an output limit. What it prints is data: it is checked as JSON, never
// interpreted here, and every failure is a plain reason on the side
// (api.DiagramSide.Fallback), so the card falls back to the text diff. Nothing
// here can fail a request or the gate.
//
// A read costs a naut run per side, so the caller asks only when the card
// shows the file. At most MaxRuns run at once, one run per (commit, path,
// naut version) at a time, and the answers sit in a bounded cache. A timeout,
// a busy server or a cancelled caller is never cached as final.
package diagram

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// Defaults and caps.
const (
	DefaultTimeout = 20 * time.Second
	DefaultMaxOut  = 4 << 20
	DefaultMaxRuns = 2
	DefaultCache   = 128
	// DefaultCacheBytes bounds the models the cache holds, however many.
	DefaultCacheBytes = 32 << 20
	// Schema is the naut diagram model schema this reads.
	Schema      = 1
	maxNotDrawn = 50
)

// Exporter is the workspace's Export (builder.Workspace).
type Exporter interface {
	Export(ctx context.Context, commit, dst string) error
}

// Modeler runs naut diagram model. It implements builder.Diagrams.
type Modeler struct {
	// Naut is the host path of the naut binary, bound read-only.
	Naut string
	// Version is naut's version: it is part of the cache key.
	Version string
	Runner  sandbox.Runner
	WS      Exporter
	// Scratch is a host directory of ours: exports and each run's
	// scratch dir are made under it.
	Scratch string

	// KeyShaped says whether a string is key-shaped (builder.KeyShapedString):
	// the card's text diff hides those, so a model holding one is not shown.
	// Required.
	KeyShaped func(string) bool
	// Logf says why a side fell back for a reason of ours (nil: silent).
	Logf func(format string, a ...any)

	Timeout    time.Duration // per run, export included; DefaultTimeout
	MaxOut     int           // stdout bytes; DefaultMaxOut
	MaxCompose int           // composed program text bytes; DefaultMaxCompose
	MaxRuns    int           // naut runs at once overall; DefaultMaxRuns
	Cache      int           // entries; DefaultCache
	CacheBytes int           // model bytes in the cache; DefaultCacheBytes

	once   sync.Once
	slots  chan struct{}
	mu     sync.Mutex
	flight map[key]*call
	lru    *list.List // of *entry, front = newest
	idx    map[key]*list.Element
	bytes  int // model bytes in the cache
}

type key struct{ commit, path, version string }

type result struct {
	side api.DiagramSide
	lang string
	// For a logic read (Logic): the file the task runs, found from the commit's
	// own nautilus.yaml, and the hash and length of its bytes.
	path     string
	fileSHA  string
	fileSize int
}

type entry struct {
	k    key
	r    result
	size int
}

type call struct {
	done chan struct{}
	r    result
}

func (m *Modeler) init() {
	m.once.Do(func() {
		n := m.MaxRuns
		if n <= 0 {
			n = DefaultMaxRuns
		}
		m.slots = make(chan struct{}, n)
		m.flight = map[key]*call{}
		m.lru = list.New()
		m.idx = map[key]*list.Element{}
		// A crash mid-run leaves its dir (with a whole export in it): ours to
		// sweep, and only what we name.
		if m.Scratch != "" {
			old, _ := filepath.Glob(filepath.Join(m.Scratch, "diagram-*"))
			for _, d := range old {
				os.RemoveAll(d)
			}
		}
	})
}

func (m *Modeler) logf(format string, a ...any) {
	if m.Logf != nil {
		m.Logf("diagram: "+format, a...)
	}
}

func (m *Modeler) timeout() time.Duration {
	if m.Timeout > 0 {
		return m.Timeout
	}
	return DefaultTimeout
}

// Diagram returns both sides of one file. The two sides run side by side;
// the run limit holds them both.
func (m *Modeler) Diagram(ctx context.Context, base, commit, p string) api.DiagramResponse {
	m.init()
	resp := api.DiagramResponse{Path: p}
	var b, h result
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); b = m.safeSide(ctx, base, p) }()
	go func() { defer wg.Done(); h = m.safeSide(ctx, commit, p) }()
	wg.Wait()
	resp.Base, resp.Head = b.side, h.side
	switch {
	case h.lang != "":
		resp.Lang = h.lang
	case b.lang != "":
		resp.Lang = b.lang
	}
	return resp
}

// safeSide is side with a recover: these goroutines are ours, so a panic
// in one would not be caught by net/http and would end the server.
func (m *Modeler) safeSide(ctx context.Context, commit, p string) (r result) {
	defer func() {
		if v := recover(); v != nil {
			m.logf("%s at %.9s: panic: %v", p, commit, v)
			r = fallback("the diagram could not be prepared")
		}
	}()
	return m.side(ctx, commit, p)
}

// side answers from the cache, joins a run already going for the same key,
// or starts one.
func (m *Modeler) side(ctx context.Context, commit, p string) result {
	return m.cachedOrRun(ctx, key{commit, p, m.Version}, func(ctx context.Context) (result, bool) { return m.run(ctx, commit, p) })
}

// cachedOrRun is side for any key: the cache, a run already going, or run.
func (m *Modeler) cachedOrRun(ctx context.Context, k key, run func(context.Context) (result, bool)) (out result) {
	commit, p := k.commit, k.path
	m.mu.Lock()
	if el, ok := m.idx[k]; ok {
		m.lru.MoveToFront(el)
		r := el.Value.(*entry).r
		m.mu.Unlock()
		return r
	}
	if c, ok := m.flight[k]; ok {
		m.mu.Unlock()
		select {
		case <-c.done:
			return c.r
		case <-ctx.Done():
			return fallback("the request was cancelled before the diagram was ready")
		}
	}
	c := &call{done: make(chan struct{})}
	m.flight[k] = c
	m.mu.Unlock()

	// However the run ends, the flight entry goes and the joiners are
	// released; a panic is a fault of ours, never cached.
	r, final := fallback("the diagram could not be prepared"), false
	defer func() {
		if v := recover(); v != nil {
			m.logf("%s at %.9s: panic: %v", p, commit, v)
			r, final = fallback("the diagram could not be prepared"), false
		}
		m.mu.Lock()
		delete(m.flight, k)
		if final {
			m.cacheLocked(k, r)
		}
		m.mu.Unlock()
		c.r, out = r, r
		close(c.done)
	}()
	// The run is not the caller's: a reader who goes away must not fail the
	// readers that joined it. The run's own time limit ends it.
	r, final = run(context.WithoutCancel(ctx))
	return r
}

// cacheLocked adds an answer, then drops the oldest while there are too
// many entries or too many model bytes. m.mu is held.
func (m *Modeler) cacheLocked(k key, r result) {
	size := len(r.side.Model) + 1024
	limit := m.CacheBytes
	if limit <= 0 {
		limit = DefaultCacheBytes
	}
	if size > limit {
		return
	}
	m.idx[k] = m.lru.PushFront(&entry{k, r, size})
	m.bytes += size
	for m.lru.Len() > m.cacheSize() || m.bytes > limit {
		old := m.lru.Remove(m.lru.Back()).(*entry)
		delete(m.idx, old.k)
		m.bytes -= old.size
	}
}

func (m *Modeler) cacheSize() int {
	if m.Cache > 0 {
		return m.Cache
	}
	return DefaultCache
}

func fallback(why string) result { return result{side: api.DiagramSide{Fallback: why}} }

// segRe is one path segment we hand to naut: no leading '-' or '.', no
// spaces or shell-looking characters.
var segRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]*$`)

// split cuts units/<unit>/<rel> and checks every segment.
func split(p string) (unit, rel string, ok bool) {
	parts := strings.Split(p, "/")
	if len(parts) < 3 || parts[0] != "units" || path.Clean(p) != p {
		return "", "", false
	}
	for _, s := range parts[1:] {
		if !segRe.MatchString(s) {
			return "", "", false
		}
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".ld", ".fbd", ".sfc":
	default:
		return "", "", false
	}
	return parts[1], strings.Join(parts[2:], "/"), true
}

// run does one naut run. final says the result may be cached: only what
// naut itself said, or what is true of the file whoever asks. A timeout, a
// busy server, a fault of ours and a naut that was killed from outside are
// never final.
func (m *Modeler) run(ctx context.Context, commit, p string) (result, bool) {
	unit, rel, ok := split(p)
	if !ok {
		return fallback("this file name can't be drawn"), true
	}
	return m.runFile(ctx, commit, p, unit, rel, nil)
}

// picker finds, in an export of a unit, the file to draw: its path relative
// to the unit, with the hash and length of its bytes; or a reason there is no
// diagram. Its answer is the commit's own and so final.
type picker func(udir string) (rel, why string)

// runFile is run, with the file either given (pick nil) or found in the
// export. p is the path in messages and logs.
func (m *Modeler) runFile(ctx context.Context, commit, p, unit, rel string, pick picker) (result, bool) {
	if m.Naut == "" || m.Runner == nil || m.WS == nil || m.Scratch == "" || m.KeyShaped == nil || !filepath.IsAbs(m.Naut) {
		return fallback("diagrams are not set up on this server"), false
	}
	wait := time.NewTimer(m.timeout())
	defer wait.Stop()
	select {
	case m.slots <- struct{}{}:
		defer func() { <-m.slots }()
	case <-wait.C:
		return fallback("the server is busy drawing other diagrams; try again"), false
	}
	// One limit for the whole run: the export holds the slot too.
	cctx, cancel := context.WithTimeout(ctx, m.timeout())
	defer cancel()
	took := func() result {
		return fallback(fmt.Sprintf("naut diagram model took longer than %s and was stopped", m.timeout()))
	}
	prep := func(what string, err error) (result, bool) {
		if cctx.Err() != nil {
			return took(), false
		}
		m.logf("%s at %.9s: %s: %v", p, commit, what, err)
		return fallback("the diagram could not be prepared"), false
	}
	if err := os.MkdirAll(m.Scratch, 0o700); err != nil {
		return prep("scratch", err)
	}
	work, err := os.MkdirTemp(m.Scratch, "diagram-")
	if err != nil {
		return prep("scratch", err)
	}
	defer func() {
		if err := os.RemoveAll(work); err != nil {
			m.logf("remove %s: %v", work, err)
		}
	}()
	exp, scratch := filepath.Join(work, "export"), filepath.Join(work, "scratch")
	if err := os.Mkdir(scratch, 0o700); err != nil {
		return prep("scratch", err)
	}
	if err := m.WS.Export(cctx, commit, exp); err != nil {
		return prep("export", err)
	}
	udir := filepath.Join(exp, "units", unit)
	if err := os.MkdirAll(udir, 0o755); err != nil { // the unit may be new or gone at this commit
		return prep("unit dir", err)
	}
	var fsha string
	var fsize int
	if pick != nil {
		var why string
		if rel, why = pick(udir); why != "" {
			return fallback(why), true
		}
	}
	missing := false
	if fi, err := os.Lstat(filepath.Join(udir, filepath.FromSlash(rel))); err != nil || !fi.Mode().IsRegular() {
		missing = true
	}
	// naut takes the folder of the file it is given as the project root, but the
	// controller (and so the picture of what runs) sees the unit's root libraries
	// and lib/ whatever folder the program is in: a block from lib/ is drawn with
	// its own pins only if they are in view. A program in a subfolder (not under
	// lib/, where naut finds the manifest's root itself) is therefore composed AND
	// modelled from a view of the unit: its library files, nautilus.yaml and what
	// that reads (profiles, tag files), with the program at the view's root.
	croot, crel, alias := udir, rel, ""
	if !missing && strings.Contains(rel, "/") && !strings.HasPrefix(rel, "lib/") {
		var err error
		if croot, crel, err = composeView(udir, filepath.Join(work, "view"), rel); err != nil {
			return prep("view", err)
		}
		alias = crel
	}
	argv := []string{"/cuttle-bin/naut", "diagram", "model", crel}
	var stdin io.Reader
	if missing {
		argv = []string{"/cuttle-bin/naut", "diagram", "model", "-", "--at", rel}
		stdin = strings.NewReader("")
	}
	max := m.MaxOut
	if max <= 0 {
		max = DefaultMaxOut
	}
	// A logic read also asks naut for the text the controller runs (libraries
	// ahead of the program file) and keeps its hash: the viewer compares it to
	// the text /api/program gave, and draws only when they are the same.
	if pick != nil {
		cmax := m.MaxCompose
		if cmax <= 0 {
			cmax = DefaultMaxCompose
		}
		cout, cerr, ccode, fb, fin := m.exec(cctx, p, commit, croot, scratch, []string{"/cuttle-bin/naut", "compose", crel}, nil, cmax, "compose", took)
		if fb != nil {
			return *fb, fin
		}
		if ccode != 0 {
			m.logf("%s at %.9s: naut compose exit %d: %q", p, commit, ccode, clean(cerr.buf.String(), 200))
			// Only exit 1 is naut's own verdict on the text ("a library that
			// fails to transpile"); anything else may be about the run.
			return fallback("naut could not compose the program the controller runs from that commit"), ccode == 1
		}
		sum := sha256.Sum256(cout.buf.Bytes())
		fsha, fsize = hex.EncodeToString(sum[:]), cout.buf.Len()
	}
	out, errb, code, fb, fin := m.exec(cctx, p, commit, croot, scratch, argv, stdin, max, "diagram model", took)
	if fb != nil {
		return *fb, fin
	}
	if out.over {
		return fallback(fmt.Sprintf("the diagram model is larger than %d MiB", max>>20)), true
	}
	if code >= 128 { // killed by a signal, from outside or by the scope
		m.logf("%s at %.9s: naut ended with %d, stderr %q", p, commit, code, clean(errb.buf.String(), 200))
		return fallback(fmt.Sprintf("naut diagram model was stopped before it finished (exit %d); try again", code)), false
	}
	raw := out.buf.Bytes()
	if alias != "" { // drawn from a view: naut's messages name the file as the card knows it
		raw = bytes.ReplaceAll(raw, []byte(alias), []byte(rel))
	}
	r, final := m.parse(raw, code, rel)
	r.side.Missing = missing
	if pick != nil {
		if missing {
			return fallback("the program file is not in that commit"), true
		}
		if r.side.Model != nil {
			r.path, r.fileSHA, r.fileSize = path.Join("units", unit, rel), fsha, fsize
		}
	}
	return r, final
}

// DefaultMaxCompose bounds the composed program text a logic read hashes.
const DefaultMaxCompose = 16 << 20

// composeView makes, in view, the project naut compose needs to print the text
// the controller runs for a program in a subfolder of the unit: the unit's
// root-level library candidates (.st, .ld, .fbd) and its lib/ tree, linked or
// copied from the export, and the program as a root file. It returns the view
// and the program's name in it. Only regular files are taken, with the skips
// naut makes under lib/ (dot folders, node_modules).
func composeView(udir, view, rel string) (string, string, error) {
	if err := os.Mkdir(view, 0o700); err != nil {
		return "", "", err
	}
	isLib := func(name string) bool {
		switch strings.ToLower(path.Ext(name)) {
		case ".st", ".ld", ".fbd":
			return true
		}
		return false
	}
	put := func(src, dst string) error {
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		if os.Link(src, dst) == nil {
			return nil
		}
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return err
		}
		return out.Close()
	}
	ents, err := os.ReadDir(udir)
	if err != nil {
		return "", "", err
	}
	for _, e := range ents {
		if e.Type().IsRegular() && isLib(e.Name()) {
			if err := put(filepath.Join(udir, e.Name()), filepath.Join(view, e.Name())); err != nil {
				return "", "", err
			}
		}
	}
	lib := filepath.Join(udir, "lib")
	if fi, err := os.Lstat(lib); err == nil && fi.IsDir() {
		err := filepath.WalkDir(lib, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if p != lib && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type().IsRegular() && isLib(d.Name()) {
				r, err := filepath.Rel(udir, p)
				if err != nil {
					return err
				}
				return put(p, filepath.Join(view, r))
			}
			return nil
		})
		if err != nil {
			return "", "", err
		}
	}
	// What naut reads from the manifest for the libraries and the model: the
	// manifest itself, the vendored device profiles (profiles/) it names, and
	// its tag files. Nothing else of the folder is in the view.
	manifest, merr := os.ReadFile(filepath.Join(udir, "nautilus.yaml"))
	if merr == nil && len(manifest) <= maxManifest {
		if err := put(filepath.Join(udir, "nautilus.yaml"), filepath.Join(view, "nautilus.yaml")); err != nil {
			return "", "", err
		}
		var mf struct {
			TagFiles []string `yaml:"tag-files"`
		}
		if yamlfile.Unmarshal(manifest, &mf) == nil {
			for _, tf := range mf.TagFiles {
				if tf = path.Clean(tf); path.IsAbs(tf) || tf == "." || tf == ".." || strings.HasPrefix(tf, "../") || strings.HasPrefix(tf, "lib/") {
					continue
				}
				if fi, err := os.Lstat(filepath.Join(udir, filepath.FromSlash(tf))); err == nil && fi.Mode().IsRegular() {
					if _, err := os.Lstat(filepath.Join(view, filepath.FromSlash(tf))); err != nil {
						if err := put(filepath.Join(udir, filepath.FromSlash(tf)), filepath.Join(view, filepath.FromSlash(tf))); err != nil {
							return "", "", err
						}
					}
				}
			}
		}
	}
	prof := filepath.Join(udir, "profiles")
	if fi, err := os.Lstat(prof); err == nil && fi.IsDir() {
		err := filepath.WalkDir(prof, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !d.Type().IsRegular() {
				return err
			}
			r, err := filepath.Rel(udir, p)
			if err != nil {
				return err
			}
			return put(p, filepath.Join(view, r))
		})
		if err != nil {
			return "", "", err
		}
	}
	// A name no file of the view has: a root file of the unit may be called
	// anything, and the program is a root file of the view.
	name := "cuttle-program" + path.Ext(rel)
	for i := 1; ; i++ {
		if _, err := os.Lstat(filepath.Join(view, name)); err != nil {
			break
		}
		name = fmt.Sprintf("cuttle-program-%d%s", i, path.Ext(rel))
	}
	if err := put(filepath.Join(udir, filepath.FromSlash(rel)), filepath.Join(view, name)); err != nil {
		return "", "", err
	}
	return view, name, nil
}

// exec runs one naut command in the sandbox on a unit export. A non-nil fb is
// the fallback to return (final says whether it may be cached).
func (m *Modeler) exec(cctx context.Context, p, commit, udir, scratch string, argv []string, stdin io.Reader, max int, what string, took func() result) (out, errb *capped, code int, fb *result, final bool) {
	out, errb = &capped{max: max}, &capped{max: 16 << 10}
	h, err := m.Runner.Start(cctx, sandbox.Spec{
		Profile:   sandbox.Gate,
		Argv:      argv,
		Dir:       "/work",
		Env:       map[string]string{"HOME": "/scratch", "TMPDIR": "/scratch"},
		ReadOnly:  []sandbox.Bind{{Src: m.Naut, Dst: "/cuttle-bin/naut"}, {Src: udir, Dst: "/work"}},
		ReadWrite: []sandbox.Bind{{Src: scratch, Dst: "/scratch"}},
		Stdin:     stdin, Stdout: out, Stderr: errb,
	})
	if err != nil {
		m.logf("%s at %.9s: start naut: %v", p, commit, err)
		r := fallback("naut could not be started to draw this file")
		return nil, nil, 0, &r, false
	}
	type waited struct {
		code int
		err  error
	}
	ch := make(chan waited, 1)
	go func() { c, e := h.Wait(); ch <- waited{c, e} }()
	var w waited
	select {
	case w = <-ch:
	case <-cctx.Done():
		h.Stop(sandbox.DefaultGrace)
		<-ch
		r := took()
		return nil, nil, 0, &r, false
	}
	if w.err != nil {
		m.logf("%s at %.9s: wait naut %s: %v", p, commit, what, w.err)
		r := fallback("naut " + what + " could not be run")
		return nil, nil, 0, &r, false
	}
	if what == "compose" && out.over {
		r := fallback("the program is too large to check against what the controller runs")
		return nil, nil, 0, &r, true
	}
	if what == "compose" && w.code >= 128 {
		r := fallback(fmt.Sprintf("naut compose was stopped before it finished (exit %d); try again", w.code))
		return nil, nil, 0, &r, false
	}
	return out, errb, w.code, nil, false
}

// envelope is naut diagram model's output, schema 1. Unknown fields are
// ignored (changes within a schema are additive).
type envelope struct {
	Schema   int                `json:"schema"`
	Lang     string             `json:"lang"`
	Model    json.RawMessage    `json:"model"`
	NotDrawn []api.NotDrawnUnit `json:"notDrawn"`
	Error    *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// parse turns what naut printed into a side, and says whether that answer
// is naut's own and so final. An old naut with no such command prints a
// usage to stderr and nothing to stdout (exit 2): that is final too, until
// the version changes. Any other output with no envelope is not.
func (m *Modeler) parse(out []byte, code int, rel string) (result, bool) {
	var e envelope
	if err := json.Unmarshal(bytes.TrimSpace(out), &e); err != nil || e.Schema == 0 {
		return fallback(fmt.Sprintf("this naut gave no diagram model (exit %d); it may not have naut diagram model", code)),
			code == 2 && len(bytes.TrimSpace(out)) == 0
	}
	final := code >= 0 && code <= 2
	if e.Schema != Schema {
		return fallback(fmt.Sprintf("naut sends diagram schema %d; Cuttle reads %d", e.Schema, Schema)), final
	}
	if e.Error != nil {
		if m.KeyShaped(e.Error.Message) {
			return fallback(keyShapedWhy), final
		}
		return fallback(fmt.Sprintf("naut could not draw this file (%s): %s", clean(e.Error.Code, 40), clean(e.Error.Message, 300))), final
	}
	want := strings.ToLower(strings.TrimPrefix(path.Ext(rel), "."))
	if e.Lang != want {
		return fallback(fmt.Sprintf("naut drew a %q diagram for a .%s file", clean(e.Lang, 10), want)), final
	}
	mod := bytes.TrimSpace(e.Model)
	if len(mod) == 0 || mod[0] != '{' {
		return fallback("naut sent no model"), final
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, mod); err != nil {
		return fallback("naut sent a model that is not JSON"), final
	}
	if m.holdsKey(buf.Bytes()) {
		return fallback(keyShapedWhy), final
	}
	s := api.DiagramSide{Model: json.RawMessage(buf.Bytes())}
	for i, u := range e.NotDrawn {
		if i == maxNotDrawn {
			break
		}
		if m.KeyShaped(u.Name) || m.KeyShaped(u.Kind) {
			return fallback(keyShapedWhy), final
		}
		s.NotDrawn = append(s.NotDrawn, api.NotDrawnUnit{Name: clean(u.Name, 100), Kind: clean(u.Kind, 30), Line: u.Line})
	}
	return result{side: s, lang: e.Lang}, final
}

// keyShapedWhy is the reason when a model holds a string the card's text
// diff hides: the person reads the text diff, where it is hidden.
const keyShapedWhy = "this file holds a string shaped like a key or token, so it is not drawn; the text diff shows it hidden"

// holdsKey reports whether any string of the model, or any key of any
// object in it, is key-shaped. It looks at the decoded strings, not the JSON
// text: a newline or a tab inside a string is "\n" or "\t" there, and a PEM
// body or "Bearer<tab>token" would pass a scan of the bytes.
func (m *Modeler) holdsKey(model []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(model))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return true // can't be read as data: don't show it
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case string:
			return m.KeyShaped(x)
		case []any:
			for _, e := range x {
				if walk(e) {
					return true
				}
			}
		case map[string]any:
			for k, e := range x {
				if m.KeyShaped(k) || walk(e) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

// clean makes naut's text safe to show: valid UTF-8, no control characters,
// at most n runes.
func clean(s string, n int) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ' ' || r == ' ' {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n]) + "…"
	}
	return s
}

// capped is a writer that keeps at most max bytes and notes the rest.
type capped struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); len(p) > room {
		if room > 0 {
			c.buf.Write(p[:room])
		}
		c.over = true
		return len(p), nil
	}
	return c.buf.Write(p)
}

// taskRe is a task name as a request may carry it.
var taskRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)

// maxManifest and maxProgram bound what is read from an export, which can hold
// whatever an approved change put there.
const (
	maxManifest = 1 << 20
	maxProgram  = 4 << 20
)

// Logic reads the model of the file a unit's task runs at commit. The file is
// found from that commit's own nautilus.yaml by the rule naut uses (the first
// task is "main"; the others are named by name:, else by the program file's
// name without its extension), never from a name the caller gives. A task that
// does not exist is ErrNoTask (an api not_found). Every other failure is a fallback with its plain
// reason, as for a diagram; a task in ST (or any language with no diagram) has
// a fallback too, and the caller shows its text. The answer is cached by
// (commit, unit, task, naut version).
func (m *Modeler) Logic(ctx context.Context, commit, unit, task string) (api.LogicDiagramResponse, error) {
	m.init()
	if task == "" {
		task = "main"
	}
	if !segRe.MatchString(unit) || !taskRe.MatchString(task) || commit == "" {
		return api.LogicDiagramResponse{}, ErrNoTask
	}
	// The task is resolved from the commit's own manifest, read alone (no
	// export, no slot), before anything is cached or run: a name the unit has
	// no task of costs one small read and takes no cache entry.
	if fr, ok := m.WS.(FileReader); ok {
		data, err := fr.File(ctx, commit, "units/"+unit+"/nautilus.yaml", maxManifest)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return api.LogicDiagramResponse{}, ErrNoTask
		case err != nil:
			m.logf("units/%s task %s at %.9s: read manifest: %v", unit, task, commit, err)
			return api.LogicDiagramResponse{Unit: unit, Task: task, Commit: commit, Diagram: api.DiagramSide{Fallback: "the diagram could not be prepared"}}, nil
		}
		prog, found := taskFile(data, task)
		if !found {
			return api.LogicDiagramResponse{}, ErrNoTask
		}
		if !drawable(prog) {
			return api.LogicDiagramResponse{Unit: unit, Task: task, Commit: commit, Diagram: api.DiagramSide{Fallback: textWhy}}, nil
		}
	}
	pick := func(udir string) (string, string) {
		rel, why, absent := pickTask(udir, task)
		if absent {
			why = noTaskWhy
		}
		return rel, why
	}
	k := key{commit, "logic:" + unit + ":" + task, m.Version}
	r := m.cachedOrRun(ctx, k, func(ctx context.Context) (result, bool) {
		return m.runFile(ctx, commit, "units/"+unit+" task "+task, unit, "", pick)
	})
	if r.side.Fallback == noTaskWhy {
		return api.LogicDiagramResponse{}, ErrNoTask
	}
	return api.LogicDiagramResponse{Unit: unit, Task: task, Commit: commit, Lang: r.lang, Path: r.path, SourceSHA256: r.fileSHA, SourceBytes: r.fileSize, Diagram: r.side}, nil
}

// ErrNoTask says the unit has no such task at the commit (or the name was
// not one).
var ErrNoTask error = &api.Error{Code: api.CodeNotFound, Message: "no such unit or task"}

const (
	noTaskWhy = "no such task at that commit"
	textWhy   = "this program is text (ST); there is no diagram of it"
)

// FileReader is what a workspace may add to Exporter (gitws.Repo has it): one
// file's bytes at a commit, without an export.
type FileReader interface {
	File(ctx context.Context, commit, p string, max int64) ([]byte, error)
}

// drawable says whether a program file's language has a diagram.
func drawable(prog string) bool {
	switch strings.ToLower(path.Ext(prog)) {
	case ".ld", ".fbd", ".sfc":
		return true
	}
	return false
}

// taskFile finds the file of a task in a nautilus.yaml, by the rule naut uses:
// the first task is "main" whatever it is named; every other task is named by
// its name:, else by its program file's name without the extension. This is
// copied from naut's internal/project Sources (project/sources.go at the pinned
// commit in overlay/diagram/NAUTILUS_PIN); the test with the real naut compares
// it to what /api/program lists, so a wrong copy fails there.
func taskFile(manifest []byte, task string) (string, bool) {
	var m struct {
		Tasks []struct {
			Name    string `yaml:"name"`
			Program string `yaml:"program"`
		} `yaml:"tasks"`
	}
	if err := yamlfile.Unmarshal(manifest, &m); err != nil {
		return "", false
	}
	found, file := false, ""
	for i, t := range m.Tasks {
		if t.Program == "" {
			continue
		}
		name := "main"
		if i > 0 {
			name = t.Name
			if name == "" {
				name = strings.TrimSuffix(path.Base(t.Program), path.Ext(t.Program))
			}
		}
		if name == task { // a later task of the same name replaces the earlier, as in naut's map
			found, file = true, t.Program
		}
	}
	return file, found
}

// pickTask finds the file a task runs in an export of its unit and checks it
// the way a path from a diff is checked: clean, every segment plain, inside the
// unit's folder, no symlink on the way, a regular file of a diagram language.
// absent says the unit has no such task (or no manifest to say).
func pickTask(udir, task string) (rel, why string, absent bool) {
	f, err := os.Open(filepath.Join(udir, "nautilus.yaml"))
	if err != nil {
		return "", "", true
	}
	data, err := io.ReadAll(io.LimitReader(f, maxManifest+1))
	f.Close()
	if err != nil || len(data) > maxManifest {
		return "", "the unit's nautilus.yaml could not be read", false
	}
	prog, ok := taskFile(data, task)
	if !ok {
		return "", "", true
	}
	if !drawable(prog) {
		return "", textWhy, false
	}
	if path.IsAbs(prog) || path.Clean(prog) != prog {
		return "", "the program's path in nautilus.yaml is not a plain path inside the unit", false
	}
	cur := udir
	for _, seg := range strings.Split(prog, "/") {
		if !segRe.MatchString(seg) {
			return "", "the program's path in nautilus.yaml is not a plain path inside the unit", false
		}
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			return "", "the program file is not in that commit", false
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", "the program's path in nautilus.yaml goes through a link", false
		}
	}
	if fi, err := os.Lstat(cur); err != nil || !fi.Mode().IsRegular() || fi.Size() > maxProgram {
		return "", "the program file is not a regular file of a size that can be drawn", false
	}
	return prog, "", false
}
