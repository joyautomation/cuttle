package remote

import (
	"context"
	"errors"
	"fmt"

	"github.com/joyautomation/reef/internal/goahead"
)

// Newer is what the git server has that a builder's repo from a copy lacks.
type Newer struct {
	Record goahead.Record // the newest go-ahead of all, the zero value for none
	Known  uint64         // the number of the last one that is known here, 0 for none
	Tip    string         // the commit of Record's, "" when it is here already
	Main   string         // the server's main, "" when the one here holds it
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
		return n, fmt.Errorf("the git server's main is %s, and its go-ahead names no such version: somebody moved main by hand. Find out who, and put it right there first", srv.main)
	}
	n.Main = srv.main
	return n, nil
}

// ErrMoved: the git server changed between two looks.
var ErrMoved = errors.New("the git server has another go-ahead by now. Run the same command again to see what it says")
