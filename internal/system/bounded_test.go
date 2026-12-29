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
