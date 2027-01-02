// Package unitvalue lists the values of a unit's files that a person may set, and sets them: a
// setpoint's init, min and max, and an alarm's delays. It changes the text of those values and no
// other byte, as what it writes is approved and signed.
//
// It offers less than naut reads. A value that it can't be sure of is left out, with the
// reason: a person then asks for the change in words.
package unitvalue

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/yamlfile"
)

// Manifest is the file that names the others.
const Manifest = "nautilus.yaml"

const (
	maxBytes = 4 << 20 // of one unit's files
	maxFiles = 50      // that the manifest names
	maxRows  = 20000   // tags and alarms
	maxSkips = 50      // reasons that are told
	maxText  = 32      // characters of a value
)

// Type is how a value is written. A change keeps it: naut takes a tag's type from its init.
type Type string

const (
	Number  Type = "number"  // with decimals
	Integer Type = "integer" // without
	Switch  Type = "switch"  // true or false
	Time    Type = "time"    // as 1m30s
)

// Value is one value that can be set.
type Value struct {
	ID   string // names it within the unit, also when it moves to another file
	File string // from the unit's folder
	Kind string // "setpoint", "alarm", or "defaults" for what alarms have that don't say
	Name string // the tag's, or the alarm's id
	Key  string // init, min, max, on-delay, off-delay
	Type Type
	Now  string // as it is in the file
	// Min and Max are the tag's, for its init: nil where it has none.
	Min, Max   *float64
	Unit, Desc string

	node *yaml.Node
}

// Skip is a value, or with no Name a whole file, that isn't offered.
type Skip struct{ File, Name, Why string }

// Get gives a file of the unit by its name in the unit's folder, up to a size.
type Get func(name string, most int64) ([]byte, error)

// List is what Read found.
type List struct {
	Values []Value
	Skips  []Skip
	More   int // how many skips aren't in Skips

	files map[string]*file
}

type file struct {
	data []byte
	doc  *yaml.Node
}

func (l *List) skip(file, name, format string, a ...any) {
	if len(l.Skips) == maxSkips {
		l.More++
		return
	}
	l.Skips = append(l.Skips, Skip{file, name, fmt.Sprintf(format, a...)})
}

// Find is the value with that ID.
func (l *List) Find(id string) (Value, bool) {
	for _, v := range l.Values {
		if v.ID == id {
			return v, true
		}
	}
	return Value{}, false
}

type reader struct {
	List
	get    Get
	room   *yamlfile.Allowance
	left   int64
	rows   int
	tried  map[string]bool // files
	cut    map[string]bool // those that weren't read to their end
	tuned  bool            // another file can replace the alarms' delays
	owners map[string]int  // how often each tag and alarm is declared
}

// Read lists the values of the unit whose files get gives.
func Read(get Get) *List {
	r := &reader{List: List{files: map[string]*file{}}, get: get, room: yamlfile.NewAllowance(), left: maxBytes, owners: map[string]int{}, tried: map[string]bool{}, cut: map[string]bool{}}
	m := r.load(Manifest)
	if m == nil {
		return &r.List
	}
	if m.Kind != yaml.MappingNode {
		r.skip(Manifest, "", "it is no manifest")
		return &r.List
	}
	alarms := at(m, "alarms")
	r.tuned = alarms != nil && at(alarms, "tuning") != nil
	r.named(m, "tag-files", r.tag)
	r.each(Manifest, "tags", at(m, "tags"), r.tag)
	r.named(m, "alarm-files", r.alarm)
	if alarms != nil && alarms.Kind == yaml.MappingNode {
		if d := at(alarms, "defaults"); d != nil && d.Kind == yaml.MappingNode {
			r.delays(Manifest, "defaults", "", d)
		}
		r.each(Manifest, "alarms.defs", at(alarms, "defs"), r.alarm)
	}
	// naut refuses two of one name. Until it did, nobody knows which one counts.
	kept := r.Values[:0]
	for _, v := range r.Values {
		if r.cut[v.File] {
			continue
		}
		if r.owners[owner(v.Kind, v.Name)] > 1 {
			r.skip(v.File, v.Name, "it is declared more than once")
			continue
		}
		kept = append(kept, v)
	}
	r.Values = kept
	return &r.List
}

// owner is what a tag or an alarm is counted by. The controller doesn't tell the case of a tag's name apart.
func owner(kind, name string) string {
	if kind == "setpoint" {
		name = strings.ToUpper(name)
	}
	return kind + "/" + name
}

// load is a file's only document, or nil with the reason told.
func (r *reader) load(name string) *yaml.Node {
	r.tried[name] = true
	if r.room.Spent() {
		r.skip(name, "", "%v", yamlfile.ErrTooMuch)
		return nil
	}
	data, err := r.get(name, r.left)
	if err == nil && int64(len(data)) > r.left {
		err, r.left = yamlfile.ErrTooMuch, 0 // nor are the files after it read
	}
	if errors.Is(err, fs.ErrNotExist) {
		r.skip(name, "", "it isn't there")
		return nil
	}
	if err != nil {
		r.skip(name, "", "it couldn't be read: %v", err)
		return nil
	}
	r.left -= int64(len(data))
	doc, err := parse(data, r.room)
	if err != nil {
		r.skip(name, "", "%v", err)
		return nil
	}
	r.files[name] = &file{data, doc}
	return doc.Content[0]
}

var errPlain = errors.New("it uses anchors, aliases or << of YAML: one text can stand for several values there")

func parse(data []byte, room *yamlfile.Allowance) (*yaml.Node, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("it isn't UTF-8")
	}
	if oddBreak.Match(data) {
		return nil, errors.New("it has line breaks other than \\n and \\r\\n") // YAML counts lines by them too, offset doesn't
	}
	if err := yamlfile.Single(data); err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := room.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, errors.New("it is empty")
	}
	if !isPlain(&doc) {
		return nil, errPlain
	}
	return &doc, nil
}

var oddBreak = regexp.MustCompile("\r(?:[^\n]|$)|[\u0085\u2028\u2029]")

func isPlain(n *yaml.Node) bool {
	if n.Anchor != "" || n.Kind == yaml.AliasNode || n.Kind == yaml.ScalarNode && n.ShortTag() == "!!merge" {
		return false
	}
	for _, c := range n.Content {
		if !isPlain(c) {
			return false
		}
	}
	return true
}

// at is the value of a key, or nil. A mapping has no key twice: parse saw to that.
func at(m *yaml.Node, key string) *yaml.Node {
	if m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if k := m.Content[i]; k.Kind == yaml.ScalarNode && k.Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func text(m *yaml.Node, key string) string {
	if n := at(m, key); n != nil && n.Kind == yaml.ScalarNode && n.ShortTag() != "!!null" {
		return n.Value
	}
	return ""
}

// named reads the files that a key of the manifest names, each once.
func (r *reader) named(m *yaml.Node, key string, row func(string, *yaml.Node)) {
	list := at(m, key)
	if list == nil {
		return
	}
	if list.Kind != yaml.SequenceNode {
		r.skip(Manifest, "", "%s is no list", key)
		return
	}
	for _, n := range list.Content {
		name := path.Clean(n.Value)
		switch {
		case n.Kind != yaml.ScalarNode || n.Value == "" || !fs.ValidPath(name) || name == "." || len(name) > 1024 || strings.ContainsFunc(name, unicode.IsControl):
			r.skip(Manifest, "", "a name under %s is no file of the unit", key)
		case r.tried[name]:
			r.skip(name, "", "it is named more than once")
		case len(r.tried) > maxFiles:
			r.skip(Manifest, "", "the files after the first %d that it names aren't read", maxFiles)
			return
		default:
			if top := r.load(name); top != nil {
				r.each(name, "the file", top, row)
			}
		}
	}
}

func (r *reader) each(file, what string, list *yaml.Node, row func(string, *yaml.Node)) {
	if list == nil || list.Kind == yaml.ScalarNode && list.ShortTag() == "!!null" {
		return
	}
	if list.Kind != yaml.SequenceNode {
		r.skip(file, "", "%s is no list", what)
		return
	}
	for _, n := range list.Content {
		if r.rows++; r.rows > maxRows {
			r.cut[file] = true
			r.skip(file, "", "its values aren't offered: the unit has more than %d tags and alarms", maxRows)
			return
		}
		if n.Kind == yaml.MappingNode {
			row(file, n)
		}
	}
}

func (r *reader) tag(file string, t *yaml.Node) {
	name := text(t, "name")
	if name == "" {
		return
	}
	r.owners[owner("setpoint", name)]++
	if !strings.EqualFold(text(t, "role"), "setpoint") {
		return
	}
	lo, hi, init := at(t, "min"), at(t, "max"), at(t, "init")
	base := Value{File: file, Kind: "setpoint", Name: name, Unit: text(t, "unit"), Desc: text(t, "desc")}
	var limits [2]*float64
	for i, n := range []*yaml.Node{lo, hi} {
		if n == nil {
			continue
		}
		// With a limit that it can't read, Reef would offer what naut refuses.
		typ, why := typeOf(n)
		if why == "" && typ != Number && typ != Integer {
			why = "it is no number"
		}
		if why != "" {
			r.skip(file, name, "its %s: %s", []string{"min", "max"}[i], why)
			return
		}
		f, _ := strconv.ParseFloat(n.Value, 64)
		limits[i] = &f
	}
	if init != nil {
		if typ, why := typeOf(init); why != "" {
			r.skip(file, name, "its init: %s", why)
			return // nobody could say whether new limits leave it in
		} else {
			v := base
			v.Key, v.Type, v.Min, v.Max = "init", typ, limits[0], limits[1]
			r.add(v, init)
		}
	}
	for i, n := range []*yaml.Node{lo, hi} {
		if n != nil {
			v := base
			v.Key, v.Type = []string{"min", "max"}[i], Number // naut reads both as numbers with decimals
			r.add(v, n)
		}
	}
}

func (r *reader) alarm(file string, a *yaml.Node) {
	id := text(a, "id")
	if id == "" {
		id = text(a, "tag") // as naut has it
	}
	if at(a, "match") != nil || id == "" {
		return // a rule: it has no name to keep it by
	}
	r.owners[owner("alarm", id)]++
	r.delays(file, "alarm", id, a)
}

func (r *reader) delays(file, kind, id string, a *yaml.Node) {
	name := id
	if kind == "defaults" {
		name = "the alarms' defaults" // a skip without a name is a whole file
	}
	for _, key := range []string{"on-delay", "off-delay"} {
		n := at(a, key)
		if n == nil {
			continue
		}
		switch {
		case r.tuned:
			r.skip(file, name, "its %s: the file under alarms.tuning can replace it", key)
		case n.Kind != yaml.ScalarNode || n.Style != 0 || !isTime(n.Value):
			r.skip(file, name, "its %s isn't written as a plain time, such as 5s", key)
		default:
			r.add(Value{File: file, Kind: kind, Name: id, Key: key, Type: Time, Desc: text(a, "name")}, n)
		}
	}
}

func (r *reader) add(v Value, n *yaml.Node) {
	if _, ok := offset(r.files[v.File].data, n); !ok {
		r.skip(v.File, v.Name, "its %s can't be found in the text", v.Key)
		return
	}
	v.ID, v.Now, v.node = owner(v.Kind, v.Name)+"/"+v.Key, n.Value, n
	r.Values = append(r.Values, v)
}

var (
	integer = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	decimal = regexp.MustCompile(`^-?(0|[1-9][0-9]*)\.[0-9]+$`)
)

// typeOf is how a tag's value is written, or why it isn't offered.
func typeOf(n *yaml.Node) (Type, string) {
	switch {
	case n.Kind != yaml.ScalarNode:
		return "", "it has parts"
	case n.Style != 0:
		return "", "it is a text, or has a tag of YAML's"
	case len(n.Value) > maxText:
		return "", "it is too long"
	case n.ShortTag() == "!!bool" && (n.Value == "true" || n.Value == "false"):
		return Switch, ""
	case n.ShortTag() == "!!int" && isInteger(n.Value):
		return Integer, ""
	case n.ShortTag() == "!!float" && decimal.MatchString(n.Value):
		return Number, ""
	}
	return "", "it is no plain number, true or false"
}

// isInteger reports a whole number as YAML and naut read it: with no 0 in front, which makes it
// another number, and within 64 bits.
func isInteger(s string) bool {
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil && integer.MatchString(s) && s != "-0"
}

func isTime(s string) bool {
	d, err := time.ParseDuration(s)
	return err == nil && d >= 0 && len(s) <= maxText && s[0] >= '0' && s[0] <= '9'
}

// written is the text for a new value of v, or why it is none.
func (v Value) written(to string) (string, error) {
	no := func(want string) (string, error) { return "", fmt.Errorf("%s takes %s", v.what(), want) }
	if to == "" || len(to) > maxText {
		return no("a short text")
	}
	switch v.Type {
	case Switch:
		if to != "true" && to != "false" {
			return no("true or false")
		}
	case Time:
		if !isTime(to) {
			return no("a time that isn't below zero, such as 5s or 1m30s")
		}
	case Integer:
		if !isInteger(to) {
			return no("a whole number")
		}
	case Number:
		if f, err := strconv.ParseFloat(to, 64); err != nil || math.IsInf(f, 0) || !integer.MatchString(to) && !decimal.MatchString(to) {
			return no("a number, such as 12 or 12.5")
		}
		// 65.0 stays a number with decimals: naut takes the tag's type from it.
		if v.node.ShortTag() == "!!float" && !strings.Contains(to, ".") {
			to += ".0"
		}
	default:
		return no("nothing")
	}
	// What Read wouldn't offer again could never be set back.
	if typ, why := typeOf(&yaml.Node{Kind: yaml.ScalarNode, Value: to}); v.Type != Time && (why != "" || typ != v.Type && v.Type != Number) {
		return no("no number of that size")
	}
	return to, nil
}

func (v Value) what() string {
	if v.Name == "" {
		return v.Key + " of the alarms' defaults"
	}
	return v.Key + " of " + strconv.Quote(v.Name)
}
