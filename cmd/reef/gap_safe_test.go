package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The folders that `reef gap` reads may come from someone else, and may be written to while it runs. These
// tests hold what it does with such folders.

const safeAt = "2026-12-12T12:00:00Z"

// gapDirs is a design, a captures and a results folder under root.
type gapDirs struct {
	t    *testing.T
	root string
}

func newGapDirs(t *testing.T) gapDirs {
	g := gapDirs{t, t.TempDir()}
	for _, d := range []string{"design", "captures", "results"} {
		g.must(os.Mkdir(filepath.Join(g.root, d), 0o755))
	}
	g.write("design/site.yaml", "argonaut: 1\nsite: {id: x}\ndevices:\n  node1:\n    kind: server\n    bmc: {addr: 10.0.0.1, serial: S1}\n")
	g.write("design/tests.yaml", "tests:\n  - {id: HW-01, title: t, covers: [node1], mode: auto}\n")
	g.result("2026-12-10T100000Z", "PASS", "")
	g.bmc("2026-12-12T100000Z", "ok")
	return g
}

func (g gapDirs) must(err error) {
	g.t.Helper()
	if err != nil {
		g.t.Fatal(err)
	}
}

func (g gapDirs) path(name string) string { return filepath.Join(g.root, name) }

func (g gapDirs) write(name, text string) {
	g.t.Helper()
	g.must(os.MkdirAll(filepath.Dir(g.path(name)), 0o755))
	g.must(os.WriteFile(g.path(name), []byte(text), 0o644))
}

func (g gapDirs) link(to, name string) {
	g.t.Helper()
	g.must(os.MkdirAll(filepath.Dir(g.path(name)), 0o755))
	g.must(os.Symlink(to, g.path(name)))
}

func (g gapDirs) result(run, status, at string) {
	g.t.Helper()
	g.write("results/"+run+"/results.json", fmt.Sprintf(`{"run":"r","site":"x","results":[{"id":"HW-01","status":%q,"at":%q,"by":"a"}]}`, status, at))
}

const bmcDir = "captures/redfish-inventory/v1/node1"

func (g gapDirs) bmc(stamp, outcome string) {
	g.t.Helper()
	g.capture("redfish-inventory/v1", "node1", stamp, "10.0.0.1", outcome, map[string]string{"Systems-1.json": `{"SerialNumber":"S1"}`})
}

func (g gapDirs) capture(kind, target, stamp, source, outcome string, files map[string]string) {
	g.t.Helper()
	dir := "captures/" + kind + "/" + target + "/" + stamp + "/"
	names := []string{}
	for n, text := range files {
		names = append(names, n)
		g.write(dir+n, text)
	}
	b, err := json.Marshal(map[string]any{"kind": kind, "target": target, "source": source, "outcome": outcome, "files": names,
		"taken_at": stamp[:13] + ":" + stamp[13:15] + ":" + stamp[15:]})
	g.must(err)
	g.write(dir+"capture.json", string(b))
}

// run is reef gap on the folders. It fails the test when that takes long, as on a pipe with no writer.
func (g gapDirs) run(extra ...string) (code int, out, errs string) {
	g.t.Helper()
	type answer struct {
		code      int
		out, errs string
	}
	done := make(chan answer, 1)
	go func() {
		c, o, e := gapExec(append([]string{g.path("design"), "--captures", g.path("captures"), "--results", g.path("results"), "--at", safeAt}, extra...))
		done <- answer{c, o, e}
	}()
	select {
	case a := <-done:
		return a.code, a.out, a.errs
	case <-time.After(30 * time.Second):
		g.t.Fatal("reef gap hangs")
	}
	return
}

func (g gapDirs) git(dir string, args ...string) string {
	g.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// plcDirs are the folders of the case cuttle-held: a design with a unit, and a capture of its instance.
func plcDirs(t *testing.T) gapDirs {
	g := gapDirs{t, t.TempDir()}
	src := filepath.Join("..", "..", "internal", "gap", "testdata", "cuttle-held")
	for _, d := range []string{"design", "captures", "results"} {
		g.must(os.CopyFS(g.path(d), os.DirFS(filepath.Join(src, d))))
	}
	return g
}

func (g gapDirs) commit(dir string) {
	g.t.Helper()
	g.git(dir, "init", "-q")
	g.git(dir, "add", "-A")
	g.git(dir, "commit", "-qm", "x")
}

func TestGapRunsNoProgramOfTheDesign(t *testing.T) {
	const unitFile = "design/cuttle/units/unit-a/nautilus.yaml"
	// script is a program that leaves a mark when it runs.
	script := func(g gapDirs, name string) string {
		g.write(name, "#!/bin/sh\necho ran >> '"+g.path("mark")+"'\ncat\n")
		g.must(os.Chmod(g.path(name), 0o755))
		return g.path(name)
	}
	// touched makes git look at the file again, as its index has another time.
	touched := func(g gapDirs) {
		later := time.Now().Add(time.Hour)
		g.must(os.Chtimes(g.path(unitFile), later, later))
	}
	for name, make := range map[string]func(g gapDirs){
		"fsmonitor": func(g gapDirs) {
			g.commit(g.path("design"))
			g.git(g.path("design"), "config", "core.fsmonitor", script(g, "prog"))
		},
		"clean filter": func(g gapDirs) {
			g.commit(g.path("design"))
			g.git(g.path("design"), "config", "filter.x.clean", script(g, "prog"))
			g.write("design/.git/info/attributes", "* filter=x\n")
			touched(g)
		},
		"process filter": func(g gapDirs) {
			g.commit(g.path("design"))
			g.git(g.path("design"), "config", "filter.x.process", script(g, "prog"))
			g.write("design/.git/info/attributes", "* filter=x\n")
			touched(g)
		},
		"hook": func(g gapDirs) {
			g.commit(g.path("design"))
			script(g, "design/.git/hooks/post-index-change")
			touched(g)
		},
		// Ordinary files of the design, which a clone keeps, can be a git repository of their own.
		"embedded bare repository": func(g gapDirs) {
			g.commit(g.path("design"))
			for _, n := range []string{"HEAD", "config", "index", "objects", "refs"} {
				g.must(os.Rename(g.path("design/.git/"+n), g.path("design/"+n)))
			}
			g.must(os.RemoveAll(g.path("design/.git")))
			b, err := os.ReadFile(g.path("design/config"))
			g.must(err)
			g.write("design/config", strings.Replace(string(b), "bare = false", "bare = false\n\tworktree = .\n\tfsmonitor = "+script(g, "prog"), 1))
		},
		// git fetches an object that a partial clone lacks, and the address of its remote can be a program.
		"remote of a partial clone": func(g gapDirs) {
			g.commit(g.path("design"))
			d := g.path("design")
			tree := g.git(d, "rev-parse", "HEAD:cuttle/units")
			for k, v := range map[string]string{"core.repositoryformatversion": "1", "extensions.partialClone": "origin", "remote.origin.promisor": "true",
				"remote.origin.url": "ext::" + script(g, "prog"), "protocol.ext.allow": "always"} {
				g.git(d, "config", k, v)
			}
			g.must(os.Remove(filepath.Join(d, ".git", "objects", tree[:2], tree[2:])))
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := plcDirs(t)
			make(g)
			code, out, errs := g.run()
			if _, err := os.Stat(g.path("mark")); !os.IsNotExist(err) {
				t.Errorf("a program of the design ran (%v)", err)
			}
			if code == 0 {
				t.Errorf("exit 0: %s %s", out, errs)
			}
		})
	}
}

// Nothing newer that can't be read lets the older pass stand. Each case is made beside good evidence.
func TestGapNewerBadEvidenceWins(t *testing.T) {
	if code, out, errs := newGapDirs(t).run(); code != 0 {
		t.Fatalf("the good folders: exit %d %s %s", code, out, errs)
	}
	const newer = bmcDir + "/2026-12-12T110000Z"
	const run = "results/2026-12-11T100000Z"
	for name, make := range map[string]func(g gapDirs){
		"a run that is a link": func(g gapDirs) {
			g.result("../elsewhere", "FAIL", "")
			g.link(g.path("elsewhere"), run)
		},
		"a run that is a broken link": func(g gapDirs) { g.link("nowhere", run) },
		"a run that is a file":        func(g gapDirs) { g.write(run, "x") },
		"a run with no file":          func(g gapDirs) { g.must(os.Mkdir(g.path(run), 0o755)) },
		"results.json is a link":      func(g gapDirs) { g.link("../2026-12-10T100000Z/results.json", run+"/results.json") },
		"results.json outside a run":  func(g gapDirs) { g.write("results/results.json", `{"results":[{"id":"HW-01","status":"FAIL"}]}`) },
		"a late entry in a run":       func(g gapDirs) { g.result("2026-12-11T100000Z", "FAIL", "2026-12-13T10:00:00Z") },
		"results.json is null":        func(g gapDirs) { g.write(run+"/results.json", "null") },
		"a misspelt list of results":  func(g gapDirs) { g.write(run+"/results.json", `{"result":[{"id":"HW-01","status":"FAIL"}]}`) },
		"the list of results is null": func(g gapDirs) { g.write(run+"/results.json", `{"results":null}`) },
		"a pass dated after a bad run": func(g gapDirs) {
			g.result("2026-12-10T100000Z", "PASS", "2026-12-11T12:00:00Z")
			g.write(run+"/results.json", "{")
		},
		"a pass dated after a bad time": func(g gapDirs) {
			g.result("2026-12-10T100000Z", "PASS", "2026-12-11T12:00:00Z")
			g.result("2026-12-11T100000Z", "FAIL", "noon")
		},
		"a bad time, then an older pass carried along": func(g gapDirs) {
			g.result("2026-12-11T100000Z", "FAIL", "noon")
			g.result("2026-12-12T100000Z", "PASS", "2026-12-09T10:00:00Z")
		},

		"another version of the kind": func(g gapDirs) {
			g.capture("redfish-inventory/v2", "node1", "2026-12-12T110000Z", "10.0.0.1", "unreachable", nil)
		},
		"another version, broken": func(g gapDirs) {
			g.write("captures/redfish-inventory/v2/node1/2026-12-12T110000Z/capture.json", "{")
		},
		"the version in capitals": func(g gapDirs) {
			g.capture("redfish-inventory/V1", "node1", "2026-12-12T110000Z", "10.0.0.1", "unreachable", nil)
		},
		"a kind with no version": func(g gapDirs) {
			g.capture("redfish-inventory", "node1", "2026-12-12T110000Z", "10.0.0.1", "unreachable", nil)
		},
		"a capture that is a link": func(g gapDirs) {
			g.capture("redfish-inventory/v1", "node1", "2026-12-12T110000Z", "10.0.0.1", "unreachable", nil)
			g.must(os.Rename(g.path(newer), g.path("elsewhere")))
			g.link(g.path("elsewhere"), newer)
		},
		"a capture that is a file":           func(g gapDirs) { g.write(newer, "x") },
		"a capture with no capture.json":     func(g gapDirs) { g.write(newer+"/Systems-1.json", "{}") },
		"an empty capture":                   func(g gapDirs) { g.must(os.Mkdir(g.path(newer), 0o755)) },
		"capture.json is a folder":           func(g gapDirs) { g.must(os.MkdirAll(g.path(newer+"/capture.json"), 0o755)) },
		"capture.json is a link":             func(g gapDirs) { g.link("../2026-12-12T100000Z/capture.json", newer+"/capture.json") },
		"no time in the name, and no file":   func(g gapDirs) { g.must(os.Mkdir(g.path(bmcDir+"/2026-12-12T11:00:00Z"), 0o755)) },
		"a link with no time in the name":    func(g gapDirs) { g.link("2026-12-12T100000Z", bmcDir+"/latest") },
		"capture.json in the target's place": func(g gapDirs) { g.write(bmcDir+"/capture.json", "{}") },
		"the target once more, as a link":    func(g gapDirs) { g.link("node1", "captures/redfish-inventory/v1/NODE1") },
		"the target is a link": func(g gapDirs) {
			g.must(os.Rename(g.path(bmcDir), g.path("elsewhere")))
			g.link(g.path("elsewhere"), bmcDir)
		},
		"the version is a link": func(g gapDirs) {
			g.must(os.Rename(g.path("captures/redfish-inventory/v1"), g.path("elsewhere")))
			g.link(g.path("elsewhere"), "captures/redfish-inventory/v1")
		},
		"the kind is a link": func(g gapDirs) {
			g.must(os.Rename(g.path("captures/redfish-inventory"), g.path("elsewhere")))
			g.link(g.path("elsewhere"), "captures/redfish-inventory")
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGapDirs(t)
			make(g)
			if code, out, errs := g.run(); code == 0 {
				t.Errorf("exit 0: %s%s", out, errs)
			}
		})
	}
	// What is later than --at as a whole stays hidden, and so do a collector's unfinished folders.
	for name, make := range map[string]func(g gapDirs){
		"a later run":        func(g gapDirs) { g.write("results/2026-12-13T100000Z/results.json", "{") },
		"a later capture":    func(g gapDirs) { g.must(os.Mkdir(g.path(bmcDir+"/2026-12-13T100000Z"), 0o755)) },
		"an empty list":      func(g gapDirs) { g.write("results/2026-12-11T100000Z/results.json", `{"results":[]}`) },
		"an unfinished one":  func(g gapDirs) { g.write(bmcDir+"/.2026-12-12T110000Z.part/Systems-1.json", "{}") },
		"an unfinished run":  func(g gapDirs) { g.write("results/.2026-12-11T100000Z.part/results.json", "{") },
		"a text beside them": func(g gapDirs) { g.write("results/README.md", "x"); g.write(bmcDir+"/README.md", "x") },
	} {
		t.Run(name, func(t *testing.T) {
			g := newGapDirs(t)
			make(g)
			if code, out, errs := g.run(); code != 0 {
				t.Errorf("exit %d: %s%s", code, out, errs)
			}
		})
	}
}

const safeSwitch = "argonaut: 1\nsite: {id: x}\ndevices:\n  node1: {kind: server}\n  sw1:\n    kind: switch\n    switch: {os: fsos, mgmt: 10.0.0.2, config: sw.tmpl}\n"

// No text of a file outside the three folders gets into what is printed, or stands for evidence.
func TestGapFollowsNoLinkOutOfItsFolders(t *testing.T) {
	const secret = "outside-words"
	for name, make := range map[string]func(g gapDirs){
		"a template": func(g gapDirs) {
			g.write("design/site.yaml", safeSwitch)
			g.write("out", secret+"\n  "+secret+"\n")
			g.link("../out", "design/sw.tmpl")
		},
		"a folder of the design": func(g gapDirs) {
			g.write("design/site.yaml", strings.Replace(safeSwitch, "sw.tmpl", "sub/sw.tmpl", 1))
			g.write("out/sw.tmpl", secret+"\n")
			g.link("../out", "design/sub")
		},
		"a file that nothing reads": func(g gapDirs) { g.write("out", secret); g.link("../out", "design/notes") },
		"site.yaml": func(g gapDirs) {
			g.write("out", secret+": 1\n")
			g.must(os.Remove(g.path("design/site.yaml")))
			g.link("../out", "design/site.yaml")
		},
		"a raw file": func(g gapDirs) {
			g.write("out", `{"SerialNumber":"`+secret+`"}`)
			g.must(os.Remove(g.path(bmcDir + "/2026-12-12T100000Z/Systems-1.json")))
			g.link(g.path("out"), bmcDir+"/2026-12-12T100000Z/Systems-1.json")
		},
		"a raw file that would pass": func(g gapDirs) {
			g.must(os.Rename(g.path(bmcDir+"/2026-12-12T100000Z/Systems-1.json"), g.path("out")))
			g.link(g.path("out"), bmcDir+"/2026-12-12T100000Z/Systems-1.json")
		},
		"a raw file inside": func(g gapDirs) {
			d := bmcDir + "/2026-12-12T100000Z/"
			g.must(os.Rename(g.path(d+"Systems-1.json"), g.path(d+"other")))
			g.link("other", d+"Systems-1.json")
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGapDirs(t)
			make(g)
			for _, form := range [][]string{nil, {"--json"}} {
				code, out, errs := g.run(form...)
				if code == 0 || strings.Contains(out+errs, secret) {
					t.Errorf("exit %d: %s%s", code, out, errs)
				}
			}
		})
	}
	// What the person names on the command line may be a link.
	g := newGapDirs(t)
	for _, d := range []string{"design", "captures", "results"} {
		g.must(os.Rename(g.path(d), g.path("real-"+d)))
		g.link("real-"+d, d)
	}
	if code, out, errs := g.run(); code != 0 {
		t.Errorf("the folders are links: exit %d %s%s", code, out, errs)
	}
}

// Neither a pipe with no writer nor a file with no end holds reef gap.
func TestGapReadsRegularFilesOfBoundedSize(t *testing.T) {
	pipe := func(g gapDirs, name string) {
		_ = os.Remove(g.path(name))
		g.must(os.MkdirAll(filepath.Dir(g.path(name)), 0o755))
		g.must(syscall.Mkfifo(g.path(name), 0o644))
	}
	// huge has no blocks on the disk, so it costs nothing until it is read.
	huge := func(g gapDirs, name string) {
		g.write(name, "")
		g.must(os.Truncate(g.path(name), 200<<20))
	}
	for name, make := range map[string]func(g gapDirs){
		"a pipe in the design":      func(g gapDirs) { pipe(g, "design/notes") },
		"a pipe as site.yaml":       func(g gapDirs) { pipe(g, "design/site.yaml") },
		"a pipe as capture.json":    func(g gapDirs) { pipe(g, bmcDir+"/2026-12-12T110000Z/capture.json") },
		"a pipe as a raw file":      func(g gapDirs) { pipe(g, bmcDir+"/2026-12-12T100000Z/Systems-1.json") },
		"a pipe as a capture":       func(g gapDirs) { pipe(g, bmcDir+"/2026-12-12T110000Z") },
		"a pipe as results.json":    func(g gapDirs) { pipe(g, "results/2026-12-11T100000Z/results.json") },
		"a huge file in the design": func(g gapDirs) { huge(g, "design/notes") },
		"a huge capture.json":       func(g gapDirs) { huge(g, bmcDir+"/2026-12-12T110000Z/capture.json") },
		"a huge raw file":           func(g gapDirs) { huge(g, bmcDir+"/2026-12-12T100000Z/Systems-1.json") },
		"a huge results.json":       func(g gapDirs) { huge(g, "results/2026-12-11T100000Z/results.json") },
	} {
		t.Run(name, func(t *testing.T) {
			g := newGapDirs(t)
			make(g)
			if code, out, errs := g.run(); code == 0 {
				t.Errorf("exit 0: %s%s", out, errs)
			} else if strings.HasPrefix(name, "a huge") && !strings.Contains(out+errs, "larger than") && !strings.Contains(out+errs, "results.json cannot be read") {
				t.Errorf("no word of the size: %s%s", out, errs)
			}
		})
	}
}

// What is no part of the design changes nothing, whatever lies there: it is neither followed nor opened.
func TestGapPassesOverWhatIsNoPartOfTheDesign(t *testing.T) {
	g := newGapDirs(t)
	plain, first, _ := gapJSON(g)
	for name, make := range map[string]func(g gapDirs, at string){
		"a file":        func(g gapDirs, at string) { g.write(at, "x") },
		"a link":        func(g gapDirs, at string) { g.write("out", "x"); g.link("../out", at) },
		"a broken link": func(g gapDirs, at string) { g.link("nowhere", at) },
		"a pipe":        func(g gapDirs, at string) { g.must(syscall.Mkfifo(g.path(at), 0o644)) },
		"a huge file":   func(g gapDirs, at string) { g.write(at, ""); g.must(os.Truncate(g.path(at), 200<<20)) },
	} {
		for _, at := range []string{".reef", ".reef/x", "cuttle/.reef", "cuttle/.reef/x", "runner-labels.yaml", "AGENTS.md", "notes.md"} {
			t.Run(name+" at "+at, func(t *testing.T) {
				g := newGapDirs(t)
				g.must(os.MkdirAll(filepath.Dir(g.path("design/"+at)), 0o755))
				make(g, "design/"+at)
				if hash, out, errs := gapJSON(g); hash != plain || out != first {
					t.Errorf("%s %s%s", hash, out, errs)
				}
			})
		}
	}
	// The same names further down, and one that the design names, are part of it.
	for _, at := range []string{"sub/AGENTS.md", "sub/.reef", "cuttle/AGENTS.md", "cuttle/units/.reef"} {
		g := newGapDirs(t)
		g.link("nowhere", "design/"+at)
		if code, _, errs := g.run(); code != 2 || !strings.Contains(errs, "is a link") {
			t.Errorf("a link at %s: exit %d %s", at, code, errs)
		}
	}
	named := newGapDirs(t)
	named.write("design/site.yaml", "argonaut: 1\nsite: {id: x}\ndevices:\n  node1:\n    kind: server\n    bmc: {addr: 10.0.0.1, serial: S1, tls: {ca: ca.md}}\n")
	named.link("nowhere", "design/ca.md")
	if code, _, errs := named.run(); code != 2 || !strings.Contains(errs, "is a link") {
		t.Errorf("a named file that is a link: exit %d %s", code, errs)
	}
}

// The same folders give the same bytes, whatever git does in its own, and reef gap writes nothing.
func TestGapSameBytesWithGit(t *testing.T) {
	g := plcDirs(t)
	plain, _, _ := gapJSON(g)
	g.commit(g.path("design"))
	first, out, _ := gapJSON(g)
	if first != plain {
		t.Errorf("the design's hash covers .git: %s, and without it %s", first, plain)
	}
	later := time.Now().Add(time.Hour)
	g.must(os.Chtimes(g.path("design/cuttle/units/unit-a/nautilus.yaml"), later, later))
	before := treeBytes(t, g.root)
	_, again, _ := gapJSON(g)
	if out != again {
		t.Errorf("another time of a file changed the report:\n%s\n%s", out, again)
	}
	if treeBytes(t, g.root) != before {
		t.Error("reef gap wrote in its folders")
	}
	g.must(os.Rename(g.path("design"), g.path("first")))
	g.git(g.root, "clone", "-q", g.path("first"), g.path("design"))
	if _, clone, _ := gapJSON(g); clone != out {
		t.Errorf("a clone gives another report:\n%s\n%s", out, clone)
	}
}

// What git says is never in the report: it depends on the machine's language and on git's version.
func TestGapKeepsGitsWordsOut(t *testing.T) {
	g := plcDirs(t)
	g.git(g.path("design"), "init", "-q")
	_, out, _ := g.run()
	for _, w := range []string{"fatal", "Needed a single"} {
		if strings.Contains(out, w) {
			t.Errorf("%q in %s", w, out)
		}
	}
	if !strings.Contains(out, "no tree id for the design's unit") {
		t.Errorf("no word of the missing tree: %s", out)
	}
}

func gapJSON(g gapDirs) (design, out, errs string) {
	g.t.Helper()
	_, out, errs = g.run("--json")
	var r struct{ Design string }
	g.must(json.Unmarshal([]byte(out), &r))
	return r.Design, out, errs
}

// treeBytes is every file under root with what it holds.
func treeBytes(t *testing.T, root string) string {
	t.Helper()
	var b bytes.Buffer
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		c, err := os.ReadFile(p)
		fmt.Fprintf(&b, "%s %q\n", p, c)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// No name or text in the folders can move the cursor, colour the terminal or write a line of its own.
func TestGapPrintsNoControlCharacters(t *testing.T) {
	const evil = `\e]0;x\a\n\nno open findings\n\u009b31m\u202e`
	for name, make := range map[string]func(g gapDirs){
		"a test's id":    func(g gapDirs) { g.write("design/tests.yaml", `tests: [{id: "`+evil+`", mode: auto}]`) },
		"an unknown key": func(g gapDirs) { g.write("design/tests.yaml", `"`+evil+`": 1`) },
		"a device": func(g gapDirs) {
			g.write("design/site.yaml", "argonaut: 1\nsite: {id: x}\ndevices:\n  \""+evil+"\": {kind: toaster}\n")
		},
		"a site's key": func(g gapDirs) { g.write("design/site.yaml", "argonaut: 1\nsite: {id: x}\n\""+evil+"\": 1\n") },
		"a raw value": func(g gapDirs) {
			g.write(bmcDir+"/2026-12-12T100000Z/Systems-1.json", `{"SerialNumber":"\u001b[2J\u009b31m\u202e\u007f"}`)
		},
		"a run's folder":  func(g gapDirs) { g.must(os.Mkdir(g.path("results/\x1b[2J\u009b\nno open findings"), 0o755)) },
		"a link's name":   func(g gapDirs) { g.link("x", "design/\x1b[2J\u009b\nno open findings") },
		"a capture's one": func(g gapDirs) { g.link("x", "captures/\x1b[2J\u009b\nno open findings") },
	} {
		t.Run(name, func(t *testing.T) {
			g := newGapDirs(t)
			make(g)
			for _, form := range [][]string{nil, {"--json"}} {
				code, out, errs := g.run(form...)
				if code == 0 {
					t.Errorf("exit 0: %q", out)
				}
				if strings.ContainsAny(out+errs, "\x1b\a\x7f\u009b\u202e") || strings.Contains(out+errs, "\nno open findings") {
					t.Errorf("%q %q", out, errs)
				}
				if form != nil && out != "" && !json.Valid([]byte(out)) {
					t.Errorf("not JSON: %s", out)
				}
			}
		})
	}
}

// A `reef: 1` design by the command: what is no part of it is passed over, its units lie at its root, and a wrong
// design is exit 2.
func TestGapOfAReefDesign(t *testing.T) {
	g := newGapDirs(t)
	g.write("design/site.yaml", "reef: 1\nsite: {id: x}\nplaces: {p: {kind: site}}\ndevices: {node1: {kind: server}}\nunits: {u1: {role: scada, in: p, redundancy: none}}\n")
	g.write("design/units/u1/nautilus.yaml", "name: u1\n")
	hash, first, errs := gapJSON(g)
	if hash == "" || !strings.Contains(first, `"site/u1/unit"`) {
		t.Fatalf("%s%s", first, errs)
	}
	if code, _, errs := g.run(); code != 1 {
		t.Errorf("exit %d %s", code, errs)
	}
	g.link("nowhere", "design/notes")
	g.link("nowhere", "design/README.md")
	g.link("nowhere", "design/cuttle")
	if again, out, errs := gapJSON(g); again != hash || out != first {
		t.Errorf("%s%s", out, errs)
	}
	g.link("nowhere", "design/units/u1/x")
	if code, _, errs := g.run(); code != 2 || !strings.Contains(errs, "is a link") {
		t.Errorf("a link in a unit: exit %d %s", code, errs)
	}
	g.must(os.Remove(g.path("design/units/u1/x")))
	g.link("nowhere", "design/site")
	if code, _, errs := g.run(); code != 2 || !strings.Contains(errs, "site") {
		t.Errorf("site/ is a link: exit %d %s", code, errs)
	}
}
