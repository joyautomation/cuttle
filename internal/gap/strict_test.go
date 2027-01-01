package gap

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

// Findings that come from odd names in the folders never share an ID, which would end the whole report.
func TestStraysNeverEndTheReport(t *testing.T) {
	caps := fstest.MapFS{}
	for _, kind := range []string{"running-config/fsos/v1", "running-config/other/v1", "running-config/OTHER/v1", "running-config/other/v2"} {
		for _, target := range []string{"ghost", "GHOST", "sw1"} {
			putInv(caps, kind, target, stamp, invCap{source: "192.0.2.2"})
		}
	}
	putInv(caps, "running-config/fsos/v1", "alone", stamp, invCap{})
	for _, kind := range []string{"reef-instance", "reef-instance/v1", "reef-instance/v2", "reef.instance/v1", "cuttle-instance/v1", "cuttle-instance/v2"} {
		putInv(caps, kind, "stray", stamp, invCap{})
	}
	results := fstest.MapFS{}
	for _, run := range []string{"Old", "old", "OLD"} {
		results[run+"/results.json"] = &fstest.MapFile{Data: []byte("{}")}
	}
	d := designFS("argonaut: 1\nsite: {id: t}\ndevices:\n  sw1: {kind: switch, switch: {os: fsos, mgmt: 192.0.2.2}}\n", "tests: [{id: a, mode: auto}]\n", nil)
	rep, err := Run(d, caps, results, mustTime(t, atBMC), MaxAges{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Finding{}
	for _, f := range rep.Findings {
		got[f.ID] = f
	}
	for _, id := range []string{"switch/ghost/present/running-config_2ffsos_2fv1", "switch/ghost/present/running-config_2fother_2fv1", "switch/ghost/present/running-config_2fother_2fv2",
		"switch/sw1/present/running-config_2fother_2fv1", "switch/alone/present", "plc/stray/instance", "plc/stray/reef-instance", "plc/stray/reef-instance_2f", "plc/stray/reef-instance_2fv2", "plc/stray/cuttle-instance_2fv2"} {
		if f, ok := got[id]; !ok || f.Status != StatusUnexpected || f.Open {
			t.Errorf("%s: %+v", id, f)
		}
	}
	if _, ok := got["switch/sw1/present"]; !ok {
		t.Error("the switch's own finding is gone")
	}
	if f := got["baseline/results/run/old"]; f.Status != StatusUnreadable || len(f.Evidence) != 3 {
		t.Errorf("%+v", f)
	}
}

func TestManyResultsInOneRun(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"results":[{"id":"a","status":"PASS"}`)
	for i := range 100000 {
		fmt.Fprintf(&b, `,{"id":"x%d","status":"PASS"}`, i)
	}
	b.WriteString("]}")
	began := time.Now()
	res, err := LoadResults(resultsFS(map[string]string{"2026-12-10T000000Z": b.String()}), mustTime(t, atBMC))
	if err != nil || len(res.Newest) != 100001 {
		t.Fatalf("%v, %d results", err, len(res.Newest))
	}
	if d := time.Since(began); d > 20*time.Second { // each against each took minutes
		t.Errorf("%v", d)
	}
}
