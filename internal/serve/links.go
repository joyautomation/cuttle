package serve

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/links"
	"github.com/joyautomation/cuttle/internal/reconcile"
	"github.com/joyautomation/cuttle/internal/unitread"
)

// A unit that reads another one is compared with it each time that it starts. naut takes a tag that the
// owner doesn't have, or has as another type, without a word, and __Online is TRUE then. So Cuttle cuts the
// link to such an owner. A unit that runs is never touched for it: the page says so (LinkFaults).

// linkLimit is what all of that may take of a start. An owner that runs and isn't compared by then is cut.
const linkLimit = 5 * time.Second

// linkRun is what a unit's run reads of others.
type linkRun struct {
	reads *links.File // nil: that can't be told, and nothing is linked
	old   bool        // the naut of this run is too old for links
	off   bool        // there is no broker, or naut is too old
	cut   map[string]misfit
	// seen is how each owner that runs now fits, as the page last had it looked up.
	seen    map[string]seenOwner
	looking bool
}

// misfit is why a link is cut: these tags of the owner, or that they couldn't be looked at.
type misfit struct {
	tags []string
	dark bool
}

type seenOwner struct {
	began time.Time // of the owner's run
	at    time.Time
	bad   *misfit // nil: it fits
}

var _ reconcile.Linker = (*NautHost)(nil)

// takeLinks reads what the run of unit in udir is made from, and makes it a first time: a reader whose
// manifest can't be made doesn't start. Any other unit does, and only doesn't publish.
func (h *NautHost) takeLinks(udir, unit string) (*links.Source, error) {
	s, err := links.Take(udir, unit)
	if err != nil {
		return nil, err
	}
	if err := s.Put(h.LinkBroker, nil); err != nil && s.Reads() {
		return nil, err
	}
	return s, nil
}

// link makes what unit runs, at a start from naut. An error is one of writing it.
func (h *NautHost) link(ctx context.Context, unit string, s *links.Source, naut string) error {
	ctx, cancel := context.WithTimeout(ctx, linkLimit)
	defer cancel()
	sum := ""
	if h.LinkBroker != "" { // nothing else asks for it, and the file is read whole
		sum = h.nautSum(naut)
	}
	h.mu.Lock()
	h.nauts[unit] = nautRun{naut, sum}
	h.mu.Unlock()
	broker, run := h.LinkBroker, &linkRun{old: h.LinksOldNaut, cut: map[string]misfit{}}
	if broker != "" && h.LinksFit != nil && !h.LinksFit(ctx, naut) {
		broker, run.old = "", true
		log.Printf("cuttle: WARNING: the links of %s are cut off: it starts from %s, which is too old for them or doesn't say what it is", unit, naut)
	}
	run.off = broker == ""
	if s.Reads() {
		run.reads = s.Bound
		if s.BoundErr != nil {
			log.Printf("cuttle: WARNING: the links of %s are cut off: what it reads can't be told: %v", unit, h.plain(s.BoundErr))
		} else if !run.off {
			for owner, m := range h.compare(ctx, s.Bound) {
				if m != nil {
					run.cut[owner] = *m
				}
			}
			h.mu.Lock()
			held := h.holds[unit]
			h.mu.Unlock()
			for _, o := range held {
				if _, ok := run.cut[o]; !ok {
					run.cut[o] = misfit{}
				}
			}
		}
	}
	var cut []string
	for o, m := range run.cut {
		cut = append(cut, o)
		log.Printf("cuttle: WARNING: %s starts with its link to %s cut: %s", unit, o, m)
	}
	slices.Sort(cut)
	if err := s.Put(broker, cut); err != nil {
		if s.Reads() {
			return err
		}
		log.Printf("cuttle: WARNING: %s doesn't publish its tags, so no other unit can read them: %v", unit, h.plain(err))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.linked[unit] = run
	if !s.Reads() {
		delete(h.linked, unit)
	}
	return nil
}

func (m misfit) String() string {
	switch {
	case m.dark:
		return "its tags couldn't be compared"
	case len(m.tags) == 0:
		return "the change that is applied now breaks it"
	}
	return fmt.Sprintf("it lacks these tags, or has them as other types: %q", m.tags[:min(len(m.tags), contract.MaxLinkTags)])
}

// compare holds what is read against the owners that run, side by side: nil for one that fits, and nothing of
// one that doesn't run. It is over when ctx is.
func (h *NautHost) compare(ctx context.Context, reads *links.File) map[string]*misfit {
	out := map[string]*misfit{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, r := range reads.Reads {
		if !h.runs(r.From) {
			continue
		}
		wg.Go(func() {
			tags, known := h.misfits(ctx, r, reads)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case len(tags) > 0:
				out[r.From] = &misfit{tags: tags}
			case !known:
				if h.runs(r.From) && h.Port(r.From) != 0 { // one that keeps ending doesn't run
					out[r.From] = &misfit{dark: true}
				}
			default:
				out[r.From] = nil
			}
		})
	}
	wg.Wait()
	return out
}

func (h *NautHost) runs(unit string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.units[unit] != ""
}

// misfits are the tags of r that its owner lacks or has as another type. known: all were looked at.
func (h *NautHost) misfits(ctx context.Context, r links.Read, of *links.File) (tags []string, known bool) {
	types, ok := h.typesOf(ctx, r.From)
	if !ok {
		return nil, false
	}
	var want []links.Wanted
	for _, t := range r.Tags {
		if types[t.Tag] != t.Type {
			tags = append(tags, t.Tag)
		} else if s := of.Type(t.Type); s != nil {
			want = append(want, links.Wanted{Tag: t.Tag, Type: *s})
		}
	}
	if len(want) == 0 {
		return tags, true
	}
	names, known := h.namesOf(ctx, r.From, want)
	var same []links.Wanted
	for _, w := range want {
		switch has, ok := names[w.Tag]; {
		case !ok:
			known = false
		case links.OtherNames(w.Type, has) != "":
			tags = append(tags, w.Tag)
		default:
			same = append(same, w)
		}
	}
	if len(same) == 0 {
		return tags, known
	}
	others := h.fields(ctx, r.From, same)
	for _, w := range same {
		wrong, ok := others[fieldsKey(w)]
		if known = known && ok; wrong {
			tags = append(tags, w.Tag)
		}
	}
	return tags, known
}

// typesOf asks a unit that runs for the types of its tags.
func (h *NautHost) typesOf(ctx context.Context, unit string) (map[string]string, bool) {
	var m unitread.Meta
	if !h.ask(ctx, unit, "/api/meta", &m) {
		return nil, false
	}
	types := map[string]string{}
	for n, t := range m.Tags {
		types[n] = t.Type
	}
	return types, true
}

// namesOf asks a unit that runs for the names of the fields of these tags, as it sends them.
func (h *NautHost) namesOf(ctx context.Context, unit string, want []links.Wanted) (map[string]map[string]bool, bool) {
	out := map[string]map[string]bool{}
	for some := range slices.Chunk(want, 40) { // naut takes no more at once
		var tags []string
		for _, w := range some {
			tags = append(tags, w.Tag)
		}
		var s struct {
			Tags map[string]json.RawMessage `json:"tags"`
		}
		if !h.ask(ctx, unit, "/api/state?tags="+url.QueryEscape(strings.Join(tags, ",")), &s) {
			return out, false
		}
		maps.Copy(out, links.FieldNames(s.Tags))
	}
	return out, true
}

// ask gets path from a unit that runs, again until it answers or ctx is over.
func (h *NautHost) ask(ctx context.Context, unit, path string, into any) bool {
	for {
		if port := h.Port(unit); port != 0 {
			one, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := get(one, h.client(), fmt.Sprintf("http://127.0.0.1:%d%s", port, path), into)
			cancel()
			if err == nil {
				return true
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (h *NautHost) client() *http.Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.init()
	return h.Client
}

// Reads implements reconcile.Linker: nothing when nothing is linked here.
func (h *NautHost) Reads(ctx context.Context, commit string) (reads, drops map[string][]string, err error) {
	if h.LinkBroker == "" {
		return nil, nil, nil
	}
	dir, err := h.export(ctx, commit)
	if err != nil {
		return nil, nil, err
	}
	defer removeExport(dir)
	reads, drops = map[string][]string{}, map[string][]string{}
	then := boundIn(dir)
	for u, f := range then {
		for _, r := range f.Reads {
			reads[u] = append(reads[u], r.From)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for u, run := range h.linked {
		if run.off || run.reads == nil {
			continue
		}
		for _, r := range run.reads.Reads {
			if _, cut := run.cut[r.From]; !cut && !readsAll(then[u], r, run.reads) {
				drops[u] = append(drops[u], r.From)
			}
		}
	}
	return reads, drops, nil
}

// readsAll says whether f still reads all of r, which is of was: each tag as the same type, and of a
// structure each field. f is nil for nothing.
func readsAll(f *links.File, r links.Read, was *links.File) bool {
	if f == nil {
		return false
	}
	i := slices.IndexFunc(f.Reads, func(n links.Read) bool { return n.From == r.From })
	if i < 0 {
		return false
	}
	for _, t := range r.Tags {
		if !slices.ContainsFunc(f.Reads[i].Tags, func(n links.Tag) bool { return n.Tag == t.Tag && n.Type == t.Type }) {
			return false
		}
		if s := was.Type(t.Type); s != nil {
			now := f.Type(t.Type)
			if now == nil || slices.ContainsFunc(s.Fields, func(x links.Field) bool { return !slices.Contains(now.Fields, x) }) {
				return false
			}
		}
	}
	return true
}

// Linked implements reconcile.Linker.
func (h *NautHost) Linked(unit string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	run := h.linked[unit]
	if run == nil || run.off || run.reads == nil {
		return nil
	}
	var out []string
	for _, r := range run.reads.Reads {
		if _, cut := run.cut[r.From]; !cut {
			out = append(out, r.From)
		}
	}
	return out
}

// HoldCut implements reconcile.Linker.
func (h *NautHost) HoldCut(cuts map[string][]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.holds = cuts
}

// LinksMoved implements reconcile.Linker.
func (h *NautHost) LinksMoved(ctx context.Context, unit string) bool {
	h.mu.Lock()
	run := h.linked[unit]
	h.mu.Unlock()
	if run == nil || run.off || run.reads == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, linkLimit)
	defer cancel()
	now := h.compare(ctx, run.reads)
	h.mu.Lock()
	defer h.mu.Unlock()
	moved := false
	for owner, m := range now { // without one that doesn't run: nothing comes from it, cut or not
		_, cut := run.cut[owner]
		moved = moved || cut != (m != nil)
		if cut && m != nil {
			run.cut[owner] = *m // one that was held cut has its reason now
		}
	}
	return moved
}

// LinkFaults says of each unit that the running unit reads why its values don't come, that they are wrong, or
// that it runs another version. Nothing for a link that works.
func (h *NautHost) LinkFaults(ctx context.Context, unit string) []contract.LinkFault {
	h.mu.Lock()
	h.init()
	run, own, client := h.linked[unit], h.units[unit], h.Client
	if run == nil || own == "" {
		h.mu.Unlock()
		return nil
	}
	if run.reads == nil {
		h.mu.Unlock()
		return []contract.LinkFault{{Why: contract.LinkUnread}}
	}
	runs, cut, seen := map[string]string{}, map[string]misfit{}, map[string]seenOwner{}
	for _, r := range run.reads.Reads {
		runs[r.From] = h.units[r.From]
		if m, ok := run.cut[r.From]; ok {
			cut[r.From] = m
		}
		if s, ok := run.seen[r.From]; ok && s.began.Equal(h.began[r.From]) {
			seen[r.From] = s
		}
	}
	if h.watch == nil && h.LinkBroker != "" {
		h.watch = &links.Watch{Broker: h.LinkBroker}
	}
	watch := h.watch
	h.lookAgain(run)
	h.mu.Unlock()
	all, broker := "", "" // the reason that no link works; what the broker does, "" when not known
	switch {
	case run.old:
		all = contract.LinkOldNaut
	case run.off:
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
	for _, r := range run.reads.Reads {
		f := contract.LinkFault{From: r.From, Why: all}
		c, isCut := cut[r.From]
		s, looked := seen[r.From]
		switch {
		case all != "":
		case runs[r.From] == "":
			f.Why = contract.LinkNotRunning
		case isCut && looked && s.bad == nil:
			f.Why = contract.LinkCutFits
		case isCut && c.dark:
			f.Why = contract.LinkUncompared
		case isCut:
			f.Why = contract.LinkCut
			f.Tags, f.More = someTags(c.tags)
		case looked && s.bad != nil && !s.bad.dark:
			f.Why = contract.LinkUnfit
			f.Tags, f.More = someTags(s.bad.tags)
		case known && online[r.Online()] != true && broker == links.Answers:
			f.Why = contract.LinkNotHeard
		case runs[r.From] != own:
			f.Why = contract.LinkVersions
		}
		if f.Why == contract.LinkOldNaut {
			f.Needs = links.NautNeeded()
		}
		if f.Why != "" {
			out = append(out, f)
		}
	}
	return out
}

func someTags(tags []string) ([]string, int) {
	n := min(len(tags), contract.MaxLinkTags)
	return slices.Clone(tags[:n]), len(tags) - n
}

// lookAgain has the owners of run compared once for each of their runs, and again after a while when that
// didn't work. Nobody waits for it. h.mu is held.
func (h *NautHost) lookAgain(run *linkRun) {
	if run.looking || run.off {
		return
	}
	began, due := map[string]time.Time{}, false
	for _, r := range run.reads.Reads {
		if h.units[r.From] == "" {
			continue
		}
		began[r.From] = h.began[r.From]
		s, ok := run.seen[r.From]
		due = due || !ok || !s.began.Equal(began[r.From]) || s.bad != nil && s.bad.dark && time.Since(s.at) > 30*time.Second
	}
	if !due {
		return
	}
	run.looking = true
	parent := h.Ctx
	go func() {
		ctx, cancel := context.WithTimeout(parent, linkLimit)
		defer cancel()
		now := h.compare(ctx, run.reads)
		h.mu.Lock()
		defer h.mu.Unlock()
		run.looking = false
		run.seen = map[string]seenOwner{}
		for o, m := range now {
			if b, ok := began[o]; ok && b.Equal(h.began[o]) {
				run.seen[o] = seenOwner{began: b, at: time.Now(), bad: m}
			}
		}
	}()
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
