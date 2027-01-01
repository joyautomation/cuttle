package manifest

import (
	"os"
	"strings"
	"testing"
)

func TestPathsAndBehind(t *testing.T) {
	m, err := loadFile("testdata/full/wide-area.yaml")
	if err != nil {
		t.Fatal(err)
	}
	paths, unreachable := m.Paths()
	if got := strings.Join(unreachable, ","); got != "spare" {
		t.Fatalf("unreachable = %q, want spare", got)
	}
	// well1's chain: its radio, the AP, the hill switch, the backhaul, the hub.
	var hops []string
	for _, h := range paths["well1"] {
		hops = append(hops, h.Toward)
	}
	if got, want := strings.Join(hops, ">"), "well1-radio>hill-ap>hill-sw>hill-bhs>hub-bhm>hub-sw"; got != want {
		t.Fatalf("well1 path towards root = %s, want %s", got, want)
	}
	// Everything at the hill and beyond sits behind the backhaul.
	idx := -1
	for i := range m.Links {
		if m.Links[i].ID == "backhaul" {
			idx = i
		}
	}
	if got, want := strings.Join(Behind(paths, idx), ","), "hill-ap,hill-bhs,hill-sw,well1,well1-radio,well2,well2-radio"; got != want {
		t.Fatalf("behind backhaul = %s, want %s", got, want)
	}
}

func TestWideAreaManifestChecksClean(t *testing.T) {
	m, err := loadFile("testdata/full/wide-area.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range Check(m, nil) {
		if f.Level != Info && !strings.Contains(f.Msg, "no profile") {
			t.Errorf("unexpected finding: %s", f)
		}
	}
}

func TestRadioRules(t *testing.T) {
	m, err := loadFile("testdata/full/wide-area.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// A remote pointed at something that is not an AP, a duplicate MAC, an
	// rf link between two remotes and a device with no way back.
	r := m.Devices["well2-radio"]
	r.Radio = &Radio{Role: "remote", Mac: "02:00:5e:00:00:01", AP: "hill-sw"}
	m.Devices["well2-radio"] = r
	m.Links = append(m.Links, Link{A: "well1-radio", B: "well2-radio", Kind: "rf"})
	m.Devices["lost"] = Device{Kind: "plc", In: "well1", Match: map[string]string{"device": "LOST"}, Sources: []string{"plc-bridge"}}
	want := []string{
		`devices.well2-radio.radio.ap: "hill-sw" is not a radio with role ap`,
		"devices.well2-radio.radio.mac: 02:00:5e:00:00:01 is also well1-radio",
		"an rf link joins a remote to an AP",
		"no path from hub-sw reaches 1 device(s): lost",
	}
	var got []string
	for _, f := range Check(m, nil) {
		got = append(got, f.String())
	}
	all := strings.Join(got, "\n")
	for _, w := range want {
		if !strings.Contains(all, w) {
			t.Errorf("missing finding %q in:\n%s", w, all)
		}
	}
}

func loadFile(path string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Load(strings.NewReader(string(raw)))
}
