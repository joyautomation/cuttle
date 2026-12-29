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
	down := errors.New("no route to host")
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
