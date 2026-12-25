package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/api"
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

func TestNautWatch(t *testing.T) {
	want := func(t *testing.T, w *nautWatch, pick, picked, moved string) {
		t.Helper()
		if got := w.pick(pick); got != picked {
			t.Errorf("picked %s, want %s", got, picked)
		}
		if got := w.moved(); got != moved {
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
		w.moved()
		if len(*lines) != 1 || !strings.Contains((*lines)[0], two) || !strings.Contains((*lines)[0], "restart cuttle serve") {
			t.Errorf("logged %q, want one line that names %s", *lines, two)
		}
		relink(t, one, link)
		want(t, w, "", one, "")
		relink(t, two, link)
		w.moved()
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
		if got := w.moved(); got != api.NautChanged { // seen before a unit is started
			t.Errorf("moved %q", got)
		}
		want(t, w, "", one, api.NautChanged)
	})
	t.Run("a relative --naut is looked up from here", func(t *testing.T) {
		dir, one, two, _ := nautDir(t)
		t.Chdir(dir)
		w, _ := watched("./naut", one)
		relink(t, two, "naut")
		os.Remove(one)
		want(t, w, "", two, api.NautChanged)
	})
}
