package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// The first round links the lift to the well, as a brief says to where links work; the next one changes only a
// program. Then the well gets a tag, and the lift reads that too.
const agentLinks = `#!/bin/sh
cd units/lift || exit 1
if grep -q 'name: Flow' ../well/nautilus.yaml; then
  sed -i 's/^    tags: \[/    tags: [{ tag: Flow, type: LREAL }, /' links.yaml
  cd ../..
  cuttle links
elif grep -q 'W_Level + 1.0' main.st; then
  sed -i 's/^tags:/tags:\n  - { name: Flow, role: state, type: LREAL }/' ../well/nautilus.yaml
elif [ -e links.yaml ]; then
  sed -i 's/Shown := W_Level;/Shown := W_Level + 1.0;/' main.st
else
  printf 'reads:\n  - from: well\n    prefix: W\n    tags: [{ tag: Level, type: LREAL, unit: m }]\n' > links.yaml
  sed -i 's/^tags:/tag-files: [tags\/links.yaml]\ntags:/' nautilus.yaml
  printf 'PROGRAM PSt\nVAR_EXTERNAL\n W_Level : LREAL; W__Online : BOOL; Shown : LREAL;\nEND_VAR\nIF W__Online THEN Shown := W_Level; ELSE Shown := -1.0; END_IF;\nEND_PROGRAM\n' > main.st
  cd ../..
  [ -d /cuttle ] && echo 'IN the sandbox'
  cuttle links 2>&1 | sed 's/^/LINKS /'
  cuttle check 2>&1 | sed 's/^/CHECK /'
fi
echo '@cost 0.01'
`

// Links through cuttle serve as it is: the agent's command in its sandbox, the gate, the card's
// note, the values over a broker, a restart of the controller, and an owner that loses a tag.
func TestRealLinksThroughServe(t *testing.T) {
	l := realLiftToStart(t, agentLinks, "", "")
	const sys = "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}, {unit: well, on: a}]\n"
	const unit = "name: %s\ntasks:\n  - { program: main.st, scan: 100ms }\ntags:\n  - { name: %s, role: state, init: 0.0 }\ndriver: { type: memory }\n"
	seedRepo(t, l.repo, map[string]string{"system.yaml": sys, "AGENTS.md": "# agents\n",
		"units/lift/nautilus.yaml": fmt.Sprintf(unit, "lift", "Shown"), "units/lift/main.st": "PROGRAM PSt\nVAR_EXTERNAL\n Shown : LREAL;\nEND_VAR\nShown := 1.0;\nEND_PROGRAM\n",
		"units/well/nautilus.yaml": fmt.Sprintf(unit, "well", "Level"), "units/well/main.st": "PROGRAM PSt\nVAR_EXTERNAL\n Level : LREAL;\nEND_VAR\nLevel := 42.5;\nEND_PROGRAM\n"})
	if out, err := exec.Command("go", "build", "-ldflags", "-X main.versionForTests=v0.0.1-links", "-o", l.cuttle, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	l.srv = l.serve([]string{"CUTTLE_DEV_UNSAFE=1"}, "--fake-agent", l.script("agent", l.agent), "--link-broker", "tcp://"+mqttBroker(t))
	defer func() { l.down() }()
	if strings.Contains(l.srv.out.String(), "the links between units are cut off") {
		t.Errorf("serve says that naut is too old:\n%s", l.srv.out.String())
	}

	var said []string // by the agent of the last request
	apply := func(text string) api.Detail {
		t.Helper()
		var id string
		l.c, id = l.fileRequestText(text)
		d := l.until(id, store.Review)
		for _, g := range d.Rounds[len(d.Rounds)-1].Gate {
			if !g.OK {
				t.Fatalf("the checks fail: %+v", g)
			}
		}
		said = nil
		for _, ev := range l.c.events(id).Events {
			said = append(said, strings.Split(ev.Text, "\n")...)
		}
		l.approve(id)
		l.until(id, store.Applied)
		return d
	}
	// lift is the running lift's process, with the manifest that it runs.
	lift := func() (int, string) {
		for _, p := range controllers(t, l.state) {
			if m, _ := os.ReadFile(filepath.Join("/proc", fmt.Sprint(p), "cwd", "nautilus.yaml")); strings.Contains(string(m), "name: lift") || strings.Contains(string(m), "name: cuttle-lift") {
				return p, string(m)
			}
		}
		return 0, ""
	}
	// links waits until the lift runs well with this to say of its link to the well, and shows this value.
	links := func(when string, want []contract.LinkFault, shown float64) {
		t.Helper()
		var last string
		defer func() {
			if t.Failed() {
				t.Logf("%s: last seen: %s", when, last)
			}
		}()
		waitFor(t, when+": the lift and its link", time.Minute, func() bool {
			st, b := l.c.do("GET", "/_cuttle/api/instance", "", nil)
			var in struct {
				Units []api.UnitStatus `json:"units"`
			}
			if st != 200 || json.Unmarshal(b, &in) != nil {
				return false
			}
			i := slices.IndexFunc(in.Units, func(u api.UnitStatus) bool { return u.Unit == "lift" })
			p, _ := lift()
			if i < 0 || p == 0 {
				return false
			}
			env, _ := os.ReadFile(fmt.Sprintf("/proc/%d/environ", p)) // it may just have ended
			_, at, _ := strings.Cut("\x00"+string(env), "\x00NAUTILUS_ADDR=")
			at, _, _ = strings.Cut(at, "\x00")
			var v struct{ Tags map[string]any }
			json.Unmarshal([]byte(apiAnswer(at, "/api/state")), &v)
			last = fmt.Sprintf("%+v, Shown %v", in.Units[i], v.Tags["Shown"])
			return in.Units[i].Healthy && reflect.DeepEqual(in.Units[i].Links, want) && v.Tags["Shown"] == shown
		})
	}

	d := apply("show the level of the well on the lift")
	all := strings.Join(said, "\n")
	if !strings.Contains(all, "IN the sandbox") || !strings.Contains(all, "LINKS cuttle links: units/lift: made links_manifest.yaml, links_types.st, tags/links.yaml") || !strings.Contains(all, "no error by Cuttle's own rules") {
		t.Errorf("the agent saw:\n%s", all)
	}
	noted := false
	for _, g := range d.Rounds[len(d.Rounds)-1].Gate {
		for _, x := range g.Diagnostics {
			noted = noted || x.ID == system.IDLinksRead && strings.Contains(x.Message, "lift reads 1 tag of well over a link")
		}
	}
	if !noted {
		t.Error("the card doesn't say what is read")
	}
	if slices.ContainsFunc(d.Flags, func(f store.Flag) bool { return f.Kind == store.FlagLinksOff }) {
		t.Errorf("the card says that no value comes: %+v", d.Flags)
	}
	links("after the first change", nil, 42.5)
	apply("one more on the level") // a program alone
	links("after a change of a program", nil, 43.5)
	was, _ := lift()
	if was == 0 {
		t.Fatal("no lift runs")
	}
	if err := syscall.Kill(was, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "another lift", time.Minute, func() bool { p, _ := lift(); return p != 0 && p != was })
	links("after its controller was killed", nil, 43.5)

	// The well's new tag is taken out under the lift, which reads it by now.
	brought := apply("a flow for the well")
	apply("the well's flow on the lift")
	st, b := l.c.do("POST", "/_cuttle/api/requests/"+brought.ID+"/revert", "application/json", strings.NewReader("{}"))
	var made struct {
		ID string `json:"id"`
	}
	if st/100 != 2 || json.Unmarshal(b, &made) != nil || made.ID == "" {
		t.Fatalf("revert: %d %s", st, b)
	}
	d = l.until(made.ID, store.Review)
	const cut = "units/lift: neither nautilus.yaml nor a tag file of well declares these tags: \"Flow\""
	if d.Override == nil || !slices.Equal(d.Override.CutLinks, []string{cut}) || len(d.Override.Failed) > 0 {
		t.Fatalf("the revert's card: %+v, %+v", d.Override, d.Rounds[len(d.Rounds)-1].Gate)
	}
	body := func(override string) string {
		return fmt.Sprintf(`{"round":%d,"commit":%q,"tree":%q,"override":%q}`, d.Round, d.Commit, d.Tree, override)
	}
	if st, b := l.c.do("POST", "/_cuttle/api/requests/"+made.ID+"/approve", "application/json", strings.NewReader(body(""))); st != 409 {
		t.Errorf("approved without a word about the link: %d %s", st, b)
	}
	if st, b := l.c.do("POST", "/_cuttle/api/requests/"+made.ID+"/approve", "application/json", strings.NewReader(body(d.Override.Hash))); st != 200 {
		t.Fatalf("approve: %d %s", st, b)
	}
	l.until(made.ID, store.Applied)
	links("after the revert", []contract.LinkFault{{From: "well", Why: contract.LinkCut, Tags: []string{"Flow"}}}, -1)
}

// mqttBroker is an MQTT broker of this process.
func mqttBroker(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := mqtt.New(&mqtt.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	s.AddHook(new(auth.AllowHook), nil)
	if err := s.AddListener(listeners.NewNet("t", ln)); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	t.Cleanup(func() { s.Close() })
	return ln.Addr().String()
}

func TestLinkBrokerFlag(t *testing.T) {
	old := filepath.Join(t.TempDir(), "naut")
	if err := os.WriteFile(old, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for given, want := range map[string]string{"": " false", "tcp://127.0.0.1:1883": " true", "tcp://10.0.0.5:1883": "error", "127.0.0.1": "error"} {
		b, tooOld, err := linkBroker(t.Context(), given, old)
		got := fmt.Sprint(b, " ", tooOld)
		if err != nil {
			got = "error"
		}
		if got != want {
			t.Errorf("%q: %q, want %q (%v)", given, got, want, err)
		}
	}
}
