package proxy

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// signInWrites are the rest of the pinned naut's writes, by naut's action.
// The guard doesn't read this list: whatever isn't in operatorWrites needs a
// sign-in. It is here so that a new route is looked at and not just closed.
var signInWrites = []route{
	{"PUT", "/api/program", "program.edit", ""},
	{"POST", "/api/program/rollback", "program.rollback", ""},
	{"POST", "/api/program/activate", "program.activate", ""},
	{"POST", "/api/io/staged", "config.stage", ""},
	{"POST", "/api/io/staged/{id}/validate", "config.validate", ""},
	{"POST", "/api/io/staged/{id}/apply", "config.apply", ""},
	{"POST", "/api/io/revert/cancel", "config.revert.cancel", ""},
	{"POST", "/api/config/commit", "config.commit", ""},
	{"POST", "/api/config/save", "config.save", ""},
	{"POST", "/api/parameters/import", "param.import", ""},
	{"PUT", "/api/iolink/{port}/params/{ref}", "param.write", ""},
	{"POST", "/api/forces", "force.set", ""},
	{"POST", "/api/forces/clear", "force.clear-all", ""},
	{"DELETE", "/api/forces/{name}", "force.clear", ""},
	{"POST", "/api/substitutes", "substitute.start", ""},
	{"POST", "/api/substitutes/ack", "substitute.ack", ""},
	{"DELETE", "/api/substitutes/{id}", "substitute.stop", ""},
	{"POST", "/api/alarms/out-of-service", "alarm.out-of-service", ""},
	{"POST", "/api/alarms/in-service", "alarm.in-service", ""},
	{"POST", "/api/sfc/step", "sfc.step", ""},
	{"POST", "/api/sfc/transition", "sfc.transition", ""},
	{"POST", "/api/checkout/runs", "checkout.begin", ""},
	{"POST", "/api/checkout/runs/{id}/results", "checkout.result", ""},
	{"POST", "/api/checkout/runs/{id}/force", "checkout.force", ""},
	{"POST", "/api/checkout/runs/{id}/force/release", "checkout.release", ""},
	{"POST", "/api/checkout/runs/{id}/seal", "checkout.seal", ""},
	{"POST", "/api/checkout/runs/{id}/abandon", "checkout.abandon", ""},
	{"POST", "/api/cluster/clear-duplicate", "redundancy.clear-duplicate", ""},
	{"POST", "/api/cluster/commission", "redundancy.commission", ""},
	{"POST", "/api/cluster/recommission", "redundancy.recommission", ""},
	{"POST", "/api/cluster/vouch", "redundancy.vouch", ""},
	{"POST", "/api/cluster/release-hold", "redundancy.release-hold", ""},
	{"POST", "/api/cluster/switchover", "redundancy.switchover", ""},
	{"POST", "/api/cluster/failback", "redundancy.failback", ""},
	{"POST", "/api/cluster/unpin", "redundancy.unpin", ""},
	{"POST", "/api/auth/grant", "auth.grant", ""},
	{"POST", "/api/auth/revoke", "auth.revoke", ""},
	{"POST", "/api/auth/reset", "auth.reset", ""},
	{"POST", "/api/camera-snapshots/purge", "camera.snapshot-purge", ""},
	{"POST", "/api/push/confirm-revocations", "push.confirm-revocations", ""},
}

// reads are the pinned naut's GET routes, each read in its source: none
// changes the program, the configuration or a value.
var reads = strings.Fields(`/ /_nautilus/ /_nautilus/assets/ /assets/ /signin /auth/oidc/start /auth/oidc/callback /auth/oidc/elevated
/alarm-ack/{token} /api/state /api/meta /api/me /api/stream /api/drivers /api/program /api/program/history /api/parameters /api/parameters/patch
/api/alarms /api/alarms/journal /api/alarms/chatter /api/alarms/out-of-service /api/forces /api/substitutes /api/sfc /api/cluster
/api/audit /api/audit.csv /api/auth/grants /api/notes /api/notes/counts /api/notes/{id} /api/push/key /api/push/subscriptions /api/push/health
/api/config/schema /api/config/files /api/config/patch /api/io /api/io/files /api/io/staged/{id} /api/iolink/{port}/params /api/iolink/{port}/params/{ref}
/api/history /api/history/ /api/cameras /api/cameras/{id}/snapshot /api/cameras/{id}/stream /api/cameras/{id}/ptz /api/cameras/{id}/hls/{name}
/api/camera-snapshots /api/camera-snapshots/{file}
/api/checkout /api/checkout/runs/{id} /api/checkout/runs/{id}/export /api/checkout/runs/{id}/sealed /api/checkout/runs/{id}/report`)

var (
	mounts  = regexp.MustCompile(`mux\.Handle(?:Func)?\(`)
	mounted = regexp.MustCompile(`mux\.Handle(?:Func)?\("([A-Z]+) (/[^"]*)",(?:\s*(?:s|a\.s)\.audited\("([^"]+)")?`)
)

func TestRouteTableIsThePinnedNauts(t *testing.T) {
	src := os.Getenv("CUTTLE_TEST_NAUT_SRC")
	if src == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT_SRC is not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT_SRC to the Nautilus source at the pinned commit")
	}
	files, _ := filepath.Glob(filepath.Join(src, "server", "*.go"))
	var writes, gets []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || strings.HasSuffix(f, "_js.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		ms := mounted.FindAllSubmatch(b, -1)
		// A route registered in a way this test can't read must not pass unseen.
		if n := len(mounts.FindAll(b, -1)); n != len(ms) {
			t.Errorf("%s: %d routes, %d of them readable", filepath.Base(f), n, len(ms))
		}
		for _, m := range ms {
			if string(m[1]) == "GET" {
				gets = append(gets, string(m[2]))
			} else {
				writes = append(writes, strings.Join([]string{string(m[1]), string(m[2]), string(m[3])}, " "))
			}
		}
	}
	var known []string
	for _, rt := range append(append([]route(nil), operatorWrites...), signInWrites...) {
		known = append(known, strings.Join([]string{rt.method, rt.path, rt.action}, " "))
	}
	same(t, "writes", writes, known)
	same(t, "reads", gets, reads)
}

func same(t *testing.T, what string, naut, ours []string) {
	t.Helper()
	count := map[string]int{}
	for _, s := range naut {
		count[s] |= 1
	}
	for _, s := range ours {
		if count[s]&2 != 0 {
			t.Errorf("%s: twice in our table: %s", what, s)
		}
		count[s] |= 2
	}
	var keys []string
	for k := range count {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		switch count[k] {
		case 1:
			t.Errorf("%s: naut has %q and the table doesn't: read its handler, then mark it", what, k)
		case 2:
			t.Errorf("%s: the table has %q and naut doesn't", what, k)
		}
	}
	if len(naut) < 40 {
		t.Errorf("%s: only %d routes found in the source", what, len(naut))
	}
}

// What each route of the table needs, as the guard itself decides it.
func TestMarks(t *testing.T) {
	fill := strings.NewReplacer("{id}", "7", "{token}", "tok", "{port}", "p1", "{ref}", "r1", "{name}", "Tag_1")
	for _, rt := range operatorWrites {
		if _, ok := operatorWrite(rt.method, fill.Replace(rt.path)); !ok || rt.by == "" {
			t.Errorf("%s %s: not open, or nothing says who uses it", rt.method, rt.path)
		}
	}
	for _, rt := range signInWrites {
		if _, ok := operatorWrite(rt.method, fill.Replace(rt.path)); ok {
			t.Errorf("%s %s is open", rt.method, rt.path)
		}
	}
}
