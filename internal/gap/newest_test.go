package gap

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// Every pair and triple of good and bad entries of one test, in runs of their own. A bad entry, or a run that
// can't be read, never loses to a pass of an older run, nor to one whose own time isn't after the bad one's run.
func TestNoBadEntryLosesToAnOlderPass(t *testing.T) {
	at := mustTime(t, "2026-12-12T12:00:00Z")
	day := func(d int) time.Time { return time.Date(2026, 12, d, 10, 0, 0, 0, time.UTC) }
	type entry struct {
		sort string // pass, no time, late, twice, unread
		own  int    // the day of its own time, or 0 for none
	}
	var entries []entry
	for _, own := range []int{0, 1, 3, 5, 7, 9} {
		entries = append(entries, entry{"pass", own}, entry{"twice", own})
	}
	entries = append(entries, entry{"no time", 0}, entry{"late", 0}, entry{"unread", 0})
	days := []int{4, 6, 8} // of the runs
	check := func(es []entry) {
		results := fstest.MapFS{}
		for i, e := range es {
			r := map[string]string{"id": "A", "status": "PASS"}
			if e.own != 0 {
				r["at"] = day(e.own).Format(time.RFC3339)
			}
			list := []map[string]string{r}
			switch e.sort {
			case "no time":
				r["at"] = "noon"
			case "late":
				r["at"] = "2026-12-13T10:00:00Z"
			case "twice":
				list = append(list, r)
			}
			b, _ := json.Marshal(map[string]any{"results": list})
			if e.sort == "unread" {
				b = []byte("{")
			}
			results[day(days[i]).Format("2006-01-02T150405Z")+"/results.json"] = &fstest.MapFile{Data: b}
		}
		// The newest pass counts, by its own time and then by its run, unless a bad entry stands in its way.
		newest, own := -1, 0
		for i, p := range es {
			o := p.own
			if o == 0 {
				o = days[i]
			}
			if p.sort == "pass" && o >= own {
				newest, own = i, o
			}
		}
		want := newest >= 0
		for j, b := range es {
			switch {
			case b.sort == "pass":
			case b.sort == "late", j > newest, own < days[j], b.sort != "unread" && own <= max(days[j], b.own):
				want = false
			}
		}
		res, err := LoadResults(results, at)
		if err != nil {
			t.Fatal(err)
		}
		r, ok := res.Lookup("A")
		got := ok && r.Bad == "" && !res.Poisoned(r)
		if got != want {
			t.Errorf("%v: passes %v, want %v (%+v)", es, got, want, r)
		}
	}
	for _, a := range entries {
		for _, b := range entries {
			check([]entry{a, b})
			for _, c := range entries {
				check([]entry{a, b, c})
			}
		}
	}
}

// For every kind that a layer reads: a capture of a declared target in another version of the kind is evidence
// that can't be read, when it is the newest, and nothing when a newer one of the version that is read is there. Only for
// an instance an older one counts too.
func TestAnotherVersionOfAKindIsUnreadable(t *testing.T) {
	seen := map[string]bool{}
	try := func(name string, caps fstest.MapFS, run func(fstest.MapFS) *Report) {
		t.Helper()
		before, err := run(caps).JSON()
		if err != nil {
			t.Fatal(err)
		}
		for p := range caps {
			parts := strings.Split(p, "/")
			n := versionAt(parts)
			if n < 0 || parts[len(parts)-1] != "capture.json" {
				continue
			}
			kind, family, target := strings.Join(parts[:n+1], "/"), strings.Join(parts[:n], "/"), parts[n+1]
			seen[kind] = true
			for _, other := range []string{family + "/v2", family + "/V1", family + "/2", family, strings.ToUpper(family) + "/v1"} {
				for when, newer := range map[string]bool{"2026-11-01T000000Z": false, "2026-12-12T115959Z": true} {
					with := fstest.MapFS{other + "/" + target + "/" + when + "/capture.json": {Data: []byte("{")}}
					for q, f := range caps {
						with[q] = f
					}
					rep := run(with)
					after, _ := rep.JSON()
					unread := 0
					for _, f := range rep.Findings {
						if f.Status == StatusUnreadable && f.Open && strings.Contains(f.Observed, "can't read") && strings.Contains(f.Observed, other) {
							unread++
						}
					}
					if newer && unread == 0 {
						t.Errorf("%s: a newer %s beside %s keeps nothing open", name, other, kind)
					}
					if older := kind == InstanceKind; older && !newer && unread == 0 {
						t.Errorf("%s: an older %s beside %s keeps nothing open", name, other, kind)
					} else if !older && !newer && string(after) != string(before) {
						t.Errorf("%s: an older %s beside %s changes the report", name, other, kind)
					}
				}
			}
		}
	}
	for _, name := range []string{"switch-green", "cable-basic", "incus-guest-limits-host", "incus-guest-limits-cluster"} {
		dir := filepath.Join("testdata", name)
		caps := fstest.MapFS{}
		if err := fs.WalkDir(os.DirFS(filepath.Join(dir, "captures")), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(filepath.Join(dir, "captures", p))
			caps[p] = &fstest.MapFile{Data: b}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		try(name, caps, func(caps fstest.MapFS) *Report {
			rep, err := Run(os.DirFS(filepath.Join(dir, "design")), caps, os.DirFS(filepath.Join(dir, "results")), mustTime(t, "2026-12-12T12:00:00Z"), MaxAges{})
			if err != nil {
				t.Fatal(err)
			}
			return rep
		})
	}
	run := func(design fstest.MapFS) func(fstest.MapFS) *Report {
		return func(caps fstest.MapFS) *Report {
			rep, err := Run(design, caps, fstest.MapFS{}, mustTime(t, "2026-12-12T12:00:00Z"), MaxAges{}, WithUnitTrees(treesA))
			if err != nil {
				t.Fatal(err)
			}
			return rep
		}
	}
	caps := fstest.MapFS{}
	putPLC(caps, NautCheckKind, "unit-a", stamp, plcCap{cleanCheck, "0", "10.99.30.2", ""})
	putPLC(caps, LogixDiffKind, "unit-a", stamp, plcCap{logixOK, "0", "10.99.30.2", ""})
	putInstance(caps, "lab-1", stamp, instanceJSON("lab-1", "unit-a", treeA, "ok", "ok"), false)
	putInv(caps, BMCKind, "node1", stamp, invCap{files: map[string]string{"Systems-1.json": `{"SerialNumber":"S1"}`}, source: "192.0.2.1"})
	site := strings.Replace(strings.Replace(plcSite, "devices:\n", "devices:\n  node1: {kind: server, bmc: {addr: 192.0.2.1, serial: S1}}\n", 1), "logix: false", "logix: true", 1)
	try("plc", caps, run(plcDesignOf(site)))
	caps = fstest.MapFS{}
	putInv(caps, KubeKind, "kc", stamp, kubeCap(nodesDoc(node("w1", "True")), ver131))
	try("kube", caps, run(invDesign()))
	for _, k := range []string{BMCKind, switchKind(webstaxOS), PortLookKind, IncusKind, KubeKind, NautCheckKind, LogixDiffKind, InstanceKind} {
		if !seen[k] {
			t.Errorf("%s was not looked at", k)
		}
	}
}

// Of two captures of one time, one that can't be read counts before one that can, wherever their folders sort.
func TestOfOneTimeTheUnreadableCaptureCounts(t *testing.T) {
	caps := fstest.MapFS{}
	putInv(caps, BMCKind, "node1", stamp, invCap{files: map[string]string{"Systems-1.json": `{"SerialNumber":"S1"}`}, source: "192.0.2.1"})
	at := mustTime(t, "2026-12-12T12:00:00Z")
	for _, other := range []string{"redfish-inventory/node1", "redfish-inventory/V1/node1", "redfish-inventory/v2/node1", "Redfish-Inventory/v1/node1",
		BMCKind + "/NODE1", BMCKind + "/nodE1"} {
		with := fstest.MapFS{other + "/" + stamp + "/capture.json": {Data: []byte("{")}}
		for p, f := range caps {
			with[p] = f
		}
		all, err := LoadCaptures(with, at)
		if err != nil {
			t.Fatal(err)
		}
		if c, have := lookupCapture(&Input{Captures: all}, BMCKind, "node1"); !have || c.Err == nil {
			t.Errorf("beside %s the readable capture counts: %+v", other, c)
		}
	}
}
