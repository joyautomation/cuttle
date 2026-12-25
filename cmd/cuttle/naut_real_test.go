package main

// The naut that --naut led to, repointed, deleted and replaced under a running cuttle serve,
// with the real naut: the unit starts in each case, and the instance says which it is.
// Needs CUTTLE_TEST_NAUT; CI builds naut at the pin.

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
)

func TestTheUnitsKeepToTheCheckedNaut(t *testing.T) {
	naut := realNaut(t)
	e := newE2ESystem(t, "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n")
	seedRepo(t, e.repo, map[string]string{
		"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: [{unit: lift, on: a}]\n",
		"units/lift/nautilus.yaml": "name: lift\nserver:\n  addr: \"localhost:8080\"\n" +
			"tasks:\n  - program: main.st\n    scan: 100ms\ntags:\n  - { name: Out, role: output, type: REAL }\ndriver:\n  type: memory\n",
		"units/lift/main.st": "PROGRAM PSt\nOut := 1.0;\nEND_PROGRAM\n",
	})
	// put writes a naut of its own at path, by a rename, as an upgrade does.
	put := func(path string) {
		t.Helper()
		in, err := os.Open(naut)
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		out, err := os.OpenFile(path+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(out, in); err != nil {
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	one, two, link := filepath.Join(e.bin, "naut-1"), filepath.Join(e.bin, "naut-2"), filepath.Join(e.bin, "naut-link")
	put(one)
	put(two)
	point := func(to string) {
		t.Helper()
		os.Remove(link)
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	point(one)
	e.naut = link
	t.Cleanup(func() {
		for _, pid := range controllers(t, e.state) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	})

	var srv *proc
	var c *client
	up := func() {
		t.Helper()
		srv = e.serve(nil)
		c, _ = e.fileRequest()
	}
	// says waits for the instance to say so: it looks at naut in its own time.
	says := func(want string) {
		t.Helper()
		var st api.InstanceStatus
		waitFor(t, "naut_moved "+strconv.Quote(want), 30*time.Second, func() bool {
			st = api.InstanceStatus{}
			code, b := c.do(http.MethodGet, "/_cuttle/api/instance", "", nil)
			return code == http.StatusOK && json.Unmarshal(b, &st) == nil && st.NautMoved == want
		})
	}
	runs := func(file string) int {
		t.Helper()
		pids := controllers(t, e.state)
		if len(pids) != 1 {
			t.Fatalf("controllers %v, want one", pids)
		}
		want, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.Stat(filepath.Join("/proc", strconv.Itoa(pids[0]), "exe"))
		if err != nil || !os.SameFile(want, got) {
			t.Fatalf("the unit doesn't run %s: %v", file, err)
		}
		return pids[0]
	}
	// restart ends the unit's controller, and waits for the supervisor's next one.
	restart := func(pid int) {
		t.Helper()
		syscall.Kill(pid, syscall.SIGKILL)
		waitFor(t, "the unit to be started again", 30*time.Second, func() bool {
			now := controllers(t, e.state)
			return len(now) == 1 && now[0] != pid
		})
		waitFor(t, "the unit to answer", 30*time.Second, func() bool {
			var st api.InstanceStatus
			_, b := c.do(http.MethodGet, "/_cuttle/api/instance", "", nil)
			return json.Unmarshal(b, &st) == nil && len(st.Units) == 1 && st.Units[0].Healthy
		})
	}

	up()
	says("")
	pid := runs(one)

	// An open page is told on the stream, without asking.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, e.origin+"/_cuttle/api/stream", nil)
	req.Header.Set("Origin", e.origin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	stream, err := (&http.Client{Jar: c.hc.Jar}).Do(req)
	if err != nil || stream.StatusCode != http.StatusOK {
		t.Fatalf("the stream: %v %+v", err, stream)
	}
	defer stream.Body.Close()

	point(two)
	lines := bufio.NewScanner(stream.Body)
	lines.Buffer(nil, 1<<20)
	for event := ""; ; {
		if !lines.Scan() {
			t.Fatalf("no instance event with naut_moved: %v", lines.Err())
		}
		if name, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
			event = name
		} else if event == api.EventInstance && strings.Contains(lines.Text(), `"naut_moved":"repointed"`) {
			break
		}
	}
	says(api.NautRepointed)
	restart(pid)
	pid = runs(one)

	if err := os.Remove(one); err != nil {
		t.Fatal(err)
	}
	says(api.NautChanged)
	restart(pid)
	runs(two)
	says(api.NautChanged)

	endServe(t, srv)
	up()
	says("")
	pid = runs(two)

	put(two) // replaced in place: the same path, another file
	says(api.NautChanged)
	restart(pid)
	runs(two)

	endServe(t, srv)
	up()
	says("")
	runs(two)
}
