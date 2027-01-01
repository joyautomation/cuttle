package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter/fake"
	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// said runs cuttle check here and returns its exit code and all that it printed.
func said(t *testing.T, args ...string) (int, string) {
	t.Helper()
	return printed(t, func() int { return runCheck(args) })
}

// printed is what run returns and prints.
func printed(t *testing.T, run func() int) (int, string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	o, e := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = w, w
	defer func() { os.Stdout, os.Stderr = o, e }()
	got := make(chan string)
	go func() { b, _ := io.ReadAll(r); got <- string(b) }()
	code := run()
	w.Close()
	return code, <-got
}

// In an agent's sandbox the command judges by the file it is given, or it checks nothing. It
// never says the "ok" of a check by hand.
func TestCuttleCheckForAnAgent(t *testing.T) {
	d := t.TempDir()
	put := func(p, body string) {
		t.Helper()
		p = filepath.Join(d, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const kept = "name: u\ntags: [{ name: A, role: state, init: 1, retain: true }]\n"
	put("system.yaml", "version: 1\ninstances: [{name: a}]\nassign: [{unit: u, on: a}]\n")
	put("units/u/nautilus.yaml", kept)
	t.Chdir(d)
	at := filepath.Join(t.TempDir(), runnerapi.CheckFile)
	give := func(g system.Given) {
		t.Helper()
		b, err := json.Marshal(g)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv(runnerapi.CheckEnv, at)
	nothing := func(what, why string, args ...string) {
		t.Helper()
		if code, s := said(t, args...); code != 2 || !strings.Contains(s, "NOTHING was checked: ") || !strings.Contains(s, why) || strings.Contains(s, "ok") {
			t.Errorf("%s: exit %d: %s", what, code, s)
		}
	}
	v := cuttleVersion()
	nothing("no file", "can't be read")
	for what, body := range map[string]string{"not JSON": "{", "no version": `{"units":[]}`, "a field more": `{"cuttle":"` + v + `","units":[],"unkept":{},"more":1}`} {
		if err := os.WriteFile(at, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		why := "can't be read"
		if what == "no version" {
			why = "names no version"
		}
		nothing(what, why)
	}
	if err := os.WriteFile(at, []byte(`{"cuttle":"v9.9.9","shape":"another"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	nothing("another version, of another shape", "this is cuttle "+v+", and v9.9.9 checks your work")
	was, err := system.GivenOf(d, v)
	if err != nil {
		t.Fatal(err)
	}
	give(was)
	nothing("a folder", "with nothing after it", "units/u")
	if code, s := said(t); code != 0 || !strings.Contains(s, "warning: ") || !strings.Contains(s, "no error by Cuttle's own rules") || !strings.Contains(s, "on removed tests, on the types of tags read from other units and on files outside units/, are not in this") || strings.Contains(s, ": ok") {
		t.Errorf("what was there before: %d %s", code, s)
	}
	put("units/u/nautilus.yaml", strings.Replace(kept, "}]", "}, { name: B, role: state, init: 1, retain: true }]", 1))
	put("units/fresh/nautilus.yaml", "name: fresh\n")
	if code, s := said(t); code != 1 || !strings.Contains(s, system.IDRetain) || !strings.Contains(s, system.IDUnassigned) || !strings.Contains(s, "cuttle check: 2 of these are errors") {
		t.Errorf("a new unit and a new value: %d %s", code, s)
	}
	// By hand nobody knows what was before.
	os.Unsetenv(runnerapi.CheckEnv)
	if code, s := said(t); code != 0 || !strings.HasSuffix(s, "cuttle check: ok\n") {
		t.Errorf("by hand: %d %s", code, s)
	}
	inSandbox = func() bool { return true }
	defer func() { inSandbox = sandbox.Inside }()
	nothing("the variable got lost", "didn't say what to check against")
}

// A runner gives its agent this very program under the name that the brief uses, and no
// other tool than before.
func TestTheToolsOfARunnersAgent(t *testing.T) {
	t.Setenv(sandbox.UnsafeEnv, "1")
	made := runnerSandbox
	defer func() { runnerSandbox = made }()
	var got map[string]string
	runnerSandbox = func(tools map[string]string, roots, refuse []string) *sandbox.Bwrap {
		got = tools
		return made(tools, roots, refuse)
	}
	o := fakeRunnerOpts(t)
	r, err := newRunner(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	r.Lock.Close()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	naut, _ := filepath.EvalSymlinks(o.Naut)
	if len(got) != 2 || got["cuttle"] != self || got["naut"] != naut {
		t.Errorf("%q", got)
	}
	if _, ok := r.Adapter.(*fake.Fake); !ok || r.Info.Version != cuttleVersion() {
		t.Errorf("%T says it is %s", r.Adapter, r.Info.Version)
	}
}

// A program that lies where no sandbox gets a file from ends the start, and the words say what
// to do. Not even the unsafe variable lets the agent run without a sandbox for it.
func TestACuttleInTheWrongPlaceEndsTheStart(t *testing.T) {
	made := runnerSandbox
	defer func() { runnerSandbox = made }()
	wrong := filepath.Join(t.TempDir(), ".git", "cuttle")
	if err := os.Mkdir(filepath.Dir(wrong), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrong, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	place := ""
	runnerSandbox = func(tools map[string]string, roots, refuse []string) *sandbox.Bwrap {
		if place != "" {
			tools["cuttle"] = place
		}
		b := made(tools, roots, refuse)
		b.Bwrap = "/bin/false" // there, and no sandbox comes of it
		return b
	}
	for _, unsafe := range []string{"", "1"} {
		t.Setenv(sandbox.UnsafeEnv, unsafe)
		place = wrong
		r, err := newRunner(context.Background(), fakeRunnerOpts(t))
		if r != nil || err == nil || !strings.Contains(err.Error(), "the cuttle program has to be moved") || !strings.Contains(err.Error(), "has a .git component") || strings.Contains(err.Error(), "can't run on this host") {
			t.Errorf("unsafe %q: %v", unsafe, err)
		}
	}
	// A host that has no sandbox is another matter: there the variable still counts.
	place = ""
	r, err := newRunner(context.Background(), fakeRunnerOpts(t))
	if err != nil {
		t.Fatal(err)
	}
	r.Lock.Close()
	if _, ok := r.Adapter.(*fake.Fake).Runner.(*sandbox.Unsafe); !ok {
		t.Errorf("%T", r.Adapter.(*fake.Fake).Runner)
	}
}

// Through a real serve, a real runner and its sandbox: the agent leaves a new unit that no
// instance has, a value that nothing keeps and a pump that no pipe meets, beside what was wrong
// on main before. `cuttle check` tells it what the gate then says, finding by finding. A runner
// with another cuttle isn't told of the command, and gets nothing from it.
func TestAnAgentRunsCuttleCheck(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n", map[string]string{
		"units/lift/nautilus.yaml": "name: lift\ntags:\n  - { name: Old, role: state, init: 1, retain: true }\n",
		"units/idle/nautilus.yaml": "name: idle\n",
	})
	build := func(name, version string) string {
		t.Helper()
		p := filepath.Join(e.bin, name)
		if out, err := exec.Command("go", "build", "-ldflags", "-X main.versionForTests="+version, "-o", p, ".").CombinedOutput(); err != nil {
			t.Fatalf("go build: %v\n%s", err, out)
		}
		return p
	}
	e.cuttle = build("cuttle", "v0.0.1-same")
	other := build("cuttle-other", "v0.0.2-other")
	agent := e.script("agent", `#!/bin/sh
grep -q '^- .cuttle check.$' && echo "the brief NAMES it"
mkdir -p units/fresh
echo 'name: fresh' > units/fresh/nautilus.yaml
grep -q New units/lift/nautilus.yaml || echo '  - { name: New, role: state, init: 1, retain: true }' >> units/lift/nautilus.yaml
echo '{"canvas":{"width":800,"height":600},"equipment":[{"id":"P","component":"Pump","x":100,"y":100,"width":90}],"pipes":[{"points":[[400,400],[500,400]]}]}' > units/lift/pump.mimic.json
cuttle check 2>&1 | sed 's/^/SAID /'
env -u CUTTLE_CHECK cuttle check > /tmp/lost 2>&1; echo "LOST $? $(head -n 1 /tmp/lost)"
[ -e /cuttle/check.json ] && echo "FILE $(cat /cuttle/check.json)"
echo '@cost 0.01'
`)
	srv := e.serve(nil)
	run := func(name, bin string) *proc {
		t.Helper()
		token := filepath.Join(e.tmp, name+".token")
		if out, err := exec.Command(e.cuttle, "runner-token", "add", "--state", e.state, "--name", name, "--out", token).CombinedOutput(); err != nil {
			t.Fatalf("runner-token add: %v\n%s", err, out)
		}
		return start(t, name, nil, bin, "runner", "--server", e.origin, "--token-file", token,
			"--fake-agent", agent, "--naut", e.naut, "--state", filepath.Join(e.tmp, name+"-state"))
	}
	// result waits for the request to come to review, and returns what the last round's agent
	// said and that round.
	result := func(c *client, id string) (lines []string, last store.Round) {
		t.Helper()
		var d api.Detail
		waitFor(t, "review", 2*time.Minute, func() bool { d = c.detail(id); return d.State == store.Review })
		for _, ev := range c.events(id).Events {
			lines = append(lines, strings.Split(ev.Text, "\n")...)
		}
		return lines, d.Rounds[len(d.Rounds)-1]
	}

	same := run("same", e.cuttle)
	c, id := e.fileRequest()
	lines, last := result(c, id)
	if !slices.Contains(lines, "the brief NAMES it") {
		t.Errorf("the brief doesn't name the command: %q", lines)
	}
	// Without the variable the program sees for itself that it is in a sandbox.
	if want := "LOST 2 cuttle check: NOTHING was checked: this round didn't say what to check against"; !slices.Contains(lines, want) {
		t.Errorf("no line %q in %q", want, lines)
	}
	var told, gate []string
	for _, l := range lines {
		if s, ok := strings.CutPrefix(l, "SAID "); ok && !strings.HasPrefix(s, "cuttle check: ") {
			told = append(told, s)
		}
		if s, ok := strings.CutPrefix(l, "FILE "); ok {
			if want := `{"cuttle":"v0.0.1-same","units":["idle","lift"],"unkept":{"lift":{"names":["Old"]}},"links":{"files":{},"tags":{"idle":null,"lift":["Old"]}},"files":[`; !strings.HasPrefix(s, want) || !strings.Contains(s, `"units/idle/nautilus.yaml"`) {
				t.Errorf("the file:\n%s\nwant\n%s", s, want)
			}
		}
	}
	ids := map[string]bool{}
	for _, s := range last.Gate {
		if s.Step != store.StepCuttleCheck {
			continue
		}
		for _, d := range s.Diagnostics {
			f := system.Finding{Warning: d.Severity == store.SevWarning, Note: d.Severity == store.SevInfo, File: d.File, ID: d.ID, Message: d.Message}
			gate = append(gate, f.String())
			ids[d.ID] = true
		}
	}
	slices.Sort(told)
	slices.Sort(gate)
	if !slices.Equal(told, gate) || !ids[system.IDUnassigned] || !ids[system.IDRetain] || !ids[system.IDScreenPipe] {
		t.Errorf("the command said\n%s\nand the gate\n%s", strings.Join(told, "\n"), strings.Join(gate, "\n"))
	}
	if strings.Contains(srv.out.String(), "agents aren't told") {
		t.Error("serve says that it isn't offered")
	}
	if st, b := c.do(http.MethodPost, "/_cuttle/api/requests/"+id+"/reject", "application/json", bytes.NewReader([]byte(`{"reason":"done"}`))); st >= 300 {
		t.Fatalf("reject: %d %s", st, b)
	}
	same.stop(t, syscall.SIGINT, false)

	run("other", other)
	c, id = e.fileText("once more")
	lines, _ = result(c, id)
	all := strings.Join(lines, "\n")
	if strings.Contains(all, "NAMES it") || strings.Contains(all, "FILE ") || !strings.Contains(all, "SAID cuttle check: NOTHING was checked") {
		t.Errorf("another version:\n%s", all)
	}
	if n := strings.Count(srv.out.String(), "runner other has cuttle v0.0.2-other and this is v0.0.1-same"); n != 1 {
		t.Errorf("serve said why %d times", n)
	}
}

// Through a real serve, runner, sandbox and git: an agent removes what it tried out, can't remove what was there
// before, nor change Cuttle's list of that, and asks. The file that it emptied instead is in no commit, and the request waits for the answer.
func TestAnAgentThatOnlyAsks(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n", map[string]string{"units/lift/nautilus.yaml": "name: lift\n"})
	e.cuttle = filepath.Join(e.bin, "cuttle-same")
	if out, err := exec.Command("go", "build", "-ldflags", "-X main.versionForTests=v0.0.1-same", "-o", e.cuttle, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	agent := e.script("agent", `#!/bin/sh
grep -q 'cuttle remove <file>' && echo "the brief NAMES it"
echo x > units/lift/tried.st
cuttle remove units/lift/tried.st 2>&1 | sed 's/^/SAID /'
[ -e units/lift/tried.st ] && echo "STILL there"
(echo '{"cuttle":"v0.0.1-same","units":[],"unkept":{},"files":[]}' > /cuttle/check.json) 2>/dev/null && echo "WROTE the list"
rm -f /cuttle/check.json 2>/dev/null && echo "WROTE the list"
cuttle remove units/lift/nautilus.yaml 2>&1 | sed 's/^/SAID /'
[ -e units/lift/nautilus.yaml ] || echo "LOST the manifest"
printf 'PROGRAM Trial\n(* nothing *)\nEND_PROGRAM\n' > units/lift/trial.st
printf '1. Where does midnight come from?\n' > QUESTIONS.md
echo '@cost 0.01'
`)
	e.serve(nil)
	token := filepath.Join(e.tmp, "r.token")
	if out, err := exec.Command(e.cuttle, "runner-token", "add", "--state", e.state, "--name", "r", "--out", token).CombinedOutput(); err != nil {
		t.Fatalf("runner-token add: %v\n%s", err, out)
	}
	start(t, "r", nil, e.cuttle, "runner", "--server", e.origin, "--token-file", token, "--fake-agent", agent, "--naut", e.naut, "--state", filepath.Join(e.tmp, "r-state"))
	c, id := e.fileRequest()
	var d api.Detail
	waitFor(t, "the round's end", 2*time.Minute, func() bool {
		d = c.detail(id)
		return d.State == store.Questions || d.State == store.Review || d.State == store.Failed
	})
	l := d.Rounds[0]
	if d.State != store.Questions || l.Commit != "" || !slices.Equal(l.Questions, []string{"Where does midnight come from?"}) || !slices.Equal(l.LeftOut, []string{"units/lift/trial.st"}) {
		t.Errorf("%s %+v", d.State, l)
	}
	var said []string
	for _, ev := range c.events(id).Events {
		said = append(said, strings.Split(ev.Text, "\n")...)
	}
	for _, want := range []string{"the brief NAMES it", "SAID cuttle remove: units/lift/tried.st is gone", `SAID cuttle remove: NOTHING was removed: "units/lift/nautilus.yaml" was there when the round began`} {
		if !slices.Contains(said, want) {
			t.Errorf("no line %q in %q", want, said)
		}
	}
	if all := strings.Join(said, "\n"); strings.Contains(all, "STILL") || strings.Contains(all, "LOST") || strings.Contains(all, "WROTE") {
		t.Error(all)
	}
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", e.repo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if at := git("rev-parse", "req/"+id); at != d.Base {
		t.Errorf("the branch is at %s, not at %s", at, d.Base)
	}
	if files := git("ls-tree", "-r", "--name-only", "req/"+id); strings.Contains(files, "trial.st") || !strings.Contains(files, "units/lift/nautilus.yaml") {
		t.Errorf("the branch has\n%s", files)
	}
}

// Through a real serve, runner, sandbox and git, by the commands that the real agent has: a request takes a unit
// away that was there before, all of it, and the card has the red flag for it.
func TestAnAgentTakesAUnitAway(t *testing.T) {
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign:\n  - {unit: lift, on: a}\n  - {unit: tank, on: a}\n", map[string]string{
		"units/lift/nautilus.yaml": "name: lift\n", "units/lift/.gitignore": "x\n", "units/tank/nautilus.yaml": "name: tank\n", "units/tank/programs/main.st": "PROGRAM main\nEND_PROGRAM\n", "units/tank/a_test.yaml": "tests: []\n"})
	e.cuttle = filepath.Join(e.bin, "cuttle-same")
	if out, err := exec.Command("go", "build", "-ldflags", "-X main.versionForTests=v0.0.1-same", "-o", e.cuttle, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	agent := e.script("agent", `#!/bin/sh
grep -q 'cuttle remove units/<name>' && echo "the brief NAMES it"
cuttle remove units/tank/programs/main.st 2>&1 | sed 's/^/SAID /'
cuttle remove units/tank/programs 2>&1 | sed 's/^/SAID /'
cuttle remove units/lift 2>&1 | sed 's/^/SAID /'
cuttle remove units/tank/ 2>&1 | sed 's/^/SAID /'
[ -e units/tank ] && echo "STILL there"
sed -i '/unit: tank/d' system.yaml
echo '@cost 0.01'
`)
	e.serve(nil)
	token := filepath.Join(e.tmp, "r.token")
	if out, err := exec.Command(e.cuttle, "runner-token", "add", "--state", e.state, "--name", "r", "--out", token).CombinedOutput(); err != nil {
		t.Fatalf("runner-token add: %v\n%s", err, out)
	}
	start(t, "r", nil, e.cuttle, "runner", "--server", e.origin, "--token-file", token, "--fake-agent", agent, "--naut", e.naut, "--state", filepath.Join(e.tmp, "r-state"))
	c, id := e.fileText("Take the unit tank away.")
	var d api.Detail
	waitFor(t, "the round's end", 2*time.Minute, func() bool {
		d = c.detail(id)
		return d.State == store.Questions || d.State == store.Review || d.State == store.Failed
	})
	if d.State != store.Review || len(d.Rounds) != 1 || !slices.ContainsFunc(d.Flags, func(f store.Flag) bool { return f.Kind == store.FlagUnitRemoved && f.Severity == store.Red }) {
		t.Errorf("%s, %d rounds, flags %+v, checks %+v", d.State, len(d.Rounds), d.Flags, d.Rounds[0].Gate)
	}
	var said []string
	for _, ev := range c.events(id).Events {
		said = append(said, strings.Split(ev.Text, "\n")...)
	}
	for _, want := range []string{"the brief NAMES it", `SAID cuttle remove: NOTHING was removed: "units/tank/programs/main.st" was there when the round began`,
		`SAID cuttle remove: NOTHING was removed: "units/tank/programs" is no file, and no whole unit`, "SAID cuttle remove: units/tank/ is gone"} {
		if !slices.Contains(said, want) {
			t.Errorf("no line %q in %q", want, said)
		}
	}
	if !slices.ContainsFunc(said, func(l string) bool {
		return strings.HasPrefix(l, `SAID cuttle remove: NOTHING was removed: "units/lift" holds "units/lift/.gitignore", which only a person can take away`)
	}) {
		t.Errorf("lift has a file that stays, and nothing said so: %q", said)
	}
	if slices.Contains(said, "STILL there") {
		t.Error("the unit is still there")
	}
	out, err := exec.Command("git", "-C", e.repo, "ls-tree", "-r", "--name-only", "req/"+id).CombinedOutput()
	if err != nil || strings.Contains(string(out), "units/tank") || !strings.Contains(string(out), "units/lift/nautilus.yaml") {
		t.Errorf("the branch has, %v\n%s", err, out)
	}
}
