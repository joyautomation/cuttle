package builder

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/joyautomation/reef/internal/system"
)

// The signed go-ahead says who builds, and only without one the role in the file does. A change can leave the role
// or give it to the one that builds.
func TestWhoseRoleAChangeMayName(t *testing.T) {
	t.Parallel()
	sys := func(instances, on string) *system.System {
		s, err := system.Parse([]byte("version: 1\ninstances: [" + instances + "]\nroles: [{role: builder, on: " + on + "}]\n"))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	const abc = "{name: a}, {name: b}, {name: c}"
	const promote = "a person does that with promote"
	for name, c := range map[string]struct {
		me, leader, was string
		next            *system.System
		want            string
	}{
		"no go-ahead, it stays":                  {"a", "", "a", sys(abc, "a"), ""},
		"no go-ahead, it goes":                   {"a", "", "a", sys(abc, "b"), "could not start again"},
		"no go-ahead, and the file never had it": {"b", "", "a", sys(abc, "a"), "could not start again"},
		"it signs, it stays":                     {"a", "a", "a", sys(abc, "a"), ""},
		"it signs, it goes":                      {"a", "a", "a", sys(abc, "b"), promote},
		"promoted, it stays with the old one":    {"b", "b", "a", sys(abc, "a"), ""},
		"promoted, it is put right":              {"b", "b", "a", sys(abc, "b"), ""},
		"promoted, it goes to a third one":       {"b", "b", "a", sys(abc, "c"), promote},
		"put right, and taken back":              {"b", "b", "b", sys(abc, "a"), promote},
		"promoted, and taken out":                {"b", "b", "a", sys("{name: a}, {name: c}", "a"), `no instance is named "b"`},
		"replaced, whatever the file says":       {"a", "b", "a", sys(abc, "a"), "b is the builder now"},
	} {
		b := &Builder{Instance: c.me, Leader: func(context.Context) (string, error) { return c.leader, nil },
			System: func(commit string) (*system.System, error) {
				if commit == "base" {
					return sys(abc, c.was), nil
				}
				return c.next, nil
			}}
		why, err := b.wouldStrand(t.Context(), "base", "next")
		if err != nil || (why == "") != (c.want == "") || !strings.Contains(why, c.want) {
			t.Errorf("%s: %q %v, want %q", name, why, err, c.want)
		}
	}
	b := &Builder{Instance: "a", Leader: func(context.Context) (string, error) { return "", errors.New("the disk") },
		System: func(string) (*system.System, error) { return sys(abc, "a"), nil }}
	if why, err := b.wouldStrand(t.Context(), "base", "next"); err == nil {
		t.Errorf("who builds isn't known: %q and no error", why)
	}
}
