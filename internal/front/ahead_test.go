package front

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Putting a revert on the plant before its push has no way in yet: nothing outside the
// builder calls it, and nothing that the front, the API, the agents' tools or the command
// line know has a name for it. The change that adds the button changes this test, and says who may.
func TestNothingOutsideReachesApplyNow(t *testing.T) {
	calls := regexp.MustCompile(`\.ApplyNow\(`)
	names := regexp.MustCompile(`(?i)apply[-_ ]?now|applynow|apply[-_ ]?again|applyseen`)
	files := 0
	for _, root := range []string{"../../internal", "../../cmd", "../../overlay/src"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if d.IsDir() || strings.HasSuffix(p, "_test.go") || !strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, ".ts") && !strings.HasSuffix(p, ".svelte") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			files++
			if m := calls.Find(b); m != nil {
				t.Errorf("%s calls it", p)
			}
			rel := filepath.ToSlash(strings.TrimPrefix(p, "../../"))
			if !strings.HasPrefix(rel, "internal/builder/") && !strings.HasPrefix(rel, "internal/store/") {
				if m := names.Find(b); m != nil {
					t.Errorf("%s names it: %s", p, m)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 100 {
		t.Errorf("only %d files were read", files)
	}
}
