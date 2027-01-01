package links

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// CutOff is the broker of a unit whose links are cut off: nothing can listen on port 0. So its
// linked tags are there, as not connected, and __Online is FALSE. Without a driver that has them
// naut faults the program that reads them.
const CutOff = "tcp://127.0.0.1:0"

const (
	// heartbeat is how often an owner says a value that doesn't change. After staleAfter without a
	// word the reader's values are marked as stale; __Online stays TRUE until the connection ends.
	heartbeat  = "5s"
	staleAfter = "15s"
	// keepalive is how often a reader asks the broker for an answer: so one that hangs turns
	// __Online FALSE within about 15 s. An owner that hangs does only when the broker gives it up,
	// after up to 45 s: naut has no setting for the owner's.
	keepalive = "5s"
)

// ParseBroker checks the address of --link-broker: the loopback, no name and no password, since
// nothing on the link is protected.
func ParseBroker(s string) (string, error) {
	const want = "want tcp://127.0.0.1:<port>, a broker on this machine"
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "tcp" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("%q: %s", s, want)
	}
	ip := net.ParseIP(u.Hostname())
	if port, err := strconv.Atoi(u.Port()); ip == nil || !ip.IsLoopback() || err != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("%q: %s", s, want)
	}
	return "tcp://" + u.Host, nil
}

// Manifest is the manifest that a unit runs, made from its nautilus.yaml. reads: it has a
// links.yaml. broker is this box's, "" for none or for links that are cut off. The same input
// always gives the same bytes, and a unit that neither reads nor publishes gets its own back.
func Manifest(own []byte, unit string, reads bool, broker string) ([]byte, error) {
	return manifest(own, unit, reads, broker, broker)
}

// manifest is Manifest with another broker to read from: "" cuts all that it reads off, and it publishes.
func manifest(own []byte, unit string, reads bool, broker, from string) ([]byte, error) {
	if !reads && broker == "" {
		return own, nil
	}
	doc, err := mapping(own)
	if err != nil {
		return nil, err
	}
	m := doc.Content[0]
	// A unit that publishes by itself keeps that: naut has one sparkplug section. No unit can
	// read it over a link, which the check says.
	if own := value(m, "sparkplug"); broker != "" && (own == nil || own.ShortTag() == "!!null") {
		drop(m, "sparkplug")
		set(m, "sparkplug", struct {
			Broker   string `yaml:"broker"`
			Group    string `yaml:"group-id"`
			Edge     string `yaml:"edge-node"`
			Defaults struct {
				Max string `yaml:"max-interval"`
			} `yaml:"default-class"`
		}{broker, Group, unit, struct {
			Max string `yaml:"max-interval"`
		}{heartbeat}})
	}
	if reads {
		if from == "" {
			from = CutOff
		}
		drivers, err := others(m)
		if err != nil {
			return nil, err
		}
		no := false
		var link yaml.Node
		if err := link.Encode(struct {
			Type     string `yaml:"type"`
			Name     string `yaml:"name"`
			Broker   string `yaml:"broker"`
			Group    string `yaml:"group-id"`
			Host     string `yaml:"host-id"`
			Primary  *bool  `yaml:"primary"` // it commands nothing
			Manifest string `yaml:"manifest"`
			Stale    string `yaml:"stale-after"`
			Alive    string `yaml:"keepalive"`
			Unknown  string `yaml:"on-unknown"` // an owner publishes all its tags, and few are read
		}{"sparkplug-host", "links", from, Group, "cuttle-" + unit, &no, ManifestFile, staleAfter, keepalive, "ignore"}); err != nil {
			return nil, err
		}
		drop(m, "driver")
		drop(m, "drivers")
		set(m, "drivers", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: append(drivers, &link)})
	}
	return encode(doc)
}

// others are the drivers of m but the memory one, which can't run beside another: naut keeps an
// output that no driver takes, so the simulated unit works without it.
func others(m *yaml.Node) ([]*yaml.Node, error) {
	var all []*yaml.Node
	if d := value(m, "driver"); d != nil && d.ShortTag() != "!!null" {
		all = append(all, d)
	}
	if ds := value(m, "drivers"); ds != nil && ds.ShortTag() != "!!null" {
		if ds.Kind != yaml.SequenceNode {
			return nil, errors.New("nautilus.yaml: drivers is not a list")
		}
		all = append(all, ds.Content...)
	}
	var out []*yaml.Node
	for _, d := range all {
		if d.Kind != yaml.MappingNode {
			return nil, errors.New("nautilus.yaml: a driver entry is not a mapping")
		}
		if t := value(d, "type"); t != nil && t.Value != "" && !strings.EqualFold(t.Value, "memory") {
			out = append(out, d)
		}
	}
	return out, nil
}

func value(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func drop(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}

// set appends key, which m doesn't have.
func set(m *yaml.Node, key string, v any) {
	n, ok := v.(*yaml.Node)
	if !ok {
		n = &yaml.Node{}
		if err := n.Encode(v); err != nil {
			panic(err) // a struct of strings
		}
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, n)
}

// Prepare makes the manifest that unit runs, in udir: its folder in a copy of the tree that is this
// run's own, and that was checked already if anything checks it. The file keeps its name, so that
// naut's command line stays the one that a controller left by an earlier Cuttle is known by.
func Prepare(udir, unit, broker string) error {
	s, err := Take(udir, unit)
	if err != nil {
		return err
	}
	return s.Put(broker, nil)
}

// Source is a unit's folder as its version has it, from which each start makes what it runs.
type Source struct {
	udir, unit string
	reads      bool
	own, bound []byte // nautilus.yaml and ManifestFile; nil for one that isn't there
	// Bound is what the unit's driver reads, by its ManifestFile, which is what naut loads: links.yaml may
	// say something else, after a revert that somebody took with that. Nil with BoundErr.
	Bound    *File
	BoundErr error
}

// Take reads the folder, which nothing has changed yet.
func Take(udir, unit string) (*Source, error) {
	root, err := os.OpenRoot(udir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	s := &Source{udir: udir, unit: unit}
	_, err = root.Lstat(Name)
	s.reads = err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if s.own, err = read(root, manifestName); err != nil {
		if s.reads {
			return nil, fmt.Errorf("%s: %w", manifestName, err)
		}
		s.own = nil // it can be the beginning of one that is too large
	}
	if s.reads {
		if s.bound, s.BoundErr = read(root, ManifestFile); s.BoundErr == nil {
			s.Bound, s.BoundErr = ReadBound(s.bound)
		}
		// It has to be made at each start, so one that can't be made is an error now.
		if _, err := Manifest(s.own, unit, true, ""); err != nil {
			return nil, fmt.Errorf("the manifest for its links: %w", err)
		}
	}
	return s, nil
}

// Reads is whether the unit has a links.yaml.
func (s *Source) Reads() bool { return s.reads }

// Put writes what the unit runs with this broker, "" for none. cut are the owners whose link is cut: their
// tags are there, as not connected, and __Online is FALSE. All are when BoundErr is set.
func (s *Source) Put(broker string, cut []string) error {
	root, err := os.OpenRoot(s.udir)
	if err != nil {
		return err
	}
	defer root.Close()
	put := func(name string, b []byte) error {
		if is, err := read(root, name); err == nil && bytes.Equal(is, b) {
			return nil // a file that needs no change isn't touched
		}
		return replace(root, name, b)
	}
	if !s.reads && broker == "" {
		if s.own == nil {
			return nil
		}
		return put(manifestName, s.own) // a start before this one may have had a broker
	}
	if s.own == nil {
		return fmt.Errorf("%s can't be read", manifestName)
	}
	from := broker
	if s.BoundErr != nil {
		from = ""
	}
	made, err := manifest(s.own, s.unit, s.reads, broker, from)
	if err != nil {
		return fmt.Errorf("the manifest for its links: %w", err)
	}
	if s.reads && s.BoundErr == nil {
		b, err := cutNodes(s.bound, cut)
		if err != nil {
			return err
		}
		if err := put(ManifestFile, b); err != nil { // first: with the old nautilus.yaml nothing reads it
			return err
		}
	}
	return put(manifestName, made)
}

// Bare takes the server: section out of the manifest in udir, a copy.
func Bare(udir string) error {
	root, err := os.OpenRoot(udir)
	if err != nil {
		return err
	}
	defer root.Close()
	own, err := read(root, manifestName)
	if err != nil {
		return fmt.Errorf("%s: %w", manifestName, err)
	}
	doc, err := mapping(own)
	if err != nil {
		return err
	}
	drop(doc.Content[0], "server")
	b, err := encode(doc)
	if err != nil {
		return err
	}
	return replace(root, manifestName, b)
}

// replace writes b beside name and puts it in its place, so that a full disk leaves name as it was.
func replace(root *os.Root, name string, b []byte) error {
	tmp := name + ".cuttle-new"
	err := root.Remove(tmp) // and nothing is written through a link of that name
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		if err = writeNew(root, tmp, b); err == nil {
			err = root.Rename(tmp, name)
		}
	}
	if err != nil {
		root.Remove(tmp)
	}
	return err
}

// mapping is the document in a manifest, which holds one mapping.
func mapping(own []byte) (*yaml.Node, error) {
	if err := yamlfile.Check(own); err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := yamlfile.Unmarshal(own, &doc); err != nil {
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("nautilus.yaml is not a YAML mapping")
	}
	return &doc, nil
}

const manifestName = "nautilus.yaml"

// writeNew writes b to a file that it makes, and to none that is there.
func writeNew(root *os.Root, name string, b []byte) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Close())
}
