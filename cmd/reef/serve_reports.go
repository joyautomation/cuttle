package main

// What the instances that follow this builder report (newBook, on the builder), and how an
// instance reports (reportFlags, with --follow).

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"sync"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/front"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/report"
	"github.com/joyautomation/reef/internal/rollout"
	"github.com/joyautomation/reef/internal/runner"
	"github.com/joyautomation/reef/internal/runnertoken"
	"github.com/joyautomation/reef/internal/system"
)

// newBook is where the reports go, and what serves the instance API. Both nil on a Reef that
// signs nothing: no instance can follow it.
func newBook(rem builder.Remote, repo *gitws.Repo, state string, logf func(string, ...any)) (*report.Book, *front.Instances) {
	r, ok := rem.(*remote.Remote)
	if !ok || !r.Signs() {
		return nil, nil
	}
	reg := runnertoken.OpenInstanceRegistry(state)
	reg.Logf = logf
	b := &report.Book{Logf: logf, Homes: homes(repo), After: repo.After,
		Known: knownTo(reg),
		Signed: func(ctx context.Context) (report.Signed, error) {
			return signedOf(r.Landed(ctx))
		}}
	b.Open(state)
	return b, &front.Instances{Reports: b, Logf: logf, SpoolDir: filepath.Join(state, "spool"), Lookup: func(bearer string) (runnertoken.Token, error) {
		t, err := reg.Lookup(bearer)
		if err != nil && !errors.Is(err, runnertoken.ErrUnknown) {
			err = fmt.Errorf("%w: %v", front.ErrTokenFile, err)
		}
		return t, err
	}}
}

// fleet is what the builder knows of the instances for a change that goes from one to the next.
type fleet struct {
	*remote.Remote
	*report.Book
	status func(context.Context) api.InstanceStatus
}

func (f fleet) Landed(ctx context.Context) (rollout.Landed, error) { return f.LandedFor(ctx) }

func (f fleet) Own(ctx context.Context) map[string]rollout.Unit {
	out := map[string]rollout.Unit{}
	for _, u := range f.status(ctx).Units {
		out[u.Unit] = rollout.Unit{Commit: u.Commit, Healthy: u.Healthy}
	}
	return out
}

// followed has b bring each change from one instance to the next, and rem sign for no other than b says. Both or
// neither: b alone would wait for ever, and rem alone would sign for nobody. It is called before b runs.
func followed(b *builder.Builder, rem builder.Remote, book *report.Book, status func(context.Context) api.InstanceStatus) {
	r := rem.(*remote.Remote) // or there were no book (newBook)
	b.Fleet = fleet{r, book, status}
	r.Order(b.MayHave)
}

// elsewhere is the front's origin when another machine can open it, "" for one on loopback.
func elsewhere(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || strings.EqualFold(u.Hostname(), "localhost") {
		return ""
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return ""
	}
	return origin
}

// knownTo says whether an instance has a token. While the tokens can't be read, all count as
// having one: nothing is dropped for that.
func knownTo(reg *runnertoken.Registry) func(name string) bool {
	return func(name string) bool { return reg.Check() != nil || reg.Named(name) }
}

// homes reads which instance each unit is on in a version. A version never changes, and the
// page asks for the same one again and again, so the last one is kept.
func homes(repo *gitws.Repo) func(context.Context, string) (map[string]string, error) {
	var mu sync.Mutex
	var last string
	var on map[string]string
	return func(ctx context.Context, commit string) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if commit == last && on != nil {
			return on, nil
		}
		data, err := repo.File(ctx, commit, "system.yaml", 1<<20)
		if err != nil {
			return nil, err
		}
		sys, err := system.Parse(data)
		if err != nil {
			return nil, err
		}
		m := map[string]string{}
		for _, a := range sys.Assign {
			m[a.Unit] = a.On
		}
		last, on = commit, m
		return m, nil
	}
}

// reportFlags are the flags of an instance that tells the builder what it runs.
type reportFlags struct {
	url, tokenFile, ca *string
	pin                *pinFlag
}

func addReportFlags(fs *flag.FlagSet) reportFlags {
	return reportFlags{
		url:       fs.String("report", "", "with --follow: tell the builder what this instance runs. Its address for runners (its --runner-origin), https://host[:port]"),
		tokenFile: fs.String("report-token-file", "", "with --report: this instance's token (ours, mode 0600), made on the builder with reef instance-token add"),
		ca:        fs.String("report-ca", "", "with --report: a file with the CA to trust for it, in place of the system's"),
		pin:       addPinFlag(fs, "report-pin", "with an https --report: that address's key, sha256//<44 characters> as curl has it. It takes the place of the CA and the name in the certificate"),
	}
}

func isReportFlag(name string) bool { return name == "report" || strings.HasPrefix(name, "report-") }

// asReport says a runner's error about --server in the words of --report.
func asReport(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(strings.ReplaceAll(err.Error(), "--server", "--report"))
}

// sender is nil without --report. What is wrong with the token's file is no error here: the
// units start all the same, and the page says it.
func (f reportFlags) sender(fs *flag.FlagSet, logf func(string, ...any)) (*report.Sender, error) {
	given := map[string]bool{}
	fs.Visit(func(x *flag.Flag) { given[x.Name] = true })
	if !given["report"] {
		if given["report-token-file"] || given["report-ca"] || given["report-pin"] {
			return nil, errors.New("--report-token-file, --report-ca and --report-pin need --report")
		}
		return nil, nil
	}
	if *f.tokenFile == "" {
		return nil, errors.New("--report needs --report-token-file")
	}
	u, err := runner.CheckRunnerServer(*f.url)
	if err != nil {
		return nil, asReport(err)
	}
	if err := f.pin.check(*f.url, "--report"); err != nil {
		return nil, err
	}
	if given["report-ca"] && f.pin.given() {
		return nil, errors.New("--report-pin takes the place of a CA: give it or --report-ca, not both")
	}
	var roots *x509.CertPool
	if given["report-ca"] {
		if u.Scheme != "https" {
			return nil, errors.New("--report-ca is for an https --report only")
		}
		if roots, err = runner.ReadCAFile(*f.ca); err != nil {
			return nil, asReport(err)
		}
	}
	client := runner.NewHTTPClient(roots)
	if f.pin.given() {
		client = runner.NewPinnedHTTPClient(f.pin.pin)
	}
	return &report.Sender{Server: u.Scheme + "://" + u.Host, HTTP: client, Logf: logf, Words: asReport,
		Token: func() (string, error) { return runner.ReadInstanceTokenFile(*f.tokenFile) }}, nil
}

// filerOf passes requests on to the builder that s reports to, with the same token.
func filerOf(s *report.Sender) *report.Filer {
	return &report.Filer{Server: s.Server, HTTP: s.HTTP, Token: s.Token}
}

// reportOf is what the instance says of itself: st is its status as it is now.
func reportOf(fo *follow.Follower, st api.InstanceStatus, naut string) report.Report {
	obeys, refused := fo.Obeys()
	p := report.Report{System: fo.System(), Instance: fo.Name(), Reef: reefVersion(), Naut: naut, Reads: system.Reads, Moves: report.KnowsMoves, State: report.OK,
		Obeys: report.Obeys{Term: obeys.Term, Number: obeys.Number, Hash: obeys.Hash}, Units: []report.Unit{}}
	switch n := st.Follows; {
	case n.Waiting != "":
		p.State = report.Waiting
	case n.Refused != "":
		p.State = report.Refused
	case n.Trouble != "":
		p.State = report.Trouble
	}
	if h := st.Follows.Held; h != nil {
		p.Held = &report.Held{By: h.By, At: h.At, Left: h.Left}
	}
	p.HoldUnread = st.Follows.HoldUnread != ""
	for _, u := range st.Units {
		p.Units = append(p.Units, report.Unit{Unit: u.Unit, Commit: u.Commit, Healthy: u.Healthy, Refused: refused[u.Unit]})
	}
	return p
}

// signedOf is what the reports need of the go-ahead that landed last.
func signedOf(rec goahead.Record, err error) (report.Signed, error) {
	if errors.Is(err, remote.ErrNoGoAhead) {
		return report.Signed{}, report.ErrNoneSigned
	}
	if err != nil {
		return report.Signed{}, err
	}
	s := report.Signed{System: rec.System, Builder: rec.Builder, Term: rec.Term, Number: rec.Number, Commits: map[string]string{}}
	for _, i := range rec.Instances {
		s.Commits[i.Name] = i.Commit
	}
	return s, nil
}
