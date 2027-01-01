// Package links is the tag links between units on one box: what a unit's links.yaml says, the
// site list that naut makes the import files from, and the manifest that a unit with links, or on
// a box with a broker, runs.
//
// Only units/<unit>/links.yaml is written by hand. Files are made from it by `cuttle links`.
package links

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// The files of a unit with links. All but Name are made from it.
const (
	Name         = "links.yaml"
	ManifestFile = "links_manifest.yaml" // naut's import manifest
	TypesFile    = "links_types.st"      // the structures; naut takes one in a unit's folder as a library
	TagsFile     = "tags/links.yaml"     // the linked tags, which nautilus.yaml lists under tag-files
)

// Made are the files that `cuttle links` makes.
var Made = []string{ManifestFile, TypesFile, TagsFile}

// Group is the Sparkplug group that all units publish in; a unit's edge node is its name.
const Group = "cuttle"

// OnlineSuffix ends the tag, after a link's prefix, that is TRUE while the owner answers.
const OnlineSuffix = "__Online"

const (
	maxReads  = 100  // units that one unit reads
	maxTags   = 1000 // tags of one link
	maxTypes  = 100
	maxFields = 200
)

// File is a links.yaml.
type File struct {
	Reads []Read `yaml:"reads"`
	Types []Type `yaml:"types,omitempty"`
}

// Read is what a unit reads of one other unit.
type Read struct {
	From   string `yaml:"from"`   // the owner, a unit
	Prefix string `yaml:"prefix"` // the reader's tag is <prefix>_<tag>
	Tags   []Tag  `yaml:"tags"`
}

// Tag is one tag of the owner. Type is the IEC type that it has there, or one of File.Types.
type Tag struct {
	Tag  string `yaml:"tag"`
	Type string `yaml:"type"`
	Unit string `yaml:"unit,omitempty"`
	Desc string `yaml:"desc,omitempty"`
}

// Type is a structure of the owner.
type Type struct {
	Name   string  `yaml:"name"`
	Fields []Field `yaml:"fields"`
}

// Field is a member of a Type; its own type is an IEC one.
type Field struct {
	Name string `yaml:"name"`
	Type string `yaml:"type"`
}

// wire is the Sparkplug type that naut publishes an IEC type as.
var wire = map[string]string{
	"BOOL": "Boolean", "SINT": "Int8", "INT": "Int16", "DINT": "Int32", "LINT": "Int64",
	"USINT": "UInt8", "UINT": "UInt16", "UDINT": "UInt32", "ULINT": "UInt64",
	"REAL": "Float", "LREAL": "Double", "STRING": "String",
}

var (
	unitRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	nameRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*(_[A-Za-z0-9]+)*$`) // no "__": naut's own tags have it
)

// Local is the reader's name for a tag of the owner.
func (r Read) Local(tag string) string { return r.Prefix + "_" + tag }

// Online is the reader's tag that says whether the owner answers.
func (r Read) Online() string { return r.Prefix + OnlineSuffix }

// Parse reads a links.yaml and checks all that it can say by itself.
func Parse(data []byte) (*File, error) {
	if err := yamlfile.Check(data); err != nil {
		return nil, err
	}
	dec, err := yamlfile.Decoder(data)
	if err != nil {
		return nil, err
	}
	dec.KnownFields(true)
	var f File
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("is empty: write reads: [] when the unit reads nothing any more, and run `cuttle links`")
		}
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("holds more than one YAML document")
	}
	return &f, f.validate()
}

// ErrNothing is what Parse says of a file that reads nothing. `cuttle links` takes such a file away
// with all that was made from it: an agent has no other way to.
var ErrNothing = errors.New("reads: names no unit. When the unit reads nothing any more, take " + TagsFile + " out of tag-files and run `cuttle links`, which then takes this file and those made from it away")

func (f *File) validate() error {
	if len(f.Reads) == 0 {
		return ErrNothing
	}
	if len(f.Reads) > maxReads || len(f.Types) > maxTypes {
		return fmt.Errorf("a unit reads at most %d units, with at most %d types", maxReads, maxTypes)
	}
	types := map[string]bool{} // in upper case: ST doesn't tell a from A
	for _, t := range f.Types {
		up := strings.ToUpper(t.Name)
		switch {
		case !nameRe.MatchString(t.Name):
			return fmt.Errorf("types: %q is no name for a type", t.Name)
		case wire[up] != "":
			return fmt.Errorf("types: %s is a type that ST has already", t.Name)
		case types[up]:
			return fmt.Errorf("types: %s is there twice", t.Name)
		case len(t.Fields) == 0 || len(t.Fields) > maxFields:
			return fmt.Errorf("types: %s needs between 1 and %d fields", t.Name, maxFields)
		}
		types[up] = true
		fields := map[string]bool{}
		for _, x := range t.Fields {
			if !nameRe.MatchString(x.Name) || fields[strings.ToUpper(x.Name)] {
				return fmt.Errorf("types: %s: the field %q has no usable name, or is there twice", t.Name, x.Name)
			}
			fields[strings.ToUpper(x.Name)] = true
			if wire[x.Type] == "" {
				return fmt.Errorf("types: %s.%s: %q can't go over a link: a field is one of %s", t.Name, x.Name, x.Type, known())
			}
		}
	}
	units, used := map[string]bool{}, map[string]bool{}
	local := map[string]string{} // the reader's tag, in upper case -> what it reads
	for _, r := range f.Reads {
		switch {
		case !unitRe.MatchString(r.From):
			return fmt.Errorf("reads: from: %q is no name of a unit", r.From)
		case units[r.From]:
			return fmt.Errorf("reads: %s is there twice: put its tags under one from", r.From)
		case !nameRe.MatchString(r.Prefix):
			return fmt.Errorf("reads: %s: prefix: %q can't begin the name of a tag: letters and digits, with single _ between them", r.From, r.Prefix)
		case len(r.Tags) == 0 || len(r.Tags) > maxTags:
			return fmt.Errorf("reads: %s needs between 1 and %d tags", r.From, maxTags)
		}
		units[r.From] = true
		names := []string{r.Online()}
		what := []string{"whether " + r.From + " answers"}
		for _, t := range r.Tags {
			if !nameRe.MatchString(t.Tag) {
				return fmt.Errorf("reads: %s: %q is no name of a tag that a link can read", r.From, t.Tag)
			}
			if wire[t.Type] == "" && !f.has(t.Type) {
				return fmt.Errorf("reads: %s: %s: type %q is neither one of %s nor under types", r.From, t.Tag, t.Type, known())
			}
			used[t.Type] = true
			names, what = append(names, r.Local(t.Tag)), append(what, r.From+"'s "+t.Tag)
		}
		for i, n := range names {
			up := strings.ToUpper(n)
			if o, ok := local[up]; ok {
				return fmt.Errorf("reads: the tag %s would be both %s and %s", n, o, what[i])
			}
			local[up] = what[i]
		}
	}
	for _, t := range f.Types {
		if !used[t.Name] {
			return fmt.Errorf("types: no tag is a %s", t.Name)
		}
	}
	return nil
}

func (f *File) has(name string) bool {
	return slices.ContainsFunc(f.Types, func(t Type) bool { return t.Name == name })
}

func known() string {
	var out []string
	for t := range wire {
		out = append(out, t)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// Sites is the site list that `naut sparkplug import --sites` makes the files from.
func (f *File) Sites() ([]byte, error) {
	type field struct{ Name, Type string }
	type typ struct {
		Name   string
		Fields []field
	}
	type metric struct {
		Name, Type string
		Unit       string `yaml:"unit,omitempty"`
		Desc       string `yaml:"desc,omitempty"`
	}
	type site struct {
		Node, Prefix string
		Metrics      []metric
	}
	out := struct {
		Group string
		Types []typ `yaml:"types,omitempty"`
		Sites []site
	}{Group: Group}
	for _, t := range f.Types {
		x := typ{Name: t.Name}
		for _, m := range t.Fields {
			x.Fields = append(x.Fields, field{m.Name, wire[m.Type]})
		}
		out.Types = append(out.Types, x)
	}
	for _, r := range f.Reads {
		s := site{Node: r.From, Prefix: r.Prefix}
		for _, t := range r.Tags {
			w := wire[t.Type]
			if w == "" {
				w = t.Type
			}
			s.Metrics = append(s.Metrics, metric{Name: t.Tag, Type: w, Unit: t.Unit, Desc: t.Desc})
		}
		out.Sites = append(out.Sites, s)
	}
	return encode(out)
}

func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	if err := e.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
