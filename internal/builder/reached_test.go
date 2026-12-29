package builder

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
)

// A push that ends, by a person's stop or a refusal, is said to be what the git server says it
// is when asked. When it can't be asked, nothing says that it arrived, nor that it didn't.
func TestAnEndedPushIsWhatTheServerHas(t *testing.T) {
	sys, err := system.Parse([]byte("version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: b}]\nroles: [{role: builder, on: a}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	const pushed, not = "arrived", "not pushed"
	down := &LookError{Err: errors.New("no route to host")}
	for name, c := range map[string]struct {
		signs, before bool // before: an earlier try said that the go-ahead landed
		has           Reached
		err           error
		shown         store.State // after a stop; "" when it had all arrived
		say           []string
		never         []string
	}{
		"nothing":              {true, false, Reached{}, nil, store.ApplyFailed, []string{"merged here, not pushed: "}, []string{"known"}},
		"the go-ahead":         {true, false, Reached{GoAhead: true}, nil, store.Unconfirmed, []string{"Other instances can run this change already", "its main doesn't have"}, []string{not, "known"}},
		"all":                  {true, false, Reached{Main: true, GoAhead: true}, nil, "", []string{"Other instances can run this change already", "its main has the change"}, []string{not, "doesn't have"}},
		"main alone":           {true, false, Reached{Main: true}, nil, store.ApplyFailed, []string{"The git server's main has it, without a go-ahead"}, []string{not}},
		"no answer":            {true, false, Reached{}, down, store.Unconfirmed, []string{"It isn't known whether the git server has this change", "lift on b", "next approval", "a revert takes it back"}, []string{not, "already"}},
		"no answer, but told":  {true, true, Reached{}, down, store.Unconfirmed, []string{"Other instances can run this change already", "whether its main has the change isn't known"}, []string{not, "doesn't have"}},
		"no key, nothing":      {false, false, Reached{}, nil, store.ApplyFailed, []string{"merged here, not pushed: "}, []string{"known"}},
		"no key, main has it":  {false, false, Reached{Main: true}, nil, "", []string{"The git server's main has it: "}, []string{not, "go-ahead"}},
		"no key and no answer": {false, false, Reached{}, down, store.ApplyFailed, []string{"It isn't known whether the git server has it"}, []string{not, "ther instances"}},
	} {
		for _, stop := range []bool{true, false} {
			t.Run(name+map[bool]string{true: ", stopped", false: ", refused"}[stop], func(t *testing.T) {
				e, fr, ck := remoteEnv(t)
				e.b.Instance, e.b.System = "a", func(string) (*system.System, error) { return sys, nil }
				fr.signs, fr.ci = c.signs, []CIResult{{State: CIPass, Seen: true}}
				fr.pushMain = errors.New("dial tcp: i/o timeout")
				if c.before {
					fr.pushMain = &AnnouncedError{Why: "deny updating a hidden ref"}
				}
				id := toWaiting(t, e)
				ck.add(11 * time.Second)
				e.step()
				e.want(id, store.Applying)
				fr.reached, fr.reachedErr = c.has, c.err
				shown := c.shown
				if stop {
					r, err := e.b.Stop(e.ctx, id, "ana", api.StopBody{Phase: api.StopPush})
					if c.shown == "" {
						var no *store.WrongStateError
						if !errors.As(err, &no) {
							t.Fatalf("it ended, and the git server has it: %+v %v", r.Remote, err)
						}
						e.want(id, store.Applying)
						fr.pushMain = nil
						e.step() // at once, whatever the backoff was
						if r := e.want(id, store.Applied); !r.Remote.MainPushed {
							t.Errorf("%+v", r.Remote)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
				} else {
					fr.pushMain = &RefusedError{Why: "HTTP 403"}
					ck.add(time.Hour)
					e.step()
					if shown == "" {
						shown = map[bool]store.State{true: store.Unconfirmed, false: store.ApplyFailed}[c.signs]
					}
				}
				r := e.want(id, store.ApplyFailed)
				say := append(slices.Clone(c.say), map[bool]string{true: "stopped by ana", false: "HTTP 403"}[stop])
				for _, w := range say {
					if !strings.Contains(r.Remote.Detail, w) {
						t.Errorf("no %q in %q", w, r.Remote.Detail)
					}
				}
				for _, w := range append(c.never, pushed) {
					if strings.Contains(r.Remote.Detail, w) {
						t.Errorf("%q in %q", w, r.Remote.Detail)
					}
				}
				if r.Shown() != shown || r.Remote.MainPushed || r.Remote.NotKnown != (c.err != nil) || len(e.ap.calls) != 0 {
					t.Errorf("shown %s, want %s: %+v", r.Shown(), shown, r.Remote)
				}
				// It isn't tried again on the plant while nobody knows that the server has it, and it
				// can be reverted.
				if why, err := e.b.overtaken(e.ctx, r); err != nil || why == "" {
					t.Errorf("it may go onto the plant: %q %v", why, err)
				}
			})
		}
	}
}

// What a person reads when a push was refused, in full: what is known counts, a look that failed
// says why, and nothing tells them to wait for a server that has the change.
func TestTheCardOfAnEndedPush(t *testing.T) {
	sys, err := system.Parse([]byte("version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: b}]\nroles: [{role: builder, on: a}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	here, err := system.Parse([]byte("version: 1\ninstances: [{name: a}, {name: b}]\nassign: [{unit: lift, on: a}]\nroles: [{role: builder, on: a}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	moved := &RefusedError{Why: "someone changed main by hand", Diverged: true, Theirs: strings.Repeat("a", 40)}
	const back = "somebody who may change the git server's main has to put it back to a commit that Cuttle made"
	raw := errors.New("fatal: unable to access 'https://x/': tok-123")
	for name, c := range map[string]struct {
		sys    *system.System // nil: the change moves lift from a to b
		signs  bool
		push   error
		has    Reached
		looked error
		want   string
	}{
		"main was changed on top of it": {sys, true, &AnnouncedError{Why: "x", Refused: moved}, Reached{Main: true, GoAhead: true}, nil,
			"Other instances can run this change already (lift on b not confirmed): the git server took its go-ahead, and its main has the change. The next approval goes on from it. Before that, " + back +
				". A revert takes it back from the other instances. The push was refused: someone changed main by hand"},
		"the same, for a unit that leaves here": {nil, true, &AnnouncedError{Why: "x", Refused: moved}, Reached{Main: true, GoAhead: true}, nil,
			"Other instances can run this change already (lift on b not confirmed): the git server took its go-ahead, and its main has the change. The units here don't have it." +
				" They get it with the next approval. Before that, " + back +
				". A revert takes it back from the other instances. The push was refused: someone changed main by hand"},
		"the same, for a unit here": {here, true, &AnnouncedError{Why: "x", Refused: moved}, Reached{Main: true, GoAhead: true}, nil,
			"merged here. The git server has its go-ahead, which reaches no unit of another instance, and its main has the change. The push was refused: someone changed main by hand" +
				". The units get it with the next approval unless it is reverted. Before that, " + back},
		"the same without a key": {here, false, moved, Reached{Main: true}, nil,
			"merged here. The git server's main has it: someone changed main by hand. The units get it with the next approval unless it is reverted. Before that, " + back},
		"no answer after the go-ahead landed": {sys, true, &AnnouncedError{Why: "x", Refused: moved}, Reached{}, &LookError{Err: raw},
			"Other instances can run this change already (lift on b not confirmed): the git server took its go-ahead, and whether its main has the change isn't known, as it gave no answer." +
				" The next approval takes it there, once the git server lets main in; a revert takes it back from the other instances. The push was refused: someone changed main by hand"},
		"no answer": {sys, true, &RefusedError{Why: "HTTP 403"}, Reached{}, &LookError{Err: raw},
			"It isn't known whether the git server has this change, as it gave no answer. If it does, other instances can run it (lift on b not confirmed)." +
				" Once a push gets through again, the next approval takes the change everywhere, and a revert takes it back everywhere. The push was refused: HTTP 403"},
		"the look failed": {sys, true, &RefusedError{Why: "HTTP 403"}, Reached{}, &LookError{Why: "it took too long", Err: raw},
			"It isn't known whether the git server has this change, as that couldn't be looked at: it took too long. If it does, other instances can run it (lift on b not confirmed)." +
				" Once a push gets through again, the next approval takes the change everywhere, and a revert takes it back everywhere. The push was refused: HTTP 403"},
		"the look failed after main": {sys, true, &RefusedError{Why: "another key", Here: true}, Reached{Main: true}, &LookError{Why: "another key", Err: raw},
			"It isn't known whether the git server has the go-ahead of this change, which its main has, as that couldn't be looked at: another key. If it does, other instances can run it (lift on b not confirmed)." +
				" Once a push gets through again, the next approval takes the change everywhere, and a revert takes it back everywhere. The push was refused: another key"},
		"nobody says why it failed": {here, true, &RefusedError{Why: "HTTP 403"}, Reached{}, raw,
			"merged here. It isn't known whether the git server has it, as that couldn't be looked at: something failed on this machine, and Cuttle's log says what. The push was refused: HTTP 403" + staysOnMain},
	} {
		t.Run(name, func(t *testing.T) {
			e, fr, ck := remoteEnv(t)
			base, err := e.ws.Head(e.ctx)
			if err != nil {
				t.Fatal(err)
			}
			e.b.Instance, e.b.System = "a", func(at string) (*system.System, error) {
				switch {
				case c.sys != nil:
					return c.sys, nil
				case at == base:
					return here, nil
				}
				return sys, nil
			}
			fr.signs, fr.ci, fr.pushMain = c.signs, []CIResult{{State: CIPass, Seen: true}}, c.push
			fr.reached, fr.reachedErr = c.has, c.looked
			id := toWaiting(t, e)
			ck.add(11 * time.Second)
			e.step()
			r := e.want(id, store.ApplyFailed)
			if r.Remote.Detail != c.want {
				t.Errorf("the card:\n%s\nwant:\n%s", r.Remote.Detail, c.want)
			}
			if told := c.has.GoAhead || errors.As(c.push, new(*AnnouncedError)); r.Remote.Announced != told {
				t.Errorf("announced: %v", r.Remote.Announced)
			}
		})
	}
}
