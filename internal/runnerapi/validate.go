package runnerapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	labelRE   = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)
	versionRE = regexp.MustCompile(`^[A-Za-z0-9._:+-]{1,64}$`)
	processRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
	leaseRE   = regexp.MustCompile(`^l-[a-z2-7]{26}$`)
	tokenRE   = regexp.MustCompile(`^cuttle_rt_[A-Za-z0-9_-]{43}$`)
	matchRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	dayRE     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// ValidLabel reports whether s may be a runner's name-like string (agent,
// model): it reaches the committed request record, so nothing else
// gets through.
func ValidLabel(s string) bool { return labelRE.MatchString(s) }

// MaxRunnerLabels is how many labels one runner token may have.
const MaxRunnerLabels = 20

// ValidRunnerLabel reports whether s may be a runner's label, as with
// runs-on: what a token has, and what the system repo's
// runner-labels.yaml needs. Not ValidLabel, which is for what a runner
// says about itself.
func ValidRunnerLabel(s string) bool { return matchRE.MatchString(s) }

// ValidVersion is ValidLabel plus '+', for version strings (version,
// agent_version, naut_version), which may carry semver build metadata
// such as naut's "0.23.1-dev+6387492fc".
func ValidVersion(s string) bool { return versionRE.MatchString(s) }

// ValidLease reports whether s has a lease id's shape.
func ValidLease(s string) bool { return leaseRE.MatchString(s) }

// ValidToken reports whether s has a runner token's shape.
func ValidToken(s string) bool { return tokenRE.MatchString(s) }

// ParseNautVersion takes the version from `naut --version`'s output
// ("nautilus 0.23.1-dev+6387492fc\n" gives "0.23.1-dev+6387492fc"). Both
// ends use it: Cuttle for its own naut, the runner for its --naut.
func ParseNautVersion(out string) (string, error) {
	f := strings.Fields(out)
	if len(f) != 2 || f[0] != "nautilus" || !ValidVersion(f[1]) {
		return "", fmt.Errorf("naut --version printed %q, not \"nautilus <version>\"", cut(out, 80))
	}
	return f[1], nil
}

// ErrBodyTooLarge is DecodeStrict's error for a body over its limit.
var ErrBodyTooLarge = errors.New("body too large")

// DecodeStrict decodes one JSON value from r into v. A body over max bytes
// is ErrBodyTooLarge; an unknown field, a second value or trailing
// non-space is an error. The server answers these as 413 too_large and
// 400 validation; the runner uses it on Cuttle's answers too.
func DecodeStrict(r io.Reader, max int64, v any) error {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return err
	}
	if int64(len(b)) > max {
		return ErrBodyTooLarge
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

// DecodeTolerant is DecodeStrict that ignores unknown fields: for what a
// runner reads from Cuttle (job.json), so that a field a newer Cuttle adds
// doesn't stop an older runner.
func DecodeTolerant(r io.Reader, max int64, v any) error {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return err
	}
	if int64(len(b)) > max {
		return ErrBodyTooLarge
	}
	d := json.NewDecoder(bytes.NewReader(b))
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

func invalid(format string, a ...any) error {
	return &Error{Code: CodeValidation, Message: fmt.Sprintf(format, a...)}
}

func label(field, s string) error {
	if !ValidLabel(s) {
		return invalid("%s must match %s", field, labelRE)
	}
	return nil
}

func version(field, s string) error {
	if !ValidVersion(s) {
		return invalid("%s must match %s", field, versionRE)
	}
	return nil
}

func money(field string, v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return invalid("%s must be a finite amount, at least 0", field)
	}
	return nil
}

// Validate checks a runner's budget report.
func (b *Budget) Validate() error {
	if b == nil {
		return nil
	}
	for _, m := range []struct {
		f string
		v float64
	}{{"budget.cap_usd", b.CapUSD}, {"budget.spent_usd", b.SpentUSD}, {"budget.remaining_usd", b.RemainingUSD}} {
		if err := money(m.f, m.v); err != nil {
			return err
		}
	}
	if !dayRE.MatchString(b.Day) {
		return invalid("budget.day must be YYYY-MM-DD")
	}
	if _, err := time.Parse(time.RFC3339, b.ResetsAt); err != nil {
		return invalid("budget.resets_at must be RFC 3339")
	}
	if !utf8.ValidString(b.Error) || utf8.RuneCountInString(b.Error) > BudgetErrorMax {
		return invalid("budget.error must be UTF-8, at most %d characters", BudgetErrorMax)
	}
	return nil
}

// Validate checks what a runner says about itself. Auth must be a known
// mode; whether it is the token's is the server's check.
func (r Runner) Validate() error {
	for _, e := range []error{
		version("runner.version", r.Version),
		label("runner.agent", r.Agent),
		version("runner.agent_version", r.AgentVersion),
		label("runner.model", r.Model),
		version("runner.naut_version", r.NautVersion),
	} {
		if e != nil {
			return e
		}
	}
	if r.Kernel != "" {
		if e := version("runner.kernel", r.Kernel); e != nil {
			return e
		}
	}
	if !r.Auth.Valid() {
		return invalid("runner.auth must be %q or %q", AuthAPIKey, AuthSubscription)
	}
	return r.Budget.Validate()
}

// Validate checks a take body.
func (b TakeBody) Validate() error {
	if b.WaitS != nil && (*b.WaitS < 0 || *b.WaitS > WaitMax) {
		return invalid("wait_s must be 0 to %d", WaitMax)
	}
	if !processRE.MatchString(b.Process) {
		return invalid("process must be 32 lowercase hex characters")
	}
	if b.Leases != 0 && b.Leases != LeaseVersion {
		return invalid("leases must be %d", LeaseVersion)
	}
	return b.Runner.Validate()
}

// Validate checks a heartbeat body.
func (b HeartbeatBody) Validate() error {
	if b.Round < 1 {
		return invalid("round must be at least 1")
	}
	if !b.Phase.Valid() {
		return invalid("phase %q is not one of fetching, running, uploading, waiting", b.Phase)
	}
	return b.Budget.Validate()
}

// Validate checks a release body.
func (b ReleaseBody) Validate() error {
	if b.Round < 1 {
		return invalid("round must be at least 1")
	}
	if !utf8.ValidString(b.Reason) || utf8.RuneCountInString(b.Reason) > ReleaseReasonMax {
		return invalid("reason must be UTF-8, at most %d characters", ReleaseReasonMax)
	}
	return nil
}

// ValidateEvents checks one events call: at most EventsCallMax events, each
// of a known kind with UTF-8 text. Cuttle then cuts each text to
// EventTextMax (CutText), drops a cost event whose text isn't an integer
// from 0 to CostMicroMax, and replaces a skewed at.
func ValidateEvents(evs []Event) error {
	if len(evs) > EventsCallMax {
		return invalid("at most %d events a call", EventsCallMax)
	}
	for i, e := range evs {
		switch e.Kind {
		case EventTool, EventText, EventCost, EventNote:
		default:
			return invalid("event %d: kind %q is not one of tool, text, cost, note", i, e.Kind)
		}
		if !utf8.ValidString(e.Text) {
			return invalid("event %d: text must be UTF-8", i)
		}
	}
	return nil
}

// CutText cuts s to at most max bytes, at a rune boundary.
func CutText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	// Back up to the start of the rune the cut lands in, so a cut never
	// splits one; invalid bytes before it are left as they are.
	i := max
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// ParseCost reads a cost event's text: the round's running total, a
// decimal integer of micro-dollars from 0 to CostMicroMax. ok is false
// for anything else, and the event is dropped.
func ParseCost(text string) (micro int64, ok bool) {
	t := strings.TrimSpace(text)
	if t == "" || len(t) > 10 {
		return 0, false
	}
	for _, c := range t {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseInt(t, 10, 64)
	if err != nil || v > CostMicroMax {
		return 0, false
	}
	return v, true
}

func cut(s string, n int) string { return CutText(s, n) }

// Validate checks result.json against the ranges. Auth must be a known
// mode; whether it is the token's, and whether Files and Bytes match the
// archive, are the server's checks. Unsent paths get treetar's path rules
// there too; here they must be non-empty and at most PathMax bytes.
func (r Result) Validate() error {
	for _, e := range []error{
		label("agent", r.Agent),
		version("agent_version", r.AgentVersion),
		label("model", r.Model),
	} {
		if e != nil {
			return e
		}
	}
	if !r.Auth.Valid() {
		return invalid("auth must be %q or %q", AuthAPIKey, AuthSubscription)
	}
	if r.ExitCode < ExitCodeMin || r.ExitCode > ExitCodeMax {
		return invalid("exit_code must be %d to %d", ExitCodeMin, ExitCodeMax)
	}
	if r.Turns < 0 || r.Turns > TurnsMax {
		return invalid("turns must be 0 to %d", TurnsMax)
	}
	if err := money("cost_usd", r.CostUSD); err != nil {
		return err
	}
	if !utf8.ValidString(r.Error) || utf8.RuneCountInString(r.Error) > ErrorMax {
		return invalid("error must be UTF-8, at most %d characters", ErrorMax)
	}
	if !utf8.ValidString(r.Final) || len(r.Final) > FinalMax {
		return invalid("final must be UTF-8, at most %d bytes", FinalMax)
	}
	if r.Files < 0 || r.Files > EntriesMax {
		return invalid("files must be 0 to %d", EntriesMax)
	}
	if r.Bytes < 0 || r.Bytes > TreeBytesMax {
		return invalid("bytes must be 0 to %d", TreeBytesMax)
	}
	if len(r.Unsent) > UnsentMax {
		return invalid("at most %d unsent entries", UnsentMax)
	}
	for i, u := range r.Unsent {
		if u.Path == "" || len(u.Path) > PathMax || !utf8.ValidString(u.Path) {
			return invalid("unsent %d: path must be UTF-8, 1 to %d bytes", i, PathMax)
		}
		if !u.Why.Valid() {
			return invalid("unsent %d: why %q is unknown", i, u.Why)
		}
	}
	if len(r.Notes) > NotesMax {
		return invalid("at most %d notes", NotesMax)
	}
	for i, n := range r.Notes {
		if !utf8.ValidString(n) || len(n) > NoteMax {
			return invalid("note %d must be UTF-8, at most %d bytes", i, NoteMax)
		}
	}
	return nil
}
