package serve

// The ranges that a version gives its tags. naut refuses a write from outside that isn't in them,
// but takes any saved value at the start and says nothing.

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/joyautomation/cuttle/internal/contract"

	"gopkg.in/yaml.v3"
)

// ranges are a version's ranges by tag, in capitals: naut's names are the same in any case.
type ranges map[string]contract.Range

// readRanges are those of the manifest in dir, a unit's folder.
func readRanges(dir string) (ranges, error) {
	b, err := readRegular(filepath.Join(dir, "nautilus.yaml"))
	if err != nil {
		return nil, err
	}
	var m struct {
		Tags []struct {
			Name string   `yaml:"name"`
			Min  *float64 `yaml:"min"`
			Max  *float64 `yaml:"max"`
		} `yaml:"tags"`
	}
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	out := ranges{}
	for _, t := range m.Tags {
		if t.Min != nil || t.Max != nil {
			out[strings.ToUpper(t.Name)] = contract.Range{Min: t.Min, Max: t.Max}
		}
	}
	return out, nil
}

// outside is the range that v's old value isn't in, nil when there is none. As for naut, a limit is
// in its range, and a range is about a whole tag that is a number.
func (rs ranges) outside(v PutValue) *contract.Range {
	if len(v.Place) != 2 || v.Place[0] != "tags" {
		return nil
	}
	r, ok := rs[strings.ToUpper(v.Place[1])]
	var x any
	if !ok || json.Unmarshal(v.Was, &x) != nil {
		return nil
	}
	f, ok := x.(float64)
	if !ok || (r.Min == nil || f >= *r.Min) && (r.Max == nil || f <= *r.Max) {
		return nil
	}
	return &r
}
