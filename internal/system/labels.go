package system

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// LabelsFile is the map of which labels a runner needs, at the root of the system repo. No file:
// no round needs a label.
const LabelsFile = "runner-labels.yaml"

// MaxLabelsFile is the map's size limit, and maxKeyLabels how many labels
// one key may list.
const (
	MaxLabelsFile = 16 << 10
	maxKeyLabels  = 10
)

// NeedsAll is the map's key that every round needs.
const NeedsAll = "all"

// needKeys are the map's keys, in the order they are shown: all, then the
// kinds of round a take starts. A gate or restart round needs what the
// round it continues or repeats needed, so those aren't keys.
var needKeys = []string{NeedsAll, "first", "answers", "comment", "rebase"}

var goType = regexp.MustCompile(`(?m) in type struct \{.*$`)

// Needs is the parsed map: key → the labels a runner must have.
type Needs map[string][]string

// ParseLabels decodes and validates the map. It is strict: a key it
// doesn't know is an error, since no one should rely on a rule that isn't
// checked.
func ParseLabels(data []byte) (Needs, error) {
	if len(data) > MaxLabelsFile {
		return nil, fmt.Errorf("%s: larger than %d bytes", LabelsFile, MaxLabelsFile)
	}
	var f struct {
		Version int `yaml:"version"`
		// Nodes, not strings: a list of strings drops a null item
		// without a word, and a need would be lost with it.
		Needs map[string][]yaml.Node `yaml:"needs"`
	}
	if err := yamlfile.Check(data); err != nil {
		return nil, fmt.Errorf("%s: %w", LabelsFile, err)
	}
	dec, err := yamlfile.Decoder(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", LabelsFile, err)
	}
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s: empty", LabelsFile)
		}
		// The card shows this: yaml's "field x not found in type struct
		// {...}" ends with the Go type.
		return nil, fmt.Errorf("%s: %s", LabelsFile, goType.ReplaceAllString(err.Error(), ""))
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: more than one YAML document", LabelsFile)
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("%s: version must be 1, got %d", LabelsFile, f.Version)
	}
	known := map[string]bool{}
	for _, k := range needKeys {
		known[k] = true
	}
	// In a fixed order, so a file with two faults names the same one each
	// time it is read.
	out := Needs{}
	for _, k := range slices.Sorted(maps.Keys(f.Needs)) {
		ls := f.Needs[k]
		switch {
		case !known[k]:
			return nil, fmt.Errorf("%s: needs: unknown key %q (the keys are %s)", LabelsFile, k, strings.Join(needKeys, ", "))
		case len(ls) == 0:
			return nil, fmt.Errorf("%s: needs: %s lists no label (leave the key out)", LabelsFile, k)
		case len(ls) > maxKeyLabels:
			return nil, fmt.Errorf("%s: needs: %s lists %d labels, the most is %d", LabelsFile, k, len(ls), maxKeyLabels)
		}
		for _, l := range ls {
			if l.ShortTag() == "!!null" {
				return nil, fmt.Errorf("%s: needs: %s: a null item is not a label (put a label that is the word null in quotes)", LabelsFile, k)
			}
			if l.Kind != yaml.ScalarNode || !runnerapi.ValidRunnerLabel(l.Value) {
				return nil, fmt.Errorf("%s: needs: %s: %q is not a label (lowercase letters, digits, dot, dash, underscore; at most 63)", LabelsFile, k, l.Value)
			}
			if !slices.Contains(out[k], l.Value) {
				out[k] = append(out[k], l.Value)
			}
		}
	}
	return out, nil
}

// For is what a round of kind needs: the union of all's labels and its
// own key's, each once.
func (n Needs) For(kind string) []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range []string{NeedsAll, kind} {
		for _, l := range n[k] {
			if !seen[l] {
				seen[l] = true
				out = append(out, l)
			}
		}
	}
	return out
}

// String is the map in one line, for the card: "all: in-plant; first:
// strong-model", or "none". It holds only known keys and valid labels.
func (n Needs) String() string {
	var parts []string
	for _, k := range needKeys {
		if len(n[k]) > 0 {
			parts = append(parts, k+": "+strings.Join(n[k], ", "))
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}

// checkLabels is cuttle check's rule for the map: no file is fine, and a
// file that doesn't parse is a finding.
func (c *checker) checkLabels() {
	if _, err := c.root.Lstat(LabelsFile); errors.Is(err, fs.ErrNotExist) {
		return
	}
	data, err := c.read(LabelsFile)
	if err == nil {
		_, err = ParseLabels(data)
	}
	if err != nil {
		c.add("", LabelsFile, IDLabels, "%v", err)
	}
}
