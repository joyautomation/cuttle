package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/boxserve"
	"github.com/joyautomation/reef/internal/report"
)

// boxFiles makes all that a person sets up for box-serve, in a folder of its own, and has this user count as root.
func boxFiles(t *testing.T, runnerAddr string) (file string, s boxserve.Settings) {
	t.Helper()
	t.Setenv("REEF_TEST_BOX_SERVE_OWNER", fmt.Sprint(os.Getuid()))
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(n string) string { return filepath.Join(d, n) }
	var out bytes.Buffer
	if code := boxServe([]string{"key", "--out", at("key")}, &out, &out); code != 0 {
		t.Fatal(out.String())
	}
	if err := os.Mkdir(at("tokens"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at("secret"), []byte(strings.Repeat("s", 44)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s = boxserve.Settings{Listen: fmt.Sprintf("127.0.0.1:%d", freePort(t)), Pin: strings.TrimSpace(out.String()), Key: at("key"), Repo: "/not/yet.git",
		GitTokens: at("tokens"), RunnerAddr: runnerAddr, Secret: at("secret")}
	writeSettings(t, at("settings.json"), s)
	for _, p := range []string{d, at("tokens")} { // whatever the umask is
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return at("settings.json"), s
}

func writeSettings(t *testing.T, file string, s boxserve.Settings) {
	t.Helper()
	b, err := json.Marshal(s)
	if err == nil {
		err = os.WriteFile(file, b, 0o644)
	}
	if err == nil {
		err = os.Chmod(file, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// b knows one address, box-serve's, by its key alone: it follows and reports there. The builder knows from where the
// report came, and believes nobody else who says so.
func TestAnInstanceBehindBoxServe(t *testing.T) {
	addr := fmt.Sprintf("127.0.0.1:%d", freePort(t))
	file, s := boxFiles(t, addr)
	p := newPair(t, "--runner-addr", addr, "--box-serve", file)
	b := p.login(p.origin, p.frontToken)
	waitFor(t, "the first go-ahead", 30*time.Second, func() bool { return gitOut(t, p.server, "for-each-ref", "refs/reef/go") != "" })
	p.add(true, "b", "b.join")
	p.join()
	s.Repo = p.server
	writeSettings(t, file, s)

	// Every git of box-serve's says what it was asked for.
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, asked := t.TempDir(), filepath.Join(t.TempDir(), "asked")
	if err := os.WriteFile(filepath.Join(bin, "git"), fmt.Appendf(nil, "#!/bin/sh\n{ echo \"$*\"; env; } >> %q\nexec %q \"$@\"\n", asked, git), 0o755); err != nil {
		t.Fatal(err)
	}
	startBox := func() *proc {
		x := start(t, "box-serve", []string{"PATH=" + bin + ":" + os.Getenv("PATH")}, p.reef, "box-serve", "--settings", file)
		waitFor(t, "box-serve to listen", 30*time.Second, func() bool {
			select {
			case <-x.done:
				t.Fatalf("it ended: %v\n%s", x.cmd.ProcessState, x.out)
			default:
			}
			return strings.Contains(x.out.String(), "listening on https://"+s.Listen)
		})
		return x
	}
	box := startBox()

	gitToken := filepath.Join(p.tmp, "b.git-token")
	p.run(true, "git-token", "add", "--box-serve", file, "--name", "b", "--out", gitToken)
	p.tokenFile = gitToken
	tokenFile := p.reports(addr)
	url := "https://" + s.Listen
	p.tell = []string{"--follow", url + "/git/b", "--follow-pin", s.Pin, "--report", url, "--report-token-file", tokenFile, "--report-pin", s.Pin}
	f, c := p.follow()

	seen := func() (x api.ReportedInstance) {
		t.Helper()
		var st api.InstanceStatus
		if code, out := b.do("GET", "/_reef/api/instance", "", nil); code != http.StatusOK || json.Unmarshal(out, &st) != nil || len(st.Instances) != 1 {
			t.Fatalf("instance: %d %s", code, out)
		}
		return st.Instances[0]
	}
	runs := func(number uint64) func() bool {
		return func() bool {
			x := seen()
			return x.Heard == api.HeardNow && x.Number == number && len(x.Units) == 1 && x.Units[0].State == api.ReportedRuns
		}
	}
	type kept struct {
		Report report.Report `json:"report"`
		Sender string        `json:"sender"`
	}
	saved := func() kept {
		t.Helper()
		var x struct {
			Instances map[string]kept `json:"instances"`
		}
		data, err := os.ReadFile(filepath.Join(p.e2e.state, "reports.json"))
		if err != nil || json.Unmarshal(data, &x) != nil {
			t.Fatalf("the saved reports: %v %s", err, data)
		}
		return x.Instances["b"]
	}
	waitFor(t, "the builder to hear of the first version", 2*time.Minute, runs(1))
	p.approve(b)
	waitFor(t, "the change to reach b", 2*time.Minute, runs(2))
	if got := saved().Sender; got != "127.0.0.1" {
		t.Errorf("the report came from %q", got)
	}

	own, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	readToken, err := os.ReadFile(gitToken)
	if err != nil {
		t.Fatal(err)
	}
	reportToken, gitsToken := strings.TrimSpace(string(own)), strings.TrimSpace(string(readToken))

	// A report straight to the builder that says from where it came: it is taken, and its address isn't.
	rep := saved().Report
	rep.Boot, rep.Seq = strings.Repeat("f", 32), 0
	waitFor(t, "a report with a made-up address to be taken", 30*time.Second, func() bool {
		rep.Seq++
		body, _ := json.Marshal(rep)
		r, _ := http.NewRequest("POST", "http://"+addr+report.Path, bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+reportToken)
		r.Header.Set("Reef-Sender-Address", "192.0.2.66")
		r.Header.Set("Reef-Sender-Code", strings.Repeat("0", 64))
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			time.Sleep(1100 * time.Millisecond) // one a second is taken, b's own too
			return false
		}
		return true
	})
	if x := saved(); x.Report.Boot != rep.Boot || x.Sender != "" {
		t.Errorf("after it the address is %q, of the report of %s", x.Sender, x.Report.Boot)
	}
	waitFor(t, "b's own next report to have its address", time.Minute, func() bool { return saved().Sender == "127.0.0.1" })

	// A push with the good token.
	was := gitOut(t, p.server, "for-each-ref")
	push := exec.Command("git", "-c", "http.pinnedPubkey="+s.Pin, "-c", "http.sslVerify=false", "-c", "credential.helper=",
		"-c", "credential.helper=!f() { echo username=x-access-token; echo password=$(cat "+gitToken+"); }; f", "--git-dir", p.server, "push", "--force", url+"/git/b", "refs/reef/go:refs/heads/main")
	push.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "HOME=/nonexistent"}
	if out, err := push.CombinedOutput(); err == nil || !strings.Contains(string(out), "not found") {
		t.Errorf("a push: %v %s", err, out)
	}
	if now := gitOut(t, p.server, "for-each-ref"); now != was {
		t.Errorf("the push changed the git server:\n%s\nwas\n%s", now, was)
	}

	// box-serve is gone for a while, and then b's git token.
	follows := func() api.Follows { t.Helper(); return *p.status(c).Follows }
	syscall.Kill(box.cmd.Process.Pid, syscall.SIGTERM)
	<-box.done
	if code := box.cmd.ProcessState.ExitCode(); code != 0 {
		t.Errorf("box-serve ended with %d", code)
	}
	waitFor(t, "b to say that its reports don't get through", time.Minute, func() bool { return follows().Reports.Trouble != "" })
	again := startBox()
	waitFor(t, "the reports to go on", time.Minute, func() bool { return follows().Reports.Trouble == "" })
	if follows().Refused != "" || follows().Trouble != "" {
		t.Errorf("b after that: %+v", follows())
	}
	p.run(true, "git-token", "revoke", "--box-serve", file, "--name", "b")
	waitFor(t, "b to say that the git server refuses it", time.Minute, func() bool { return follows().Trouble != "" })
	if n := p.edits(c); n != 1 {
		t.Errorf("the unit runs %d edits", n)
	}

	logs := map[string]string{"box-serve's log": box.out.String() + again.out.String(), "b's log": f.out.String(), "the builder's log": p.builder.out.String()}
	for name, path := range map[string]string{"what box-serve's git was given": asked, "what b's git was given": p.gitLog} {
		x, err := os.ReadFile(path)
		if err != nil || len(x) == 0 {
			t.Fatal(name, err)
		}
		logs[name] = string(x)
	}
	for where, text := range logs {
		for what, secret := range map[string]string{"the git token": gitsToken, "the report's token": reportToken, "the shared secret": strings.Repeat("s", 44)} {
			if strings.Contains(text, secret) {
				t.Errorf("%s is in %s", what, where)
			}
		}
	}
	if l := logs["box-serve's log"]; strings.Contains(l, "/git/") || strings.Contains(l, report.Path) {
		t.Errorf("box-serve logs a path:\n%s", l)
	}
	if strings.Contains(logs["what box-serve's git was given"], "GIT_PROTOCOL") {
		t.Error("git was told of a protocol")
	}
}
