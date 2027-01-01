package main

// An instance that follows becomes the builder while its units run. reef builder promote leaves a person's word in
// the state folder (follow.Ask) and serve --follow takes it up. All that a builder needs is made and checked first,
// then the go-ahead is signed, then the instance changes its role in place: no unit is started, stopped or changed.
// A start with --follow on a machine that signed the newest go-ahead gets there again, by what is saved.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/front"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/store"
)

const (
	askEach   = time.Second // how often serve looks for a person's word
	againEach = time.Minute // and tries again to build, when it is the builder and can't
)

// builderParts is what a builder is made of on the state folder of an instance that follows.
type builderParts struct {
	name, state, naut, origin string
	host                      net.IP
	addr, runnerAddr          string // the front's, and the runners' own or ""
	linksOff                  string
	dir                       *follow.Dir
}

// open makes and checks all that needs no git server. Nothing is signed. The caller closes what it gives.
func (p builderParts) open(ctx context.Context, x follow.Builds) (*building, error) {
	rem, times, keys, err := p.remote(x)
	if err != nil {
		return nil, err
	}
	sb, err := newSandbox(ctx, p.state, p.naut)
	if err != nil {
		return nil, err
	}
	ver, err := nautVersion(ctx, sb.Naut)
	if err != nil {
		return nil, err
	}
	rollout, err := rolloutTimes(builder.DefaultWindow, os.Getenv("REEF_TEST_ROLLOUT_TIMES")) // as serve
	if err != nil {
		return nil, err
	}
	// The follower's own look at the repo has the scratch folder git, and a unit may be reading through it.
	b, err := openBuilding(ctx, buildOpts{Name: p.name, Repo: p.dir.Repo(), State: p.state, Scratch: "git-builder", Origin: p.origin, Host: p.host,
		Sandbox: sb, NautVersion: ver, Remote: rem, RemoteTimes: times, Keys: keys, RoundTimeout: builder.DefaultTimeout,
		Rollout: rollout, LinksOff: p.linksOff, RunnerAddr: p.runnerAddr})
	if err != nil {
		return nil, err
	}
	b.promoted = &api.Promoted{By: x.By, At: x.At, NoCI: x.NoCI}
	return b, nil
}

// remote reads x as serve reads its flags, so that it holds to the same rules.
func (p builderParts) remote(x follow.Builds) (*remote.Remote, builder.RemoteTimes, signingKeys, error) {
	var none signingKeys
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rf := addRemoteFlags(fs)
	args := []string{"--remote", x.Remote, "--remote-token-file", x.TokenFile, "--signing-key", x.SigningKey}
	if x.NoCI {
		args = append(args, "--remote-no-ci")
	}
	if x.CIAPI != "" {
		args = append(args, "--remote-ci-api", x.CIAPI)
	}
	if x.CIRepo != "" {
		args = append(args, "--remote-ci-repo", x.CIRepo)
	}
	for _, c := range x.Checks {
		args = append(args, "--remote-ci-check", c)
	}
	if err := fs.Parse(args); err != nil {
		return nil, builder.RemoteTimes{}, none, err
	}
	rem, times, err := rf.build(fs, p.dir.Repo(), p.state)
	if err != nil {
		return nil, times, none, err
	}
	keys, err := rf.keys(p.name, p.dir.Repo(), p.state)
	if err != nil {
		return nil, times, none, err
	}
	for _, k := range p.dir.Builders() { // the old builder can come back, and another one can take over
		if k.ID() != keys.key.ID() {
			keys.others = append(keys.others, k)
		}
	}
	return rem.(*remote.Remote), times, keys, nil
}

// errLooked ends a promote that was only to look.
var errLooked = errors.New("only looked")

// before is asked by follow.Promote with what it found, before anything is signed. seen is what the person read, ""
// to look only: then look is what they have to read.
func before(ctx context.Context, rem *remote.Remote, seen string, found follow.Found) (look *follow.Look, err error) {
	if seen != "" && found.Hash != seen {
		return nil, fmt.Errorf("the git server has another go-ahead by now, number %d of %s, and nothing was signed. Run the same command again and read what it says", found.Record.Number, found.Record.Builder)
	}
	main, err := rem.MayLead(ctx, found.Commit)
	if err != nil {
		return nil, err
	}
	if seen != "" {
		return nil, nil
	}
	rec, err := json.Marshal(found.Record)
	if err != nil {
		return nil, err
	}
	return &follow.Look{Record: rec, Hash: found.Hash, Main: found.Main, Server: main}, errLooked
}

// leading is the serve --follow that can become the builder.
type leading struct {
	builderParts
	fo    *follow.Follower
	repo  *gitws.Repo // the follower's
	inst  *instance.Instance
	nauts *serve.NautHost
	roles *roleVersions
	front *front.Front
	left  func()          // ends what only an instance that follows does
	loop  *sync.WaitGroup // what the builder runs is in it
	logf  func(string, ...any)

	now atomic.Pointer[building] // once it builds
	bad atomic.Pointer[string]   // why it can't although it is the builder; nil: it isn't, or it can
}

// cantBuild is for the page, "" for nothing.
func (l *leading) cantBuild() string {
	if s := l.bad.Load(); s != nil {
		return *s
	}
	return ""
}

// waits is why an instance that is the builder doesn't build yet, where nothing is wrong with what it builds with.
type waits struct {
	error
	held bool // a person has to let go, or to confirm a copy
}

// unread is that nobody can say whether an instance is the builder.
type unread struct{ error }

func (l *leading) failed(err error) {
	text := "This instance is the builder, by the newest signed go-ahead, and it can't build: " + err.Error() +
		". So nobody approves or sends a change now. The units run on. To put it right, run reef builder promote on this machine again, with the right files. Reef also tries again each minute"
	if errors.As(err, new(unread)) {
		text = "Whether this instance is the builder can't be read: " + err.Error() + ". If it is, nobody approves or sends a change now. The units run on. Reef tries again each minute"
	}
	if errors.As(err, new(waits)) {
		text = "This instance is the builder, by the newest signed go-ahead, and it doesn't build yet: " + err.Error() +
			". So nobody approves or sends a change now. The units stay as they are, and it builds by itself once that is over"
	}
	if l.cantBuild() != text {
		l.logf("reef serve: WARNING: %s", text)
	}
	l.bad.Store(&text)
}

// mine reports whether this instance signed the newest go-ahead, by what is saved, or by what it has heard since this
// start: after a kill in the middle of a promote only the git server may have it. saved: the system repo says so.
// Neither holds once it obeys a later one of somebody else's: its own repo may not have heard of that.
// An error says that what is saved can't be read, so that this instance may be the builder, whatever is says.
func (l *leading) mine(ctx context.Context) (is, saved bool, err error) {
	last, err := remote.Saved(ctx, l.repo)
	if err != nil {
		err = unread{err}
	}
	n := l.fo.News()
	over := n.Builder != "" && n.Builder != l.name && n.Number > last.Number
	saved = err == nil && last.Builder == l.name && !over
	return saved || n.Builder == l.name && n.HeardAt != nil && n.Refused == "", saved, err
}

// watch takes up what a person asks, and has the instance build when it is the builder and doesn't yet. Until ctx ends.
func (l *leading) watch(ctx context.Context) {
	t := time.NewTicker(askEach)
	defer t.Stop()
	var next time.Time
	held := false // at the last try
	for {
		if a, ok := l.dir.TakeAsk(time.Now(), l.logf); ok {
			if err := l.dir.Answer(l.heed(ctx, a)); err != nil {
				l.logf("reef serve: the answer to reef builder promote can't be saved: %v", err)
			}
		}
		if n := l.fo.News(); held && n.Held == nil && n.HoldUnread == "" && n.Waiting == "" {
			held, next = false, time.Time{} // somebody let go
		}
		if l.now.Load() == nil && !time.Now().Before(next) {
			switch is, _, err := l.mine(ctx); {
			case is:
				next = time.Now().Add(againEach)
				if err := l.fo.Between(ctx, l.resume); err != nil && ctx.Err() == nil {
					if is, _, no := l.mine(ctx); !is && no == nil { // that was heard on the way
						next = time.Time{}
						break
					}
					l.failed(err)
					// A look cuts off a question to the git server, and a hold can last for days.
					if w := (waits{}); errors.As(err, &w) && !w.held {
						next = time.Time{}
					} else {
						held = w.held
					}
				}
			case ctx.Err() != nil:
			case err != nil: // nobody may be left to build, so it isn't for the log alone
				next = time.Now().Add(againEach)
				l.failed(err)
			default: // never, or not any more
				l.bad.Store(nil)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// mended is x for an instance that is the builder already, where the command only puts right what it builds with: who
// named it, and when, stays as it was.
func mended(dir *follow.Dir, x follow.Builds) follow.Builds {
	if was, err := dir.Builds(); err == nil {
		x.By, x.At = was.By, was.At
	}
	return x
}

// heed does what a asks.
func (l *leading) heed(ctx context.Context, a follow.Ask) follow.Answer {
	ans := follow.Answer{ID: a.ID}
	if l.now.Load() != nil {
		ans.Done, ans.Text = true, l.name+" is the builder already"
		return ans
	}
	err := l.fo.Between(ctx, func(ctx context.Context) (bool, error) { return l.promote(ctx, a, &ans) })
	if ctx.Err() != nil && err != nil {
		err = errors.New("reef serve was told to stop. Run the same command again: it says who the builder is")
	}
	if err != nil {
		ans.Text = err.Error()
	}
	return ans
}

// promote is the whole way, in the loop of the follower: it gives end once this instance builds.
func (l *leading) promote(ctx context.Context, a follow.Ask, ans *follow.Answer) (end bool, err error) {
	if err := l.fo.Held(); err != nil {
		return false, err
	}
	req, res, ok := l.fo.Took()
	if !ok {
		return false, errNotYet
	}
	is, _, _ := l.mine(ctx)
	if is {
		a.Builds = mended(l.dir, a.Builds)
	}
	b, err := l.ready(ctx, a.Builds)
	if err != nil {
		return false, err
	}
	defer func() {
		if !end {
			b.close()
		}
	}()
	if a.Seen != "" || is {
		// It makes nobody the builder, and has to be there as soon as this instance is.
		if err := l.dir.SaveBuilds(a.Builds); err != nil {
			return false, fmt.Errorf("what it builds with can't be saved, and nothing was signed: %w", err)
		}
	}
	rem := b.o.Remote.(*remote.Remote)
	r, _, err := l.fo.Promote(ctx, b.o.Keys.key, l.repo, rem, func(f follow.Found) error {
		if req, res, ok = l.fo.Took(); !ok { // the newest go-ahead came only now, with another version
			return errNotYet
		}
		look, err := before(ctx, rem, a.Seen, f)
		ans.Look = look
		return err
	})
	if errors.Is(err, errLooked) {
		ans.Done = true
		return false, nil
	}
	if err != nil {
		if is, _, _ := l.mine(ctx); is {
			l.failed(err)
		}
		return false, err
	}
	if err := l.settle(ctx, b); err != nil {
		l.failed(err)
		return false, fmt.Errorf("%s is the builder now (term %d), and can't build yet: %w", l.name, r.Term, err)
	}
	l.turn(ctx, b, builder.StartedBefore(req), res)
	ans.Done = true
	ans.Text = isNow(r)
	return true, nil
}

var errNotYet = errors.New("the units here haven't taken the newest version yet, and nothing was signed. This instance's page says more. Try again once they have")

// ready is open with the instance, and the runners' address taken.
func (l *leading) ready(ctx context.Context, x follow.Builds) (*building, error) {
	b, err := l.open(ctx, x)
	if err != nil {
		return nil, err
	}
	if err = b.join(l.inst, b.twinsOf(l.inst.Pool, l.host.String())); err == nil {
		err = b.listen()
	}
	if err != nil {
		b.close()
		return nil, err
	}
	return b, nil
}

// settle is what comes once the go-ahead is this instance's: main, which an instance that follows has none of, and
// the builder's look at the git server.
func (l *leading) settle(ctx context.Context, b *building) error {
	main, err := l.fo.Main(ctx, l.repo)
	if err == nil {
		err = b.deps.Repo.BringMain(ctx, main)
	}
	if err != nil {
		return err
	}
	return b.sign(ctx)
}

// noted is the plant as the builder's half brings changes to it: what each unit did is noted for a start at which this
// instance can't build (follow.Built).
type noted struct {
	contract.Applier
	fo *follow.Follower
}

func (p noted) Apply(ctx context.Context, req contract.ApplyRequest) (contract.ApplyResult, error) {
	return p.fo.Built(ctx, req, func() (contract.ApplyResult, error) { return p.Applier.Apply(ctx, req) })
}

// turn changes the role, with the units as they run. It can't fail.
func (l *leading) turn(ctx context.Context, b *building, p builder.StartPlan, res contract.ApplyResult) {
	b.take()
	l.roles.turn(versions{b.deps.Export, b.deps.Repo})
	b.began(p, res)
	l.builds(ctx, b)
}

// builds runs b, which has the units.
func (l *leading) builds(ctx context.Context, b *building) {
	l.left()
	b.svc.Builder.Applier = noted{l.inst, l.fo}
	b.run(ctx, l.loop)
	l.now.Store(b)
	l.bad.Store(nil)
	l.front.Turn(b.role())
	// The units run on when it fails: an instance that was made the builder doesn't end for it.
	b.serveRunners(ctx, func() { l.logf("reef serve: WARNING: no runner can connect until reef serve is started again") })
	l.logf("reef serve: this machine was made the builder on %s, named by %s; its service still says --follow, and that is no fault", b.promoted.At.Format(time.RFC3339), b.promoted.By)
	l.logf("reef serve: no runner is connected, so requests wait: make new runner tokens here (reef runner-token add). %s", runnersLine(l.addr, l.runnerAddr, ""))
	if b.promoted.NoCI {
		l.logf("reef serve: --remote-no-ci was given when it was made the builder: no check on the git server is waited for")
	}
}

// resume has an instance build that is the builder already: after a kill in the middle of a promote, or at a start.
func (l *leading) resume(ctx context.Context) (end bool, err error) {
	if err := l.fo.Held(); err != nil {
		return false, waits{err, true}
	}
	req, res, ok := l.fo.Took()
	if !ok {
		return false, waits{errors.New("the units here haven't had their turn with the version that is approved for them"), false}
	}
	x, err := l.dir.Builds()
	if err != nil {
		return false, err
	}
	b, err := l.ready(ctx, x)
	if err != nil {
		return false, err
	}
	defer func() {
		if !end {
			b.close()
		}
	}()
	if _, saved, _ := l.mine(ctx); !saved {
		if _, _, err := l.fo.Promote(ctx, b.o.Keys.key, l.repo, b.o.Remote.(*remote.Remote), func(f follow.Found) error {
			return fmt.Errorf("the newest go-ahead is of %s by now", f.Record.Builder)
		}); err != nil {
			return false, err
		}
	}
	if err := l.settle(ctx, b); err != nil {
		return false, err
	}
	l.turn(ctx, b, builder.StartedBefore(req), res)
	return true, nil
}

// start is the start of a builder that has merged changes of its own: as any builder's, since the requests say more of
// the units than the go-ahead does. false: it isn't one, or can't build, and the units start as those of an instance that
// follows, by the go-ahead that it signed itself.
func (l *leading) start(ctx context.Context) bool {
	if _, saved, err := l.mine(ctx); err != nil && ctx.Err() == nil {
		l.failed(err)
		return false
	} else if !saved {
		return false
	}
	x, err := l.dir.Builds()
	if err != nil {
		l.failed(err)
		return false
	}
	b, err := l.ready(ctx, x)
	if err != nil {
		l.failed(err)
		return false
	}
	if own, err := merged(ctx, b.deps, x.At); err != nil || !own {
		if err != nil {
			l.failed(err)
		}
		b.close()
		return false
	}
	for !l.fo.Ready(ctx) { // a state from a copy waits for a person's word
		select {
		case <-ctx.Done():
			b.close()
			return true
		case <-time.After(l.fo.Poll):
		}
	}
	// What is saved here is read by now: another one may have taken over.
	if _, saved, err := l.mine(ctx); err != nil || !saved {
		b.close()
		return false
	}
	// The units of a builder go to main, and a person's hold would end without a word.
	if err := l.fo.Held(); err != nil {
		l.failed(waits{err, true})
		b.close()
		return false
	}
	if err := b.sign(ctx); err != nil {
		l.failed(err)
		b.close()
		return false
	}
	b.take()
	was := l.roles.turn(versions{b.deps.Export, b.deps.Repo})
	if err := b.start(ctx, noted{plantStart{l.inst, l.nauts, b.deps.Leader}, l.fo}); errors.Is(err, contract.ErrCutOff) {
		b.close()
		return true
	} else if err != nil {
		l.roles.turn(was)
		l.failed(err)
		b.close()
		return false
	}
	l.builds(ctx, b)
	return true
}

// early refuses a start without --follow on the state folder of an instance that joined, but for one that was made the
// builder and has brought a change to its units since. The others would start their units on a main that is older than what
// they ran, or that a unit here didn't take. For that one it gives what notes the applies (noted); nil: nobody joined here.
// One that was replaced since isn't refused: it never followed the new one, so its own main is still what its units ran.
func early(ctx context.Context, state, name string, d *deps, logf func(string, ...any)) (*follow.Follower, error) {
	const how = "Start it with --follow, as before. No unit was started"
	dir := follow.OpenDir(state)
	follows, joined, err := dir.Follows()
	if !joined {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("an instance joined on this state folder, and what it follows can't be read (%w). No unit was started, and with --follow none starts either until it has joined again: make a new file on the builder with reef instance add, and run reef instance join here. "+follow.OwnFile+" Then start it with --follow", err)
	}
	if _, err := d.Leader(ctx); err != nil {
		return nil, fmt.Errorf("%w. "+how, err)
	}
	if follows == "" {
		return nil, errors.New("this instance has obeyed no go-ahead since it joined, so it isn't known here which version its units may run. Its service needs --follow: start it with that. No unit was started")
	}
	if follows != name {
		return nil, fmt.Errorf("this instance follows %s, and without --follow its units would go back to an old version. "+how, follows)
	}
	x, err := dir.Builds()
	if err != nil {
		return nil, fmt.Errorf("what reef builder promote saved here can't be read: %w. "+how, err)
	}
	if own, err := merged(ctx, d, x.At); err != nil {
		return nil, err
	} else if !own {
		return nil, errors.New("reef builder promote was used on this state folder, and no change has gone through this instance since. Start it with --follow as before until one has: only then is it known here which version each unit may run. No unit was started")
	}
	fo := &follow.Follower{Dir: dir, Repo: d.Repo, Own: d.Repo, Logf: logf}
	if err := fo.Open(); err != nil {
		return nil, err
	}
	if !fo.Ready(ctx) {
		return nil, fmt.Errorf("no unit was started. %s", fo.News().Waiting)
	}
	if err := fo.Held(); err != nil {
		return nil, fmt.Errorf("%w. "+how, err)
	}
	return fo, nil
}

// merged reports whether main has a change that brought units something since then.
func merged(ctx context.Context, d *deps, since time.Time) (bool, error) {
	head, err := d.Head(ctx)
	if err != nil {
		return false, nil // no main yet: a promote was cut off before it
	}
	all, err := d.Store.List()
	if err != nil {
		return false, err
	}
	for _, r := range all {
		if brought(r, since) && d.Repo.Holds(ctx, head, r.Merge) {
			return true, nil
		}
	}
	return false, nil
}

// brought reports whether r was merged, with a result that says what units did with it. Before that, as when serve was
// killed in the first apply, only the follower's state knows what each unit ran. since is when this instance was made the
// builder: one that had been the builder before, and then followed another one, has older requests too.
func brought(r store.Request, since time.Time) bool {
	return r.Merge != "" && r.Apply != nil && len(r.Apply.Units) > 0 && r.Decision != nil && !r.Decision.At.Before(since)
}
