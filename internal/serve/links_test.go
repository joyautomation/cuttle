package serve

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/links"
)

func (h *NautHost) rootOf(unit string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.roots[unit]
}

// What a unit runs, by whether it has a links.yaml and the box a broker. The command line is the
// same each time: a controller that an earlier Cuttle left is known by it.
func TestTheManifestThatAUnitRuns(t *testing.T) {
	const own = "name: u # mine\nretain: {}\n"
	for _, c := range []struct {
		name, links, broker string
		has, not            []string
	}{
		{"nothing", "", "", []string{own}, []string{"sparkplug"}},
		{"a broker", "", "tcp://127.0.0.1:1", []string{"edge-node: u", "tcp://127.0.0.1:1", "retain: {}"}, []string{"sparkplug-host"}},
		{"links, no broker", "x", "", []string{"sparkplug-host", links.CutOff, "retain: {}"}, []string{"edge-node"}},
		{"links and a broker", "x", "tcp://127.0.0.1:1", []string{"sparkplug-host", "edge-node: u"}, []string{links.CutOff}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, ctx := fakeHost(t)
			h.LinkBroker = c.broker
			export := h.Export
			var given string // the export, as whoever checks it sees it
			h.Export = func(ctx context.Context, commit, dir string) error {
				if err := export(ctx, commit, dir); err != nil {
					return err
				}
				udir := filepath.Join(dir, "units", "u")
				if c.links != "" {
					os.WriteFile(filepath.Join(udir, links.Name), []byte(c.links), 0o644)
				}
				err := os.WriteFile(filepath.Join(udir, "nautilus.yaml"), []byte(own), 0o644)
				b, _ := os.ReadFile(filepath.Join(udir, "nautilus.yaml"))
				given = string(b)
				return err
			}
			if err := h.Start(ctx, "u", "c1"); err != nil {
				t.Fatal(err)
			}
			root := h.rootOf("u")
			b, err := os.ReadFile(filepath.Join(root, "nautilus.yaml"))
			if err != nil || given != own {
				t.Fatal(err, given)
			}
			if c.links == "" && c.broker == "" && string(b) != own {
				t.Errorf("another manifest: %s", b)
			}
			for _, w := range c.has {
				if !strings.Contains(string(b), w) {
					t.Errorf("no %q in\n%s", w, b)
				}
			}
			for _, w := range c.not {
				if strings.Contains(string(b), w) {
					t.Errorf("%q in\n%s", w, b)
				}
			}
			if saves(root) != savesSome {
				t.Error("the unit doesn't count as one that saves any more")
			}
		})
	}
}

// A manifest that can't be made keeps a reader from starting, and costs any other unit only its
// publishing.
func TestAManifestThatCantBeMade(t *testing.T) {
	for _, reads := range []bool{false, true} {
		h, ctx := fakeHost(t)
		h.LinkBroker = "tcp://127.0.0.1:1"
		export := h.Export
		const own = "- no mapping\n"
		h.Export = func(ctx context.Context, commit, dir string) error {
			err := export(ctx, commit, dir)
			os.WriteFile(filepath.Join(dir, "units", "u", "nautilus.yaml"), []byte(own), 0o644)
			if reads {
				os.WriteFile(filepath.Join(dir, "units", "u", links.Name), nil, 0o644)
			}
			return err
		}
		err := h.Start(ctx, "u", "c1")
		if reads != (err != nil) {
			t.Fatalf("reads %v: %v", reads, err)
		}
		if reads {
			if ents, _ := os.ReadDir(filepath.Join(h.StateDir, "exports")); len(ents) > 0 {
				t.Error("the export of a unit that didn't start is left")
			}
			continue
		}
		if b, _ := os.ReadFile(filepath.Join(h.rootOf("u"), "nautilus.yaml")); string(b) != own {
			t.Errorf("%s", b)
		}
	}
}
