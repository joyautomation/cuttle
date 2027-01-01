package gap

import (
	"encoding/json"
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
