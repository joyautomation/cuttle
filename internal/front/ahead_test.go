package front

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A person puts a revert on the plant before its push, on the front page's card, and nobody
// else. So only these name it, outside the builder and the store: the rule table, the API's
// types, the route and the card. The agents' tools, the service API, the runners' routes and
// the command line don't, and one place calls the builder's.
var namesApplyNow = map[string]bool{
	"internal/authz/authz.go": true, "internal/api/api.go": true, "internal/front/front.go": true,
	"internal/follow/service.go": true, // which refuses it
	"overlay/src/Card.svelte":    true, "overlay/src/card.ts": true, "overlay/src/api.ts": true, "overlay/src/types.ts": true,
}
var callsApplyNow = map[string]bool{"internal/builder/service.go": true, "internal/front/front.go": true}

func TestWhoReachesApplyNow(t *testing.T) {
	calls := regexp.MustCompile(`\.Apply(Now|Again)\(`)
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
			if d.IsDir() || strings.HasSuffix(p, "_test.go") || strings.HasSuffix(p, ".test.ts") || !strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, ".ts") && !strings.HasSuffix(p, ".svelte") {
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			files++
			rel := filepath.ToSlash(strings.TrimPrefix(p, "../../"))
			if m := calls.Find(b); m != nil && !callsApplyNow[rel] {
				t.Errorf("%s calls it", p)
			}
			if !strings.HasPrefix(rel, "internal/builder/") && !strings.HasPrefix(rel, "internal/store/") && !namesApplyNow[rel] {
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
