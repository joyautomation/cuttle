package system

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/yamlfile"
)

func manyKeys(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "  k%d: 1\n", i)
	}
	return b.String()
}

func TestParseIsBounded(t *testing.T) {
	long := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("n", 90000)))
	_, err := Parse([]byte("version: 1\ninstances:\n  - name: &n !!binary " + long + "\n" + strings.Repeat("  - { name: *n }\n", 3000)))
	if !errors.Is(err, yamlfile.ErrTooLarge) {
		if err != nil && len(err.Error()) > 200 {
			err = errors.New(err.Error()[:200])
		}
		t.Errorf("%v", err)
	}
}

// The gate reads the system.yaml of a change, and nothing looked at it before.
func TestCheckChangeIsBounded(t *testing.T) {
	long := strings.Repeat("t", 100000)
	for name, c := range map[string]struct{ file, want string }{
		"a long tag many times": {"version: 1\ninstances: [&n !<" + long + "> x" + strings.Repeat(", *n", 2000) + "]\n", yamlfile.ErrTooLarge.Error()},
		"a long tag in short":   {"%TAG !e! tag:" + strings.Repeat(long, 5) + "\n---\ninstances: [" + strings.Repeat("!e!x a,", 2000) + "]\n", yamlfile.ErrTooLarge.Error()},
		"too many keys":         {"version: 1\nx:\n" + manyKeys(10001), yamlfile.ErrTooManyKeys.Error()},
		"merges of nothing":     {strings.Repeat("<<: {}\n", 5000) + "version: 1\n", yamlfile.ErrSameKey.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "system.yaml"), []byte(c.file), 0o644); err != nil {
				t.Fatal(err)
			}
			var a, b runtime.MemStats
			runtime.ReadMemStats(&a)
			got, err := CheckChange(dir, Change{})
			runtime.ReadMemStats(&b)
			if mb := (b.TotalAlloc - a.TotalAlloc) >> 20; mb > 256 {
				t.Errorf("%d MB allocated", mb)
			}
			if err != nil || len(got) == 0 || !strings.Contains(got[0].Message, c.want) {
				t.Errorf("%v %.300v", err, got)
			}
		})
	}
	if _, err := ParseLabels([]byte("version: 1\nneeds: { all: [a], all: [b] }\n")); !errors.Is(err, yamlfile.ErrSameKey) {
		t.Errorf("labels: %v", err)
	}
}

// site writes units, each with its tag files, and returns the repo.
func site(t *testing.T, units int, names []string, tags func(u, f int) string) string {
	t.Helper()
	dir := t.TempDir()
	put := func(p, data string) {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	system := "version: 1\ninstances:\n  - { name: a }\nroles:\n  - { role: builder, on: a }\nassign:\n"
	for u := range units {
		system += fmt.Sprintf("  - { unit: u%02d, on: a }\n", u)
		put(fmt.Sprintf("units/u%02d/nautilus.yaml", u), "tag-files: ["+strings.Join(names, ", ")+"]\n")
		for f, name := range names {
			put(fmt.Sprintf("units/u%02d/%s", u, name), tags(u, f))
		}
	}
	put("system.yaml", system)
	return dir
}

// Many tag files, whatever their name, are one allowance together.
func TestCheckReadsTagFilesOutOfOneAllowance(t *testing.T) {
	many := "- [" + strings.Repeat("a,", 500000) + "a]\n"
	dir := site(t, 4, []string{"a.tags", "b.txt", "c.yaml", "d", "e", "f"}, func(int, int) string { return many })
	got, err := CheckChange(dir, Change{})
	said := 0
	for _, f := range got {
		if strings.Contains(f.Message, "too much to check") {
			said++
		}
	}
	if err != nil || said != 1 {
		t.Errorf("%v %d %.600v", err, len(got), got)
	}
	// What wasn't read isn't known to be kept.
	unkept, err := Unkept(dir)
	if err != nil || !unkept["u03"].Unknown {
		t.Errorf("%v %v", err, unkept)
	}
}

// Large sites are read whole: many large units, and more units of fewer tags.
func TestCheckReadsALargeSite(t *testing.T) {
	var meta strings.Builder
	for i := range 2500 {
		fmt.Fprintf(&meta, "  T%05d: { description: a pump }\n", i)
	}
	for _, c := range []struct{ units, rows int }{{34, 10000}, {60, 4500}} {
		dir := site(t, c.units, []string{"a.yaml", "b.yaml"}, func(u, f int) string {
			var b strings.Builder
			for i := range c.rows {
				fmt.Fprintf(&b, "- { name: U%02d_%d_%05d, role: state, unit: degC, description: the pump by the inlet }\n", u, f, i)
			}
			return b.String()
		})
		for u := range c.units {
			man := "tag-files: [a.yaml, b.yaml]\ntag-meta:\n" + meta.String()
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("units/u%02d/nautilus.yaml", u)), []byte(man), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := CheckChange(dir, Change{})
		if err != nil || len(got) != 0 {
			t.Errorf("%d units: %v %d %.600v", c.units, err, len(got), got)
		}
	}
}
