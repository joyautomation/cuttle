package main

import (
	"errors"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/report"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/unitmoves"
)

// claims work out for each report how far the units are that this instance is to let go of. One goroutine uses it.
type claims struct {
	claim func(unit string) (reconcile.Released, error) // serve.NautHost.Claim
	had   func(unit string) (bool, error)               // unitmoves.WasHere
	logf  func(string, ...any)
	said  map[string]string // unit -> what was logged last of it
}

func claimsOf(nauts *serve.NautHost, state string, logf func(string, ...any)) *claims {
	return &claims{nauts.Claim, func(u string) (bool, error) { return unitmoves.WasHere(state, u) }, logf, map[string]string{}}
}

// of is for a report that says obeys: of another go-ahead it says nothing. The report has codes alone, and the log what a
// person needs, which can name processes and users of this machine.
func (c *claims) of(l follow.Leaving, obeys string) (out []report.Leave) {
	said := map[string]string{}
	if l.By == obeys {
		for _, u := range l.Units {
			rel, err := c.one(u)
			x, words := report.Leave{Unit: u.Unit}, "it has let go of "+u.Unit+", which goes to "+u.To
			if err == nil {
				x.Claim = &report.Claim{Values: rel.Values, At: rel.At, Clean: rel.Clean}
			} else {
				x.Why, words = err.Code, "it can't say that it has let go of "+u.Unit+", which is to go to "+u.To+": "+err.Error()
			}
			if c.said[u.Unit] != words {
				c.logf("reef serve: to the builder: %s", words)
			}
			out, said[u.Unit] = append(out, x), words
		}
	}
	c.said = said
	return out
}

func (c *claims) one(u follow.Leave) (reconcile.Released, *serve.NoClaim) {
	if had, err := c.had(u.Unit); err != nil {
		return reconcile.Released{}, &serve.NoClaim{Code: contract.NoClaimNoMemory, Err: err}
	} else if !had {
		return reconcile.Released{}, &serve.NoClaim{Code: contract.NoClaimNoMemory,
			Err: errors.New("by its state folder it didn't run here when that was ordered. Another machine with the name of this instance may run it still")}
	}
	rel, err := c.claim(u.Unit)
	var no *serve.NoClaim
	switch {
	case err == nil:
		return rel, nil
	case !errors.As(err, &no):
		no = &serve.NoClaim{Code: contract.NoClaimCantLook, Err: err}
	case no.Code == contract.NoClaimRuns && u.NoCopy:
		no = &serve.NoClaim{Code: contract.NoClaimNoCopy, Err: errors.New("it runs on, as its saved values can't be copied")}
	}
	return reconcile.Released{}, no
}
