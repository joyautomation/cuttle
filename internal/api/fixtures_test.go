package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The fixtures in testdata/ are the API contract with the overlay (it
// builds its TypeScript types and fake API from them). Each one must decode
// into its Go type with no unknown field, and encode back to the same JSON,
// so a renamed, dropped or added field breaks this test until the fixture
// (and the overlay) follows.
var fixtures = map[string]func() any{
	"error.json":                       func() any { return new(ErrorBody) },
	"error_stale_round.json":           func() any { return new(ErrorBody) },
	"create_response.json":             func() any { return new(CreateResponse) },
	"diagram.json":                     func() any { return new(DiagramResponse) },
	"diagram_fallback.json":            func() any { return new(DiagramResponse) },
	"logic_diagram.json":               func() any { return new(LogicDiagramResponse) },
	"logic_diagram_fallback.json":      func() any { return new(LogicDiagramResponse) },
	"where.json":                       func() any { return new(WhereInput) },
	"list.json":                        func() any { return new(ListResponse) },
	"list_no_ci.json":                  func() any { return new(ListResponse) },
	"list_builder.json":                func() any { return new(ListResponse) },
	"detail_remote_no_ci.json":         func() any { return new(Detail) },
	"detail_review.json":               func() any { return new(Detail) },
	"detail_moves.json":                func() any { return new(Detail) },
	"detail_moves_nothing.json":        func() any { return new(Detail) },
	"detail_moves_no_reason.json":      func() any { return new(Detail) },
	"detail_drawing.json":              func() any { return new(Detail) },
	"detail_drawing_dropped.json":      func() any { return new(Detail) },
	"detail_rejected.json":             func() any { return new(Detail) },
	"detail_gating.json":               func() any { return new(Detail) },
	"detail_withdrawn.json":            func() any { return new(Detail) },
	"detail_failed.json":               func() any { return new(Detail) },
	"detail_plan.json":                 func() any { return new(Detail) },
	"detail_planned.json":              func() any { return new(Detail) },
	"detail_planned_open.json":         func() any { return new(Detail) },
	"detail_planned_stopped.json":      func() any { return new(Detail) },
	"detail_planned_ended.json":        func() any { return new(Detail) },
	"detail_stands.json":               func() any { return new(Detail) },
	"detail_planned_unsure.json":       func() any { return new(Detail) },
	"detail_step.json":                 func() any { return new(Detail) },
	"detail_behind_rollout.json":       func() any { return new(Detail) },
	"detail_rolling_out.json":          func() any { return new(Detail) },
	"detail_stopped.json":              func() any { return new(Detail) },
	"detail_stopped_revert.json":       func() any { return new(Detail) },
	"detail_not_signed.json":           func() any { return new(Detail) },
	"detail_stopped_commit_above.json": func() any { return new(Detail) },
	"detail_rolled_out.json":           func() any { return new(Detail) },
	"detail_from_instance.json":        func() any { return new(Detail) },
	"detail_values.json":               func() any { return new(Detail) },
	"detail_values_approved.json":      func() any { return new(Detail) },
	"value_list.json":                  func() any { return new(ValuesResponse) },
	"filed_list.json":                  func() any { return new(FiledList) },
	"filed_response.json":              func() any { return new(FiledResponse) },
	"plan_body.json":                   func() any { return new(PlanBody) },
	"plan_step_body.json":              func() any { return new(PlanStepBody) },
	"plan_steer_body.json":             func() any { return new(PlanSteerBody) },
	"detail_questions.json":            func() any { return new(Detail) },
	"detail_working.json":              func() any { return new(Detail) },
	"detail_queued.json":               func() any { return new(Detail) },
	"detail_waiting.json":              func() any { return new(Detail) },
	"detail_remote.json":               func() any { return new(Detail) },
	"detail_personal.json":             func() any { return new(Detail) },
	"answer_body.json":                 func() any { return new(AnswerBody) },
	"comment_body.json":                func() any { return new(CommentBody) },
	"approve_body.json":                func() any { return new(ApproveBody) },
	"approve_override_body.json":       func() any { return new(ApproveBody) },
	"detail_remote_down.json":          func() any { return new(Detail) },
	"detail_ahead.json":                func() any { return new(Detail) },
	"detail_ahead_again.json":          func() any { return new(Detail) },
	"detail_apply_starts.json":         func() any { return new(Detail) },
	"detail_apply_blocked.json":        func() any { return new(Detail) },
	"detail_override.json":             func() any { return new(Detail) },
	"detail_override_blocked.json":     func() any { return new(Detail) },
	"detail_overrode.json":             func() any { return new(Detail) },
	"detail_undo.json":                 func() any { return new(Detail) },
	"detail_undo_overlap.json":         func() any { return new(Detail) },
	"detail_undo_gone.json":            func() any { return new(Detail) },
	"detail_undo_together.json":        func() any { return new(Detail) },
	"detail_undo_several.json":         func() any { return new(Detail) },
	"detail_held.json":                 func() any { return new(Detail) },
	"detail_held_end.json":             func() any { return new(Detail) },
	"detail_held_plan.json":            func() any { return new(Detail) },
	"detail_undo_revert.json":          func() any { return new(Detail) },
	"detail_undo_many.json":            func() any { return new(Detail) },
	"reject_body.json":                 func() any { return new(RejectBody) },
	"stop_body.json":                   func() any { return new(StopBody) },
	"withdraw_body.json":               func() any { return new(StopBody) },
	"instance.json":                    func() any { return new(InstanceStatus) },
	"event_state.json":                 func() any { return new(StateEvent) },
	"event_agent.json":                 func() any { return new(AgentEvent) },
	"events.json":                      func() any { return new(EventsResponse) },
	"lost.json":                        func() any { return new(LostResponse) },
	"detail_applied.json":              func() any { return new(Detail) },
	"detail_apply_failed.json":         func() any { return new(Detail) },
	"detail_failed_runner.json":        func() any { return new(Detail) },
	// The service API: reef's examples too.
	"service_request.json": func() any { return new(RequestStatus) },
	"service_events.json":  func() any { return new(LifecycleResponse) },
	"instance_v1.json":     func() any { return new(InstanceV1) },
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
	for name, mk := range fixtures {
		t.Run(name, func(t *testing.T) {
			raw := read(t, name)
			v := mk()
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(v); err != nil {
				t.Fatalf("decode: %v", err)
			}
			out, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if d := diff(canon(t, raw), canon(t, out), ""); len(d) > 0 {
				t.Errorf("round trip differs at %v", d)
			}
		})
	}
}

// diff lists the key paths where two decoded JSON values differ.
func diff(a, b any, p string) []string {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		var out []string
		for k := range am {
			out = append(out, diff(am[k], bm[k], p+"."+k)...)
		}
		for k := range bm {
			if _, ok := am[k]; !ok {
				out = append(out, p+"."+k+" (only encoded)")
			}
		}
		return out
	}
	as, aok := a.([]any)
	bs, bok := b.([]any)
	if aok && bok && len(as) == len(bs) {
		var out []string
		for i := range as {
			out = append(out, diff(as[i], bs[i], fmt.Sprintf("%s[%d]", p, i))...)
		}
		return out
	}
	if !reflect.DeepEqual(a, b) {
		return []string{fmt.Sprintf("%s (fixture %v, encoded %v)", p, a, b)}
	}
	return nil
}

func TestEveryFixtureIsListed(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.json")
	for _, f := range files {
		if _, ok := fixtures[filepath.Base(f)]; !ok {
			t.Errorf("%s is not in the fixtures table", f)
		}
	}
}

// keys lists every JSON key path a type can produce ("rounds[].gate[].ok").
func keys(t reflect.Type, prefix string, out map[string]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		if t.Kind() == reflect.Slice {
			if t.Elem().Kind() == reflect.Uint8 { // json.RawMessage
				return
			}
			prefix += "[]"
		}
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.PkgPath() == "time" {
		return
	}
	// A field of the struct itself shadows an embedded one of the same
	// name, as in encoding/json (Detail's lease over the request's).
	own := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		if f := t.Field(i); !f.Anonymous {
			own[strings.Split(f.Tag.Get("json"), ",")[0]] = true
		}
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := strings.Split(f.Tag.Get("json"), ",")[0]
		if f.Anonymous && tag == "" {
			sub := map[string]bool{}
			keys(f.Type, prefix, sub)
			for k := range sub {
				top := strings.TrimPrefix(k, prefix)
				top = strings.TrimPrefix(top, ".")
				top = strings.SplitN(strings.SplitN(top, ".", 2)[0], "[]", 2)[0]
				if !own[top] {
					out[k] = true
				}
			}
			continue
		}
		if tag == "-" || !f.IsExported() {
			continue
		}
		p := tag
		if prefix != "" {
			p = prefix + "." + tag
		}
		out[p] = true
		keys(f.Type, p, out)
	}
}

func present(v any, prefix string, out map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			out[p] = true
			present(e, p, out)
		}
	case []any:
		for _, e := range x {
			present(e, prefix+"[]", out)
		}
	}
}

// Every diff kind is a []FileDiff, so a field shown under one kind counts
// for all of them.
var diffKinds = regexp.MustCompile(`^diff\.(screens|logic|tests|config|system)`)

// neverShown are fields the store keeps that the API scrubs: a
// round's lease id, the token id of its upload, and the old place of again. An approval has no value that was taken back,
// and one that is set aside is never open. No fixture may show
// them, and the coverage check doesn't ask for them.
var neverShown = map[string]bool{"rounds[].lease": true, "rounds[].upload_token": true,
	"decision.apply_now.again": true, "decision.apply_now.again.by": true, "decision.apply_now.again.at": true,
	"decision.values[].back": true, "aside[].open": true}

// The detail fixtures together, and the instance fixture, show every field,
// so the overlay sees a value for each one.
func TestFixturesCoverEveryField(t *testing.T) {
	for _, c := range []struct {
		typ   reflect.Type
		files []string
	}{
		{reflect.TypeOf(Detail{}), []string{"detail_review.json", "detail_rejected.json", "detail_failed.json",
			"detail_questions.json", "detail_working.json", "detail_applied.json", "detail_apply_failed.json", "detail_queued.json",
			"detail_failed_runner.json", "detail_waiting.json", "detail_personal.json", "detail_remote.json", "detail_gating.json", "detail_withdrawn.json",
			"detail_override.json", "detail_override_blocked.json", "detail_overrode.json", "detail_remote_down.json", "detail_ahead.json", "detail_ahead_again.json", "detail_apply_blocked.json", "detail_apply_starts.json", "detail_remote_no_ci.json",
			"detail_undo.json", "detail_undo_overlap.json", "detail_undo_gone.json", "detail_undo_together.json", "detail_undo_several.json", "detail_undo_revert.json", "detail_held.json", "detail_held_end.json", "detail_held_plan.json", "detail_undo_many.json", "detail_moves.json", "detail_moves_nothing.json", "detail_moves_no_reason.json", "detail_drawing.json", "detail_drawing_dropped.json", "detail_plan.json", "detail_planned.json", "detail_planned_open.json", "detail_planned_stopped.json", "detail_planned_ended.json", "detail_planned_unsure.json", "detail_stands.json", "detail_step.json", "detail_from_instance.json", "detail_rolling_out.json", "detail_stopped.json", "detail_stopped_revert.json", "detail_not_signed.json", "detail_stopped_commit_above.json", "detail_rolled_out.json", "detail_behind_rollout.json", "detail_values.json", "detail_values_approved.json"}},
		{reflect.TypeOf(InstanceStatus{}), []string{"instance.json"}},
		{reflect.TypeOf(LostResponse{}), []string{"lost.json"}},
		{reflect.TypeOf(ListResponse{}), []string{"list.json", "list_no_ci.json", "list_builder.json"}},
		{reflect.TypeOf(ValuesResponse{}), []string{"value_list.json"}},
		{reflect.TypeOf(ErrorBody{}), []string{"error.json", "error_stale_round.json"}},
		{reflect.TypeOf(DiagramResponse{}), []string{"diagram.json", "diagram_fallback.json"}},
		{reflect.TypeOf(LogicDiagramResponse{}), []string{"logic_diagram.json", "logic_diagram_fallback.json"}},
		{reflect.TypeOf(WhereInput{}), []string{"where.json"}},
		{reflect.TypeOf(FiledList{}), []string{"filed_list.json"}},
		{reflect.TypeOf(FiledResponse{}), []string{"filed_response.json"}},
		{reflect.TypeOf(RequestStatus{}), []string{"service_request.json"}},
		{reflect.TypeOf(LifecycleResponse{}), []string{"service_events.json"}},
		{reflect.TypeOf(InstanceV1{}), []string{"instance_v1.json"}},
	} {
		want := map[string]bool{}
		keys(c.typ, "", want)
		got := map[string]bool{}
		for _, f := range c.files {
			present(canon(t, read(t, f)), "", got)
		}
		for k := range got {
			got[diffKinds.ReplaceAllString(k, "diff.*")] = true
		}
		var missing []string
		for k := range neverShown {
			if got[k] {
				t.Errorf("%v: a fixture shows %s, which the API never sends", c.files, k)
			}
			delete(want, k)
		}
		for k := range want {
			if strings.HasPrefix(k, "rounds[].drawing_back") { // the store's alone, scrubbed whole
				continue
			}
			if !got[diffKinds.ReplaceAllString(k, "diff.*")] {
				missing = append(missing, k)
			}
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			t.Errorf("%v: no fixture shows %v", c.files, missing)
		}
	}
}

func TestErrorStatus(t *testing.T) {
	for code, want := range map[string]int{CodeStaleRound: 409, CodeWrongState: 409, CodeWrongOrigin: 403,
		CodeForbidden: 403, CodeUnauthenticated: 401, CodeNotFound: 404, CodeTooLarge: 413, CodeBadType: 415,
		CodeValidation: 400, CodeInternal: 500, "nonsense": 500} {
		if got := (&Error{Code: code}).Status(); got != want {
			t.Errorf("%s: %d, want %d", code, got, want)
		}
	}
}
