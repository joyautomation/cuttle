package remote

import (
	"context"
	"errors"
	"strings"

	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/pin"
)

// The refs that a follower asks a git server for, besides those of olddata.Refs: box-serve shows no other.
const (
	MainRef = mainRef
	GoRef   = goRef
)

// Reader is the git server as an instance sees it that follows another one's go-aheads. It
// has no way to push: nothing here gives git that word.
type Reader struct{ r *Remote }

// NewReader is for the server at url, read into the bare repo gitDir. tokenFile and
// scratch are as in Config.
func NewReader(url, tokenFile, gitDir, scratch string) (*Reader, error) {
	return newReader(Config{URL: url, TokenFile: tokenFile, GitDir: gitDir, Scratch: scratch, NoCI: true})
}

// NewPinnedReader is NewReader for the one server that has the key p. The Reader's first question to it begins with a try
// whether this machine's git keeps to a pin (pinTry), and until one has passed the later ones do too, at most every 5 seconds.
// Without that the server isn't asked, and the question ends with an error that says why, as when the server can't be reached.
func NewPinnedReader(url string, p pin.Pin, tokenFile, gitDir, scratch string) (*Reader, error) {
	return newReader(Config{URL: url, TokenFile: tokenFile, GitDir: gitDir, Scratch: scratch, NoCI: true, Pin: &p})
}

func newReader(cfg Config) (*Reader, error) {
	if cfg.Pin != nil && !strings.HasPrefix(strings.ToLower(cfg.URL), "https://") {
		return nil, errors.New("--follow-pin is for an https:// --follow only")
	}
	r, err := New(cfg)
	if err != nil {
		// New speaks of the builder's flags.
		return nil, errors.New(strings.ReplaceAll(strings.ReplaceAll(err.Error(), "--remote-token-file", "--follow-token-file"), "--remote", "--follow"))
	}
	return &Reader{r}, nil
}

// LimitsHold is Remote.LimitsHold.
func (d *Reader) LimitsHold(ctx context.Context) bool { return d.r.LimitsHold(ctx) }

// Tip is the commit of the server's go-ahead, "" for none.
func (d *Reader) Tip(ctx context.Context) (string, error) {
	s, err := d.r.serverRefs(ctx)
	return s.goAhead, err
}

// Look reads the go-ahead alone, in a repo of its own that is thrown away. commit is
// what the server gave, which needn't be what Tip said. The other two are nil for something
// that isn't in the form of a go-ahead.
func (d *Reader) Look(ctx context.Context) (commit string, record, signature []byte, err error) {
	return d.r.fetchGoAhead(ctx)
}

// Fetch brings the go-ahead with all that it has below it to gitws.Incoming, and its objects to
// gitws.IncomingObjects, as one pack: the limit on a file's size is then one on all of it.
func (d *Reader) Fetch(ctx context.Context) error {
	at, done, err := d.r.apart(ctx)
	if err != nil {
		return err
	}
	defer done()
	long := *d.r
	long.cfg.GitTimeout = fetchTime
	long.objects = gitws.IncomingObjects(d.r.cfg.GitDir)
	_, err = long.runLimited(ctx, long.fetch, fetchBlocks, append(at, "-c", "fetch.unpackLimit=1", "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules",
		"--no-auto-maintenance", serverSide, d.r.cfg.URL, "+"+goRef+":"+gitws.Incoming)...)
	if err != nil {
		return refusal(err.(*gitErr))
	}
	return nil
}
