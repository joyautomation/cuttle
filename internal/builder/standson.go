package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// What a change stands on: the values that a unit's manifest declares, with the tag and alarm files that
// the manifest names. Cuttle reads them itself, so that a value that nobody speaks of is on the card too. naut
// has no command that lists them. What this reader can't resolve, the list names.

const (
	manifestName   = "nautilus.yaml"
	maxStandsFiles = 50  // that one manifest names, read for one card
	maxStandsRows  = 300 // of one unit, on the card
	maxStandsText  = 200 // characters of one value
)

// settled are the parts of a manifest that declare no tag and no alarm, or that this file reads. Any
// other one, also of a later naut, is named when it changes.
var settled = words("name dialect server pwa checkout cameras camera-snapshots camera-streams tasks tag-files tags driver drivers " +
	"requirements docs sparkplug opcua retain redundancy audit auth alarms alarm-files check")

// settledAlarms is the same for the alarms: part.
var settledAlarms = words("defaults rules defs shelve-times journal notify oncall escalation channels chatter flood site-from area-from")

// told are the keys of a tag or an alarm that only describe it.
var told = words("id name desc notes consequence response rationalization display class site area equipment suppress-reason")

// elsewhere are the files that declare no tag and no alarm, whatever naut's version: programs and texts.
var elsewhere = map[string]bool{".st": true, ".ld": true, ".fbd": true, ".sfc": true, ".md": true}

var roles = words("setpoint state output input")

var standsOrder = strings.Fields("init min max tag match priority on-delay off-delay")
var standsKinds = strings.Fields("setpoint alarm rule defaults state output input tag")

var decimal = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?$`)

func words(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// declared is one tag, alarm or alarm rule.
type declared struct {
	kind, key, name, desc, file string
	sets                        map[string]string
}

// unitValues is what one version of a unit declares.
type unitValues struct {
	there bool // it has a manifest
	rows  []declared
	parts map[string]string // those that aren't settled, by name
	read  map[string]bool   // the files, from the unit's folder
	reqs  string            // the file of its requirements
	notes []string          // what of it couldn't be read
}

// standsOn lists by unit what the change from base to commit sets anew, changes or takes away. files is its diff.
func (b *Builder) standsOn(ctx context.Context, base, commit string, files []api.FileDiff) []api.StandsOn {
	changed := map[string]map[string]api.Change{} // by unit, by the file's name in it: how
	for _, f := range files {
		if u := UnitOf(f.Path); u != "" {
			if changed[u] == nil {
				changed[u] = map[string]api.Change{}
			}
			changed[u][strings.TrimPrefix(f.Path, "units/"+u+"/")] = f.Change
		}
	}
	var out []api.StandsOn
	for _, u := range slices.Sorted(maps.Keys(changed)) {
		get := func(commit string) func(string) ([]byte, error) {
			return func(name string) ([]byte, error) {
				data, err := b.WS.File(ctx, commit, "units/"+u+"/"+name, maxKeyFile)
				if err == nil {
					if key, kerr := pemLines(ctx, string(data)); kerr != nil {
						err = kerr
					} else if len(key) > 0 {
						err = errHoldsKey
					}
				}
				return data, err
			}
		}
		if s := standsOf(readValues(get(base)), readValues(get(commit)), changed[u]); s != nil {
			s.Unit = u
			out = append(out, *s)
		}
	}
	return out
}

var errHoldsKey = errors.New("it holds a private key")

// standsOf compares the two versions of a unit, nil when there is nothing to say.
func standsOf(was, is unitValues, changed map[string]api.Change) *api.StandsOn {
	if !is.there && len(is.notes) == 0 { // taken away, or no unit yet
		return nil
	}
	s := &api.StandsOn{New: !was.there && len(was.notes) == 0, Unread: is.notes}
	// Without a part that couldn't be read, what is only there isn't gone.
	rows := compareRows(was.rows, is.rows, len(is.notes) == 0)
	if len(was.notes) > 0 && len(rows) > 0 {
		s.Unread = append(s.Unread, "Not all that the unit had before could be read, so a value that is listed as new may not be.")
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(is.parts)) {
		if is.parts[k] != was.parts[k] {
			parts = append(parts, k)
		}
	}
	if len(parts) > 0 {
		s.Unread = append(s.Unread, "New or changed in the manifest, and not read for this list: "+strings.Join(cutList(parts), ", ")+".")
	}
	var unread []string
	for _, f := range slices.Sorted(maps.Keys(changed)) {
		kind := DiffKind("units/u/" + f)
		if kind == "config" && changed[f] != api.Deleted && !is.read[f] && f != is.reqs && !elsewhere[strings.ToLower(path.Ext(f))] && !strings.HasSuffix(f, ".mimic.json") {
			unread = append(unread, f)
		}
	}
	if len(unread) > 0 {
		s.Unread = append(s.Unread, "New or changed files that aren't read for this list: "+strings.Join(cutList(unread), ", ")+".")
	}
	if len(rows) == 0 && len(s.Unread) == 0 {
		return nil
	}
	if len(rows) > 0 && slices.ContainsFunc(is.rows, func(d declared) bool { return d.kind == "rule" }) {
		s.Unread = append(s.Unread, "The unit has alarm rules. A rule makes an alarm of each tag that fits it, and those alarms aren't listed.")
	}
	slices.SortStableFunc(rows, func(a, b api.StandsValue) int {
		return slices.Index(standsKinds, a.Kind) - slices.Index(standsKinds, b.Kind)
	})
	if n := len(rows) - maxStandsRows; n > 0 {
		rows, s.More = rows[:maxStandsRows], n
	}
	for i := range rows {
		v := &rows[i]
		for _, t := range []*string{&v.Name, &v.Desc, &v.Unit, &v.File} {
			*t = standsText(*t)
		}
		for j := range v.Sets {
			x := &v.Sets[j]
			x.Key, x.Now, x.Was = standsText(x.Key), standsText(x.Now), standsText(x.Was)
		}
	}
	for i, n := range s.Unread {
		s.Unread[i], _ = redactKeys(n, false)
	}
	s.Values = rows
	return s
}

// cutList is names for a sentence of the card.
func cutList(names []string) []string {
	const most = 12
	out := []string{}
	for _, n := range names[:min(len(names), most)] {
		out = append(out, standsText(n))
	}
	if n := len(names) - most; n > 0 {
		out = append(out, fmt.Sprintf("and %d more", n))
	}
	return out
}

// standsText is s without a key-shaped string, and not longer than the card shows.
func standsText(s string) string {
	s, _ = redactKeys(s, false)
	if r := []rune(s); len(r) > maxStandsText {
		return string(r[:maxStandsText]) + "… (cut)"
	}
	return s
}

// compareRows gives the rows of is that aren't in was as they are, and with gone those that are only in was.
// A name that is there twice is naut's to refuse: each counts here.
func compareRows(was, is []declared, gone bool) []api.StandsValue {
	left := map[string][]declared{}
	for _, d := range was {
		left[d.key] = append(left[d.key], d)
	}
	same := make([]bool, len(is))
	for i, d := range is {
		if j := slices.IndexFunc(left[d.key], func(x declared) bool { return maps.Equal(x.sets, d.sets) }); j >= 0 {
			left[d.key], same[i] = slices.Delete(left[d.key], j, j+1), true
		}
	}
	var out []api.StandsValue
	for i, d := range is {
		if same[i] {
			continue
		}
		old := declared{}
		if l := left[d.key]; len(l) > 0 {
			old, left[d.key] = l[0], l[1:]
		}
		if v := d.view(old); len(v.Sets) > 0 || v.Is == api.Added {
			out = append(out, v)
		}
	}
	for _, d := range was {
		if l := left[d.key]; gone && len(l) > 0 {
			left[d.key] = l[1:]
			out = append(out, declared{}.view(l[0]))
		}
	}
	return out
}

// view is d for the card, where it was old before. A zero one of the two: there was none, or there is none now.
func (d declared) view(old declared) api.StandsValue {
	is, at := api.Modified, d
	switch {
	case old.key == "":
		is = api.Added
	case d.key == "":
		is, at = api.Deleted, old
	}
	v := api.StandsValue{Kind: at.kind, Name: at.name, Desc: at.desc, File: at.file, Is: is, Unit: at.sets["unit"], Sets: []api.StandsSet{}}
	keys := map[string]bool{}
	for _, m := range []map[string]string{d.sets, old.sets} {
		for k := range m {
			keys[k] = true
		}
	}
	list := slices.Sorted(maps.Keys(keys))
	slices.SortStableFunc(list, func(a, b string) int { return standsRank(a) - standsRank(b) })
	for _, k := range list {
		switch now, was := d.sets[k], old.sets[k]; {
		case now == was, is != api.Modified && (k == "unit" || k == "role" && at.kind != "tag"): // v says it already
		default:
			v.Sets = append(v.Sets, api.StandsSet{Key: k, Now: now, Was: was})
		}
	}
	return v
}

func standsRank(k string) int {
	if i := slices.Index(standsOrder, k); i >= 0 {
		return i
	}
	return len(standsOrder)
}

// readValues reads the unit whose files get gives, by their names in its folder.
func readValues(get func(string) ([]byte, error)) unitValues {
	u := unitValues{parts: map[string]string{}, read: map[string]bool{}}
	room := yamlfile.NewAllowance()
	load := func(name string, into any) bool {
		u.read[name] = true
		data, err := get(name)
		if name == manifestName {
			if errors.Is(err, fs.ErrNotExist) {
				return false
			}
			u.there = true
		}
		if err == nil {
			err = room.Unmarshal(data, into)
		}
		if err != nil {
			u.notes = append(u.notes, "Not read: "+standsText(name)+" "+whyUnread(err)+".")
			return false
		}
		if moreDocuments(data) {
			u.notes = append(u.notes, "Only the first YAML document of "+standsText(name)+" is read.")
		}
		return true
	}
	bad := func(what, file string) {
		u.notes = append(u.notes, "Not read: "+what+" in "+standsText(file)+" isn't written as naut has it.")
	}
	var m map[string]yaml.Node
	if !load(manifestName, &m) {
		return u
	}
	named := func(key string, read func(name string)) {
		n, ok := m[key]
		var list []string
		if !ok {
			return
		}
		if n.Decode(&list) != nil {
			bad(key, manifestName)
			return
		}
		for _, f := range list {
			name := path.Clean(f)
			switch {
			case f == "" || path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../"):
				u.notes = append(u.notes, "Not read: "+standsText(strconv.Quote(f))+", under "+key+", is no file of the unit.")
			case u.read[name]:
			case len(u.read) > maxStandsFiles:
				u.notes = append(u.notes, fmt.Sprintf("Not read: all that %s names after the first %d files.", key, maxStandsFiles))
				return
			default:
				read(name)
			}
		}
	}
	tags := func(file string, list []map[string]yaml.Node) {
		for _, t := range list {
			d := row(t, file)
			d.kind, d.name = d.sets["role"], plain(t["name"])
			if !roles[d.kind] {
				d.kind = "tag"
			}
			d.key = "tag " + strings.ToLower(d.name)
			d.desc = plain(t["desc"])
			u.rows = append(u.rows, d)
		}
	}
	alarm := func(kind, file string, t map[string]yaml.Node) {
		d := row(t, file)
		d.kind, d.name, d.desc = kind, plain(t["id"]), plain(t["name"])
		if d.name == "" {
			d.name = d.sets["tag"] // as naut has it; a rule has no name then
		}
		d.key = kind + " " + d.name
		if d.name == "" {
			d.key += d.sets["match"]
		}
		u.rows = append(u.rows, d)
	}
	alarms := func(part map[string]yaml.Node) {
		for k, n := range part {
			if !settledAlarms[k] {
				u.parts["alarms."+k] = nodeText(&n)
			}
		}
		if n, ok := part["defaults"]; ok {
			var t map[string]yaml.Node
			if n.Decode(&t) != nil {
				bad("alarms.defaults", manifestName)
			} else if len(t) > 0 {
				d := row(t, manifestName)
				d.kind, d.key = "defaults", "defaults"
				u.rows = append(u.rows, d)
			}
		}
		for _, kind := range []string{"alarm", "rule"} {
			key := map[string]string{"alarm": "defs", "rule": "rules"}[kind]
			n, ok := part[key]
			if !ok {
				continue
			}
			var list []map[string]yaml.Node
			if n.Decode(&list) != nil {
				bad("alarms."+key, manifestName)
				continue
			}
			for _, t := range list {
				alarm(kind, manifestName, t)
			}
		}
	}
	named("tag-files", func(name string) {
		var list []map[string]yaml.Node
		if load(name, &list) {
			tags(name, list)
		}
	})
	if n, ok := m["tags"]; ok {
		var list []map[string]yaml.Node
		if n.Decode(&list) != nil {
			bad("tags", manifestName)
		}
		tags(manifestName, list)
	}
	named("alarm-files", func(name string) {
		var list []map[string]yaml.Node
		if !load(name, &list) {
			return
		}
		for _, t := range list {
			if _, rule := t["match"]; rule {
				alarm("rule", name, t)
			} else {
				alarm("alarm", name, t)
			}
		}
	})
	if n, ok := m["alarms"]; ok {
		var part map[string]yaml.Node
		if n.Decode(&part) != nil {
			bad("alarms", manifestName)
		}
		alarms(part)
	}
	for k, n := range m {
		if !settled[k] {
			u.parts[k] = nodeText(&n)
		}
	}
	if n, ok := m["requirements"]; ok {
		u.reqs = path.Clean(plain(n))
	}
	return u
}

func whyUnread(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "isn't there"
	case errors.Is(err, ErrNotFile):
		return "is no plain file, or too large"
	case errors.Is(err, errHoldsKey):
		return "holds what looks like a private key"
	case errors.Is(err, yamlfile.ErrTooMuch), errors.Is(err, yamlfile.ErrTooLarge), errors.Is(err, yamlfile.ErrTooManyKeys):
		return "is too large, with the files before it"
	}
	return "couldn't be read as YAML of the kind that naut takes"
}

func moreDocuments(data []byte) bool {
	dec, err := yamlfile.Decoder(data)
	if err != nil {
		return false
	}
	var n yaml.Node
	return dec.Decode(&n) == nil && dec.Decode(&n) != io.EOF
}

// row is a tag or an alarm with every key that says more than what it is called.
func row(t map[string]yaml.Node, file string) declared {
	d := declared{file: file, sets: map[string]string{}}
	for k, n := range t {
		if !told[k] {
			d.sets[k] = nodeText(&n)
		}
	}
	return d
}

func plain(n yaml.Node) string {
	if n.Kind == yaml.AliasNode {
		n = *n.Alias
	}
	return n.Value
}

// nodeText is n in one line, as YAML has it: a text that would read as a number has quotes. The file's
// bound, which counts what aliases repeat, bounds it too.
func nodeText(n *yaml.Node) string {
	switch n.Kind {
	case yaml.AliasNode:
		return nodeText(n.Alias)
	case yaml.SequenceNode:
		var l []string
		for _, x := range n.Content {
			l = append(l, nodeText(x))
		}
		return "[" + strings.Join(l, ", ") + "]"
	case yaml.MappingNode:
		var l []string
		for i := 0; i+1 < len(n.Content); i += 2 {
			l = append(l, nodeText(n.Content[i])+": "+nodeText(n.Content[i+1]))
		}
		slices.Sort(l) // their order says nothing
		return "{" + strings.Join(l, ", ") + "}"
	}
	tag := n.ShortTag()
	if tag == "!!null" {
		return "null"
	}
	if tag != "!!str" {
		if n.Style&yaml.TaggedStyle != 0 {
			return tag + " " + n.Value
		}
		if (tag == "!!int" || tag == "!!float") && !decimal.MatchString(n.Value) { // 0x10, 010, 1_000: the number that naut takes
			var v any
			if n.Decode(&v) == nil {
				return fmt.Sprint(v)
			}
		}
		return n.Value
	}
	if as := (&yaml.Node{Kind: yaml.ScalarNode, Value: n.Value}); as.ShortTag() != "!!str" || n.Value == "" || strings.ContainsAny(n.Value, "\r\n\t\"{}[],") {
		return strconv.Quote(n.Value)
	}
	return n.Value
}
