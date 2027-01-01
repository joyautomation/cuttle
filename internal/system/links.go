package system

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/links"
)

// The rules for tag links (internal/links). They go by names; that a tag has the type that its
// reader says is the gate's to find out, which asks naut (internal/gate/links.go).

const (
	// IDLinks is a links.yaml that can't work: it doesn't parse, or reads what isn't there.
	IDLinks = "cuttle/links"
	// IDLinksLater is a change to both ends of a link at once. The units of a request restart one
	// after another, and one of them can be rolled back, so each end has to fit the other as it
	// was before the request too.
	IDLinksLater = "cuttle/links-later"
	// IDLinksOnline is a warning: nothing in the reader looks whether the owner answers.
	IDLinksOnline = "cuttle/links-online"
	// IDLinksRead is a note for the person who approves: what the change makes a unit read.
	IDLinksRead = "cuttle/links-read"
	// IDLinksCut is a warning in place of IDLinks and IDLinksLater: a revert breaks a
	// link, which must not hold it up, and which the person who approves it accepts
	// (store.Request.CutLinks).
	IDLinksCut = "cuttle/links-cut"
	// IDLinksBroken is a warning in place of all of these: the link was broken in the same way
	// before the change, which doesn't have to mend it.
	IDLinksBroken = "cuttle/links-broken"
)

// LinksBefore is what the units of a repo read of each other, and the tags that they have.
type LinksBefore struct {
	Files map[string]links.File `json:"files"` // by reader
	Tags  map[string][]string   `json:"tags"`  // by unit
	// Blind are, by reader, the owners of which nothing looks whether they answer.
	Blind map[string][]string `json:"blind,omitempty"`
	// Broken is what is wrong with the links already, each as CutText.
	Broken []string `json:"broken,omitempty"`
	// Unparsed has, by unit, a hash of each links.yaml that can't be read, with the files made from it.
	// Nothing says what such a unit reads, so its fault is the one before only when all of them are as
	// they were.
	Unparsed map[string]string `json:"unparsed,omitempty"`
	// Unknown are the units of which not all could be read. No rule goes by those.
	Unknown []string `json:"unknown,omitempty"`
}

// LinksOf is LinksBefore of the repo at dir.
func LinksOf(dir string) (*LinksBefore, error) {
	c, err := open(dir)
	if err != nil {
		return nil, err
	}
	defer c.root.Close()
	c.revert = true // what is broken comes as CutText
	out := &LinksBefore{Files: map[string]links.File{}, Tags: map[string][]string{}}
	names, units, on := c.unitDirs(), map[string]*unitInfo{}, map[string]string{}
	if data, err := c.read("system.yaml"); err == nil {
		if sys, err := Parse(data); err == nil {
			for _, a := range sys.Assign {
				on[a.Unit] = a.On
			}
		}
	}
	for _, u := range names {
		if !nameRe.MatchString(u) {
			continue
		}
		if _, err := c.root.Lstat("units/" + u + "/nautilus.yaml"); errors.Is(err, fs.ErrNotExist) {
			continue // it is no unit yet
		}
		info := c.loadUnit(u)
		units[u] = info
		if !info.ok || info.tagsUnread || info.badLinks {
			out.Unknown = append(out.Unknown, u)
		}
		if info.badLinks {
			if out.Unparsed == nil {
				out.Unparsed = map[string]string{}
			}
			out.Unparsed[u] = c.linksSum("units/" + u)
		}
		if info.links != nil {
			out.Files[u] = *info.links
			for _, r := range info.links.Reads {
				if !c.looksAt("units/"+u, r) {
					if out.Blind == nil {
						out.Blind = map[string][]string{}
					}
					out.Blind[u] = append(out.Blind[u], r.From)
				}
			}
		}
		out.Tags[u] = sortedKeys(info.tags)
	}
	c.checkLinks(names, units, on, nil, nil)
	for _, f := range c.findings {
		if f.ID == IDLinksCut {
			out.Broken = append(out.Broken, f.Message)
		}
	}
	return out, nil
}

// CutText is what a finding of IDLinksCut or IDLinksBroken says: the unit that it is at, and msg.
func CutText(unit, msg string) string { return clipText("units/"+unit+": "+msg, maxFinding) }

// addLink is add for the rules about links.
func (c *checker) addLink(unit, file, id, format string, a ...any) {
	c.addMisfit("", "", unit, file, id, format, a...)
}

// addMisfit is addLink for an owner that lacks what reader reads of it.
func (c *checker) addMisfit(reader, owner, unit, file, id, format string, a ...any) {
	f := Finding{Unit: unit, File: file, ID: id, Message: CutText(unit, fmt.Sprintf(format, a...)), Reader: reader, Owner: owner}
	switch {
	case slices.Contains(c.broken, f.Message):
		f.Warning, f.ID = true, IDLinksBroken
	case c.revert:
		f.Warning, f.ID = true, IDLinksCut
	default:
		f.Message = clipText(fmt.Sprintf(format, a...), maxFinding)
	}
	c.put(f)
}

// loadLinks reads a unit's links.yaml, if it has one.
func (c *checker) loadLinks(u, dir string, info *unitInfo) {
	p := dir + "/" + links.Name
	if _, err := c.root.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return
	}
	b, err := c.read(p)
	if err == nil {
		info.links, err = links.Parse(b)
	}
	if err != nil {
		info.links, info.badLinks = nil, true
		if was := c.unparsed[u]; was != "" && was != c.linksSum(dir) {
			defer func(b []string) { c.broken = b }(c.broken)
			c.broken = nil // the same words, about other files
		}
		c.addLink(u, p, IDLinks, "%s: %v", links.Name, err)
	}
}

// linksSum is a hash of the links.yaml in dir and the files made from it, of each what is there.
func (c *checker) linksSum(dir string) string {
	h := sha256.New()
	for _, n := range append([]string{links.Name}, links.Made...) {
		b, err := c.read(dir + "/" + n)
		if err != nil {
			fmt.Fprintf(h, "%s: %v\n", n, err)
			continue
		}
		fmt.Fprintf(h, "%s: %d\n%s\n", n, len(b), b)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// checkLinks holds each links.yaml against the units that it reads, and the change against what
// was read before it. on is where system.yaml has each unit run. was is what the rules go by, and
// before what the notes on the card do: a revert has only the second.
func (c *checker) checkLinks(names []string, units map[string]*unitInfo, on map[string]string, was, before *LinksBefore) {
	for _, u := range names {
		if info := units[u]; info != nil && info.links != nil {
			c.linksOf(u, info, units, on, was, before)
		}
	}
	if was == nil {
		return
	}
	readers := make([]string, 0, len(was.Files))
	for u := range was.Files {
		readers = append(readers, u)
	}
	slices.Sort(readers)
	for _, u := range readers {
		for _, r := range was.Files[u].Reads {
			o := units[r.From]
			if o != nil && (!o.ok || o.tagsUnread) {
				continue // that is a finding of its own
			}
			var gone []string
			for _, t := range r.Tags {
				if (o == nil || !o.tags[t.Tag]) && slices.Contains(was.Tags[r.From], t.Tag) {
					gone = append(gone, t.Tag)
				}
			}
			if len(gone) > 0 {
				c.addMisfit(u, r.From, r.From, "units/"+r.From, IDLinksLater, "%s", withNames("the unit "+u+" reads tags of "+r.From+" that this change takes away. First a request that takes them out of units/"+u+"/"+links.Name+
					", and once that one is applied, another one that takes the tags away: ", gone, false))
			}
		}
	}
}

func (c *checker) linksOf(u string, info *unitInfo, units map[string]*unitInfo, on map[string]string, was, before *LinksBefore) {
	dir := "units/" + u
	file := dir + "/" + links.Name
	for _, m := range links.Made {
		if _, err := c.root.Lstat(dir + "/" + m); errors.Is(err, fs.ErrNotExist) && (m != links.TypesFile || len(info.links.Types) > 0) {
			c.addLink(u, dir+"/"+m, IDLinks, "%s isn't there: `cuttle links` makes it from %s", m, links.Name)
		}
	}
	if !info.listsLinks {
		c.addLink(u, dir+"/nautilus.yaml", IDLinks, "nautilus.yaml has to list %s under tag-files, or the unit doesn't know the tags that it reads", links.TagsFile)
	}
	own, kept := map[string]bool{}, map[string]bool{}
	for t := range info.ownTags {
		own[strings.ToLower(t)] = true
	}
	for _, t := range info.marked {
		kept[strings.ToLower(t)] = true
	}
	for _, r := range info.links.Reads {
		c.linkedUnit(u, file, r, units, on)
		var twice, marked []string
		local := []string{r.Online()}
		for _, t := range r.Tags {
			local = append(local, r.Local(t.Tag))
		}
		for _, n := range local {
			if own[strings.ToLower(n)] {
				twice = append(twice, n)
			}
			if kept[strings.ToLower(n)] {
				marked = append(marked, n)
			}
		}
		c.linkTags("", u, file, twice, "these come over the link from "+r.From+", so nothing else in the unit may declare them. Take them out of nautilus.yaml and the other tag files, or give the link another prefix: ")
		c.linkTags("", u, file, marked, "a value that comes over a link is never kept over a restart. Take the mark away from: ")
		if o := units[r.From]; o != nil && o.ok && !o.tagsUnread && r.From != u {
			c.linkedTags(u, file, r, o, was)
		}
		if before != nil && !slices.ContainsFunc(before.Files[u].Reads, func(b links.Read) bool { return reflect.DeepEqual(b, r) }) {
			names := make([]string, len(r.Tags))
			for i, t := range r.Tags {
				names[i] = t.Tag
			}
			c.put(Finding{Warning: true, Note: true, Unit: u, File: file, ID: IDLinksRead, Message: clipText(withNames(fmt.Sprintf("with this change %s reads %s of %s over a link. Any program on the machine can publish as %s, so no logic that protects people or equipment may go by them. They are: ",
				u, count(len(r.Tags), "tag"), r.From, r.From), names, false), maxFinding)})
		}
		if !c.looksAt(dir, r) {
			c.put(Finding{Warning: true, Note: before != nil && slices.Contains(before.Blind[u], r.From), Unit: u, File: file, ID: IDLinksOnline, Message: clipText(fmt.Sprintf(
				"nothing in %s looks at %s. While it is FALSE, from the first scan on, the values of %s are old or were never there, and one that hangs shows only after about 45 s. "+
					"Say what holds then. A link's values aren't proven: logic that protects people or equipment doesn't belong on it", u, r.Online(), r.From), maxFinding)})
		}
	}
}

func count(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// linkedUnit is whether the owner can be read at all.
func (c *checker) linkedUnit(u, file string, r links.Read, units map[string]*unitInfo, on map[string]string) {
	o := units[r.From]
	switch {
	case r.From == u:
		c.addLink(u, file, IDLinks, "%s reads its own tags over a link", u)
	case o == nil:
		c.addLink(u, file, IDLinks, "it reads %s, and there is no such unit", r.From)
	case on[u] != "" && on[r.From] == "":
		c.addLink(u, file, IDLinks, "it reads %s, which system.yaml assigns to no instance, so it doesn't run", r.From)
	case on[u] != "" && on[u] != on[r.From]:
		c.addLink(u, file, IDLinks, "it reads %s, which runs on the instance %s, and %s runs on %s: a link goes only between units of one instance", r.From, on[r.From], u, on[u])
	case o.publishes && path.Base(o.pubFile) == "nautilus.yaml":
		c.addLink(u, file, IDLinks, "it reads %s, whose nautilus.yaml has a sparkplug: section of its own. Cuttle keeps that one, so %s doesn't publish where links are read. Take the section out", r.From, r.From)
	}
}

// linkedTags is whether the owner has the tags, and had them before the change.
func (c *checker) linkedTags(u, file string, r links.Read, o *unitInfo, was *LinksBefore) {
	var none, onward, fresh []string
	for _, t := range r.Tags {
		switch {
		case !o.tags[t.Tag]:
			if !was.Reads(u, r.From, t.Tag) { // else checkLinks says it, with what to do
				none = append(none, t.Tag)
			}
		case !o.ownTags[t.Tag]:
			onward = append(onward, t.Tag)
		case was != nil && !slices.Contains(was.Unknown, r.From) && !slices.Contains(was.Tags[r.From], t.Tag) && !was.asks(u, r.From, t.Tag):
			fresh = append(fresh, t.Tag)
		}
	}
	c.linkTags(r.From, u, file, none, "neither nautilus.yaml nor a tag file of "+r.From+" declares these tags: ")
	c.linkTags("", u, file, onward, r.From+" itself reads these over a link. Read them from the unit that has them: ")
	if len(fresh) > 0 {
		c.addLink(u, file, IDLinksLater, "%s", withNames("these tags of "+r.From+" are new with this change. First a request that adds them to "+r.From+", and once that one is applied, another one that reads them: ", fresh, false))
	}
}

// linkTags is addLink of msg with the tags: one finding for each that is a warning, so that one
// tag less, or more, doesn't make the others new, and one for the rest. owner is the one that lacks them, if
// that is what is wrong.
func (c *checker) linkTags(owner, u, file string, tags []string, msg string) {
	reader := ""
	if owner != "" {
		reader = u
	}
	var rest []string
	for _, t := range tags {
		if one := withNames(msg, []string{t}, false); c.revert || slices.Contains(c.broken, CutText(u, one)) {
			c.addMisfit(reader, owner, u, file, IDLinksCut, "%s", one)
		} else {
			rest = append(rest, t)
		}
	}
	if len(rest) > 0 {
		c.addMisfit(reader, owner, u, file, IDLinks, "%s", withNames(msg, rest, false))
	}
}

// Reads is whether reader read owner's tag before the change, and owner had it.
func (b *LinksBefore) Reads(reader, owner, tag string) bool {
	return b != nil && slices.Contains(b.Tags[owner], tag) && b.asks(reader, owner, tag)
}

// asks is whether reader's links.yaml named owner's tag, there or not: an owner that gets back what
// a revert took from it mends the link.
func (b *LinksBefore) asks(reader, owner, tag string) bool {
	return slices.ContainsFunc(b.Files[reader].Reads, func(r links.Read) bool {
		return r.From == owner && slices.ContainsFunc(r.Tags, func(t links.Tag) bool { return t.Tag == tag })
	})
}

var identRe = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)

// looksAt says whether the unit in dir looks at r's __Online: a program does when any program
// uses a tag of the link, else a screen or an alarm is enough. True when that can't be told.
func (c *checker) looksAt(dir string, r links.Read) bool {
	online, tags := strings.ToLower(r.Online()), map[string]bool{}
	for _, t := range r.Tags {
		tags[strings.ToLower(r.Local(t.Tag))] = true
	}
	var uses, inProgram, elsewhere, unsure bool
	size := 0
	fs.WalkDir(c.root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case d.IsDir():
			if p != dir && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
				return fs.SkipDir
			}
			return nil
		}
		rel := strings.TrimPrefix(p, dir+"/")
		ext := strings.ToLower(path.Ext(rel))
		if rel == links.Name || rel == "field.yaml" || slices.Contains(links.Made, rel) || strings.HasSuffix(rel, "_test.yaml") {
			return nil
		}
		program := slices.Contains([]string{".st", ".ld", ".fbd", ".sfc"}, ext)
		if !program && !slices.Contains([]string{".json", ".yaml", ".yml", ".svelte", ".html", ".js", ".ts"}, ext) {
			return nil
		}
		b, err := c.read(p)
		if size += len(b); err != nil || size > maxSource {
			unsure = true
			return nil
		}
		words := identRe.FindAllString(string(b), -1)
		if ext == ".st" {
			words = bodyWords(string(b))
		}
		for _, w := range words {
			w = strings.ToLower(w)
			switch {
			case w == online && program:
				inProgram = true
			case w == online:
				elsewhere = true
			case program && tags[w]:
				uses = true
			}
		}
		return nil
	})
	return inProgram || !uses && elsewhere || unsure
}

// bodyWords are the words of an ST source that aren't in a declaration, a comment or a string.
func bodyWords(src string) (out []string) {
	l, declares := &words{s: src}, false
	for w := l.next(); w != ""; w = l.next() {
		switch up := strings.ToUpper(w); {
		case up == "END_VAR":
			declares = false
		case up == "VAR" || strings.HasPrefix(up, "VAR_") && slices.Contains([]string{"VAR_EXTERNAL", "VAR_GLOBAL", "VAR_INPUT", "VAR_OUTPUT", "VAR_IN_OUT", "VAR_TEMP"}, up):
			declares = true
		case !declares && isWord(w[0]):
			out = append(out, w)
		}
	}
	return out
}
