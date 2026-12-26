package runnerapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The fixtures in testdata/ are the contract between Cuttle and the
// runner. Each one must decode strictly into its Go type and encode back to
// the same JSON, so a renamed, dropped or added field breaks this test
// until the fixture (and the other end) follows.
var fixtures = map[string]func() any{
	"take_body.json":                      func() any { return new(TakeBody) },
	"take_body_exhausted.json":            func() any { return new(TakeBody) },
	"take_lease.json":                     func() any { return new(Lease) },
	"take_lease_subscription.json":        func() any { return new(Lease) },
	"take_lease_subscription_picked.json": func() any { return new(Lease) },
	"take_body_leases.json":               func() any { return new(TakeBody) },
	"job.json":                            func() any { return new(Job) },
	"heartbeat_body.json":                 func() any { return new(HeartbeatBody) },
	"heartbeat_working.json":              func() any { return new(HeartbeatAnswer) },
	"heartbeat_gating.json":               func() any { return new(HeartbeatAnswer) },
	"heartbeat_next_round.json":           func() any { return new(HeartbeatAnswer) },
	"heartbeat_ended.json":                func() any { return new(HeartbeatAnswer) },
	"release_body.json":                   func() any { return new(ReleaseBody) },
	"events.json":                         func() any { return new([]Event) },
	"result.json":                         func() any { return new(Result) },
	"result_error.json":                   func() any { return new(Result) },
	"upload_accepted.json":                func() any { return new(UploadAnswer) },
	"error_lease_lost.json":               func() any { return new(ErrorBody) },
	"error_version_mismatch.json":         func() any { return new(ErrorBody) },
	"error_bad_upload.json":               func() any { return new(ErrorBody) },
	"error_too_large.json":                func() any { return new(ErrorBody) },
	"error_token_in_use.json":             func() any { return new(ErrorBody) },
}

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func canon(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestFixturesRoundTrip(t *testing.T) {
	names, _ := filepath.Glob("testdata/*.json")
	if len(names) != len(fixtures) {
		t.Errorf("%d fixtures in testdata, %d in the table", len(names), len(fixtures))
	}
	for name, mk := range fixtures {
		t.Run(name, func(t *testing.T) {
			b := read(t, name)
			v := mk()
			if err := DecodeStrict(bytes.NewReader(b), 1<<20, v); err != nil {
				t.Fatalf("strict decode: %v", err)
			}
			out, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := canon(t, out), canon(t, b); !reflect.DeepEqual(got, want) {
				t.Errorf("round trip changed it:\n got %s\nwant %s", out, b)
			}
			if c, ok := v.(interface{ Validate() error }); ok {
				if err := c.Validate(); err != nil {
					t.Errorf("Validate: %v", err)
				}
			}
			if evs, ok := v.(*[]Event); ok {
				if err := ValidateEvents(*evs); err != nil {
					t.Errorf("ValidateEvents: %v", err)
				}
			}
			if a, ok := v.(*HeartbeatAnswer); ok && !a.Status.Valid() {
				t.Errorf("status %q", a.Status)
			}
			if e, ok := v.(*ErrorBody); ok {
				if _, known := statuses[e.Error.Code]; !known {
					t.Errorf("code %q isn't in the table", e.Error.Code)
				}
			}
		})
	}
}

// The fixtures stay within their size limits.
func TestFixtureSizes(t *testing.T) {
	for name, max := range map[string]int{
		"take_body.json": BodyMax, "heartbeat_body.json": BodyMax, "release_body.json": BodyMax,
		"events.json": EventsBodyMax, "result.json": ResultMax,
	} {
		if n := len(read(t, name)); n > max {
			t.Errorf("%s is %d bytes, over %d", name, n, max)
		}
	}
	var l Lease
	if err := json.Unmarshal(read(t, "take_lease.json"), &l); err != nil {
		t.Fatal(err)
	}
	if l.Limits != DefaultLimits() {
		t.Errorf("take_lease.json's limits %+v aren't DefaultLimits", l.Limits)
	}
	if !ValidLease(l.Lease) || l.HeartbeatS != int(HeartbeatEvery/time.Second) {
		t.Errorf("lease %q, heartbeat_s %d", l.Lease, l.HeartbeatS)
	}
}

// The reason-to-cut table, every row.
func TestCutFor(t *testing.T) {
	want := map[Reason]Cut{
		ReasonLapsed: CutLeaseLost, ReasonDeadline: CutLeaseLost,
		ReasonReleased: CutReleased, ReasonSuperseded: CutReleased,
		ReasonRevoked: CutRevoked,
	}
	if len(Reasons) != len(want) || len(cuts) != len(want) {
		t.Fatalf("%d reasons listed, %d in the table, want %d", len(Reasons), len(cuts), len(want))
	}
	for _, r := range Reasons {
		if c, ok := CutFor(r); !ok || c != want[r] {
			t.Errorf("CutFor(%q) = %q, %v; want %q", r, c, ok, want[r])
		}
	}
	if _, ok := CutFor("eaten"); ok {
		t.Error("an unknown reason mapped to a cut")
	}
}

// The error table: status and retry, every code.
func TestCodes(t *testing.T) {
	want := map[string]struct {
		status int
		retry  bool
	}{
		CodeUnauthenticated: {401, false}, CodeForbidden: {403, false},
		CodeLeaseLost: {409, false}, CodeAlreadyUploaded: {409, false},
		CodeUploadInProgress: {409, true}, CodeTokenInUse: {409, true},
		CodeVersionMismatch: {409, false}, CodeStaleRound: {409, false},
		CodeIncomplete: {400, true}, CodeBadUpload: {400, false}, CodeValidation: {400, false},
		CodeTooLarge: {413, false}, CodeNoSpace: {507, true}, CodeInternal: {500, true},
	}
	if len(Codes) != len(want) || len(statuses) != len(want) {
		t.Fatalf("%d codes listed, %d statuses, want %d", len(Codes), len(statuses), len(want))
	}
	for _, c := range Codes {
		if StatusOf(c) != want[c].status || Retryable(c) != want[c].retry {
			t.Errorf("%s: status %d retry %v, want %+v", c, StatusOf(c), Retryable(c), want[c])
		}
	}
	if StatusOf("nope") != 500 || Retryable("nope") {
		t.Error("an unknown code")
	}
}

func TestPaths(t *testing.T) {
	l := "l-abcdefghijklmnopqrstuvwxyz"
	for got, want := range map[string]string{
		TakePath():        "/_cuttle/runner/v1/take",
		HeartbeatPath(l):  "/_cuttle/runner/v1/leases/" + l + "/heartbeat",
		ReleasePath(l):    "/_cuttle/runner/v1/leases/" + l + "/release",
		ContextPath(l, 3): "/_cuttle/runner/v1/leases/" + l + "/rounds/3/context",
		EventsPath(l, 3):  "/_cuttle/runner/v1/leases/" + l + "/rounds/3/events",
		UploadPath(l, 3):  "/_cuttle/runner/v1/leases/" + l + "/rounds/3/upload",
	} {
		if got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
	for _, p := range []string{PatternTake, PatternHeartbeat, PatternRelease, PatternContext, PatternEvents, PatternUpload} {
		if _, path, _ := strings.Cut(p, " "); !strings.HasPrefix(path, Prefix) {
			t.Errorf("pattern %q isn't under %s", p, Prefix)
		}
	}
}

func TestShapes(t *testing.T) {
	for _, s := range []string{"claude", "claude-opus-5-5", "2.1.346", "a:b.c_d-e", strings.Repeat("a", 64)} {
		if !ValidLabel(s) || !ValidVersion(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"", strings.Repeat("a", 65), "a b", "a/b", "a\nb", "é", "<b>", "0.23.1+abc"} {
		if ValidLabel(s) {
			t.Errorf("label %q accepted", s)
		}
	}
	if !ValidVersion("0.23.1-dev+6387492fc") || ValidVersion("1 2") || ValidVersion("") {
		t.Error("ValidVersion")
	}
	if !ValidToken(TokenPrefix+strings.Repeat("A", 42)+"_") || ValidToken(TokenPrefix+strings.Repeat("A", 42)) ||
		ValidToken("cuttle_pat_"+strings.Repeat("A", 43)) {
		t.Error("ValidToken")
	}
	if ValidLease("l-ABCDEFGHIJKLMNOPQRSTUVWXYZ") || ValidLease("l-abcdefghijklmnopqrstuvwxy1") {
		t.Error("ValidLease")
	}
}

func TestParseNautVersion(t *testing.T) {
	if v, err := ParseNautVersion("nautilus 0.23.1-dev+6387492fc\n"); err != nil || v != "0.23.1-dev+6387492fc" {
		t.Errorf("%q %v", v, err)
	}
	for _, out := range []string{"", "nautilus", "naut 0.23.1", "nautilus 0.23.1 extra", "nautilus 0.23/1"} {
		if _, err := ParseNautVersion(out); err == nil {
			t.Errorf("%q accepted", out)
		}
	}
}

func TestDecodeStrict(t *testing.T) {
	var b ReleaseBody
	for in, want := range map[string]string{
		`{"round":1,"started":true,"reason":""}`:         "",
		`{"round":1,"started":true,"reason":"","x":1}`:   "unknown field",
		`{"round":1,"started":true,"reason":""} {}`:      "trailing",
		`{"round":1,"started":true,"reason":""}` + "\n ": "",
	} {
		err := DecodeStrict(strings.NewReader(in), BodyMax, &b)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v, want %q", in, err, want)
		}
	}
	big := `{"round":1,"started":true,"reason":"` + strings.Repeat("a", BodyMax) + `"}`
	if err := DecodeStrict(strings.NewReader(big), BodyMax, &b); !errors.Is(err, ErrBodyTooLarge) {
		t.Errorf("big body: %v", err)
	}
}

func validation(t *testing.T, what string, err error) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Code != CodeValidation || e.Status() != 400 {
		t.Errorf("%s: %v, want a validation error", what, err)
	}
}

func good(t *testing.T, name string, v any) {
	t.Helper()
	if err := json.Unmarshal(read(t, name), v); err != nil {
		t.Fatal(err)
	}
}

func TestTakeValidate(t *testing.T) {
	bad := map[string]func(*TakeBody){
		"wait -1":        func(b *TakeBody) { n := -1; b.WaitS = &n },
		"wait 51":        func(b *TakeBody) { n := WaitMax + 1; b.WaitS = &n },
		"process":        func(b *TakeBody) { b.Process = "ABC" },
		"agent":          func(b *TakeBody) { b.Runner.Agent = "claude code" },
		"agent '+'":      func(b *TakeBody) { b.Runner.Agent = "claude+x" },
		"model":          func(b *TakeBody) { b.Runner.Model = "" },
		"version":        func(b *TakeBody) { b.Runner.Version = "1\n2" },
		"naut_version":   func(b *TakeBody) { b.Runner.NautVersion = "nautilus 0.23" },
		"agent_version":  func(b *TakeBody) { b.Runner.AgentVersion = strings.Repeat("1", 65) },
		"auth":           func(b *TakeBody) { b.Runner.Auth = "fake" },
		"kernel":         func(b *TakeBody) { b.Runner.Kernel = "6.8 <b>" },
		"budget NaN":     func(b *TakeBody) { b.Runner.Budget.SpentUSD = math.NaN() },
		"budget -1":      func(b *TakeBody) { b.Runner.Budget.CapUSD = -1 },
		"budget day":     func(b *TakeBody) { b.Runner.Budget.Day = "12/12/2026" },
		"budget resets":  func(b *TakeBody) { b.Runner.Budget.ResetsAt = "midnight" },
		"budget error":   func(b *TakeBody) { b.Runner.Budget.Error = strings.Repeat("é", BudgetErrorMax+1) },
		"budget bad utf": func(b *TakeBody) { b.Runner.Budget.Error = "\xff" },
		"leases 1":       func(b *TakeBody) { b.Leases = 1 },
		"leases 3":       func(b *TakeBody) { b.Leases = LeaseVersion + 1 },
		"leases -1":      func(b *TakeBody) { b.Leases = -1 },
	}
	for what, f := range bad {
		var b TakeBody
		good(t, "take_body.json", &b)
		f(&b)
		validation(t, what, b.Validate())
	}
	var b TakeBody
	good(t, "take_body.json", &b)
	b.WaitS, b.Runner.Budget = nil, nil
	if err := b.Validate(); err != nil || b.Wait() != WaitDefault*time.Second {
		t.Errorf("no wait_s, no budget: %v, %v", err, b.Wait())
	}
	zero := 0
	if b.WaitS = &zero; b.Wait() != 0 {
		t.Error("wait_s 0")
	}
	if b.Leases = LeaseVersion; b.Validate() != nil {
		t.Error("leases 2 refused")
	}
	// Only a runner in a declared guest names its kernel: a Cuttle from
	// before the field refuses a take that has it.
	if out, _ := json.Marshal(b); strings.Contains(string(out), "kernel") {
		t.Errorf("a take without a kernel says %s", out)
	}
	if b.Runner.Kernel = "6.6.87.2-microsoft-standard-WSL2"; b.Validate() != nil {
		t.Error("a kernel release refused")
	}
}

// TestScopeOf: a token from before scopes keeps what its mode took, and
// pool with a subscription is never a scope.
func TestScopeOf(t *testing.T) {
	for _, c := range []struct {
		s    Scope
		a    Auth
		want Scope
	}{
		{"", AuthAPIKey, ScopePool},
		{"", AuthSubscription, ScopePersonal},
		{"", "fake", ""},
		{ScopePersonal, AuthAPIKey, ScopePersonal},
		{ScopePersonal, AuthSubscription, ScopePersonal},
		{ScopePool, AuthAPIKey, ScopePool},
		{ScopePool, AuthSubscription, ""},
		{ScopePool, "", ""},
		{"team", AuthAPIKey, ""},
	} {
		if got := ScopeOf(c.s, c.a); got != c.want {
			t.Errorf("ScopeOf(%q, %q) = %q, want %q", c.s, c.a, got, c.want)
		}
		if got := (Caller{Auth: c.a, Scope: c.s}).EffectiveScope(); got != c.want {
			t.Errorf("EffectiveScope(%q, %q) = %q", c.s, c.a, got)
		}
	}
}

func TestHeartbeatAndReleaseValidate(t *testing.T) {
	var h HeartbeatBody
	good(t, "heartbeat_body.json", &h)
	h.Phase = "thinking"
	validation(t, "phase", h.Validate())
	h.Phase, h.Round = PhaseWaiting, 0
	validation(t, "round 0", h.Validate())

	var r ReleaseBody
	good(t, "release_body.json", &r)
	r.Reason = strings.Repeat("é", ReleaseReasonMax)
	if err := r.Validate(); err != nil {
		t.Errorf("200 characters: %v", err)
	}
	r.Reason += "a"
	validation(t, "reason 201", r.Validate())
	r.Reason, r.Round = "", 0
	validation(t, "round 0", r.Validate())
}

func TestEventsValidate(t *testing.T) {
	var evs []Event
	good(t, "events.json", &evs)
	evs[0].Kind = "thought"
	validation(t, "kind", ValidateEvents(evs))
	evs[0].Kind, evs[0].Text = EventText, "\xff"
	validation(t, "text", ValidateEvents(evs))
	validation(t, "count", ValidateEvents(make([]Event, EventsCallMax+1)))
}

func TestCutText(t *testing.T) {
	if CutText("abc", 5) != "abc" || CutText("abcdef", 3) != "abc" || CutText("aé", 2) != "a" || CutText("ééé", 4) != "éé" {
		t.Error("CutText")
	}
	// Invalid bytes before the cut don't strip the whole string.
	if got := CutText("\xffabcdef", 4); got != "\xffabc" {
		t.Errorf("CutText after an invalid byte: %q", got)
	}
}

func TestParseCost(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "412000": 412000, " 7\n": 7, "1000000000": CostMicroMax} {
		if v, ok := ParseCost(in); !ok || v != want {
			t.Errorf("ParseCost(%q) = %d, %v", in, v, ok)
		}
	}
	for _, in := range []string{"", "-1", "+1", "1000000001", "1.5", "1e6", "0x10", "99999999999", "1 2", "٣"} {
		if _, ok := ParseCost(in); ok {
			t.Errorf("ParseCost(%q) accepted", in)
		}
	}
}

func TestResultValidate(t *testing.T) {
	bad := map[string]func(*Result){
		"agent":         func(r *Result) { r.Agent = "" },
		"agent_version": func(r *Result) { r.AgentVersion = "2 1" },
		"model":         func(r *Result) { r.Model = "opus+" },
		"auth":          func(r *Result) { r.Auth = "" },
		"exit low":      func(r *Result) { r.ExitCode = -256 },
		"exit high":     func(r *Result) { r.ExitCode = 256 },
		"turns":         func(r *Result) { r.Turns = TurnsMax + 1 },
		"turns neg":     func(r *Result) { r.Turns = -1 },
		"cost neg":      func(r *Result) { r.CostUSD = -0.01 },
		"cost inf":      func(r *Result) { r.CostUSD = math.Inf(1) },
		"error":         func(r *Result) { r.Error = strings.Repeat("é", ErrorMax+1) },
		"final":         func(r *Result) { r.Final = strings.Repeat("a", FinalMax+1) },
		"final utf8":    func(r *Result) { r.Final = "\xff" },
		"files":         func(r *Result) { r.Files = EntriesMax + 1 },
		"bytes":         func(r *Result) { r.Bytes = TreeBytesMax + 1 },
		"unsent count":  func(r *Result) { r.Unsent = make([]Unsent, UnsentMax+1) },
		"unsent why":    func(r *Result) { r.Unsent[0].Why = "gone" },
		"unsent empty":  func(r *Result) { r.Unsent[0].Path = "" },
		"unsent long":   func(r *Result) { r.Unsent[0].Path = strings.Repeat("a", PathMax+1) },
		"notes count":   func(r *Result) { r.Notes = make([]string, NotesMax+1) },
		"note long":     func(r *Result) { r.Notes[0] = strings.Repeat("a", NoteMax+1) },
	}
	for what, f := range bad {
		var r Result
		good(t, "result.json", &r)
		f(&r)
		validation(t, what, r.Validate())
	}
	var r Result
	good(t, "result.json", &r)
	r.CostUSD = 5000
	if err := r.Validate(); err != nil || r.Cost() != CostUSDMax {
		t.Errorf("cost over $1,000 is clamped, not refused: %v %v", err, r.Cost())
	}
	r.ExitCode, r.Turns = ExitCodeMin, TurnsMax
	if err := r.Validate(); err != nil {
		t.Errorf("edges: %v", err)
	}
}

func TestEnums(t *testing.T) {
	for _, w := range []Why{WhySymlink, WhyHardlink, WhyDevice, WhyFIFO, WhySocket, WhyUnreadable, WhyOther, WhyKeyShaped} {
		if !w.Valid() {
			t.Errorf("why %q", w)
		}
	}
	if Why("").Valid() || Phase("").Valid() || Status("").Valid() || Auth("").Valid() {
		t.Error("an empty enum is valid")
	}
	if strconv.Itoa(CostMicroMax) != "1000000000" || MinLeaseMicro != 500_000 {
		t.Error("constants")
	}
}

// runnerapi imports only the standard library, and treetar only that and
// runnerapi, so internal/runner can import both without reaching a
// builder, a store or serve.
func TestStdlibOnly(t *testing.T) {
	for _, dir := range []string{".", "../treetar"} {
		files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			pf, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range pf.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if p == "github.com/joyautomation/cuttle/internal/runnerapi" && dir != "." {
					continue // treetar shares runnerapi's limits; runnerapi is checked itself
				}
				if first, _, _ := strings.Cut(p, "/"); strings.Contains(first, ".") {
					t.Errorf("%s imports %s", f, p)
				}
			}
		}
	}
}
