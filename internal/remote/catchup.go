package remote

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/goahead"
)

// Newer is what the git server has that a builder's repo from a copy lacks.
type Newer struct {
	Record goahead.Record // the newest go-ahead of all, the zero value for none
	Known  uint64         // the number of the last one that is known here, 0 for none
	Tip    string         // the commit of Record's, "" when it is here already
	Main   string         // the server's main, "" when the one here holds it
	Server string         // the server's main in any case, "" when it has none
	Over   bool           // Record is another builder's that took over: nothing is to be taken
}

// Newer looks at the server for the builder with the key own, whose repo store is, with main at head. It only reads, also
// here: what it says is verified with keys, and nothing of it has come into the repo. A refusal says what a person has to
// look at first.
func (d *Reader) Newer(ctx context.Context, store GoStore, own goahead.PublicKey, keys *goahead.Keys, head string) (n Newer, err error) {
	srv, err := d.r.serverRefs(ctx)
	if err != nil {
		return n, err
	}
	n.Server = srv.main
	saved, err := store.GoRefs(ctx)
	if err != nil {
		return n, err
	}
	open := func(oid string) (goahead.Record, error) {
		rec, sig, err := store.ReadGoAhead(ctx, oid)
		if err != nil {
			return goahead.Record{}, fmt.Errorf("the go-ahead saved here can't be read: %w", err)
		}
		x, err := keys.Open(rec, sig)
		if err != nil {
			return x, fmt.Errorf("the go-ahead saved here doesn't hold with the keys given: %w", err)
		}
		return x, nil
	}
	if oid := saved["replaced-by"]; oid != "" {
		n.Over = true
		n.Record, err = open(oid)
		return n, err
	}
	var last goahead.Record
	if oid := saved["go"]; oid != "" {
		if last, err = open(oid); err != nil {
			return n, err
		}
		if last.Key != own.ID() {
			return n, fmt.Errorf("the last go-ahead here is signed with another key (%s, term %d): give that one", last.Key[:12], last.Term)
		}
	}
	n.Record, n.Known = last, last.Number
	switch {
	case srv.goAhead == saved["go"]: // also none on both sides
	case srv.goAhead == "":
		return n, fmt.Errorf("the git server has no go-ahead, and this repo knows number %d. The server was put back from a copy, or somebody deleted it: see \"When the go-ahead on the server isn't Reef's last one\" in docs/Git-server.md", last.Number)
	default:
		here := false
		for _, oid := range saved { // one of ours whose push had seemed to fail: the next start takes it
			here = here || oid == srv.goAhead
		}
		if here {
			x, err := open(srv.goAhead)
			if err != nil {
				return n, err
			}
			if x.Key == own.ID() && x.Number > last.Number {
				n.Record = x
				break
			}
		}
		at, rec, sig, err := d.r.fetchGoAhead(ctx)
		if err != nil {
			return n, err
		}
		x, err := keys.Open(rec, sig)
		if err != nil {
			return n, fmt.Errorf("the go-ahead on the git server isn't signed with a key that was given: %w", err)
		}
		switch {
		case x.Key != own.ID() && x.Term > last.Term:
			n.Record, n.Over = x, true
			return n, nil
		case x.Key != own.ID():
			return n, fmt.Errorf("the go-ahead on the git server is of %s, term %d, and this repo knows one of term %d: it isn't a newer one", x.Builder, x.Term, last.Term)
		case x.Number <= last.Number:
			return n, fmt.Errorf("the git server is behind: its go-ahead is number %d, and this repo knows number %d. See \"When the go-ahead on the server isn't Reef's last one\" in docs/Git-server.md", x.Number, last.Number)
		case at != srv.goAhead:
			return n, ErrMoved
		}
		n.Record, n.Tip = x, at
	}
	if srv.main == "" {
		if n.Tip != "" {
			return n, errors.New("the git server has a newer go-ahead and no main: somebody deleted it. Find out who, and put it back first")
		}
		return n, nil
	}
	in, err := d.r.hasTheirs(ctx, head, srv.main)
	if err != nil || in {
		return n, err
	}
	if !anyAt(n.Record.Instances, srv.main) {
		return n, fmt.Errorf("the git server's main is %s, and its go-ahead names no such version: a push of Reef's stopped halfway, or somebody moved main by hand. Look at that version, and put the server right first: see \"Put a builder back from a copy\" in docs/Git-server.md", srv.main)
	}
	n.Main = srv.main
	return n, nil
}

// ErrMoved: the git server changed between two looks.
var ErrMoved = errors.New("the git server has another go-ahead by now. Run the same command again to see what it says")

// Empty is what Gone gives for a server that answers and has nothing.
const Empty = "it answers, and has neither a main nor a go-ahead"

// refusedWith is an answer with an HTTP status of the 4xx kind, of the git server or of a proxy on the way to it, as git and curl
// write it. The server's own 404 is looked at apart.
var refusedWith = regexp.MustCompile(`(?i)(returned error: 4(0[0-35-9]|[1-9]\d)|(http code|response) 4\d\d)\b`)

// Gone asks the git server, for a person who says that it is gone for good, and gives what says so: nobody answers, there is
// no repo, or an empty one. Anything else is an error, also a server that only refuses the token: it may have a newer
// go-ahead. doubt is what the person has to look at before they say so, if what the server says can also mean something else.
func (d *Reader) Gone(ctx context.Context) (why, doubt string, err error) {
	srv, err := d.r.serverRefs(ctx)
	var g *gitErr
	var refused *builder.RefusedError
	switch {
	case ctx.Err() != nil:
		return "", "", ctx.Err()
	case err == nil && srv == (refs{}):
		return Empty, "", nil
	case err == nil:
		return "", "", errors.New("the git server answers, so what it has decides: run the same command without --server-gone")
	case errors.As(err, &refused):
		why = refused.Why
	case !errors.As(err, &g) || g.none || g.own:
		return "", "", fmt.Errorf("the git server couldn't be asked, so nobody knows whether it is gone: %w", err)
	case strings.Contains(strings.ToLower(g.text), "certificate"):
		return "", "", fmt.Errorf("something answers at the git server's address, and its certificate isn't trusted here. Put that right first: %w", err)
	}
	if refused == nil {
		if why = oneLine(g.text); refusedWith.MatchString(g.text) {
			return "", "", fmt.Errorf("something answers at the git server's address, or on the way to it, and refuses. So nobody knows whether the server is gone: %w", err)
		}
	}
	t := strings.ToLower(why)
	switch none := strings.Contains(t, "not found") || strings.Contains(t, "returned error: 404"); {
	case none && strings.HasPrefix(d.r.cfg.URL, "https:"):
		return why, "CHECK THE TOKEN AND THE ADDRESS: GitHub and other git servers also say \"not found\" (404) of a repo that is there, to a\n" +
			"token without rights to it. Look at the repo in a browser before you type anything.", nil
	case refused == nil && !none:
		return why, "NO GIT SERVER GAVE AN ANSWER THAT COUNTS. A fault in THIS machine's network, or in a proxy, looks the same: check that\n" +
			"this machine reaches another address before you type anything.", nil
	case none || strings.Contains(t, "does not appear to be a git repository"):
		return why, "", nil
	}
	return "", "", fmt.Errorf("the git server answers, and refuses what it was asked with, so it isn't gone. Give a token that may read there: %w", err)
}
