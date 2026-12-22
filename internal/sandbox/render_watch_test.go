package sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func goodWalls() string {
	var b strings.Builder
	for k, w := range chromeWalls {
		b.WriteString("kind=" + k + " " + w + " oom=300\n")
	}
	return b.String() + "kind=zygote " + wallsZygoteAdmin + " oom=1000\n"
}

func TestReadWalls(t *testing.T) {
	good := goodWalls()
	if said, err := ReadWalls("{\"a\": \"kind=\"}\n" + good); err != nil || said != "{\"a\": \"kind=\"}\n" {
		t.Errorf("%q %v", said, err)
	}
	for _, c := range []struct{ what, why, old, new string }{
		{"a renderer without its filter", "renderer has", "kind=renderer " + chromeWalls["renderer"], "kind=renderer " + wallsApart + " filters=+0" + wallsRest},
		{"a renderer in naut's namespaces", "renderer has", "kind=renderer " + chromeWalls["renderer"], "kind=renderer " + wallsSame + " filters=+1" + wallsRest},
		{"a GPU process without its filter", "gpu-process has", "kind=gpu-process " + chromeWalls["gpu-process"], "kind=gpu-process " + wallsSame + " filters=+0" + wallsRest},
		{"a renderer with rights", "renderer has", "kind=renderer " + chromeWalls["renderer"], "kind=renderer " + wallsZygoteAdmin},
		{"a kind that nobody knows", "doesn't know", "kind=broker ", "kind=helper "},
		{"no broker", "no broker process", "kind=broker " + chromeWalls["broker"], "x"},
	} {
		if !strings.Contains(good, c.old) {
			t.Fatalf("%s: nothing to change", c.what)
		}
		if _, err := ReadWalls(strings.Replace(good, c.old, c.new, 1)); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: want %q: %v", c.what, c.why, err)
		}
	}
	// One bad renderer among good ones.
	if _, err := ReadWalls(good + "kind=renderer " + wallsSame + " filters=+0" + wallsRest + " oom=300\n"); err == nil {
		t.Error("a second renderer without walls passed")
	}
	if said, err := ReadWalls("{}\n"); err == nil || said != "{}\n" {
		t.Errorf("no process at all: %q %v", said, err)
	}
}

// The reasons that a browser doesn't start, each with the real one: a library
// that isn't there, and a sandbox in which nothing can make a namespace.
func TestWhyNoBrowser(t *testing.T) {
	b := newRTB(t)
	why := func(b *Bwrap) error { return b.WhyNoBrowser(context.Background()) }
	if err := why(b.Bwrap); err != nil {
		t.Fatalf("a browser that works: %v", err)
	}

	wrap := filepath.Join(b.dir(t, "wrap"), "bwrap")
	if err := os.WriteFile(wrap, []byte("#!/bin/sh\nexec "+b.bwrap+" --disable-userns \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	closed := testBwrap(b.root)
	closed.Bwrap, closed.Browser, closed.Tools["naut"] = wrap, b.Browser, b.Tools["naut"]
	if err := why(closed); !errors.Is(err, ErrNoNested) {
		t.Errorf("no namespaces: %v", err)
	}

	shell := filepath.Join(b.Browser, "chrome-headless-shell")
	bin, err := os.ReadFile(shell)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"libnss3.so", "libgbm.so.1"} {
		if !bytes.Contains(bin, []byte("\x00"+l+"\x00")) {
			t.Fatalf("the browser doesn't need %s", l)
		}
		bin = bytes.Replace(bin, []byte("\x00"+l+"\x00"), []byte("\x00"+strings.Replace(l, "lib", "lob", 1)+"\x00"), 1)
	}
	if err := os.WriteFile(shell, bin, 0o755); err != nil {
		t.Fatal(err)
	}
	var libs *MissingLibrariesError
	if err := why(b.Bwrap); !errors.As(err, &libs) {
		t.Fatalf("two missing libraries: %v", err)
	}
	slices.Sort(libs.Libs)
	if !slices.Equal(libs.Libs, []string{"lobgbm.so.1", "lobnss3.so"}) {
		t.Errorf("missing: %v", libs.Libs)
	}
}

// The watcher reads /proc, and in a render that holds the render's own processes
// only: one outside that looks like Chrome's isn't seen. Without the sandbox the
// same watcher sees it.
func TestWatchSeesOnlyTheRender(t *testing.T) {
	b := newRTB(t)
	decoy := exec.Command("/bin/sleep", "60")
	decoy.Args[0] = "/x/chrome-headless-shell --type=decoy"
	if err := decoy.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { decoy.Process.Kill(); decoy.Wait() }()
	argv := WatchRender("/bin/sleep", "1")

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	outside := exec.Command(self, argv[1:]...)
	outside.Args[0] = HelperName
	if out, err := outside.CombinedOutput(); err != nil || !strings.Contains(string(out), "kind=decoy ") {
		t.Fatalf("the control: %v %s", err, out)
	}
	if code, err, out := run(t, b, Spec{Profile: Render, Argv: argv}); code != 0 || err != nil || strings.Contains(out, kindLine) {
		t.Errorf("in a render: %d %v %s", code, err, out)
	}
}
