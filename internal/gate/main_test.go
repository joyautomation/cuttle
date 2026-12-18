package gate

import (
	"testing"

	"github.com/joyautomation/cuttle/internal/testns"
)

// The tests here start and stop processes without a sandbox (sandbox.Unsafe):
// they run in a PID namespace of their own, or not at all.
func TestMain(m *testing.M) { testns.Main(m) }
