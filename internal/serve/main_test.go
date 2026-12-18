package serve

import (
	"testing"

	"github.com/joyautomation/cuttle/internal/testns"
)

// The tests here start and stop controllers by looking for processes: they
// run in a PID namespace of their own, or not at all.
func TestMain(m *testing.M) { testns.Main(m) }
