package gap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every testdata/cable-* case is a golden: want.json and want.txt, refreshed with -update.
func TestCableGoldens(t *testing.T) {
	dirs, _ := filepath.Glob(filepath.Join("testdata", "cable-*"))
	if len(dirs) < 20 {
		t.Fatalf("only %d cable cases", len(dirs))
	}
	for _, d := range dirs {
		name := filepath.Base(d)
		t.Run(name, func(t *testing.T) {
			rep := runCase(t, name)
			j, err := rep.JSON()
			if err != nil {
				t.Fatal(err)
			}
			for f, g := range map[string]string{"want.txt": rep.Text(), "want.json": string(j)} {
				p := filepath.Join(d, f)
				if *update {
					os.WriteFile(p, []byte(g), 0o644)
				}
				w, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				if string(w) != g {
					t.Errorf("%s differs from golden:\n%s", f, g)
				}
			}
		})
	}
}

// cableFindings: the link-layer findings of a case by ID.
func cableFindings(t *testing.T, name string) map[string]Finding {
	t.Helper()
	out := map[string]Finding{}
	for _, f := range runCase(t, name).Findings {
		if f.Layer == "link" {
			out[f.ID] = f
		}
	}
	return out
}

type cableWant struct {
	status, fresh string
	open          bool
	obs           string // a substring of observed
}

func ports(n string) string { return "sw1_2fgigabitethernet_201_2f" + n }

// What every cable case must say, asserted directly so a wrong colour fails on its own and not
// only against a golden.
func TestCableVerdicts(t *testing.T) {
	cases := map[string]map[string]cableWant{
		"cable-basic": {
			ports("17") + "/cable/radio1":   {StatusOK, Fresh, false, "neighbour confirms it"},
			ports("3") + "/cable/hosta":     {StatusOK, Fresh, false, "seen on this port"},
			ports("5") + "/cable/dev4":      {StatusOK, Fresh, false, "seen on this port"}, // one of the three reads
			ports("20") + "/cable/quiet":    {StatusUnobserved, Fresh, true, "not seen in this read: 1 address on this port, none declared for quiet"},
			ports("24") + "/cable/trunkdev": {StatusUnobserved, Fresh, true, "8 addresses on this port, none declared for trunkdev"},
			ports("8") + "/cable/noaddr":    {StatusUnobserved, Fresh, true, "no hardware address is known for noaddr"},
			ports("2") + "/cable/downdev":   {StatusDiffers, Fresh, true, "no link on this port"},
			ports("4") + "/cable/spare":     {StatusOK, Fresh, false, "down, as the design expects"},
			ports("7") + "/cable/spare2":    {StatusDiffers, Fresh, true, "up on a port the design expects down"},
			ports("12") + "/cable/spare3":   {StatusOK, Fresh, false, "down, as the design expects"},
			ports("11") + "/port":           {StatusUnexpected, Fresh, false, "design has no link on it"},
		},
		"cable-swapped": {
			ports("3") + "/cable/deva": {StatusDiffers, Fresh, true, "seen on GigabitEthernet 1/7 instead"},
			ports("7") + "/cable/devb": {StatusDiffers, Fresh, true, "seen on GigabitEthernet 1/3 instead"},
		},
		"cable-lldp-other": {
			ports("17") + "/cable/radio2": {StatusDiffers, Fresh, true, "radio1 is here instead"},
		},
		"cable-guest": {
			ports("7") + "/cable/hosth":  {StatusOK, Fresh, false, "seen on this port"},
			ports("3") + "/cable/hosth":  {StatusUnobserved, Fresh, true, "not seen in this read"}, // a physical nic gives nothing
			ports("20") + "/cable/hosth": {StatusUnobserved, Fresh, true, "not seen in this read"}, // a stopped guest gives nothing
		},
		"cable-guest-stale-incus": {
			ports("7") + "/cable/hosth": {StatusOK, Stale, true, "seen on this port"},
		},
		"cable-switch-both": {
			ports("24") + "/cable/sw2": {StatusOK, Fresh, false, "seen on this port"},
		},
		"cable-switch-one-stale": {
			ports("24") + "/cable/sw2": {StatusOK, Fresh, false, "(stale)"},
		},
		"cable-switch-one-unread": {
			ports("24") + "/cable/sw2": {StatusOK, Fresh, false, "sw2/GigabitEthernet 1/20: partial"},
		},
		"cable-switch-contra": {
			ports("24") + "/cable/sw2": {StatusDiffers, Fresh, true, "seen on GigabitEthernet 1/5 instead"},
		},
		"cable-address-elsewhere": {
			ports("17") + "/cable/radio1": {StatusOK, Fresh, false, "also seen on GigabitEthernet 1/11"},
			ports("3") + "/cable/hosta":   {StatusUnobserved, Fresh, true, "on both GigabitEthernet 1/3, GigabitEthernet 1/7"},
		},
		"cable-two-links": {
			ports("3") + "/cable/hostt": {StatusOK, Fresh, false, "seen on this port"},
			ports("7") + "/cable/hostt": {StatusUnobserved, Fresh, true, "is on GigabitEthernet 1/3, not on this port"},
		},
		"cable-two-links-swapped": {
			ports("3") + "/cable/hostt": {StatusDiffers, Fresh, true, "seen on GigabitEthernet 1/7 instead"},
			ports("7") + "/cable/hostt": {StatusDiffers, Fresh, true, "seen on GigabitEthernet 1/3 instead"},
		},
		"cable-two-links-port-specific": {
			ports("3") + "/cable/hostt": {StatusOK, Fresh, false, "seen on this port"},
			ports("7") + "/cable/hostt": {StatusOK, Fresh, false, "seen on this port"},
		},
		"cable-switch-wrong-source": { // sw2's running-config is of another address: its own address proves nothing
			ports("24") + "/cable/sw2": {StatusUnobserved, Fresh, true, "not seen in this read"},
		},
		"cable-teamed": { // sw1 does not go red: the host is also cabled to sw2; sw2 proves its own end
			ports("3") + "/cable/host1":                 {StatusUnobserved, Fresh, true, "is on GigabitEthernet 1/24, not on this port"},
			"sw2_2fgigabitethernet_201_2f3/cable/host1": {StatusOK, Fresh, false, "seen on this port"},
		},
		"cable-shared-addr": { // two devices hold the address: LLDP naming it proves nothing
			ports("17") + "/cable/radio1": {StatusUnobserved, Fresh, true, "not seen in this read"},
		},
		"cable-shared-addr-here": { // ... and does not say radio1 or radio2 is here instead
			ports("17") + "/cable/radio3": {StatusUnobserved, Fresh, true, "not seen in this read"},
		},
		"cable-portless": {
			"noport_3asw1/cable/hostu": {StatusUnverified, None, false, "names no port"},
			"noport_3asw1/cable/hostv": {StatusUnverified, None, false, "names no port"},
			"noport_3asw1/cable/oob":   {StatusUnobserved, None, true, "names no port"},
		},
		"cable-lldp-far-elsewhere": {
			ports("11") + "/cable/hosta": {StatusUnobserved, Fresh, true, "LLDP names hostA, but by an address that belongs to another of its ports"},
		},
		"cable-quiet": {
			ports("20") + "/cable/quiet": {StatusUnobserved, Fresh, true, "not seen in this read: nothing on this port"},
		},
		"cable-guest-wrong-source": {
			ports("7") + "/cable/hosth": {StatusUnobserved, Fresh, true, "no hardware address is known"},
		},
		"cable-ring": {
			ports("3") + "/cable/ringdev": {StatusUnobserved, Fresh, true, "not on this port"},
			ports("7") + "/cable/ringdev": {StatusOK, Fresh, false, "seen on this port"},
		},
		"cable-unverified": {
			ports("17") + "/cable/radio1": {StatusUnverified, Fresh, false, "neighbour confirms it"},
			"id_3au1/cable/hostu":         {StatusUnverified, None, false, "names no port"},
		},
		"cable-no-capture":   {ports("3") + "/cable/hosta": {StatusUnobserved, None, true, "no capture"}},
		"cable-partial":      {ports("3") + "/cable/hosta": {StatusUnreachable, Fresh, true, "partial"}},
		"cable-stale":        {ports("3") + "/cable/hosta": {StatusOK, Stale, true, "seen on this port"}},
		"cable-other-source": {ports("3") + "/cable/hosta": {StatusUnreadable, Fresh, true, "another address"}},
		"cable-unreadable":   {ports("3") + "/cable/hosta": {StatusUnreadable, Fresh, true, "mac-address-table-2.txt"}},
		"cable-other-os":     {},
	}
	for name, wants := range cases {
		t.Run(name, func(t *testing.T) {
			got := cableFindings(t, name)
			for id, w := range wants {
				f, ok := got["link/"+id]
				if !ok {
					t.Errorf("no finding link/%s; have %v", id, keysOf(got))
					continue
				}
				if f.Status != w.status || f.Freshness != w.fresh || f.Open != w.open || !strings.Contains(f.Observed, w.obs) {
					t.Errorf("%s = %s/%s open=%v %q, want %+v", id, f.Status, f.Freshness, f.Open, f.Observed, w)
				}
				if f.Closer != CloserPerson {
					t.Errorf("%s closer = %s", id, f.Closer)
				}
			}
			if name == "cable-other-os" && len(got) != 0 {
				t.Errorf("a switch of another os got link findings: %v", keysOf(got))
			}
			if name == "cable-no-capture" || name == "cable-partial" {
				// "no capture" and "not seen in this read" must stay different words.
				for _, f := range got {
					if strings.Contains(f.Observed, "not seen in this read") {
						t.Errorf("%s says not seen on a capture that proves nothing: %q", f.ID, f.Observed)
					}
				}
			}
		})
	}
}

func keysOf(m map[string]Finding) []string {
	var o []string
	for k := range m {
		o = append(o, k)
	}
	return o
}

// The stale guest capture is named in the evidence next to the port look; the fresh case is not
// made stale by a stale capture it did not use.
func TestCableEvidenceNamesBothCaptures(t *testing.T) {
	f := cableFindings(t, "cable-guest-stale-incus")["link/"+ports("7")+"/cable/hosth"]
	var files []string
	for _, e := range f.Evidence {
		files = append(files, e.File)
	}
	j := strings.Join(files, " ")
	if !strings.Contains(j, "port-look/") || !strings.Contains(j, "incus-inventory/") {
		t.Errorf("evidence %v", files)
	}
	// An address the design itself holds needs no Incus capture: a stale Incus capture does not
	// make that proof stale.
	g := cableFindings(t, "cable-guest")["link/"+ports("7")+"/cable/hosth"]
	if g.Freshness != Fresh {
		t.Error("fresh guest case is not fresh")
	}
}

// reef never files a link finding to cuttle, whatever its status.
func TestLinkFindingsAreNeverFiled(t *testing.T) {
	for _, name := range []string{"cable-basic", "cable-swapped", "cable-unverified"} {
		for _, f := range runCase(t, name).Findings {
			if f.Layer != "link" {
				continue
			}
			if ok, _ := fileable(f); ok {
				t.Errorf("%s is fileable", f.ID)
			}
			g := f
			g.Closer = CloserAgent // even a wrong closer cannot make a link finding fileable
			if ok, _ := fileable(g); ok {
				t.Errorf("%s is fileable with closer agent", f.ID)
			}
		}
	}
}
