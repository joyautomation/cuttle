package main

// A builder whose repo is from a copy: its start, and reef builder catch-up.

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/store"
	"github.com/joyautomation/reef/internal/unitmoves"
)

// notStarted is before the reason of a start that ends before it touches a unit.
const notStarted = "No unit was started, and controllers that still run were left as they are. "

// own looks whether the builder's repo or state folder is from a copy, and keeps a new marker when nothing says so. The first one
// is made only where another instance may run units: with one alone, nobody else can have them. One that is there always
// counts: the copy can be from when there was one instance. It asks no server.
func (b *building) own(ctx context.Context) error {
	o := follow.OpenRepoMark(b.o.Repo, b.o.State)
	if why := o.Copied(); why != "" {
		return fmt.Errorf(notStarted+"This builder's system repo or its state folder is from a copy: %s. Since then another instance may have got units that ran here. "+
			"Run reef builder catch-up, which asks the git server what is newer and asks you whether another machine runs as %s "+
			"(see \"Put a builder back from a copy\" in docs/Git-server.md, also for a git server that is gone for good)", why, b.o.Name)
	}
	b.renewMark(ctx, o)
	b.marks = true
	return nil
}

// beforeLanding renews the marker before a change lands on main, so that a state folder from before the change names one that is
// gone. Never over a sign of a copy: that is for the next start. Nothing here keeps a change, which can be a revert, off main. A builder
// that was promoted and was started with --follow didn't look at the marker at its start, and doesn't here.
func (b *building) beforeLanding(ctx context.Context) {
	if !b.marks {
		return
	}
	o := follow.OpenRepoMark(b.o.Repo, b.o.State)
	if why := o.Copied(); why != "" {
		b.tokens.Logf("reef serve: WARNING: the system repo or the state folder looks like a copy: %s. The next start of reef serve ends before it starts a unit, and asks for reef builder catch-up", why)
		return
	}
	b.renewMark(ctx, o)
}

// renewMark makes a new marker where there is one, or where another instance may run units.
func (b *building) renewMark(ctx context.Context, o follow.RepoMark) {
	if head, err := b.deps.Repo.Head(ctx); !o.Kept() && err == nil && !several(ctx, b.deps.Repo, head, len(b.o.Keys.others)) {
		return
	}
	if err := o.Renew(b.o.Keys.key != nil); err != nil { // the old one still holds
		b.tokens.Logf("reef serve: WARNING: the marker that tells a repo from a copy can't be renewed: %v", err)
	} else if o.Blind() {
		b.tokens.Logf("reef serve: WARNING: this file system doesn't show whether the system repo was put back from a copy. Before you put one back, read \"Put a builder back from a copy\" in docs/Git-server.md")
	}
}

// several reports whether another instance may run units: by what the repo says, or by the key of another builder.
func several(ctx context.Context, repo *gitws.Repo, head string, others int) bool {
	return others > 0 || remote.Several(ctx, repo, head)
}

type catchUpOpts struct {
	repo, state, remote, tokenFile, key, name string
	others                                    stringList
	gone                                      bool
	step                                      func(string) // tests: called after each step that changes something
}

const catchUpUsage = `usage: reef builder catch-up --repo <repo> --state <dir> --remote <url> --remote-token-file <file> --signing-key <file>.pub
         [--builder-key <file>.pub]...
On a builder whose system repo or state folder was put back from a copy, with reef serve stopped. It takes over what the git
server has from this builder, and never signs or pushes. For a builder that never had a signing key:
         reef builder catch-up --repo <repo> --state <dir> --name <this instance>
With --server-gone beside the first form, for a git server that is gone for good: it asks for each unit here whether that runs
nowhere else, and then reef serve starts them on the version that the copy has.`

func catchUpCmd(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	o := catchUpOpts{step: func(string) {}}
	fs := flag.NewFlagSet("builder catch-up", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.repo, "repo", "", "the system repo, as for reef serve")
	fs.StringVar(&o.state, "state", "", "reef serve's state folder")
	fs.StringVar(&o.remote, "remote", "", "the git server, https://... or file:///...")
	fs.StringVar(&o.tokenFile, "remote-token-file", "", "the git server's token (ours, mode 0600); one that can only read is enough")
	fs.StringVar(&o.key, "signing-key", "", "this builder's public key, its .pub file")
	fs.Var(&o.others, "builder-key", "another builder's public key, its .pub file (repeat for each)")
	fs.StringVar(&o.name, "name", "", "this instance, where nothing was ever signed")
	fs.BoolVar(&o.gone, "server-gone", false, "the git server is gone for good: start the units on what the copy has, once you have typed each one's name")
	signs := func() bool { return o.remote != "" && o.tokenFile != "" && o.key != "" && o.name == "" }
	alone := func() bool {
		return o.name != "" && !o.gone && o.remote == "" && o.tokenFile == "" && o.key == "" && len(o.others) == 0
	}
	if fs.Parse(args) != nil || fs.NArg() > 0 || o.repo == "" || o.state == "" || !signs() && !alone() {
		fmt.Fprintln(stderr, catchUpUsage)
		return 2
	}
	if err := catchUp(ctx, o, stdin, stdout); err != nil {
		fmt.Fprintln(stderr, "reef builder catch-up:", printable(err.Error()))
		return 1
	}
	return 0
}

func catchUp(ctx context.Context, o catchUpOpts, stdin io.Reader, stdout io.Writer) (err error) {
	for _, d := range []string{o.repo, o.state} { // a wrong path makes no folder
		if _, err := os.Stat(d); err != nil {
			return err
		}
	}
	state, lock, err := openState(o.state)
	if errors.Is(err, serve.ErrStateInUse) {
		return errors.New("stop reef serve first: it runs on this state folder. Nothing was changed")
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	repoDir, err := filepath.Abs(o.repo)
	if err != nil {
		return err
	}
	logf := func(f string, a ...any) {
		fmt.Fprintln(stdout, printable(strings.TrimPrefix(fmt.Sprintf(f, a...), "reef serve: ")))
	}
	repo, err := gitws.OpenFollowing(ctx, repoDir, filepath.Join(state, "git"), logf)
	if err != nil {
		return err
	}
	defer func() { // what wasn't taken
		ctx := context.WithoutCancel(ctx)
		err = errors.Join(err, repo.SweepFetch(ctx))
	}()
	if err := repo.SweepFetch(ctx); err != nil { // of one that was killed
		return err
	}
	head, err := repo.Head(ctx)
	if err != nil {
		return err
	}
	if o.gone {
		return serverGone(ctx, o, repo, repoDir, state, head, stdin, stdout)
	}
	var n remote.Newer
	mark, name, doubt := follow.OpenRepoMark(repoDir, state), o.name, ""
	if name != "" {
		refs, err := repo.GoRefs(ctx)
		if err != nil {
			return err
		}
		if len(refs) > 0 {
			return errors.New("this builder has signed go-aheads: " + notByName)
		}
		if doubt, err = neverSigned(mark, state); err != nil {
			return err
		}
		if names, err := repo.InstancesAt(ctx, head); err != nil {
			return err
		} else if !slices.Contains(names, name) {
			return fmt.Errorf("--name: system.yaml has no instance %s", name)
		}
	} else if name, n, err = newer(ctx, o, repo, repoDir, state, head); err != nil {
		return err
	}
	if err := sayCatchUp(ctx, stdout, repo, state, name, head, n, o.key != ""); err != nil {
		return err
	}
	if err := overtaken(ctx, repo, state, cmp.Or(n.Main, head)); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\nNo other machine runs as %[1]s: the one that did is switched off, or its reef serve and its units are stopped for good.\nIf one still runs, two controllers will drive the same outputs. Type %[1]s: ", name)
	in := bufio.NewReader(stdin)
	typed := func(want string) error {
		if l, err := in.ReadString('\n'); err != nil && l == "" || strings.TrimSpace(l) != want {
			fmt.Fprintln(stdout)
			return errors.New("not confirmed: nothing was taken over")
		}
		return nil
	}
	if err := typed(name); err != nil {
		return err
	}
	if doubt != "" {
		fmt.Fprintf(stdout, "\n%s Type no key: ", doubt)
		if err := typed("no key"); err != nil {
			return err
		}
	}
	// In this order: killed before the first ref moves, nothing has changed but the list, and from then on the record says that
	// this was cut off, and no start gets past it. The same command goes on from there. The list comes first: the copy's own
	// one would call an instance new that joined since.
	if err := follow.OpenGiven(repoDir).Doubt(); err != nil {
		return fmt.Errorf("the list of the instances that got a join file: %w", err)
	}
	o.step("list")
	if n.Tip != "" || n.Main != "" {
		if err := mark.Begin(o.key != ""); err != nil {
			return fmt.Errorf("that this has begun can't be saved, so nothing was taken over: %w", err)
		}
		o.step("begun")
	}
	if n.Tip != "" {
		if err := repo.KeepGoAhead(ctx, n.Tip); err != nil {
			return err
		}
		o.step("kept")
		// A folder from a copy can't say what this machine ran since, so none of the units counts as had here.
		if err := unitmoves.MarkFor(state, unitmoves.Box{Name: n.Record.Builder}, goahead.Record{}, n.Record); err != nil {
			return err
		}
		if err := repo.SetGoRef(ctx, "go", n.Tip); err != nil {
			return err
		}
		o.step("go-ahead")
	}
	if n.Main != "" {
		if err := repo.BringMain(ctx, n.Main); err != nil {
			return err
		}
		o.step("main")
	}
	now, err := repo.Head(ctx)
	if err != nil {
		return err
	}
	floor, err := nextFloor(ctx, repo, mark, now, n)
	if err != nil {
		return fmt.Errorf("the version below which no unit may start can't be told, so run the same command again: %w", err)
	}
	if err := saveWord(ctx, repo, mark, now, floor, o); err != nil {
		return err
	}
	o.step("marker")
	fmt.Fprintln(stdout, "\nDone. Start reef serve again, as before. Nothing was signed, and nothing was sent to the git server.")
	return nil
}

// nextFloor is the version below which no unit here starts from now on, with main here at head. Where a git server was asked it is
// what that has: what only main here has was never sent, and a unit can run elsewhere by the last go-ahead. When another builder
// took over, nothing of its was fetched, so it is what both are known to have, "" for nothing. A floor from before stays while main
// here has it, unless the new one goes further: a server that was put back from a copy lowers nothing.
func nextFloor(ctx context.Context, repo *gitws.Repo, mark follow.RepoMark, head string, n remote.Newer) (floor string, err error) {
	floor = head
	if n.Over {
		if floor = ""; n.Server != "" {
			if floor, err = repo.Common(ctx, head, n.Server); err != nil {
				return "", err
			}
		}
	} else if n.Server != "" {
		floor = n.Server
	}
	if old := heldFloor(ctx, repo, mark, head); old != "" && (floor == "" || repo.Holds(ctx, old, floor)) {
		floor = old
	}
	return floor, ctx.Err() // a git that was told to stop says no
}

// saveWord keeps what a person typed. As at a start, one instance alone gets no first marker, since its units are nobody else's.
func saveWord(ctx context.Context, repo *gitws.Repo, mark follow.RepoMark, head, floor string, o catchUpOpts) error {
	save := mark.CaughtUpAlone
	if mark.Kept() || several(ctx, repo, head, len(o.others)) {
		save = mark.CaughtUp
	}
	if err := save(o.key != "", floor); err != nil {
		return fmt.Errorf("your word can't be saved, so run the same command again: %w", err)
	}
	return nil
}

const notByName = "give --remote, --remote-token-file and --signing-key in place of --name, with the key that serve is started with from now on"

// neverSigned refuses a builder that has a signing key. Its units can have gone to another instance with a go-ahead that only the
// git server knows, so a name alone is no word for it. doubt is what a person has to vouch for when nothing here says whether it
// has one, "" for nothing.
func neverSigned(mark follow.RepoMark, state string) (doubt string, err error) {
	signed, known := mark.Signed()
	if signed {
		return "", errors.New("reef serve has had a signing key here: " + notByName + ". If the git server is gone for good, add --server-gone")
	}
	if known {
		return "", nil
	}
	// A record from before it said so, or none that can be read.
	s, err := store.OpenState(state)
	if err != nil {
		return "", err
	}
	defer s.Close()
	all, err := s.List()
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(all, func(r store.Request) bool { return r.Remote != nil }) {
		return "This builder has worked with a git server, and nothing here says that it never had a signing key. If it had one, a unit can run on\n" +
			"another instance by now: stop here, and " + notByName + ".\nIf it surely never had one, say so.", nil
	}
	return "", nil
}

// askedWith gives what the git server is asked with, and the keys given, with this builder's first.
func askedWith(o catchUpOpts, repoDir, state string) (own goahead.PublicKey, keys *goahead.Keys, r *remote.Reader, err error) {
	var all []goahead.PublicKey
	for _, p := range append([]string{o.key}, o.others...) {
		k, err := goahead.ReadPublic(p)
		if err != nil {
			return own, nil, nil, err
		}
		all = append(all, k)
	}
	if keys, err = goahead.NewKeys(all...); err != nil {
		return own, nil, nil, err
	}
	if r, err = remote.NewReader(o.remote, o.tokenFile, repoDir, filepath.Join(state, "remote")); err != nil {
		return own, nil, nil, errors.New(strings.ReplaceAll(err.Error(), "--follow", "--remote"))
	}
	return all[0], keys, r, nil
}

// newer looks at the git server, and fetches what the repo lacks, apart from the repo's own. What it gives is verified: the
// go-ahead by this builder's key, and main by the go-ahead.
func newer(ctx context.Context, o catchUpOpts, repo *gitws.Repo, repoDir, state, head string) (name string, n remote.Newer, err error) {
	own, keys, reader, err := askedWith(o, repoDir, state)
	if err != nil {
		return "", n, err
	}
	name = own.Builder
	if n, err = reader.Newer(ctx, repo, own, keys, head); err != nil {
		if _, _, gone := reader.Gone(ctx); gone == nil {
			err = fmt.Errorf("%w. Wait for the git server if it is only away. If it is gone for good, run the same command with --server-gone", err)
		}
		return "", n, err
	}
	if n.Tip != "" {
		if err := reader.Fetch(ctx); err != nil {
			return "", n, err
		}
		if at, err := repo.Fetched(ctx); err != nil {
			return "", n, err
		} else if at != n.Tip {
			return "", n, remote.ErrMoved
		}
	}
	if n.Main == "" {
		return name, n, nil
	}
	if in, err := repo.After(ctx, n.Main, head); err != nil {
		return "", n, err
	} else if !in {
		return "", n, fmt.Errorf("main here, %s, has changes that the git server's, %s, hasn't, so it can't be taken over: see \"Put a builder back from a copy\" in docs/Git-server.md", head, n.Main)
	}
	files, err := repo.FilesSum(ctx, n.Main)
	if err != nil {
		return "", n, err
	}
	for _, i := range n.Record.Instances {
		if i.Commit == n.Main && i.Files != files {
			return "", n, errors.New("the files of the git server's main aren't those that were signed")
		}
	}
	return name, n, nil
}

// sayCatchUp is what a person reads before they say that no other machine runs as name.
func sayCatchUp(ctx context.Context, w io.Writer, repo *gitws.Repo, state, name, head string, n remote.Newer, asked bool) error {
	fmt.Fprintf(w, "instance: %s\n", name)
	switch {
	case n.Over:
		fmt.Fprintf(w, "%s was made the builder since (term %d, go-ahead number %d). Nothing is taken over from it here: this instance can follow it\n"+
			"(see \"Make it the builder, when the builder is lost\" in docs/Git-server.md). If you start it as before, its units start on %s, as in the copy.\n", n.Record.Builder, n.Record.Term, n.Record.Number, head)
		return nil
	case n.Record.Number == 0 && !asked:
		fmt.Fprintf(w, "No go-ahead is saved in this repo. The git server was not asked. Nothing is compared. main is %s.\n", head)
		return nil
	case n.Record.Number == 0:
		fmt.Fprintf(w, "No go-ahead is saved in this repo, and the git server has none: either nothing was ever signed, or the go-aheads were\n"+
			"removed for a key that was stolen or lost. Nothing is compared, and nothing is taken from the git server. main is %s.\n", head)
		return nil
	}
	known := "none"
	if n.Known > 0 {
		known = fmt.Sprintf("number %d", n.Known)
	}
	fmt.Fprintf(w, "the last go-ahead known here: %s\nthe git server's, with this builder's key: number %d of %s\n", known, n.Record.Number, n.Record.At)
	halfway := false
	for _, i := range n.Record.Instances {
		fmt.Fprintf(w, "  %s may run %s\n", i.Name, i.Commit)
		halfway = halfway || i.Commit != n.Record.Instances[0].Commit
	}
	if halfway {
		fmt.Fprintf(w, "THE INSTANCES ARE ON DIFFERENT VERSIONS: a change was halfway. The units of %s start on main all the same, as the copy doesn't know of it.\n", name)
	}
	switch {
	case n.Main != "":
	case n.Server != "" && n.Server != head:
		fmt.Fprintf(w, "MAIN HERE IS AHEAD: %s has all that the git server's, %s, has, and changes that the git server hasn't.\n", head, n.Server)
		return nil
	default:
		fmt.Fprintf(w, "main here, %s, has all that the git server's has.\n", head)
		return nil
	}
	fmt.Fprintf(w, "main here: %s\nthe git server's: %s, which is taken over\n", head, n.Main)
	return missing(ctx, w, repo, state, head, n.Main)
}

// missing names the requests of the changes between the two versions, and what the request store here says of each. It refuses
// when one here isn't the merged one: with its id it would count as merged, and its change would be lost without a word.
func missing(ctx context.Context, w io.Writer, repo *gitws.Repo, state, from, to string) error {
	ms, err := repo.MergesBetween(ctx, from, to)
	if err != nil || len(ms) == 0 {
		return err
	}
	s, err := store.OpenState(state)
	if err != nil {
		return err
	}
	defer s.Close()
	all, err := s.List()
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "The requests of those changes, newest first:")
	var others []error
	for _, m := range ms {
		says := "not here any more: its card is lost, its change isn't"
		if i := slices.IndexFunc(all, func(r store.Request) bool { return r.ID == m.ID }); i >= 0 {
			says = "here as " + string(all[i].State) + ", from before it was merged"
			if why := notMerged(ctx, repo, m, all[i]); why != "" {
				says = "here as " + string(all[i].State) + ", and " + why
				others = append(others, anotherOne(state, m.ID, why))
			}
		}
		fmt.Fprintf(w, "  %s (%s)\n", m.ID, says)
	}
	return errors.Join(others...)
}

// anotherOne refuses a request here that has the id of a merged one and isn't that one.
func anotherOne(state, id, why string) error {
	return fmt.Errorf("the request %s here: %s. It would count as merged, and its own change would be lost. Nothing was changed. "+
		"Its text is in its file. %s, start reef serve, and file the request anew", id, why, moveAway(state, id))
}

func moveAway(state, id string) string {
	return fmt.Sprintf("Move that file away, with: mv %s %s. Then run the same command again", filepath.Join(state, "requests", id+".json"), filepath.Join(state, id+".set-aside.json"))
}

// overtaken refuses while a request here would go on by itself at the next start with a version that is older than main: it was
// halfway when the copy was made, and was merged, with others after it. Its apply would bring the units here back to its own
// version, on which one can still be here that has moved since.
//
// And it refuses while the way of any change to the instances is open here, also a stopped one, which a person can let go on, and
// also when main has nothing newer: nobody knows how far it got since, and serve would sign for the rest of it. And while a
// request is in work here that main has in another form: what is done for it from now on would be lost at its approval.
func overtaken(ctx context.Context, repo *gitws.Repo, state, main string) error {
	s, err := store.OpenState(state)
	if err != nil {
		return err
	}
	defer s.Close()
	all, err := s.List()
	if err != nil {
		return err
	}
	ms, err := repo.MergesBetween(ctx, "", main)
	if err != nil {
		return err
	}
	var old []error
	for _, r := range all {
		if r.Rollout.Open() {
			old = append(old, fmt.Errorf("the request %s is on its way from one instance to the next here, and nobody knows how far it got since the copy was made. Going on with it could take an instance back to an older version. "+
				"Nothing was changed. With its card the rest of its way is lost: an instance that didn't get the change gets it with the next one that you approve. %s", r.ID, moveAway(state, r.ID)))
			continue
		}
		i := slices.IndexFunc(ms, func(m builder.Merge) bool { return m.ID == r.ID })
		if i < 0 || r.State.Terminal() {
			continue
		}
		if r.Merge == "" { // in work here, and merged since
			if why := notMerged(ctx, repo, ms[i], r); why != "" {
				old = append(old, anotherOne(state, r.ID, why))
				continue
			}
		}
		if (r.State == store.Approved || r.State == store.Applying) && ms[i].Commit != main {
			old = append(old, fmt.Errorf("the request %s is halfway here (%s), and main has its change and newer ones. Going on with it would bring the units here back to an older version. "+
				"Nothing was changed, and nothing of it is lost but its card. %s", r.ID, r.State, moveAway(state, r.ID)))
		}
	}
	return errors.Join(old...)
}

// notMerged is why r, a request in the store here, isn't the one that m brought, or not any more: "" for the same one, from
// before its merge. The merge has the request's record, with when it was filed and when it was approved. What can't be read
// counts as another one.
func notMerged(ctx context.Context, repo *gitws.Repo, m builder.Merge, r store.Request) string {
	var was struct {
		At       string `json:"at"`
		Decision *struct {
			At time.Time `json:"at"`
		} `json:"decision"`
	}
	b, err := repo.File(ctx, m.Commit, ".reef/requests/"+m.ID+".md", 16<<20)
	head, _, ok := strings.Cut(strings.TrimPrefix(string(b), "---\n"), "\n---\n")
	switch {
	case err != nil || !ok || json.Unmarshal([]byte(head), &was) != nil || was.At == "" || was.Decision == nil || was.Decision.At.IsZero():
		return "the merge doesn't say when its request was filed and approved, so it can be another one"
	case r.CreatedAt.IsZero() || r.CreatedAt.UTC().Format("2006-01-02T15:04:05Z") != was.At:
		return "it is another one, filed here later under the same id"
	case r.Decision != nil && r.Decision.At.Equal(was.Decision.At):
		return ""
	case r.UpdatedAt.IsZero() || r.UpdatedAt.After(was.Decision.At):
		return "it went on here after the merged one was approved"
	}
	return ""
}
