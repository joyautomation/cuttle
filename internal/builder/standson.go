package builder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"sync"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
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
	maxStandsName  = 60  // characters of one name or key
	maxStandsSets  = 12  // keys of one tag or alarm: an alarm has no more that count
	maxStandsNotes = 12  // sentences on what couldn't be read, of one unit

	// What one version of a unit may take to read.
	maxStandsBytes = 4 << 20  // its files
	maxStandsRead  = 20000    // tags, alarms and rules
	maxStandsValue = 64 << 10 // one value as text
	maxStandsTexts = 4 << 20  // all of them

	keptStands = 32 // lists that are kept
)

// tooLong stands for a value that is over the bounds. A text of the change has quotes when it has spaces.
const tooLong = "(too long to read: see the change)"

// settled are the parts of a manifest that declare no tag and no alarm, or that this file reads. Any
// other one, also of a later naut, is named when it changes.
var settled = words("name dialect server pwa checkout cameras camera-snapshots camera-streams tasks tag-files tags driver drivers " +
	"requirements docs sparkplug opcua retain redundancy audit auth alarms alarm-files check")

// settledAlarms is the same for the alarms: part.
var settledAlarms = words("defaults rules defs shelve-times journal notify oncall escalation channels chatter flood site-from area-from")

// told are the keys of a tag or an alarm that only describe it. Its class, site and area say who is told of it.
var told = words("id name desc notes consequence response rationalization display equipment suppress-reason")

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
	there  bool // it has a manifest
	open   bool // which could be read
	rows   []declared
	parts  map[string]string // those that aren't settled, by name: a digest
	files  map[string]bool   // what those parts, and the drivers, say: a file that naut reads for them is in it
	assets string            // the folder of asset types that naut reads beside the plant's file
	tuning string            // the file that can replace the alarms' delays
	read   map[string]bool   // the files, from the unit's folder
	reqs   string            // the file of its requirements
	notes  []string          // what of it couldn't be read, the first maxStandsNotes
	more   int               // how many more
	failed error             // the last failure that another try may not have
}

func (u *unitValues) note(format string, a ...any) {
	if len(u.notes) == maxStandsNotes {
		u.more++
		return
	}
	u.notes = append(u.notes, fmt.Sprintf(format, a...))
}

// names says whether naut reads the file for a part that this list doesn't have.
func (u *unitValues) names(file string) bool {
	return u.files[file] || u.assets != "" && path.Dir(file) == u.assets && strings.HasSuffix(file, ".asset.yaml")
}

// standsUnit is one unit's list. sum is a digest of all that the list is made of, also of what the card has no
// room for.
type standsUnit struct {
	on  *api.StandsOn // nil when there is nothing to say
	sum string
}

// standsCache keeps the last lists: commits don't change, and an open card asks again and again. One list is
// made at a time.
type standsCache struct {
	mu   sync.Mutex
	is   map[[3]string]standsUnit
	keys [][3]string // oldest first
}

// standsOn lists by unit what the change from base to commit sets anew, changes or takes away. files is its diff.
// sum differs when anything in the lists does. With an error the lists say what they lack.
func (b *Builder) standsOn(ctx context.Context, base, commit string, files []api.FileDiff) (out []api.StandsOn, sum string, err error) {
	changed := map[string]map[string]api.Change{} // by unit, by the file's name in it: how
	for _, f := range files {
		if u := UnitOf(f.Path); u != "" {
			if changed[u] == nil {
				changed[u] = map[string]api.Change{}
			}
			changed[u][strings.TrimPrefix(f.Path, "units/"+u+"/")] = f.Change
		}
	}
	for _, u := range slices.Sorted(maps.Keys(changed)) {
		s, uerr := b.standsOfUnit(ctx, base, commit, u, changed[u])
		if uerr != nil {
			err = uerr
		}
		if s.on != nil {
			out, sum = append(out, *s.on), sum+u+" "+s.sum+"\n"
		}
	}
	return out, sum, err
}

func (b *Builder) standsOfUnit(ctx context.Context, base, commit, unit string, changed map[string]api.Change) (standsUnit, error) {
	c, key := &b.stands, [3]string{base, commit, unit}
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.is[key]; ok {
		return s, nil
	}
	read := func(commit string) unitValues {
		return readValues(func(name string, most int64) ([]byte, error) {
			data, err := b.WS.File(ctx, commit, "units/"+unit+"/"+name, most)
			if err == nil {
				if key, kerr := pemLines(ctx, string(data)); kerr != nil {
					err = kerr
				} else if len(key) > 0 {
					err = errHoldsKey
				}
			}
			return data, err
		})
	}
	was, is := read(base), read(commit)
	s := standsOf(was, is, changed)
	if s.on != nil {
		s.on.Unit = unit
	}
	if err := errors.Join(was.failed, is.failed); err != nil {
		return s, err // and it isn't kept
	}
	if c.is == nil {
		c.is = map[[3]string]standsUnit{}
	}
	if len(c.keys) == keptStands {
		delete(c.is, c.keys[0])
		c.keys = slices.Delete(c.keys, 0, 1)
	}
	c.is[key], c.keys = s, append(c.keys, key)
	return s, nil
}

// standsMoved says why the approval of the change from base to commit, for what the card listed then, doesn't
// stand for the one from newBase to newCommit, or "".
func (b *Builder) standsMoved(ctx context.Context, base, commit, newBase, newCommit string, diffs []api.FileDiff) (string, error) {
	old, err := b.diffSince(ctx, base, commit)
	if err != nil {
		return "", err
	}
	_, was, err1 := b.standsOn(ctx, base, commit, old)
	_, is, err2 := b.standsOn(ctx, newBase, newCommit, diffs)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err := errors.Join(err1, err2); err != nil {
		b.Logf("builder: the list of what a change stands on: %v", err)
		return "the values that the change stands on couldn't all be read again", nil
	}
	if was != is {
		return "the list of what the change stands on isn't the one that was approved", nil
	}
	return "", nil
}

// standsFlag has fl say why the change goes back to review.
func standsFlag(fl []store.Flag, why string) []store.Flag {
	why = "rebasing onto main changed what was reviewed: " + why + ". Approve this round to merge it."
	for i, f := range fl {
		if f.Kind == store.FlagRebaseMoved {
			fl[i].Detail = f.Detail + " And " + why
			return fl
		}
	}
	return append(fl, store.Flag{Kind: store.FlagRebaseMoved, Severity: store.Red, Detail: why})
}

var errHoldsKey = errors.New("it holds a private key")

// standsOf compares the two versions of a unit.
func standsOf(was, is unitValues, changed map[string]api.Change) standsUnit {
	if !is.there && len(is.notes) == 0 { // taken away, or no unit yet
		return standsUnit{}
	}
	s := &api.StandsOn{New: !was.there && len(was.notes) == 0}
	say := func(format string, a ...any) { s.Unread = append(s.Unread, fmt.Sprintf(format, a...)) }
	// Without a part that couldn't be read, what is only there isn't gone.
	rows := compareRows(was.rows, is.rows, len(is.notes) == 0)
	if len(was.notes) > 0 {
		say("Not all that the unit had before could be read, so a value that is listed as new may not be, and one that is gone may not be listed.")
	}
	var parts, out []string
	for _, k := range slices.Sorted(maps.Keys(is.parts)) {
		if is.parts[k] != was.parts[k] {
			parts = append(parts, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(was.parts)) {
		if is.parts[k] == "" && is.open {
			out = append(out, k)
		}
	}
	if len(parts) > 0 {
		say("New or changed in the manifest, and not read for this list: %s.", cutList(parts))
	}
	if len(out) > 0 {
		say("Taken out of the manifest, and not read for this list: %s.", cutList(out))
	}
	var unread, gone []string
	for _, f := range slices.Sorted(maps.Keys(changed)) {
		part := is.names(f) || was.names(f)
		known := is.read[f] || f == is.reqs || elsewhere[strings.ToLower(path.Ext(f))] || strings.HasSuffix(f, ".mimic.json")
		switch {
		case part && changed[f] == api.Deleted:
			gone = append(gone, f)
		case part, DiffKind("units/u/"+f) == "config" && changed[f] != api.Deleted && !known:
			unread = append(unread, f)
		}
	}
	if len(unread) > 0 {
		say("New or changed files that aren't read for this list: %s.", cutList(unread))
	}
	if len(gone) > 0 {
		say("Deleted files that weren't read for this list: %s.", cutList(gone))
	}
	if len(rows)+len(s.Unread)+len(is.notes) == 0 {
		return standsUnit{}
	}
	if len(rows) > 0 && slices.ContainsFunc(is.rows, func(d declared) bool { return d.kind == "rule" }) {
		say("The unit has alarm rules. A rule makes an alarm of each tag that fits it, and those alarms aren't listed.")
	}
	listed := func(kinds string) bool {
		return slices.ContainsFunc(rows, func(v api.StandsValue) bool { return v.Is != api.Deleted && words(kinds)[v.Kind] })
	}
	if is.tuning != "" && listed("alarm rule defaults") {
		say("The unit has an alarm tuning file, %s. It can replace each delay that is listed here, and isn't read for this list.", inQuotes(is.tuning))
	}
	if i := slices.IndexFunc(is.rows, func(d declared) bool { return d.kind == "defaults" }); i >= 0 && listed("alarm rule") {
		var l []string
		v := is.rows[i].view(declared{})
		for _, x := range v.Sets[:min(len(v.Sets), maxStandsSets)] {
			l = append(l, shownName(x.Key)+" "+shownValue(x.Now, maxStandsName))
		}
		say("The unit has alarm defaults: %s. An alarm or rule that doesn't say one of these for itself gets it, also where the list doesn't show it.", strings.Join(l, ", "))
	}
	// The sentences above are Cuttle's own few. One for each bad name comes after them, and not without end.
	if n := max(0, maxStandsNotes-len(s.Unread)); len(is.notes) > n {
		is.notes, is.more = is.notes[:n], is.more+len(is.notes)-n
	}
	s.Unread = append(s.Unread, is.notes...)
	if is.more > 0 {
		say("And %d more that couldn't be read.", is.more)
	}
	slices.SortStableFunc(rows, func(a, b api.StandsValue) int {
		return slices.Index(standsKinds, a.Kind) - slices.Index(standsKinds, b.Kind)
	})
	h := sha256.New()
	json.NewEncoder(h).Encode([]any{s, rows}) //nolint:errcheck // strings and numbers, into a hash
	if n := len(rows) - maxStandsRows; n > 0 {
		rows, s.More = rows[:maxStandsRows], n
	}
	for i := range rows {
		v := &rows[i]
		v.Name, v.File, v.Unit = shownName(v.Name), shownName(v.File), shownValue(v.Unit, maxStandsName)
		if v.Desc != "" {
			v.Desc = inQuotesTo(v.Desc, maxStandsText)
		}
		if n := len(v.Sets) - maxStandsSets; n > 0 {
			v.Sets, v.More = v.Sets[:maxStandsSets], n
		}
		for j := range v.Sets {
			x := &v.Sets[j]
			x.Key, x.Now, x.Was = shownName(x.Key), shownValue(x.Now, maxStandsText), shownValue(x.Was, maxStandsText)
		}
	}
	s.Values = rows
	return standsUnit{on: s, sum: hex.EncodeToString(h.Sum(nil))}
}

// cutList is names for a sentence of the card.
func cutList(names []string) string {
	const most = 12
	out := []string{}
	for _, n := range names[:min(len(names), most)] {
		out = append(out, inQuotes(n))
	}
	if n := len(names) - most; n > 0 {
		out = append(out, fmt.Sprintf("and %d more", n))
	}
	return strings.Join(out, ", ")
}

// Whatever comes out of the change has quotes on the card, but for a plain word or number: else it could read
// as one more value, or as Cuttle's own words.

// inQuotes is a name for a sentence.
func inQuotes(s string) string { return inQuotesTo(s, maxStandsName) }

func inQuotesTo(s string, most int) string {
	s, cut := cutText(s, most)
	return strconv.Quote(s) + cut
}

// shownName is a name or a key for the list.
func shownName(s string) string {
	if t, cut := cutText(s, maxStandsName); !odd(t) {
		return t + cut
	}
	return inQuotes(s)
}

// shownValue is what nodeText gave, which has its quotes. A cut leaves none of them open.
func shownValue(s string, most int) string {
	s, _, _ = strings.Cut(s, "\x00")
	s, cut := cutText(s, most)
	open := false
	for i := 0; i < len(s); i++ {
		switch {
		case open && s[i] == '\\':
			i++
		case s[i] == '"':
			open = !open
		}
	}
	if open {
		s = strings.TrimRight(s, "\\") + `"`
	}
	return s + cut
}

// cutText is s without a key-shaped string, up to most characters, and what to put behind it.
func cutText(s string, most int) (text, cut string) {
	const window = 16 << 10 // far more than is shown: no key in what is shown ends behind it
	whole := len(s)
	s, _ = redactKeys(strings.ToValidUTF8(s[:min(whole, window)], "\uFFFD"), false)
	if r := []rune(s); len(r) > most {
		return string(r[:most]), "… (cut)"
	}
	if whole > window {
		return s, "… (cut)"
	}
	return s, ""
}

// odd says whether s needs quotes: it has something else than letters, digits and the signs of names, units
// and paths. The four letters look like a space.
func odd(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !strings.ContainsRune("_-./%°+:#@$*^()&", r) || strings.ContainsRune("\u115F\u1160\u3164\uFFA0", r)
	})
}

// compareRows gives the rows of is that aren't in was as they are, and with gone those that are only in was.
// A name that is there twice is naut's to refuse: each counts here.
func compareRows(was, is []declared, gone bool) []api.StandsValue {
	same, left := map[string]int{}, map[string][]declared{}
	for _, d := range is {
		same[d.all()]++
	}
	for _, d := range was {
		if a := d.all(); same[a] > 0 {
			same[a]--
			continue
		}
		left[d.key] = append(left[d.key], d)
	}
	// What is left in same has no equal before.
	var out []api.StandsValue
	for i := len(is) - 1; i >= 0; i-- { // from the end: of two that are the same, the first was there
		d := is[i]
		a := d.all()
		if same[a] == 0 {
			continue
		}
		same[a]--
		old := declared{}
		if l := left[d.key]; len(l) > 0 {
			old, left[d.key] = l[len(l)-1], l[:len(l)-1]
		}
		if v := d.view(old); len(v.Sets) > 0 || v.Is == api.Added {
			out = append(out, v)
		}
	}
	slices.Reverse(out)
	for _, d := range was {
		if l := left[d.key]; gone && len(l) > 0 {
			left[d.key] = l[1:]
			out = append(out, declared{}.view(l[0]))
		}
	}
	return out
}

// all is one text for what d is and sets.
func (d declared) all() string {
	var b strings.Builder
	b.WriteString(d.key)
	for _, k := range slices.Sorted(maps.Keys(d.sets)) {
		b.WriteString("\x01" + k + "\x02" + d.sets[k])
	}
	return b.String()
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

// rowsRead is a list of tags, alarms or rules: the first ones, and one more when there are more than are read. A file
// can have very many, and each becomes a map.
type rowsRead []map[string]yaml.Node

func (l *rowsRead) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode && len(n.Content) > maxStandsRead+1 {
		c := *n
		c.Content = c.Content[:maxStandsRead+1]
		n = &c
	}
	return n.Decode((*[]map[string]yaml.Node)(l))
}

// readValues reads the unit whose files get gives, by their names in its folder, up to a size.
func readValues(get func(name string, most int64) ([]byte, error)) unitValues {
	u := unitValues{parts: map[string]string{}, files: map[string]bool{}, read: map[string]bool{}}
	room, left := yamlfile.NewAllowance(), int64(maxStandsBytes)
	x := &texts{left: maxStandsTexts, digests: map[*yaml.Node]string{}}
	load := func(name string, into any) bool {
		u.read[name] = true
		data, err := get(name, left)
		left -= int64(len(data))
		if name == manifestName {
			if errors.Is(err, fs.ErrNotExist) {
				return false
			}
			u.there = true
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, ErrNotFile) && !errors.Is(err, errHoldsKey) {
			u.failed = err
			u.note("Not read: %s couldn't be read.", inQuotes(name))
			return false
		}
		if err == nil {
			err = room.Unmarshal(data, into)
		}
		if err != nil {
			u.note("Not read: %s %s.", inQuotes(name), whyUnread(err))
			return false
		}
		if moreDocuments(data) {
			u.note("Only the first YAML document of %s is read.", inQuotes(name))
		}
		return true
	}
	full := false
	bad := func(what, file string) {
		u.note("Not read: %s in %s isn't written as naut has it.", what, inQuotes(file))
	}
	add := func(d declared) bool {
		if len(u.rows) == maxStandsRead {
			if !full {
				u.note("Not read: the tags and alarms after the first %d.", maxStandsRead)
			}
			full = true
			return false
		}
		u.rows = append(u.rows, d)
		return true
	}
	var m map[string]yaml.Node
	if !load(manifestName, &m) {
		return u
	}
	u.open = true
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
			case f == "" || !fs.ValidPath(name) || len(name) > 1024 || strings.ContainsFunc(name, unicode.IsControl):
				u.note("Not read: %s, under %s, is no file of the unit.", inQuotes(f), key)
			case u.read[name]:
			case full:
				return
			case len(u.read) > maxStandsFiles:
				u.note("Not read: all that %s names after the first %d files.", key, maxStandsFiles)
				return
			default:
				read(name)
			}
		}
	}
	tags := func(file string, list rowsRead) {
		for _, t := range list {
			d := x.row(t, file)
			d.kind, d.name = d.sets["role"], x.name(t["name"])
			if !roles[d.kind] {
				d.kind = "tag"
			}
			d.key = "tag " + strings.ToLower(d.name)
			d.desc = plain(t["desc"])
			if !add(d) {
				return
			}
		}
	}
	alarm := func(kind, file string, t map[string]yaml.Node) bool {
		d := x.row(t, file)
		d.kind, d.name, d.desc = kind, x.name(t["id"]), plain(t["name"])
		if d.name == "" {
			d.name = x.name(t["tag"]) // as naut has it; a rule has no name then
		}
		d.key = kind + " " + d.name
		if d.name == "" {
			d.key += d.sets["match"]
		}
		return add(d)
	}
	unread := func(name string, n yaml.Node) {
		u.parts[name] = x.digest(&n)
		textsOf(&n, u.files)
	}
	alarms := func(part map[string]yaml.Node) {
		for k, n := range part {
			if !settledAlarms[k] {
				unread("alarms."+k, n)
			}
		}
		if n := part["tuning"]; plain(n) != "" {
			u.tuning = plain(n)
		}
		if n, ok := part["defaults"]; ok {
			var t map[string]yaml.Node
			if n.Decode(&t) != nil {
				bad("alarms.defaults", manifestName)
			} else if len(t) > 0 {
				d := x.row(t, manifestName)
				d.kind, d.key = "defaults", "defaults"
				add(d)
			}
		}
		for _, kind := range []string{"alarm", "rule"} {
			key := map[string]string{"alarm": "defs", "rule": "rules"}[kind]
			n, ok := part[key]
			if !ok {
				continue
			}
			var list rowsRead
			if n.Decode(&list) != nil {
				bad("alarms."+key, manifestName)
				continue
			}
			for _, t := range list {
				if !alarm(kind, manifestName, t) {
					return
				}
			}
		}
	}
	named("tag-files", func(name string) {
		var list rowsRead
		if load(name, &list) {
			tags(name, list)
		}
	})
	if n, ok := m["tags"]; ok {
		var list rowsRead
		if n.Decode(&list) != nil {
			bad("tags", manifestName)
		}
		tags(manifestName, list)
	}
	named("alarm-files", func(name string) {
		var list rowsRead
		if !load(name, &list) {
			return
		}
		for _, t := range list {
			kind := "alarm"
			if _, rule := t["match"]; rule {
				kind = "rule"
			}
			if !alarm(kind, name, t) {
				return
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
			unread(k, n)
		} else if k == "driver" || k == "drivers" { // a driver can have a file of its own
			textsOf(&n, u.files)
		}
	}
	if n, ok := m["plant"]; ok {
		u.assets = path.Join(path.Dir(path.Clean(plain(n))), "asset-types")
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

// textsOf puts every text in n into into, as the name of a file.
func textsOf(n *yaml.Node, into map[string]bool) {
	seen := map[*yaml.Node]bool{}
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.AliasNode {
			n = n.Alias
		}
		if seen[n] {
			return
		}
		seen[n] = true
		if n.Kind == yaml.ScalarNode && n.Value != "" && len(n.Value) <= 1024 {
			into[path.Clean(n.Value)] = true
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(n)
}

// texts makes texts of the values of one version of a unit. An alias can repeat a value very many times, so
// they are bounded, one by one and together. One past that has a digest behind its text, to compare it by.
type texts struct {
	left    int
	digests map[*yaml.Node]string // so that what aliases repeat is read once
}

// row is a tag or an alarm with every key that says more than what it is called.
func (x *texts) row(t map[string]yaml.Node, file string) declared {
	d := declared{file: file, sets: map[string]string{}}
	for _, k := range slices.Sorted(maps.Keys(t)) {
		if n := t[k]; !told[k] {
			d.sets[k] = x.of(&n)
		}
	}
	return d
}

func (x *texts) of(n *yaml.Node) string {
	most := min(x.left, maxStandsValue)
	left := most
	s := nodeText(n, &left)
	x.left -= most - max(left, 0)
	if left < 0 {
		return tooLong + "\x00" + x.digest(n)
	}
	return s
}

// name is a name as it is, but for one that is far too long to be one.
func (x *texts) name(n yaml.Node) string {
	s := plain(n)
	if len(s) > 1024 {
		return s[:1024] + "\x00" + x.digest(&n)
	}
	return s
}

// digest is the same for two values that nodeText has the same text for.
func (x *texts) digest(n *yaml.Node) string {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if d, ok := x.digests[n]; ok {
		return d
	}
	var l []string
	switch n.Kind {
	case yaml.SequenceNode:
		for _, c := range n.Content {
			l = append(l, x.digest(c))
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			l = append(l, x.digest(n.Content[i])+x.digest(n.Content[i+1]))
		}
		slices.Sort(l)
	default:
		l = []string{scalarText(n)}
	}
	h := sha256.New()
	fmt.Fprint(h, n.Kind, len(l))
	for _, s := range l {
		io.WriteString(h, s) //nolint:errcheck // a hash takes all
	}
	d := hex.EncodeToString(h.Sum(nil))
	x.digests[n] = d
	return d
}

func plain(n yaml.Node) string {
	if n.Kind == yaml.AliasNode {
		n = *n.Alias
	}
	return n.Value
}

// nodeText is n in one line, as YAML has it: a text that would read as a number, or as more than one word, has
// quotes. It takes its length from left. Below zero the text isn't whole.
func nodeText(n *yaml.Node, left *int) string {
	if *left < 0 {
		return ""
	}
	switch n.Kind {
	case yaml.AliasNode:
		return nodeText(n.Alias, left)
	case yaml.SequenceNode:
		var l []string
		for i := 0; i < len(n.Content) && *left >= 0; i++ {
			*left -= 2
			l = append(l, nodeText(n.Content[i], left))
		}
		return "[" + strings.Join(l, ", ") + "]"
	case yaml.MappingNode:
		var l []string
		for i := 0; i+1 < len(n.Content) && *left >= 0; i += 2 {
			*left -= 4
			l = append(l, nodeText(n.Content[i], left)+": "+nodeText(n.Content[i+1], left))
		}
		slices.Sort(l) // their order says nothing
		return "{" + strings.Join(l, ", ") + "}"
	}
	if len(n.Value) > *left {
		*left = -1
		return ""
	}
	s := scalarText(n)
	*left -= len(s)
	return s
}

func scalarText(n *yaml.Node) string {
	tag := n.ShortTag()
	if tag == "!!null" {
		return "null"
	}
	if tag != "!!str" {
		if n.Style&yaml.TaggedStyle != 0 {
			if odd(strings.TrimLeft(tag, "!")) {
				tag = strconv.Quote(tag)
			}
			return tag + " " + wordOr(n.Value)
		}
		if (tag == "!!int" || tag == "!!float") && !decimal.MatchString(n.Value) { // 0x10, 010, 1_000: the number that naut takes
			var v any
			if n.Decode(&v) == nil {
				return fmt.Sprint(v)
			}
		}
		return n.Value
	}
	if as := (&yaml.Node{Kind: yaml.ScalarNode, Value: n.Value}); as.ShortTag() != "!!str" || n.Value == "" {
		return strconv.Quote(n.Value)
	}
	return wordOr(n.Value)
}

// wordOr is s, with quotes when it isn't a plain word.
func wordOr(s string) string {
	if odd(s) {
		return strconv.Quote(s)
	}
	return s
}
