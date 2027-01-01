package wall

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/testns"
)

// Without the wall, the probes really do what a unit mustn't do. They aim only
// at what a test made, and they run in a PID namespace of their own, or not at
// all.
func TestMain(m *testing.M) {
	if os.Getenv(probeEnv) != "" {
		probeMain()
		return
	}
	testns.Main(m)
}

const (
	probeEnv  = "REEF_WALL_PROBE"
	layersEnv = "REEF_WALL_LAYERS" // the helper makes only these, by name
)

// A package's variables are set before its init functions run, and the helper
// is one of those.
var _ = func() bool {
	if v, ok := os.LookupEnv(layersEnv); ok {
		// What it does on older kernels: one that won't do, and Ubuntu 24.04's first (6.8).
		layers = append(layers, layer{"landlock-1", func(s Spec) error { return landlockAs(s, 1) }},
			layer{"landlock-4", func(s Spec) error { return landlockAs(s, 4) }})
		layers = slices.DeleteFunc(layers, func(l layer) bool { return !slices.Contains(strings.Split(v, ","), l.name) })
	}
	return true
}()
