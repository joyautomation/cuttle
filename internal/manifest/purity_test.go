package manifest

import (
	"testing"

	"github.com/joyautomation/reef/internal/purity"
)

// The manifest package is on the pure path of `reef gap`: no files, no sockets, no clock.
var purityRule = purity.Rule{
	Allow: map[string]bool{
		"bytes": true, "crypto/ed25519": true, "crypto/sha256": true, "encoding/base64": true, "encoding/binary": true, "errors": true, "encoding/json": true, "fmt": true, "io": true, "io/fs": true, "math": true,
		"net/netip": true, "path": true, "regexp": true, "sort": true, "strconv": true, "strings": true,
		"time": true, "gopkg.in/yaml.v3": true,
		"github.com/joyautomation/reef/internal/yamlfile": true,
	},
	SelfPrefix: "github.com/joyautomation/reef/internal/manifest",
	DepsArg:    ".",
}

func TestPurity(t *testing.T) { purityRule.Check(t) }
