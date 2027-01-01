package links

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// What a reader's driver takes from others, as naut's import manifest (ManifestFile) says it.

// cutPrefix begins the node that a cut link waits for. No unit's name has a _.
const cutPrefix = "cuttle_cut_"

// bound is naut's import manifest, as far as `cuttle links` makes one.
type bound struct {
	Group string `yaml:"group"`
	Types []struct {
		Name   string `yaml:"name"`
		Fields []struct {
			Name     string `yaml:"name"`
			Type     string `yaml:"type"`
			ArrayLen int    `yaml:"arraylen"`
		} `yaml:"fields"`
	} `yaml:"types"`
	Nodes []struct {
		EdgeNode  string    `yaml:"edgenode"`
		Prefix    string    `yaml:"prefix"`
		OnlineTag string    `yaml:"onlinetag"`
		Devices   yaml.Node `yaml:"devices"`
	} `yaml:"nodes"`
	Tags []struct {
		Node     string `yaml:"node"`
		Device   string `yaml:"device"`
		Metric   string `yaml:"metric"`
		Member   string `yaml:"member"`
		Type     string `yaml:"type"`
		ArrayLen int    `yaml:"arraylen"`
		Writable bool   `yaml:"writable"`
	} `yaml:"tags"`
}

// ReadBound gives what a ManifestFile reads, as a links.yaml would say it. One with anything in it that
// `cuttle links` never writes is an error.
func ReadBound(data []byte) (*File, error) {
	if err := yamlfile.Check(data); err != nil {
		return nil, err
	}
	var b bound
	if err := yamlfile.Unmarshal(data, &b); err != nil {
		return nil, err
	}
	if b.Group != Group {
		return nil, fmt.Errorf("%s: group %q is not %s", ManifestFile, b.Group, Group)
	}
	iec := map[string]string{}
	for t, w := range wire {
		iec[w] = t
	}
	f := &File{}
	for _, t := range b.Types {
		x := Type{Name: t.Name}
		for _, m := range t.Fields {
			if iec[m.Type] == "" || m.ArrayLen != 0 {
				return nil, fmt.Errorf("%s: %s.%s is no field that a link reads", ManifestFile, t.Name, m.Name)
			}
			x.Fields = append(x.Fields, Field{m.Name, iec[m.Type]})
		}
		f.Types = append(f.Types, x)
	}
	at := map[string]int{}
	for _, n := range b.Nodes {
		_, twice := at[n.EdgeNode]
		if !unitRe.MatchString(n.EdgeNode) || twice || n.OnlineTag != n.Prefix+OnlineSuffix || len(n.Devices.Content) > 0 {
			return nil, fmt.Errorf("%s: %q is no node that a link reads", ManifestFile, n.EdgeNode)
		}
		at[n.EdgeNode] = len(f.Reads)
		f.Reads = append(f.Reads, Read{From: n.EdgeNode, Prefix: n.Prefix})
	}
	for _, t := range b.Tags {
		i, ok := at[t.Node]
		typ := iec[t.Type]
		if typ == "" && f.has(t.Type) {
			typ = t.Type
		}
		if !ok || typ == "" || t.Device != "" || t.Member != "" || t.ArrayLen != 0 || t.Writable {
			return nil, fmt.Errorf("%s: %q of %q is nothing that a link reads", ManifestFile, t.Metric, t.Node)
		}
		f.Reads[i].Tags = append(f.Reads[i].Tags, Tag{Tag: t.Metric, Type: typ})
	}
	if len(f.Reads) == 0 {
		return nil, errors.New(ManifestFile + " names no node")
	}
	return f, nil
}

// cutNodes is data, a ManifestFile, with a node in place of each of owners that no unit can be. Without
// owners it is data.
func cutNodes(data []byte, owners []string) ([]byte, error) {
	if len(owners) == 0 {
		return data, nil
	}
	doc, err := mapping(data)
	if err != nil {
		return nil, err
	}
	for list, key := range map[string]string{"nodes": "edgenode", "tags": "node"} {
		l := value(doc.Content[0], list)
		if l == nil {
			continue
		}
		for _, x := range l.Content {
			if n := value(x, key); n != nil && slices.Contains(owners, n.Value) {
				n.SetString(cutPrefix + n.Value)
			}
		}
	}
	return encode(doc)
}

// Type is the structure of that name, nil for none.
func (f *File) Type(name string) *Type {
	for i, t := range f.Types {
		if t.Name == name {
			return &f.Types[i]
		}
	}
	return nil
}

// FieldsArgs are naut's arguments that say whether FieldsProgram fits the unit in its folder.
var FieldsArgs = []string{"check", "--json", "--render=false", "."}

// FieldsFile is the name of FieldsProgram in the folder.
const FieldsFile = "cuttle_links_probe.st"

// FieldsProgram puts each field of the unit's tag into a variable of the type that want has for it, and
// back. naut compiles it if the tag has those fields, of the same types. Field i is on line i+2.
func FieldsProgram(tag string, want Type) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "PROGRAM CuttleLinksProbe VAR_EXTERNAL %s : %s; END_VAR VAR", tag, want.Name)
	for i, f := range want.Fields {
		fmt.Fprintf(&b, " cuttle%d : %s;", i, f.Type)
	}
	b.WriteString(" END_VAR\n")
	for i, f := range want.Fields {
		fmt.Fprintf(&b, "cuttle%d := %s.%s; %s.%s := cuttle%d;\n", i, tag, f.Name, tag, f.Name, i)
	}
	b.WriteString("END_PROGRAM\n")
	return []byte(b.String())
}

// PutFields writes FieldsProgram into udir, a private copy of the unit's folder.
func PutFields(udir, tag string, want Type) error {
	root, err := os.OpenRoot(udir)
	if err != nil {
		return err
	}
	defer root.Close()
	return root.WriteFile(FieldsFile, FieldsProgram(tag, want), 0o644)
}

// FieldsSay is what naut, run with FieldsArgs, said of FieldsProgram for want: wrong is how the tag's
// structure isn't want, "" when it is, and cant why that can't be told.
func FieldsSay(unit string, want Type, out []byte, code int) (wrong, cant string) {
	var said struct {
		Diagnostics *[]struct {
			Severity string `json:"severity"`
			File     string `json:"file"`
			Line     int    `json:"line"`
			Message  string `json:"message"`
		} `json:"diagnostics"`
	}
	if json.Unmarshal(out, &said) != nil || said.Diagnostics == nil {
		return "", "naut check gave no result"
	}
	other := ""
	for _, d := range *said.Diagnostics {
		switch i := d.Line - 2; {
		case d.Severity != "error":
		case filepath.Base(d.File) != FieldsFile:
			other = cmp.Or(other, d.Message)
		case i >= 0 && i < len(want.Fields):
			return fmt.Sprintf("%s has no field %s that is %s (%s)", want.Name, want.Fields[i].Name, want.Fields[i].Type, short(d.Message)), ""
		default:
			return "", short(d.Message)
		}
	}
	if other != "" || code != 0 {
		return "", "naut check fails on " + unit + ": " + short(other)
	}
	return "", ""
}

func short(s string) string {
	s = strings.ToValidUTF8(s, "")
	if r := []rune(s); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return s
}
