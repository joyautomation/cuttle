package gitws

import (
	"testing"

	"github.com/joyautomation/cuttle/internal/testns"
)

// Some tests here start a git whose child stays, and kill it by its number: they run in a
// PID namespace of their own, or not at all.
func TestMain(m *testing.M) { testns.Main(m) }
