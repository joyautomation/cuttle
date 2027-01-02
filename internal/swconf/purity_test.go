package swconf

import (
	"testing"

	"github.com/joyautomation/reef/internal/purity"
)

var purityRule = purity.Rule{
	Allow: map[string]bool{
		"bytes": true, "errors": true, "fmt": true, "regexp": true, "time": true, "sort": true, "strconv": true, "strings": true, "text/template": true, "text/template/parse": true,
		"github.com/joyautomation/reef/internal/manifest": true,
	},
	SelfPrefix: "github.com/joyautomation/reef/internal/swconf",
	DepsArg:    ".",
}

func TestPurityRuleCatchesViolations(t *testing.T) { purityRule.SelfTest(t) }
func TestPurity(t *testing.T)                      { purityRule.Check(t) }
