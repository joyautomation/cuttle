package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/links"
)

// prepareLinks makes the manifest that unit runs in udir. A unit that reads no other one starts
// all the same when that fails: it only doesn't publish.
func (h *NautHost) prepareLinks(udir, unit string) error {
	err := links.Prepare(udir, unit, h.LinkBroker)
	if err == nil {
		return nil
	}
	if _, lerr := os.Lstat(filepath.Join(udir, links.Name)); !os.IsNotExist(lerr) {
		return err
	}
	log.Printf("cuttle: WARNING: %s doesn't publish its tags, so no other unit can read them: %v", unit, h.plain(err))
	return nil
}

// readsOf is what the unit in udir reads of others, nil when its links.yaml can't be read: the
// checks refuse such a one.
func readsOf(udir string) []links.Read {
	b, err := readRegular(filepath.Join(udir, links.Name))
	if err != nil {
		return nil
	}
	f, err := links.Parse(b)
	if err != nil {
		return nil
	}
	return f.Reads
}

// LinkFaults says of each unit that the running unit reads why its values don't come, or that it
// runs another version. Nothing for a link that works.
func (h *NautHost) LinkFaults(ctx context.Context, unit string) []contract.LinkFault {
	h.mu.Lock()
	h.init()
	reads, own, client := h.links[unit], h.units[unit], h.Client
	runs := map[string]string{}
	for _, r := range reads {
		runs[r.From] = h.units[r.From]
	}
	if h.watch == nil && h.LinkBroker != "" {
		h.watch = &links.Watch{Broker: h.LinkBroker}
	}
	watch := h.watch
	h.mu.Unlock()
	if len(reads) == 0 || own == "" {
		return nil
	}
	all, broker := "", "" // the reason that no link works; what the broker does, "" when not known
	switch {
	case h.LinksOldNaut:
		all = contract.LinkOldNaut
	case h.LinkBroker == "":
		all = contract.LinkNoBroker
	default:
		switch broker = watch.State(); broker {
		case links.Down:
			all = contract.LinkBrokerDown
		case links.Silent:
			all = contract.LinkBrokerSilent
		}
	}
	online, known := map[string]any(nil), false
	if all == "" {
		online, known = onlineTags(ctx, client, h.Port(unit))
	}
	var out []contract.LinkFault
	for _, r := range reads {
		why := all
		switch {
		case why != "":
		case runs[r.From] == "":
			why = contract.LinkNotRunning
		case known && online[r.Online()] != true && broker == links.Answers:
			why = contract.LinkNotHeard
		case runs[r.From] != own:
			why = contract.LinkVersions
		}
		if why != "" {
			f := contract.LinkFault{From: r.From, Why: why}
			if why == contract.LinkOldNaut {
				f.Needs = links.NautNeeded()
			}
			out = append(out, f)
		}
	}
	return out
}

// onlineTags are the reader's __Online tags. known is false when it can't be asked: it may want a
// sign-in for that.
func onlineTags(ctx context.Context, c *http.Client, port int) (tags map[string]any, known bool) {
	// One pattern: naut takes 40 at most, and a unit may read more others than that.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/state?tags=%s", port, url.QueryEscape("*"+links.OnlineSuffix)), nil)
	if err != nil {
		return nil, false
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	var s struct {
		Tags map[string]any `json:"tags"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&s) != nil {
		return nil, false
	}
	return s.Tags, true
}
