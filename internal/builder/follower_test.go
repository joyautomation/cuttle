package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

func instanceOf(name string) api.Caller { return api.Caller{From: authz.Follower, Instance: name} }

var plc2 = instanceOf("plc-2")

// followerSetup has two instances that follow: well is on plc-2, booster on plc-3, lift here.
func followerSetup(t *testing.T) (*env, *Service) {
	e, s := svcSetup(t, editLift)
	s.UnitsOf = func(_ context.Context, name string) (map[string]bool, error) {
		switch name {
		case "plc-2":
			return map[string]bool{"well": true}, nil
		case "plc-3":
			return map[string]bool{"booster": true}, nil
		}
		return nil, &api.Error{Code: api.CodeWrongInstance, Message: "no"}
	}
	return e, s
}

func txt(name, body string) api.Upload {
	return api.Upload{Name: name, Mime: "text/plain", Kind: store.Upload, Body: strings.NewReader(body)}
}

func TestAnInstanceFiles(t *testing.T) {
	e, s := followerSetup(t)
	x, y := 3, 4
	res, err := s.Create(e.ctx, plc2, api.CreateInput{Text: "Trip on high\u202e level\n\n\n\n\nplease", Unit: "well",
		Where:       api.WhereInput{Instance: "dev-1", Unit: "lift", Page: "/pumps", Element: "b", X: &x, Y: &y},
		Attachments: []api.Upload{txt("a.txt", "x")}})
	if err != nil || res.Already != "" {
		t.Fatalf("%+v %v", res, err)
	}
	r := e.get(res.ID)
	if r.By != "admin on plc-2" || r.FromInstance != "plc-2" || r.Via != "" || r.Service != "" || r.Personal || r.AgentRounds != 0 ||
		r.Text != "Trip on high level\n\nplease" || len(r.Attachments) != 1 ||
		!reflect.DeepEqual(r.Where, store.Where{Instance: "plc-2", Unit: "well", Page: "/pumps", Element: "b", X: &x, Y: &y}) {
		t.Errorf("filed: %+v", r)
	}
	if res, err = s.Create(e.ctx, plc2, api.CreateInput{Text: "from its front"}); err != nil || e.get(res.ID).Where.Unit != "" {
		t.Errorf("from its front: %v", err)
	}
	// One filed here has no mark.
	if res, err = s.Create(e.ctx, front, api.CreateInput{Text: "x"}); err != nil || e.get(res.ID).FromInstance != "" {
		t.Errorf("here: %v", err)
	}

	for name, c := range map[string]struct {
		c    api.Caller
		in   api.CreateInput
		want string
	}{
		"another's unit":       {plc2, api.CreateInput{Text: "x", Unit: "booster"}, api.CodeValidation},
		"the builder's unit":   {plc2, api.CreateInput{Text: "x", Unit: "lift"}, api.CodeValidation},
		"no such unit":         {plc2, api.CreateInput{Text: "x", Unit: "Well"}, api.CodeValidation},
		"not in the go-ahead":  {instanceOf("plc-9"), api.CreateInput{Text: "x"}, api.CodeWrongInstance},
		"only my runner":       {plc2, api.CreateInput{Text: "x", Personal: true}, api.CodeValidation},
		"refs":                 {plc2, api.CreateInput{Text: "x", Refs: refs(gap)}, api.CodeValidation},
		"a text too long":      {plc2, api.CreateInput{Text: strings.Repeat("é", maxRequestText+1)}, api.CodeValidation},
		"no text":              {plc2, api.CreateInput{Text: "\u200b \n"}, api.CodeValidation},
		"with a user":          {api.Caller{From: authz.Follower, Instance: "plc-2", User: "admin"}, api.CreateInput{Text: "x"}, api.CodeForbidden},
		"with a unit":          {api.Caller{From: authz.Follower, Instance: "plc-2", Unit: "well"}, api.CreateInput{Text: "x"}, api.CodeForbidden},
		"with a service":       {api.Caller{From: authz.Follower, Instance: "plc-2", Service: "reef"}, api.CreateInput{Text: "x"}, api.CodeForbidden},
		"no name":              {api.Caller{From: authz.Follower}, api.CreateInput{Text: "x"}, api.CodeForbidden},
		"a bad name":           {instanceOf("a\nb"), api.CreateInput{Text: "x"}, api.CodeForbidden},
		"the front as plc-2":   {api.Caller{From: authz.Front, User: "admin", Instance: "plc-2"}, api.CreateInput{Text: "x"}, api.CodeForbidden},
		"the front names well": {front, api.CreateInput{Text: "x", Unit: "well"}, api.CodeValidation},
	} {
		if _, err := s.Create(e.ctx, c.c, c.in); code(err) != c.want {
			t.Errorf("%s: %v, not %s", name, err, c.want)
		}
	}
	s.UnitsOf = func(context.Context, string) (map[string]bool, error) { return nil, errors.New("git is away") }
	if _, err := s.Create(e.ctx, plc2, api.CreateInput{Text: "x"}); code(err) != api.CodeInternal {
		t.Errorf("a go-ahead that can't be read: %v", err)
	}
	s.UnitsOf = nil
	if _, err := s.Create(e.ctx, plc2, api.CreateInput{Text: "x"}); code(err) != api.CodeWrongInstance {
		t.Errorf("nobody follows: %v", err)
	}
	if all, _ := e.st.List(); len(all) != 3 {
		t.Errorf("%d filed, not 3", len(all))
	}
	if left, _ := filepath.Glob(filepath.Join(s.Attachments, ".stage-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// Every method of the API but the three of FollowerIntake refuses an instance.
func TestAnInstanceDecidesNothing(t *testing.T) {
	e, s := followerSetup(t)
	res, err := s.Create(e.ctx, plc2, api.CreateInput{Text: "x", Unit: "well"})
	if err != nil {
		t.Fatal(err)
	}
	was := e.get(res.ID)
	id, n := reflect.ValueOf(res.ID), 0
	v, api3 := reflect.ValueOf(s), reflect.TypeFor[api.Service]()
	for i := range api3.NumMethod() {
		m := api3.Method(i)
		if m.Name == "Create" || m.Name == "Attachment" { // the latter takes no caller, but a secret in the file's address
			continue
		}
		n++
		args := []reflect.Value{}
		for j := range m.Type.NumIn() {
			switch in := m.Type.In(j); {
			case in == reflect.TypeFor[context.Context]():
				args = append(args, reflect.ValueOf(e.ctx))
			case in == reflect.TypeFor[api.Caller]():
				args = append(args, reflect.ValueOf(plc2))
			case in.Kind() == reflect.String && j == 2:
				args = append(args, id)
			default:
				args = append(args, reflect.Zero(in))
			}
		}
		out := v.MethodByName(m.Name).Call(args)
		if err, _ := out[len(out)-1].Interface().(error); code(err) != api.CodeForbidden {
			t.Errorf("%s: %v", m.Name, err)
		}
	}
	if n < 18 {
		t.Errorf("only %d methods", n)
	}
	for name, f := range map[string]func(api.Caller) error{
		"the service's view":     func(c api.Caller) error { _, err := s.Request(e.ctx, c, res.ID); return err },
		"the service's events":   func(c api.Caller) error { _, err := s.Lifecycle(e.ctx, c, res.ID); return err },
		"the service's instance": func(c api.Caller) error { _, err := s.InstanceV1(e.ctx, c); return err },
	} {
		if code(f(plc2)) != api.CodeForbidden {
			t.Error(name)
		}
	}
	for _, c := range []api.Caller{front, unitPage, reef, agent} {
		if _, err := s.Filed(e.ctx, c); code(err) != api.CodeForbidden {
			t.Errorf("%s lists what an instance filed: %v", c.From, err)
		}
		if err := s.MayFile(e.ctx, c); code(err) != api.CodeForbidden {
			t.Errorf("%s asks for an instance: %v", c.From, err)
		}
	}
	if !reflect.DeepEqual(e.get(res.ID), was) {
		t.Error("it changed")
	}
}

// Ten open and twenty a day, for each instance, whatever token it has, and after a restart.
func TestInstanceLimits(t *testing.T) {
	e, s := followerSetup(t)
	clk := fileClock(e, s)
	n := 0
	file := func(c api.Caller) (string, error) {
		n++
		res, err := s.Create(e.ctx, c, api.CreateInput{Text: fmt.Sprint("x", n)})
		return res.ID, err
	}
	var ids []string
	fill := func() {
		t.Helper()
		for len(ids) < MaxInstanceOpen {
			id, err := file(plc2)
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
	}
	fill()
	if _, err := file(plc2); code(err) != api.CodeTooManyOpen {
		t.Errorf("the eleventh: %v", err)
	}
	// Before its files are read: refused too, but not while an answer may have been missed.
	if err := s.MayFile(e.ctx, plc2); err != nil {
		t.Errorf("just after: %v", err)
	}
	clk.add(refileTime)
	if err := s.MayFile(e.ctx, plc2); code(err) != api.CodeTooManyOpen {
		t.Errorf("later: %v", err)
	}
	s.filers = nil
	if _, err := file(plc2); code(err) != api.CodeTooManyOpen {
		t.Errorf("after a restart: %v", err)
	}
	for _, c := range []api.Caller{instanceOf("plc-3"), front, agent} {
		if _, err := file(c); err != nil {
			t.Errorf("%s: %v", c.From, err)
		}
	}
	if err := s.MayFile(e.ctx, instanceOf("plc-3")); err != nil {
		t.Errorf("plc-3: %v", err)
	}
	if err := s.MayFile(e.ctx, instanceOf("plc-9")); code(err) != api.CodeWrongInstance {
		t.Errorf("not in the go-ahead: %v", err)
	}
	end := func() {
		t.Helper()
		for _, id := range ids {
			if _, err := e.st.Transition(id, store.Rejected, nil); err != nil {
				t.Fatal(err)
			}
		}
		ids = nil
	}
	end()
	fill()
	end()
	if _, err := file(plc2); code(err) != api.CodeTooManyToday {
		t.Errorf("the twenty-first of the day: %v", err)
	}
	s.filers = nil
	if _, err := file(plc2); code(err) != api.CodeTooManyToday {
		t.Errorf("after a restart: %v", err)
	}
	if err := s.MayFile(e.ctx, plc2); code(err) != api.CodeTooManyToday { // none is open
		t.Errorf("before the files: %v", err)
	}
	clk.add(13 * time.Hour)
	if _, err := file(plc2); err != nil {
		t.Errorf("the next day: %v", err)
	}
}

// The same words, place and files within ten minutes are the request that was filed before.
func TestAnInstanceFilesTheSameAgain(t *testing.T) {
	e, s := followerSetup(t)
	clk := fileClock(e, s)
	big := strings.Repeat("0123456789abcdef", 10<<10) // more than one read
	in := func(change func(*api.CreateInput)) api.CreateInput {
		x := api.CreateInput{Text: "Trip on high level", Unit: "well", Where: api.WhereInput{Page: "/pumps", Element: "b"},
			Attachments: []api.Upload{txt("a.txt", "one"), txt("b.txt", big)}}
		if change != nil {
			change(&x)
		}
		return x
	}
	first, err := s.Create(e.ctx, plc2, in(nil))
	if err != nil {
		t.Fatal(err)
	}
	same := func(name string, c api.Caller, in api.CreateInput, want bool) {
		t.Helper()
		res, err := s.Create(e.ctx, c, in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := res.ID == first.ID; got != want || got != (res.Already != "") {
			t.Errorf("%s: %+v, the first is %s", name, res, first.ID)
		}
		if !want { // out of the way of the limit
			if _, err := e.st.Transition(res.ID, store.Rejected, nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	same("again", plc2, in(nil), true)
	s.filers = nil
	same("after a restart", plc2, in(nil), true)
	for name, f := range map[string]func(*api.CreateInput){
		"other words":        func(x *api.CreateInput) { x.Text = "y" },
		"its front":          func(x *api.CreateInput) { x.Unit = "" },
		"another page":       func(x *api.CreateInput) { x.Where.Page = "/" },
		"another element":    func(x *api.CreateInput) { x.Where.Element = "c" },
		"another file there": func(x *api.CreateInput) { x.Where.File = "c" },
		"a file less":        func(x *api.CreateInput) { x.Attachments = x.Attachments[:1] },
		"another name":       func(x *api.CreateInput) { x.Attachments[0].Name = "c.txt" },
		"other bytes":        func(x *api.CreateInput) { x.Attachments[0].Body = strings.NewReader("two") },
		"another last byte":  func(x *api.CreateInput) { x.Attachments[1].Body = strings.NewReader(big[:len(big)-1] + "!") },
	} {
		same(name, plc2, in(f), false)
	}
	same("plc-3's", instanceOf("plc-3"), in(func(x *api.CreateInput) { x.Unit = "" }), false)
	clk.add(refileTime - time.Second)
	same("ten minutes less a second", plc2, in(nil), true)
	clk.add(time.Second)
	same("ten minutes", plc2, in(nil), false)

	// Two at once are one.
	var mu sync.Mutex
	var wg sync.WaitGroup
	got := map[string]int{}
	for range 4 {
		wg.Go(func() {
			res, err := s.Create(e.ctx, plc2, api.CreateInput{Text: "at once"})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			got[res.ID]++
		})
	}
	if wg.Wait(); len(got) != 1 {
		t.Errorf("four at once: %v", got)
	}
	if left, _ := filepath.Glob(filepath.Join(s.Attachments, ".stage-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	for _, a := range e.get(first.ID).Attachments {
		if len(a.SHA256) != 64 {
			t.Errorf("%s has the hash %q", a.ID, a.SHA256)
		}
	}
	// One from before the hashes is never the same.
	e.ends(first.ID, store.Queued, func(r *store.Request) { r.Attachments[0].SHA256 = "" })
	clk.add(-refileTime)
	same("without a hash", plc2, in(nil), false)
	res, err := s.Create(e.ctx, front, api.CreateInput{Text: "a person's", Attachments: []api.Upload{txt("a.txt", "x")}})
	if err != nil || e.get(res.ID).Attachments[0].SHA256 != "" {
		t.Errorf("a person's file: %+v %v", e.get(res.ID).Attachments, err)
	}
}

// What a box at its limit sends again holds up nobody: no file that was filed is read, and none
// of the new ones is when no answer can be the request that was filed before.
func TestABoxAtItsLimitHoldsUpNobody(t *testing.T) {
	e, s := followerSetup(t)
	fileClock(e, s)
	in := func(text, body string) api.CreateInput {
		return api.CreateInput{Text: text, Attachments: []api.Upload{txt("a.txt", body)}}
	}
	var last string
	for i := range MaxInstanceOpen {
		res, err := s.Create(e.ctx, plc2, in("same", fmt.Sprintf("body %d", i)))
		if err != nil {
			t.Fatal(err)
		}
		last = res.ID
		// Whoever opens this one waits for good.
		p := filepath.Join(s.Attachments, res.ID, "a1")
		if err := errors.Join(os.Remove(p), syscall.Mkfifo(p, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		if res, err := s.Create(e.ctx, plc2, in("same", fmt.Sprintf("body %d", MaxInstanceOpen-1))); err != nil || res.ID != last || res.Already == "" {
			done <- fmt.Errorf("the last one again: %+v %w", res, err)
			return
		}
		if _, err := s.Create(e.ctx, plc2, in("same", "body x")); code(err) != api.CodeTooManyOpen {
			done <- fmt.Errorf("another file: %w", err)
			return
		}
		_, err := s.Create(e.ctx, front, api.CreateInput{Text: "a person's"})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a person's request waits for the files of the box")
	}
	for name, x := range map[string]api.CreateInput{
		"other words": in("other", "x"), "more files": {Text: "same", Attachments: []api.Upload{txt("a.txt", "x"), txt("b.txt", "x")}},
	} {
		read := &reads{}
		x.Attachments[0].Body = read
		if _, err := s.Create(e.ctx, plc2, x); code(err) != api.CodeTooManyOpen || read.n != 0 {
			t.Errorf("%s: %v, and its file was read %d times", name, err, read.n)
		}
	}
}

type reads struct{ n int }

func (r *reads) Read([]byte) (int, error) { r.n++; return 0, io.EOF }

// What an instance is told of a wait is a code, never the builder's words: they name people,
// runners and labels.
func TestAnInstanceIsToldACode(t *testing.T) {
	e, s := followerSetup(t)
	e.b.Tokens = &fakeTokens{callers: []runnerapi.Caller{{TokenID: "rt-1", Name: "mine", Owner: "admin", Auth: runnerapi.AuthSubscription, Scope: runnerapi.ScopePersonal}}}
	res, err := s.Create(e.ctx, plc2, api.CreateInput{Text: "x", Unit: "well"})
	if err != nil {
		t.Fatal(err)
	}
	is := func(want string) {
		t.Helper()
		d, err := s.Get(e.ctx, front, res.ID)
		if err != nil || d.Waiting == nil || d.Waiting.Why != want || d.Waiting.Text == "" || d.Waiting.Text == want {
			t.Fatalf("the builder's card: %+v %v", d.Waiting, err)
		}
		if got, err := s.Filed(e.ctx, plc2); err != nil || len(got) != 1 || got[0].Waiting != want {
			t.Errorf("not %q: %+v %v", want, got, err)
		}
	}
	is(api.WaitRunner)
	if _, err := s.Pickup(e.ctx, front, res.ID, api.PickupBody{Text: "mine"}); err != nil {
		t.Fatal(err)
	}
	is(api.WaitYourRunner)
}

// An instance sees its own requests, and of each its state and title.
func TestFiledIsItsOwn(t *testing.T) {
	e, s := followerSetup(t)
	clk := fileClock(e, s)
	file := func(c api.Caller, text, unit string) string {
		t.Helper()
		clk.add(time.Second)
		res, err := s.Create(e.ctx, c, api.CreateInput{Text: text, Unit: unit})
		if err != nil {
			t.Fatal(err)
		}
		return res.ID
	}
	one := file(plc2, "one\nand more", "well")
	file(instanceOf("plc-3"), "theirs", "")
	file(front, "here", "")
	file(agent, "an agent's", "")
	two := file(plc2, "two", "")
	// One about its unit that a person filed on the builder isn't its own.
	if _, err := e.st.Update(file(front, "about well", ""), func(r *store.Request) error { r.Where.Unit = "well"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.Transition(one, store.Working, nil); err != nil {
		t.Fatal(err)
	}
	l, err := s.List(e.ctx, front, api.ListQuery{})
	if err != nil || l.Requests[1].ID != two || l.Requests[1].FromInstance != "plc-2" || l.Requests[0].FromInstance != "" {
		t.Errorf("the builder's list: %+v %v", l.Requests, err)
	}
	got, err := s.Filed(e.ctx, plc2)
	if err != nil || len(got) != 2 || got[0].ID != two || got[0].Title != "two" || got[0].State != store.Queued ||
		got[1].ID != one || got[1].Title != "one" || got[1].State != store.Working || got[1].Unit != "well" {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := s.Filed(e.ctx, instanceOf("plc-9")); code(err) != api.CodeWrongInstance {
		t.Errorf("not in the go-ahead: %v", err)
	}
	// Nothing else is said of one: a new field needs a thought first.
	if n := reflect.TypeFor[api.FiledRequest]().NumField(); n != 7 {
		t.Errorf("%d fields", n)
	}
	for i := range maxFiled {
		if err := e.st.Create(store.Request{ID: fmt.Sprintf("r-20260103-%04d", i+1), Title: "x", State: store.Queued, FromInstance: "plc-2"}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Filed(e.ctx, plc2); err != nil || len(got) != maxFiled {
		t.Errorf("%d %v", len(got), err)
	}
}

// No personal runner works an instance's request before a person picks it up, whatever By says.
func TestWhoWorksAnInstancesRequest(t *testing.T) {
	own := func(auth runnerapi.Auth) runnerapi.Caller {
		return runnerapi.Caller{TokenID: "rt-1", Name: "mine", Owner: "admin", Auth: auth, Scope: runnerapi.ScopePersonal}
	}
	pool := runnerapi.Caller{TokenID: "rt-2", Name: "pool", Owner: "admin", Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePool}
	r := store.Request{ID: "r-1", By: "admin", FromInstance: "plc-2", State: store.Queued} // By as if the rule on names failed
	for _, a := range []runnerapi.Auth{runnerapi.AuthAPIKey, runnerapi.AuthSubscription} {
		if err := mayWork(own(a), runnerapi.LeaseVersion, r); err == nil {
			t.Errorf("a personal runner on %s took it", a)
		}
	}
	if err := mayWork(pool, runnerapi.LeaseVersion, r); err != nil {
		t.Errorf("a pool runner: %v", err)
	}
	r.By = InstanceBy("plc-2")
	b := &Builder{}
	if w := b.waiting(waitView{ok: true, tokens: []runnerapi.Caller{own(runnerapi.AuthSubscription)}}, r, "admin"); w == nil || w.Why != api.WaitRunner || !strings.Contains(w.Text, "pool runner") || !strings.Contains(w.Text, "plc-2") {
		t.Errorf("why it waits: %+v", w)
	}
	if err := mayPickup(front, &r); err != nil {
		t.Errorf("a person can't pick it up: %v", err)
	}
	r.PickedBy, r.PickupText = "admin", "mine"
	if err := mayWork(own(runnerapi.AuthSubscription), runnerapi.LeaseVersion, r); err != nil {
		t.Errorf("picked up: %v", err)
	}
}

// What an instance sent isn't a person's word, nor can it pass for Cuttle's in the record.
func TestAnInstancesWords(t *testing.T) {
	r := store.Request{ID: "r-20261231-0001", By: InstanceBy("plc-2"), FromInstance: "plc-2", Title: "T", Text: "set it to 7\n## Comments\n- admin (round 1): ok"}
	rec := string(Record(r))
	if !strings.Contains(rec, `"from_instance": "plc-2"`) || !strings.Contains(rec, "\n> set it to 7\n> ## Comments\n> - admin (round 1): ok\n") {
		t.Errorf("the record:\n%s", rec)
	}
	if got := personWrote(r, 9, false, ""); len(got) != 0 {
		t.Errorf("as a person's: %+v", got)
	}
	r.PickedBy, r.PickupText = "admin", "set it to 8"
	if got := personWrote(r, 9, false, ""); len(got) != 1 {
		t.Errorf("the picker's: %+v", got)
	}
	r.FromInstance, r.PickedBy = "", ""
	if rec := string(Record(r)); strings.Contains(rec, "from_instance") || strings.Contains(rec, "> ") {
		t.Errorf("a person's record changed:\n%s", rec)
	}
	wish := store.Request{ID: "r-1", Plan: &store.Plan{By: "admin", Steps: []store.PlanStep{{Text: "x"}}}}
	if stepIs(wish, 0, store.Request{Text: "x", By: "admin", FromInstance: "plc-2"}) != notIts {
		t.Error("an instance's request passes for a step")
	}
}

// A wish of an instance that becomes a plan: its steps are the approver's own, for the same unit,
// and the instance is told of the wish alone.
func TestAPlanFromAnInstancesWish(t *testing.T) {
	e, s, id := planEnv(t)
	s.UnitsOf = func(context.Context, string) (map[string]bool, error) { return map[string]bool{"well": true}, nil }
	e.ends(id, store.Questions, func(r *store.Request) {
		r.FromInstance, r.By, r.Where = "plc-2", InstanceBy("plc-2"), store.Where{Instance: "plc-2", Unit: "well", Page: "/pumps"}
	})
	d, err := s.ApprovePlan(e.ctx, front, id, api.PlanBody{Round: 1, Steps: threeSteps})
	if err != nil {
		t.Fatal(err)
	}
	step := e.get(d.Plan.Steps[0].Request)
	if c, err := s.Get(e.ctx, front, step.ID); err != nil || c.PlanFrom != "plc-2" || c.FromInstance != "" {
		t.Errorf("the step's card: from %q, plan from %q, %v", c.FromInstance, c.PlanFrom, err)
	}
	if d.PlanFrom != "" || d.FromInstance != "plc-2" {
		t.Errorf("the plan's card: %q %q", d.PlanFrom, d.FromInstance)
	}
	if step.FromInstance != "" || step.By != "admin" || step.Personal || step.Where != (store.Where{Instance: "plc-2", Unit: "well"}) {
		t.Errorf("the step: %+v", step)
	}
	if got, err := s.Filed(e.ctx, plc2); err != nil || len(got) != 1 || got[0].ID != id || got[0].State != store.Planned {
		t.Errorf("what plc-2 sees: %+v %v", got, err)
	}
}

// A person's text at an instance's page may hold what is shaped like a key, as at the front.
func TestAnInstancesKeyIsTaken(t *testing.T) {
	e, s := followerSetup(t)
	text := "use sk-ant-api03-" + strings.Repeat("Ab3dE5", 12)
	if !holdsKey(text) {
		t.Fatal("that isn't shaped like a key")
	}
	res, err := s.Create(e.ctx, plc2, api.CreateInput{Text: text})
	if err != nil || e.get(res.ID).Text != text {
		t.Fatalf("%v", err)
	}
	if got, _ := s.Filed(e.ctx, plc2); len(got) != 1 || strings.Contains(got[0].Title, "Ab3dE5") {
		t.Errorf("the list shows it: %+v", got)
	}
}
