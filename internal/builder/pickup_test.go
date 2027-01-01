package builder

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/store"
)

// TestMayTakeScopes is the owner and scope rules as a table:
// scope × mode × whose request, who picked it up, and whose words it
// carries.
func TestMayTakeScopes(t *testing.T) {
	sub, key := runnerapi.AuthSubscription, runnerapi.AuthAPIKey
	personal, pool := runnerapi.ScopePersonal, runnerapi.ScopePool
	adminSub := runnerapi.Caller{Name: "desk", Owner: "admin", Auth: sub}                   // from before scopes: personal
	adminSubP := runnerapi.Caller{Name: "desk", Owner: "admin", Auth: sub, Scope: personal} // as add issues it now
	adminKeyP := runnerapi.Caller{Name: "desk", Owner: "admin", Auth: key, Scope: personal} // a personal API-key runner
	poolOld := runnerapi.Caller{Name: "box", Owner: "admin", Auth: key}                     // from before scopes: pool
	poolNew := runnerapi.Caller{Name: "box", Owner: "admin", Auth: key, Scope: pool}
	subPool := runnerapi.Caller{Name: "bad", Owner: "admin", Auth: sub, Scope: pool} // never issued; takes nothing
	badScope := runnerapi.Caller{Name: "bad", Owner: "admin", Auth: key, Scope: "team"}
	noOwner := runnerapi.Caller{Name: "x", Auth: key, Scope: personal}

	own := store.Request{ID: "r-own", By: "admin"}
	bobs := store.Request{ID: "r-bob", By: "bob"}
	ownPersonal := store.Request{ID: "r-op", By: "admin", Personal: true}
	bobsPersonal := store.Request{ID: "r-bp", By: "bob", Personal: true}
	picked := store.Request{ID: "r-pick", By: "bob", PickedBy: "admin", PickupText: "mine"}
	pickedCarol := store.Request{ID: "r-carol", By: "bob", PickedBy: "carol", PickupText: "carol's"}
	svc := store.Request{ID: "r-svc", By: ServiceBy("reef"), Service: "reef"}
	svcPicked := store.Request{ID: "r-svcp", By: ServiceBy("reef"), Service: "reef", PickedBy: "admin"}
	ownAnswers := store.Request{ID: "r-oa", By: "admin", Answers: []store.Answer{{By: "admin"}}, Comments: []store.Comment{{By: "admin"}}}
	bobAnswer := store.Request{ID: "r-ba", By: "admin", Answers: []store.Answer{{By: "admin"}, {By: "bob"}}}
	oldAnswer := store.Request{ID: "r-na", By: "admin", Answers: []store.Answer{{By: ""}}}
	bobComment := store.Request{ID: "r-bc", By: "admin", Comments: []store.Comment{{By: "bob"}}}
	pickedBobComment := store.Request{ID: "r-pbc", By: "bob", PickedBy: "admin", Comments: []store.Comment{{By: "bob"}}}

	for _, c := range []struct {
		c      runnerapi.Caller
		leases int
		r      store.Request
		ok     bool
	}{
		// A personal runner: its owner's own requests, in its owner's
		// words only.
		{adminSub, 0, own, true},
		{adminSubP, 2, own, true},
		{adminKeyP, 0, own, true},
		{adminSubP, 2, bobs, false},
		{adminKeyP, 2, bobs, false},
		{adminSubP, 2, ownAnswers, true},
		{adminSubP, 2, bobAnswer, false},
		{adminKeyP, 2, bobAnswer, false},
		{adminSubP, 2, oldAnswer, false}, // D3: an answer with no by is no one's own
		{adminSubP, 2, bobComment, false},
		{noOwner, 2, own, false},
		{noOwner, 2, store.Request{ID: "r-e"}, false},
		// ... plus a shared request its owner picked up, and no other.
		{adminSubP, 2, picked, true},
		{adminSub, 2, picked, true},
		{adminSubP, 0, picked, false}, // a runner that reads no picked_by
		{adminKeyP, 0, picked, true},  // an API-key lease carries no by
		{adminSubP, 2, pickedCarol, false},
		{adminSubP, 2, pickedBobComment, false},
		// Never a service's request, picked up or not.
		{adminSubP, 2, svc, false},
		{adminKeyP, 2, svc, false},
		{adminSubP, 2, svcPicked, false},
		{adminKeyP, 2, svcPicked, false},
		// A pool runner: anyone's, but not one a person picked up.
		{poolOld, 0, own, true},
		{poolOld, 0, bobs, true},
		{poolNew, 2, bobAnswer, true},
		{poolNew, 2, svc, true},
		// Nor one its requester keeps for their own runner.
		{poolOld, 0, ownPersonal, false},
		{poolNew, 2, ownPersonal, false},
		{adminSubP, 2, ownPersonal, true},
		{adminSub, 0, ownPersonal, true}, // by == owner: an older runner works it too
		{adminKeyP, 0, ownPersonal, true},
		{adminSubP, 2, bobsPersonal, false},
		{adminKeyP, 2, bobsPersonal, false},
		{poolOld, 0, picked, false},
		{poolNew, 2, pickedCarol, false},
		// A scope its mode doesn't allow takes nothing.
		{subPool, 2, own, false},
		{subPool, 2, picked, false},
		{badScope, 2, own, false},
		{runnerapi.Caller{Owner: "admin", Auth: "other"}, 2, own, false},
	} {
		if err := mayTake(c.c, c.leases, c.r, labelMap{}); (err == nil) != c.ok {
			t.Errorf("%s (%s, %q) leases %d on %s: %v, want ok=%v", c.c.Name, c.c.Auth, c.c.Scope, c.leases, c.r.ID, err, c.ok)
		}
	}
}

// TestBriefPickedUp: a picked-up round is worked from the picker's words
// alone: none of the requester's text, nor their attachments' names.
// The record keeps both, and who picked it up.
func TestBriefPickedUp(t *testing.T) {
	now := time.Now()
	r := store.Request{ID: "r-20261214-0001", Title: "bob's title", Text: "BOB-TEXT-CANARY", By: "bob",
		Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/BOB-PAGE-CANARY", Element: "BOB-ELEMENT-CANARY",
			File: "BOB-WHERE-FILE-CANARY", Query: "?BOB-QUERY-CANARY"},
		Attachments: []store.Attachment{{ID: "a1", Name: "BOB-FILE-CANARY.png", Kind: "image"}},
		PickedBy:    "admin", PickedAt: &now, PickupText: "add a trip, in admin's words",
		Rounds: []store.Round{{N: 1, Kind: store.RoundFirst}}}
	b := Brief(r, r.Rounds[0], "", "", false, false, false, true)
	if strings.Contains(b, "BOB-") || !strings.Contains(b, "add a trip, in admin's words") || strings.Contains(b, "Attachments") ||
		!strings.Contains(b, "instance dev-1, unit lift") {
		t.Errorf("brief:\n%s", b)
	}
	if w := forRound(r).Where; w != (store.Where{Instance: "dev-1", Unit: "lift"}) {
		t.Errorf("a picked-up round's where: %+v", w)
	}
	rec := string(Record(r))
	if !strings.Contains(rec, `"picked_by": "admin"`) || !strings.Contains(rec, "BOB-TEXT-CANARY") || !strings.Contains(rec, "## Picked up by admin\n\nadd a trip, in admin's words") {
		t.Errorf("record:\n%s", rec)
	}
	r.PickedBy = ""
	if b := Brief(r, r.Rounds[0], "", "", false, false, false, true); !strings.Contains(b, "BOB-TEXT-CANARY") || !strings.Contains(b, "BOB-FILE-CANARY") ||
		!strings.Contains(b, "BOB-ELEMENT-CANARY") {
		t.Errorf("an unpicked brief lost the request's own words:\n%s", b)
	}
}

func asUser(u string) api.Caller { return api.Caller{User: u, From: authz.Front} }

// TestPickupRules: who may
// pick up, when, and what changes once it is picked up.
func TestPickupRules(t *testing.T) {
	e, s := svcSetup(t, `if echo "$BRIEF" | grep -q "A: latch it"; then
`+editLift+`else
printf -- '- Latch the trip?\n' > QUESTIONS.md
echo "## Summary"; echo "Asked."
fi
`)
	admin, bob, carol := asUser("admin"), asUser("bob"), asUser("carol")
	mk := func(by string) string {
		r, err := e.st.CreateNew(store.Request{Title: "x", Text: "BOB-TEXT-CANARY", By: by, State: store.Queued,
			Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/"}})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	id := mk("bob")
	body := api.PickupBody{Text: "latch the trip, as admin says"}

	// Refusals before any pickup.
	if _, err := s.Pickup(e.ctx, bob, id, body); code(err) != api.CodeWrongState {
		t.Errorf("bob picks up his own: %v", err)
	}
	if _, err := s.Pickup(e.ctx, admin, id, api.PickupBody{Text: " \n"}); code(err) != api.CodeValidation {
		t.Errorf("no text: %v", err)
	}
	if _, err := s.Pickup(e.ctx, api.Caller{From: authz.Front}, id, body); code(err) != api.CodeUnauthenticated {
		t.Errorf("no user: %v", err)
	}
	if _, err := s.Pickup(e.ctx, api.Caller{User: "admin", From: authz.Unit, Unit: "lift"}, id, body); code(err) != api.CodeForbidden {
		t.Errorf("from a unit page: %v", err)
	}
	if _, err := s.Pickup(e.ctx, admin, "r-20990101-0001", body); code(err) != api.CodeNotFound {
		t.Errorf("a missing request: %v", err)
	}
	if _, err := s.Drop(e.ctx, admin, id); code(err) != api.CodeWrongState {
		t.Errorf("drop of an unpicked request: %v", err)
	}
	if _, err := s.Drop(e.ctx, api.Caller{User: "admin", From: authz.Unit, Unit: "lift"}, id); code(err) != api.CodeForbidden {
		t.Errorf("drop from a unit page: %v", err)
	}

	// admin picks it up; carol can't, and can't drop it.
	d, err := s.Pickup(e.ctx, admin, id, body)
	if err != nil || d.Request.PickedBy != "admin" || d.Request.PickupText != body.Text || d.Request.PickedAt == nil {
		t.Fatalf("pickup: %+v %v", d.Request, err)
	}
	if _, err := s.Pickup(e.ctx, carol, id, api.PickupBody{Text: "mine"}); code(err) != api.CodeWrongState {
		t.Errorf("a second pickup: %v", err)
	}
	if _, err := s.Drop(e.ctx, carol, id); code(err) != api.CodeForbidden {
		t.Errorf("carol drops admin's pick: %v", err)
	}
	if r := e.get(id); r.PickedBy != "admin" {
		t.Fatalf("carol's drop changed it: picked by %q", r.PickedBy)
	}

	// A pool runner skips it; a subscription runner that reads no
	// picked_by skips it; admin's own does, at leases 2.
	e.run.c = runnerapi.Caller{TokenID: "rt-pool", Name: "pool", Owner: "admin", Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePool}
	if l, err := e.run.take(e.ctx); l != nil || err != nil {
		t.Fatalf("a pool runner took a picked-up request: %+v %v", l, err)
	}
	e.run.c = runnerapi.Caller{TokenID: "rt-sub", Name: "desk", Owner: "admin", Auth: runnerapi.AuthSubscription}
	if l, err := e.run.take(e.ctx); l != nil || err != nil {
		t.Fatalf("an old subscription runner took it: %+v %v", l, err)
	}
	e.run.leases = runnerapi.LeaseVersion
	e.step()
	r := e.want(id, store.Questions)
	if r.Rounds[0].Runner != "desk" {
		t.Errorf("round 1 ran on %q", r.Rounds[0].Runner)
	}
	var job runnerapi.Job
	jb, err := os.ReadFile(filepath.Join(e.b.roundDir(id, 1), "job.json"))
	if err != nil || json.Unmarshal(jb, &job) != nil || job.By != "bob" || job.Owner != "admin" || job.PickedBy != "admin" || job.Scope != runnerapi.ScopePersonal {
		t.Errorf("job.json: %s %v", jb, err)
	}
	brief, _ := os.ReadFile(filepath.Join(e.b.roundDir(id, 1), "brief.md"))
	if strings.Contains(string(brief), "BOB-TEXT-CANARY") || !strings.Contains(string(brief), body.Text) {
		t.Errorf("brief:\n%s", brief)
	}

	// Its questions go to admin: bob can't answer, nor drop it.
	qa := api.AnswerBody{Answers: []api.QA{{Q: "Latch the trip?", A: "latch it"}}}
	if _, err := s.Answer(e.ctx, bob, id, qa); code(err) != api.CodeForbidden {
		t.Errorf("bob answers admin's pick: %v", err)
	}
	if _, err := s.Drop(e.ctx, admin, id); code(err) != api.CodeWrongState {
		t.Errorf("drop while in questions: %v", err)
	}
	if _, err := s.Answer(e.ctx, admin, id, qa); err != nil {
		t.Fatalf("admin answers: %v", err)
	}
	if r := e.get(id); len(r.Answers) != 1 || r.Answers[0].By != "admin" {
		t.Errorf("answers %+v", r.Answers)
	}
	e.step()
	r = e.want(id, store.Review)
	l := r.Latest()
	ab := api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree}

	// In review: the requester can't approve (he may reject:
	// TestRequesterTakesItBack); only the picker comments.
	if _, err := s.Approve(e.ctx, bob, id, ab); code(err) != api.CodeForbidden {
		t.Errorf("bob approves admin's pick: %v", err)
	}
	if _, err := s.Comment(e.ctx, carol, id, api.CommentBody{Text: "CAROL-CANARY"}); code(err) != api.CodeForbidden {
		t.Errorf("carol comments on admin's pick: %v", err)
	}
	if r := e.want(id, store.Review); r.Decision != nil || len(r.Comments) != 0 {
		t.Errorf("changed: %+v %+v", r.Decision, r.Comments)
	}
	// admin's own comment queues it again; it has rounds now, so admin
	// can't drop it back to the pool (nor to bob's runner).
	if _, err := s.Comment(e.ctx, admin, id, api.CommentBody{Text: "also log it"}); err != nil {
		t.Fatal(err)
	}
	if r := e.want(id, store.Queued); r.Lease != nil || len(r.Rounds) == 0 {
		t.Fatalf("after the comment: %+v", r)
	}
	if _, err := s.Drop(e.ctx, admin, id); code(err) != api.CodeWrongState {
		t.Errorf("drop after a round: %v", err)
	}
	e.step()
	r = e.want(id, store.Review)
	l = r.Latest()
	ab = api.ApproveBody{Round: l.N, Commit: l.Commit, Tree: l.Tree}
	// Anyone else approves as for any request admin filed.
	if _, err := s.Approve(e.ctx, carol, id, ab); err != nil {
		t.Errorf("carol approves: %v", err)
	}
	if r := e.get(id); r.Decision == nil || r.Decision.By != "carol" {
		t.Errorf("decision %+v", r.Decision)
	}

	// Pickup needs a queued request that no one has worked yet, not a
	// service's and not a revert.
	if _, err := s.Pickup(e.ctx, carol, id, body); code(err) != api.CodeWrongState {
		t.Errorf("pickup of an approved request: %v", err)
	}
	sid, err := e.st.CreateNew(store.Request{Title: "x", Text: "x", By: ServiceBy("reef"), Service: "reef", State: store.Queued,
		Where: store.Where{Instance: "dev-1", Page: "/"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pickup(e.ctx, admin, sid.ID, body); code(err) != api.CodeWrongState {
		t.Errorf("pickup of a service's request: %v", err)
	}
	rv, err := e.st.CreateNew(store.Request{Title: "x", Text: "x", By: "bob", RevertOf: store.Reverts(id), State: store.Queued,
		Where: store.Where{Instance: "dev-1", Page: "/"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pickup(e.ctx, admin, rv.ID, body); code(err) != api.CodeWrongState {
		t.Errorf("pickup of a revert: %v", err)
	}
	// bob's request, worked by a pool runner: in review it can't be
	// picked up, nor once a comment queues it again (it has rounds).
	for _, x := range []string{sid.ID, rv.ID} { // out of the pool's way
		if _, err := e.st.Transition(x, store.Rejected, func(r *store.Request) error {
			r.Decision = &store.Decision{Kind: store.Reject, By: "admin", At: time.Now()}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Rejected before any round: no rounds, no lease, still not queued.
	gone := mk("bob")
	if _, err := s.Reject(e.ctx, bob, gone, api.RejectBody{Reason: "never mind"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pickup(e.ctx, admin, gone, body); code(err) != api.CodeWrongState {
		t.Errorf("pickup of a rejected request: %v", err)
	}
	worked := mk("bob")
	e.run.c = runnerapi.Caller{TokenID: "rt-pool", Name: "pool", Owner: "admin", Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePool}
	for i := 0; i < 5 && e.get(worked).State == store.Queued; i++ {
		e.step()
	}
	if r := e.get(worked); r.State != store.Questions {
		all, _ := e.st.List()
		for _, x := range all {
			t.Logf("%s %s by %s picked %q", x.ID, x.State, x.By, x.PickedBy)
		}
		t.Fatalf("worked is %s", r.State)
	}
	if _, err := s.Pickup(e.ctx, admin, worked, body); code(err) != api.CodeWrongState {
		t.Errorf("pickup in questions: %v", err)
	}
	if _, err := s.Answer(e.ctx, bob, worked, qa); err != nil {
		t.Fatal(err)
	}
	if r := e.want(worked, store.Queued); len(r.Rounds) == 0 || r.Lease != nil {
		t.Fatalf("worked: %+v", r)
	}
	if _, err := s.Pickup(e.ctx, admin, worked, body); code(err) != api.CodeWrongState {
		t.Errorf("pickup of a queued request with rounds: %v", err)
	}
}

// TestRequesterTakesItBack: someone picks up bob's
// request and works it no further. Bob drops the pick before a round, and
// rejects it before and after one; carol, neither picker nor requester,
// can't drop it.
func TestRequesterTakesItBack(t *testing.T) {
	e, s := svcSetup(t, editLift)
	bob, mallory, carol := asUser("bob"), asUser("mallory"), asUser("carol")
	mk := func() string {
		r, err := e.st.CreateNew(store.Request{Title: "x", Text: "BOB-TEXT", By: "bob", State: store.Queued,
			Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/"}})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	pick := func(id string) {
		t.Helper()
		if _, err := s.Pickup(e.ctx, mallory, id, api.PickupBody{Text: "mine now"}); err != nil {
			t.Fatalf("mallory picks up: %v", err)
		}
	}

	// Before a round: carol can't drop it, bob can.
	id := mk()
	pick(id)
	if _, err := s.Drop(e.ctx, carol, id); code(err) != api.CodeForbidden {
		t.Errorf("carol drops mallory's pick: %v", err)
	}
	d, err := s.Drop(e.ctx, bob, id)
	if err != nil {
		t.Fatalf("bob drops mallory's pick: %v", err)
	}
	if r := e.want(id, store.Queued); r.PickedBy != "" || r.PickedAt != nil || r.PickupText != "" || d.Request.PickedBy != "" {
		t.Errorf("after bob's drop: %+v", r)
	}

	// Before a round: bob rejects it.
	id2 := mk()
	pick(id2)
	if _, err := s.Reject(e.ctx, bob, id2, api.RejectBody{Reason: "not that"}); err != nil {
		t.Fatalf("bob rejects mallory's pick before a round: %v", err)
	}
	if r := e.want(id2, store.Rejected); r.Decision == nil || r.Decision.By != "bob" {
		t.Errorf("decision %+v", r.Decision)
	}
	// Rejected before any round: no rounds and no lease, but not queued,
	// so no one can drop the pick.
	for _, c := range []api.Caller{bob, mallory} {
		if _, err := s.Drop(e.ctx, c, id2); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "only a request no runner has worked yet") {
			t.Errorf("%s drops a rejected pick: %v", c.User, err)
		}
	}
	if r := e.get(id2); r.PickedBy != "mallory" || r.State != store.Rejected {
		t.Errorf("after the drops: picked by %q, %s", r.PickedBy, r.State)
	}

	// After a round on mallory's runner: drop is closed to everyone, and
	// bob rejects it.
	if _, err := e.st.Transition(id, store.Rejected, func(r *store.Request) error { // out of the way
		r.Decision = &store.Decision{Kind: store.Reject, By: "admin", At: time.Now()}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	id3 := mk()
	pick(id3)
	e.run.c = runnerapi.Caller{TokenID: "rt-m", Name: "mdesk", Owner: "mallory", Auth: runnerapi.AuthSubscription}
	e.run.leases = runnerapi.LeaseVersion
	for i := 0; i < 5 && e.get(id3).State == store.Queued; i++ { // the rejects' records go first
		e.step()
	}
	r := e.want(id3, store.Review)
	if len(r.Rounds) != 1 || r.Rounds[0].Runner != "mdesk" {
		t.Fatalf("rounds %+v", r.Rounds)
	}
	for _, c := range []api.Caller{bob, mallory} {
		if _, err := s.Drop(e.ctx, c, id3); code(err) != api.CodeWrongState || !strings.Contains(err.Error(), "a round has run: reject it and file it again") {
			t.Errorf("%s drops after a round: %v", c.User, err)
		}
	}
	if _, err := s.Reject(e.ctx, bob, id3, api.RejectBody{Reason: "not that"}); err != nil {
		t.Fatalf("bob rejects mallory's pick after a round: %v", err)
	}
	if r := e.want(id3, store.Rejected); r.Decision == nil || r.Decision.By != "bob" {
		t.Errorf("decision %+v", r.Decision)
	}
}

// TestDropGoesBackToThePool: the picker drops it, and a pool runner takes
// it with the requester's own words again.
func TestDropGoesBackToThePool(t *testing.T) {
	e, s := svcSetup(t, editLift)
	r, err := e.st.CreateNew(store.Request{Title: "x", Text: "BOB-TEXT", By: "bob", State: store.Queued,
		Where: store.Where{Instance: "dev-1", Unit: "lift", Page: "/"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pickup(e.ctx, asUser("admin"), r.ID, api.PickupBody{Text: "mine"}); err != nil {
		t.Fatal(err)
	}
	e.run.c = runnerapi.Caller{TokenID: "rt-pool", Name: "pool", Owner: "admin", Auth: runnerapi.AuthAPIKey}
	if l, err := e.run.take(e.ctx); l != nil || err != nil {
		t.Fatalf("a pool runner took it while picked: %+v %v", l, err)
	}
	d, err := s.Drop(e.ctx, asUser("admin"), r.ID)
	if err != nil || d.Request.PickedBy != "" || d.Request.PickupText != "" || d.Request.PickedAt != nil {
		t.Fatalf("drop: %+v %v", d.Request, err)
	}
	e.step()
	x := e.want(r.ID, store.Review)
	if x.Rounds[0].Runner != "pool" {
		t.Errorf("ran on %q", x.Rounds[0].Runner)
	}
	brief, _ := os.ReadFile(filepath.Join(e.b.roundDir(r.ID, 1), "brief.md"))
	if !strings.Contains(string(brief), "BOB-TEXT") {
		t.Errorf("brief:\n%s", brief)
	}
}

// The owner's own request: a comment by someone else sends it to a
// pool runner; the owner's personal runner never gets it.
func TestOthersCommentMakesItPoolOnly(t *testing.T) {
	e, s := svcSetup(t, editLift)
	id := e.create("trip", "lift")
	e.run.c = runnerapi.Caller{TokenID: "rt-sub", Name: "desk", Owner: "admin", Auth: runnerapi.AuthSubscription, Scope: runnerapi.ScopePersonal}
	e.run.leases = runnerapi.LeaseVersion
	e.step()
	e.want(id, store.Review)
	if _, err := s.Comment(e.ctx, asUser("bob"), id, api.CommentBody{Text: "BOB-COMMENT"}); err != nil {
		t.Fatal(err)
	}
	if l, err := e.run.take(e.ctx); l != nil || err != nil {
		t.Fatalf("admin's subscription runner took a request carrying bob's comment: %+v %v", l, err)
	}
	e.want(id, store.Queued)
	e.run.c = runnerapi.Caller{TokenID: "rt-pool", Name: "pool", Owner: "admin", Auth: runnerapi.AuthAPIKey, Scope: runnerapi.ScopePool}
	e.step()
	if r := e.want(id, store.Review); r.Latest().Runner != "pool" {
		t.Errorf("round 2 ran on %q", r.Latest().Runner)
	}
}
