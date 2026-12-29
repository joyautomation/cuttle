package serve

// The ranges that a version gives its tags. naut refuses a write from outside that isn't in them,
// but takes any saved value at the start and says nothing.

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/system"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// ranges are a version's ranges by tag, in capitals: naut's names are the same in any case. nil is
// for no range at all.
type ranges struct {
	of     map[string]contract.Range
	unread bool // what the version has can't be read
}

// writtenTag is what counts here of a tag, in the manifest and in a tag file.
type writtenTag struct {
	Name string   `yaml:"name"`
	Role string   `yaml:"role"`
	Init any      `yaml:"init"`
	Min  *float64 `yaml:"min"`
	Max  *float64 `yaml:"max"`
}

// readTags are the tags of the version in dir, a unit's folder: those in its manifest and in the tag
// files that this names. naut takes a tag's range and initial value from nowhere else.
func readTags(dir string) ([]writtenTag, error) {
	root, err := os.OpenRoot(dir) // no name leads out of it
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var m struct {
		Tags     []writtenTag `yaml:"tags"`
		TagFiles []string     `yaml:"tag-files"`
	}
	// All the files of one reading share one allowance.
	alw := yamlfile.NewAllowance()
	if err := readYAML(root, alw, "nautilus.yaml", &m); err != nil {
		return nil, err
	}
	// A file that the list names again is read once, at its last place: of two tags with one name
	// the later counts.
	seen := map[string]bool{}
	var files []string
	for _, f := range slices.Backward(m.TagFiles) {
		if f = path.Clean(f); !seen[f] {
			seen[f] = true
			files = append(files, f)
		}
	}
	if len(files) > system.MaxTagFiles {
		return nil, fmt.Errorf("nautilus.yaml: tag-files names %d files, and %d is the most", len(files), system.MaxTagFiles)
	}
	for _, f := range slices.Backward(files) {
		var ts []writtenTag // a bare list
		if err := readYAML(root, alw, f, &ts); err != nil {
			return nil, err
		}
		m.Tags = append(m.Tags, ts...)
	}
	return m.Tags, nil
}

func readRanges(dir string) (*ranges, error) {
	tags, err := readTags(dir)
	if err != nil {
		return nil, err
	}
	out := &ranges{of: map[string]contract.Range{}}
	for _, t := range tags {
		if r, ok := t.limits(); ok {
			out.of[strings.ToUpper(t.Name)] = r
		}
	}
	return out, nil
}

// readYAML reads a regular file of root, never through a link, capped.
func readYAML(root *os.Root, alw *yamlfile.Allowance, name string, into any) error {
	fi, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxRegular+1))
	if err == nil && len(b) > maxRegular {
		err = fmt.Errorf("%s is %w: more than %d bytes", name, errTooBig, maxRegular)
	}
	if err == nil {
		if err = alw.Unmarshal(b, into); err != nil {
			err = fmt.Errorf("%s: %w", name, err)
		}
	}
	return err
}

// limits are t's as naut goes by them, which only asks whether a number is below the one or above
// the other: a limit that is no number, or is infinitely far out, is none.
func (t writtenTag) limits() (r contract.Range, ok bool) {
	if t.Min != nil && !math.IsNaN(*t.Min) && !math.IsInf(*t.Min, -1) {
		r.Min = t.Min
	}
	if t.Max != nil && !math.IsNaN(*t.Max) && !math.IsInf(*t.Max, 1) {
		r.Max = t.Max
	}
	if r.Min != nil && math.IsInf(*r.Min, 1) || r.Max != nil && math.IsInf(*r.Max, -1) {
		return contract.Range{None: true}, true
	}
	return r, r.Min != nil || r.Max != nil
}

// ranged is v's old value if it can have a range: a whole tag that is a number.
func ranged(v PutValue) (f float64, ok bool) {
	var x any
	if len(v.Place) != 2 || v.Place[0] != "tags" || json.Unmarshal(v.Was, &x) != nil {
		return 0, false
	}
	f, ok = x.(float64)
	return f, ok
}

// outside is the range that v's old value isn't in, nil when there is none. As for naut, a limit is
// in its range.
func (rs *ranges) outside(v PutValue) *contract.Range {
	f, ok := ranged(v)
	if !ok || rs == nil {
		return nil
	}
	r, ok := rs.of[strings.ToUpper(v.Place[1])]
	if !ok || !r.None && (r.Min == nil || f >= *r.Min) && (r.Max == nil || f <= *r.Max) {
		return nil
	}
	return &r
}

// bars is why v stays out of a start on the version, "" when it doesn't.
func (rs *ranges) bars(v PutValue) string {
	if _, ok := ranged(v); ok && rs != nil && rs.unread {
		return contract.PutUnread
	}
	if rs.outside(v) != nil {
		return contract.PutRange
	}
	return ""
}
