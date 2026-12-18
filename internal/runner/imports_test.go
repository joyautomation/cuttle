package runner

import (
	"os/exec"
	"strings"
	"testing"
)

// the runner knows Cuttle only over HTTP. Neither it nor anything it
// imports may pull in the builder, the store or serve (nor gitws, which
// imports the builder).
func TestImportsNoCuttleInternals(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/joyautomation/cuttle/internal/runner").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	banned := []string{"builder", "store", "serve", "gitws", "front", "instance", "gate", "contextb", "twin", "reconcile"}
	for _, dep := range strings.Fields(string(out)) {
		for _, b := range banned {
			if dep == "github.com/joyautomation/cuttle/internal/"+b {
				t.Errorf("internal/runner imports %s", dep)
			}
		}
	}
}
