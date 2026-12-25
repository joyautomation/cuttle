package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/instance"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/serve"
)

// nautDir is a folder with two stand-ins for naut and a link to the first.
func nautDir(t *testing.T) (dir, one, two, link string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	one, two, link = filepath.Join(dir, "one"), filepath.Join(dir, "two"), filepath.Join(dir, "naut")
	for _, p := range []string{one, two} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	relink(t, one, link)
	return dir, one, two, link
}

func relink(t *testing.T, to, link string) {
	t.Helper()
	os.Remove(link)
	if err := os.Symlink(to, link); err != nil {
		t.Fatal(err)
	}
}

func watched(flag, checks string) (*nautWatch, *[]string) {
	var lines []string
	return newNautWatch(flag, checks, func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }), &lines
}

// looked is what a look made now finds.
func looked(t *testing.T, w *nautWatch) string {
	t.Helper()
	moved, ok := w.Now(context.Background())
	if !ok {
		t.Fatal("no look")
	}
	return moved
}

func TestNautWatch(t *testing.T) {
	want := func(t *testing.T, w *nautWatch, pick, picked, moved string) {
		t.Helper()
		if got := w.pick(pick); got != picked {
			t.Errorf("picked %s, want %s", got, picked)
		}
		if got := looked(t, w); got != moved {
			t.Errorf("moved %q, want %q", got, moved)
		}
	}
	t.Run("as at the start", func(t *testing.T) {
		_, one, _, link := nautDir(t)
		w, lines := watched(link, one)
		want(t, w, "", one, "")
		if len(*lines) != 0 {
			t.Errorf("logged %q", *lines)
		}
	})
	t.Run("repointed, and back", func(t *testing.T) {
		_, one, two, link := nautDir(t)
		w, lines := watched(link, one)
		relink(t, two, link)
		want(t, w, "", one, api.NautRepointed)
		looked(t, w)
		if len(*lines) != 1 || !strings.Contains((*lines)[0], two) || !strings.Contains((*lines)[0], "restart cuttle serve") {
			t.Errorf("logged %q, want one line that names %s", *lines, two)
		}
		relink(t, one, link)
		want(t, w, "", one, "")
		relink(t, two, link)
		looked(t, w)
		if len(*lines) != 2 {
			t.Errorf("the second time isn't logged: %q", *lines)
		}
	})
	t.Run("a broken link", func(t *testing.T) {
		dir, one, _, link := nautDir(t)
		w, _ := watched(link, one)
		relink(t, filepath.Join(dir, "none"), link)
		want(t, w, "", one, api.NautRepointed)
		os.Remove(one) // nothing is left: the old name, for the supervisor to try again
		want(t, w, "", one, api.NautChanged)
	})
	t.Run("the old file deleted", func(t *testing.T) {
		_, one, two, link := nautDir(t)
		w, _ := watched(link, one)
		relink(t, two, link)
		os.Remove(one)
		want(t, w, "", two, api.NautChanged)
	})
	t.Run("the old file can't be run", func(t *testing.T) {
		_, one, two, link := nautDir(t)
		w, _ := watched(link, one)
		relink(t, two, link)
		os.Chmod(one, 0o644)
		want(t, w, "", two, api.NautChanged)
	})
	t.Run("the old file failed to start", func(t *testing.T) {
		_, one, two, link := nautDir(t)
		w, _ := watched(link, one)
		relink(t, two, link)
		want(t, w, one, two, api.NautChanged)
		// The other failed too: the old one again. A unit was started elsewhere: it stays said.
		want(t, w, two, one, api.NautChanged)
	})
	t.Run("replaced in place", func(t *testing.T) {
		dir, one, _, link := nautDir(t)
		w, _ := watched(link, one)
		next := filepath.Join(dir, "next")
		os.WriteFile(next, []byte("#!/bin/sh\n"), 0o755)
		if err := os.Rename(next, one); err != nil {
			t.Fatal(err)
		}
		if got := looked(t, w); got != api.NautChanged { // seen before a unit is started
			t.Errorf("moved %q", got)
		}
		want(t, w, "", one, api.NautChanged)
	})
	// Nothing was repointed, and nothing can be started.
	for name, spoil := range map[string]func(p string){
		"can't be executed": func(p string) { os.Chmod(p, 0o644) },
		"is a folder":       func(p string) { os.Remove(p); os.Mkdir(p, 0o755) },
	} {
		t.Run("the file --naut still leads to "+name, func(t *testing.T) {
			_, one, _, link := nautDir(t)
			w, lines := watched(link, one)
			spoil(one)
			if got := looked(t, w); got != api.NautChanged {
				t.Errorf("moved %q", got)
			}
			if len(*lines) != 1 || !strings.Contains((*lines)[0], "no naut to start a unit from") ||
				strings.Contains((*lines)[0], "starts now runs") || strings.Contains((*lines)[0], "no longer leads") {
				t.Errorf("logged %q", *lines)
			}
		})
	}
	t.Run("a relative --naut is looked up from here", func(t *testing.T) {
		dir, one, two, _ := nautDir(t)
		t.Chdir(dir)
		w, _ := watched("./naut", one)
		relink(t, two, "naut")
		os.Remove(one)
		want(t, w, "", two, api.NautChanged)
	})
}

// A --naut on a disk that hangs holds up no start, status or shutdown, and no approval for
// long; one look waits for it, however often it is asked for.
func TestALookThatHangsHoldsUpNothing(t *testing.T) {
	_, one, two, link := nautDir(t)
	w, _ := watched(link, one)
	w.wait = 50 * time.Millisecond
	var looks atomic.Int32
	hang := make(chan struct{})
	w.find = func(name string) (string, error) {
		looks.Add(1)
		<-hang
		return realPath(name)
	}
	soon := func(what string, f func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { defer close(done); f() }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s waits for the look", what)
		}
	}
	inst := &instance.Instance{Nauts: &serve.NautHost{}, Rec: &reconcile.Reconciler{}, Naut: w}
	soon("a start", func() {
		if p := w.pick(""); p != one {
			t.Errorf("picked %s", p)
		}
	})
	// The tick, as serve runs it, and then its shutdown.
	ctx, cancel := context.WithCancel(context.Background())
	var tick sync.WaitGroup
	var ticks atomic.Int32
	tick.Add(1)
	go func() {
		defer tick.Done()
		for ctx.Err() == nil {
			inst.Status(ctx)
			ticks.Add(1)
			time.Sleep(time.Millisecond)
		}
	}()
	soon("the tick", func() {
		for ticks.Load() < 20 {
			time.Sleep(time.Millisecond)
		}
	})
	soon("the shutdown", func() { cancel(); tick.Wait() })
	for range 3 {
		soon("an approval of failed checks", func() {
			if moved, ok := w.Now(context.Background()); ok {
				t.Errorf("an answer without a look: %q", moved)
			}
		})
	}
	if n := looks.Load(); n != 1 {
		t.Errorf("%d looks wait for the disk, want one", n)
	}
	// It answers again, after a change that the look which hung may not have seen.
	relink(t, two, link)
	close(hang)
	w.wait = 5 * time.Second
	if got := looked(t, w); got != api.NautRepointed {
		t.Errorf("moved %q", got)
	}
}

// A look that began before an approval doesn't answer it.
func TestAnApprovalsLookBeginsAfterIt(t *testing.T) {
	_, one, two, link := nautDir(t)
	w, _ := watched(link, one)
	var looks atomic.Int32
	first, hang := make(chan struct{}), make(chan struct{})
	w.find = func(name string) (string, error) {
		p, err := realPath(name) // as it was before the change below
		if looks.Add(1) == 1 {
			close(first)
			<-hang
		}
		return p, err
	}
	w.Moved()
	<-first
	relink(t, two, link)
	time.AfterFunc(100*time.Millisecond, func() { close(hang) })
	if got := looked(t, w); got != api.NautRepointed {
		t.Errorf("moved %q", got)
	}
}

// A unit is started from another file than the checked one while a look hangs:
// the status says so at once, and an approval gets no answer without a look.
func TestAFallbackStartShowsWhileTheLookHangs(t *testing.T) {
	_, one, two, link := nautDir(t)
	w, _ := watched(link, one)
	w.wait = 100 * time.Millisecond
	var n atomic.Int32
	gate := make(chan struct{})
	defer close(gate)
	w.find = func(name string) (string, error) {
		if n.Add(1) == 1 { // the look's
			<-gate
		}
		return realPath(name)
	}
	if got := w.Moved(); got != "" { // starts the look that hangs
		t.Fatalf("moved %q", got)
	}
	for n.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	relink(t, two, link)
	if p := w.pick(one); p != two { // the checked file couldn't be executed
		t.Fatalf("picked %s", p)
	}
	if got := w.Moved(); got != api.NautChanged {
		t.Errorf("a unit runs %s, the status says %q", two, got)
	}
	if m, ok := w.Now(context.Background()); ok {
		t.Errorf("an approval got %q from no look", m)
	}
}

// The checked file is replaced in place and a unit is started from it while the
// look hangs: the start itself sees that it is not the file that was checked.
func TestAReplacedFileStartShowsWhileTheLookHangs(t *testing.T) {
	dir, one, _, link := nautDir(t)
	w, _ := watched(link, one)
	gate := make(chan struct{})
	defer close(gate)
	w.find = func(name string) (string, error) { <-gate; return realPath(name) }
	w.Moved()
	os.WriteFile(dir+"/next", []byte("#!/bin/sh\n#\n"), 0o755)
	os.Rename(dir+"/next", one)
	if got := w.Moved(); got != "" {
		t.Logf("before a start: %q", got)
	}
	if p := w.pick(""); p != one {
		t.Fatalf("picked %s", p)
	}
	if got := w.Moved(); got != api.NautChanged {
		t.Errorf("a unit runs the replaced file, the status says %q", got)
	}
}

// The look in flight ends and the approval's own look hangs: the approval gets
// no answer, after about the wait, and never one from the earlier look.
func TestAnApprovalsOwnLookThatHangs(t *testing.T) {
	_, one, two, link := nautDir(t)
	w, _ := watched(link, one)
	w.wait = 300 * time.Millisecond
	var n atomic.Int32
	first, gate := make(chan struct{}), make(chan struct{})
	defer close(gate)
	w.find = func(name string) (string, error) {
		switch n.Add(1) {
		case 1:
			<-first
		case 2:
			<-gate
		}
		return realPath(name)
	}
	w.Moved()
	for n.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	relink(t, two, link)
	time.AfterFunc(50*time.Millisecond, func() { close(first) })
	d := within(t, "the approval", 3*time.Second, func() {
		if m, ok := w.Now(context.Background()); ok {
			t.Errorf("answered %q, ok, from a look that began before the call", m)
		}
	})
	if d > time.Second {
		t.Errorf("waited %s", d)
	}
}

// within fails the test if f has not returned after max, and says how long it took.
func within(t *testing.T, what string, max time.Duration, f func()) time.Duration {
	t.Helper()
	at := time.Now()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(max):
		t.Fatalf("%s: still waiting after %s", what, max)
	}
	return time.Since(at)
}
