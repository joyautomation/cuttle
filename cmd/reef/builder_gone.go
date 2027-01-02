package main

// reef builder catch-up --server-gone: a builder from a copy whose git server is gone for good.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/system"
)

// serverGone has a person say of each unit here that it runs nowhere else, and saves that as the new marker: so it holds for
// this copy alone, and a git server that is heard later decides again. All units or none: serve has no way to keep one down
// that system.yaml wants here, over its restarts and each later apply.
func serverGone(ctx context.Context, o catchUpOpts, repo *gitws.Repo, repoDir, state, head string, stdin io.Reader, w io.Writer) error {
	own, keys, reader, err := askedWith(o, repoDir, state)
	if err != nil {
		return err
	}
	mark, name := follow.OpenRepoMark(repoDir, state), own.Builder
	why := mark.Copied()
	if why != "" {
		why = "the repo is from a copy: " + why
	} else if f, err := mark.Floor(); err == nil && f != "" && !repo.Holds(ctx, head, f) { // serve starts nothing then
		why = "main here, " + head + ", doesn't have " + f + ", the oldest version to start on since the last catch-up"
	}
	if why == "" {
		return errors.New("nothing here shows that the repo is from a copy, so reef serve starts the units also without the git server. Nothing was changed")
	}
	silent, doubt, err := reader.Gone(ctx)
	if err != nil {
		return err
	}
	refs, err := repo.GoRefs(ctx)
	if err != nil {
		return err
	}
	if refs["go"] != "" { // another instance's key would list its units
		rec, sig, err := repo.ReadGoAhead(ctx, refs["go"])
		if err != nil {
			return err
		}
		if x, err := keys.Open(rec, sig); err != nil {
			return fmt.Errorf("the go-ahead saved here doesn't hold with the keys given: %w", err)
		} else if x.Key != own.ID() {
			return fmt.Errorf("the last go-ahead here is signed with another key, of %s: give this builder's own with --signing-key", x.Builder)
		}
	}
	if names, err := repo.InstancesAt(ctx, head); err != nil {
		return err
	} else if !slices.Contains(names, name) {
		return fmt.Errorf("--signing-key is the key of %s, and system.yaml has no such instance", name)
	}
	last, err := remote.Saved(ctx, repo)
	if err != nil {
		return err
	}
	if err := overtaken(ctx, repo, state, head); err != nil {
		return err
	}
	on, units, err := startsWithout(ctx, repo, state, name, head, heldFloor(ctx, repo, mark, head), silent == remote.Empty)
	if err != nil {
		return err
	}
	date, err := repo.Date(ctx, on)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "instance: %s\n%s\nthe git server %s is gone: %s\n", name, why, o.remote, printable(silent))
	if last.Number > 0 {
		fmt.Fprintf(w, "the last go-ahead known here: number %d of %s\n", last.Number, last.At)
	}
	if last.Builder != "" && last.Builder != name {
		fmt.Fprintf(w, "%s was made the builder since. This instance can follow it instead (see \"Make it the builder, when the builder is lost\" in docs/Git-server.md).\n", last.Builder)
	}
	fmt.Fprintf(w, "version:  %s of %s. The units here start on it. What was approved after the copy was made is lost.\n", on, date)
	fmt.Fprintf(w, "units:    %s\n", strings.Join(units, ", "))
	for _, i := range last.Instances { // it can be newer than the version: a catch-up that was cut off had taken it over
		data, err := repo.File(ctx, i.Commit, "system.yaml", 1<<20)
		if err != nil || i.Name == name {
			continue
		}
		if sys, err := system.Parse(data); err == nil {
			for _, u := range sys.UnitsOn(i.Name) {
				if slices.Contains(units, u) {
					fmt.Fprintf(w, "THE LAST GO-AHEAD KNOWN HERE HAS %s ON %s: look there first.\n", u, i.Name)
				}
			}
		}
	}
	fmt.Fprintln(w, "\nSince that version a unit can have moved to another instance. If one still runs there, or on a machine that ran as this one,\n"+
		"two controllers will drive the same outputs. Look at each instance that there is. If you are in doubt about one unit, stop\n"+
		"here: none starts then. If the git server is only away for a time, stop here too, and wait for it.")
	if doubt != "" { // last, right above the names: further up it is read over
		fmt.Fprintf(w, "\n%s\n", doubt)
	}
	in := bufio.NewReader(stdin)
	typed := func(ask, want string) error {
		fmt.Fprintf(w, "%s. Type %s: ", ask, want)
		l, err := in.ReadString('\n')
		if fmt.Fprintln(w); err != nil && l == "" || strings.TrimSpace(l) != want {
			return errors.New("not confirmed: nothing was changed, and no unit here starts, also none whose name you typed")
		}
		return nil
	}
	for _, u := range units {
		if err := typed(u+" runs nowhere else", u); err != nil {
			return err
		}
	}
	if len(units) == 0 {
		if err := typed("No other machine runs as "+name, name); err != nil {
			return err
		}
	}
	if err := follow.OpenGiven(repoDir).Doubt(); err != nil { // first, as in catchUp
		return fmt.Errorf("the list of the instances that got a join file: %w", err)
	}
	o.step("list")
	if err := saveWord(ctx, repo, mark, head, on, o); err != nil {
		return err
	}
	o.step("marker")
	fmt.Fprintln(w, "\nDone. Start reef serve again, as before: its units start. Nothing was signed, and nothing was sent anywhere.\n"+
		"If the git server is heard again with something newer from this builder, the next start of serve ends before it starts a unit, as before.")
	return nil
}

// heldFloor is the floor of an earlier catch-up, where main here still has it, else "": the copy is from before that one, and the
// word that is given now is for what the copy has.
func heldFloor(ctx context.Context, repo *gitws.Repo, mark follow.RepoMark, head string) string {
	if f, err := mark.Floor(); err == nil && f != "" && repo.Holds(ctx, head, f) {
		return f
	}
	return ""
}

// startsWithout is the version that the next start of serve chooses without the git server, and the units it would start: also
// those of main, for a start without --remote.
//
// empty: the git server answers and has nothing, which serve can see too.
func startsWithout(ctx context.Context, repo *gitws.Repo, state, name, head, floor string, empty bool) (on string, units []string, err error) {
	s, err := store.OpenState(state)
	if err != nil {
		return "", nil, err
	}
	defer s.Close()
	unitsAt := func(c string) ([]string, error) {
		data, err := repo.File(ctx, c, "system.yaml", 1<<20)
		if err != nil {
			return nil, err
		}
		sys, err := system.Parse(data)
		if err != nil {
			return nil, err
		}
		return sys.UnitsOn(name), nil
	}
	p, err := builder.Start{Remote: noServer{empty: empty}, Head: head, Floor: floor, List: s.List,
		Merges: func() ([]builder.Merge, error) { return repo.Merges(ctx, "") },
		Exists: func(c string) bool { return repo.HasCommit(ctx, c) },
		Holds:  func(c, old string) bool { return repo.Holds(ctx, c, old) },
		Wants: func(c, unit string) bool {
			us, err := unitsAt(c)
			return err == nil && slices.Contains(us, unit)
		},
		Units: unitsAt, Last: (&instance.Instance{StateDir: state}).Last(), Logf: func(string, ...any) {}}.Plan(ctx)
	if err == nil {
		err = ctx.Err() // a git that was told to stop answers wrong without an error
	}
	if err != nil {
		return "", nil, err
	}
	for _, c := range []string{p.Commit, head} {
		us, err := unitsAt(c)
		if err != nil {
			return "", nil, err
		}
		units = append(units, us...)
	}
	slices.Sort(units)
	return p.Commit, slices.Compact(units), nil
}

// noServer is a remote that can't be asked, or an empty one, which answers as remote.Remote does of it. Only what
// builder.Start asks is there.
type noServer struct {
	builder.Remote
	empty bool
}

var errNoServer = errors.New("the git server is gone")

func (s noServer) says() error {
	if s.empty {
		return nil
	}
	return errNoServer
}

func (s noServer) HeldHead(_ context.Context, head string) (string, error) {
	if s.empty {
		return head, nil
	}
	return "", errNoServer
}
func (s noServer) MainHolds(context.Context, string) (bool, error) { return false, s.says() }
func (s noServer) Announced(context.Context, string) (bool, error) { return false, s.says() }
