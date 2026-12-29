package system

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/yamlfile"
)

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
