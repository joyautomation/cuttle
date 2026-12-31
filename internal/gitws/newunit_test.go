package gitws

import "testing"

// Nothing was changed about a unit that is new: its keys are set, and the card says what they are for. A new file
// of a unit that is there changes that unit.
func TestTheKeysOfANewUnitAreSet(t *testing.T) {
	const file = "alarms: { journal: { path: a.log } }\nretain: { file: x.json }\n"
	r, main := newRepo(t, map[string]string{"units/lift/nautilus.yaml": "name: l\n"})
	c := seed(t, r, main, map[string]string{
		"units/lift/more.yaml":     file,
		"units/tank/more.yaml":     "tls: x\n",
		"units/tank/nautilus.yaml": "name: t\n" + file,
		"units/odd/more.yaml":      "tls: x\n", // no manifest: no unit yet
	}, nil)
	got, err := r.ManifestKeys(ctx, main, c)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		why   string
		isNew bool
	}{
		"units/lift/more.yaml":     {"changed: journal, retain", false},
		"units/tank/more.yaml":     {"sets: tls", true},
		"units/tank/nautilus.yaml": {"sets: journal (where naut writes the history of alarms), retain (which values naut keeps over a restart)", true},
		"units/odd/more.yaml":      {"changed: tls", false},
	}
	if len(got) != len(want) {
		t.Errorf("%+v", got)
	}
	for _, k := range got {
		if w := want[k.Path]; k.Why != w.why || k.New != w.isNew {
			t.Errorf("%+v, not %+v", k, w)
		}
	}
}
