package remote

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/goahead"
	"github.com/joyautomation/cuttle/internal/rollout"
)

// may says which instances a push may bring to its version. The others stay where they are.
type may func(instance string) bool

func everyone(string) bool { return true }

// Who says which instances may have the version commit now, in a go-ahead that follows last. That can be
// another one than its caller saw last: a push whose answer was lost may have landed since. It is asked under
// the lock of a push, so it must not call the Remote. An error: that isn't known, and nothing is signed.
type Who func(ctx context.Context, commit string, last rollout.Landed) (func(instance string) bool, error)

// landed is k for those who follow a change from one instance to the next.
func (k known) landed() rollout.Landed {
	l := rollout.Landed{Term: k.rec.Term, Number: k.rec.Number, Hash: k.hash, Commits: map[string]string{}}
	for _, i := range k.rec.Instances {
		l.Commits[i.Name] = i.Commit
	}
	return l
}

// Order has every go-ahead ask who before it brings an instance to a version: a push of main, and the
// looks at a start and before a change. Without it every instance may have what is on main. It is called
// after Sign and before the first push.
func (r *Remote) Order(who Who) { r.sign.who = who }

// mayHave is who's answer for commit, in a go-ahead that follows last.
func (s *signing) mayHave(ctx context.Context, commit string, last known) (may, error) {
	if s.who == nil {
		return everyone, nil
	}
	to, err := s.who(ctx, commit, last.landed())
	if err == nil && to == nil {
		err = errors.New("remote: nobody said which instances may have " + commit)
	}
	return to, err
}

// targets is the one place that says which version a go-ahead has each instance run: last is the
// one that landed, commit the version that is pushed, and instances those that commit declares.
//
//   - One that to has, or that last doesn't name, gets commit. A new one can't be named at a
//     version from before it.
//   - Any other keeps what last says of it, to the letter.
//   - One that commit takes out keeps its version until no other instance has an older one, and to
//     has it: left out, it looks at every version in the go-ahead, and refuses it if one of them declares it.
//
// nil: none of them may have commit, or had it before, so nothing is signed for it, not even for one that is
// new. The first go-ahead of all has everybody at commit, as nobody has another version to keep.
//
// An instance at commit has no Files yet: next fills them in.
func targets(last known, commit string, instances []string, to may) []goahead.Instance {
	var all []goahead.Instance
	held, some := false, last.oid == ""
	for _, n := range instances {
		i, ok := last.rec.For(n)
		some = some || to(n) || i.Commit == commit
		if !ok || to(n) || i.Commit == commit {
			i = goahead.Instance{Name: n, Commit: commit}
		} else {
			held = true
		}
		all = append(all, i)
	}
	if !some {
		return nil
	}
	var out []goahead.Instance // those that commit takes out
	for _, i := range last.rec.Instances {
		if !slices.Contains(instances, i.Name) {
			out = append(out, i)
			held = held || !to(i.Name)
		}
	}
	if held {
		all = append(all, out...)
	}
	slices.SortFunc(all, func(a, b goahead.Instance) int { return strings.Compare(a.Name, b.Name) })
	return all
}

// anyAt reports whether any of the instances has the version commit.
func anyAt(all []goahead.Instance, commit string) bool {
	return slices.ContainsFunc(all, func(i goahead.Instance) bool { return i.Commit == commit })
}

// parents are those of the go-ahead that names all and follows last: last first, for whoever
// goes back over the ones before, then each version once, so that one fetch brings them all.
func parents(last known, commit string, all []goahead.Instance) []string {
	var p []string
	if last.oid != "" {
		p = append(p, last.oid)
	}
	p = append(p, commit)
	for _, i := range all {
		if !slices.Contains(p, i.Commit) {
			p = append(p, i.Commit)
		}
	}
	return p
}
