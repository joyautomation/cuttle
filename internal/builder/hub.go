package builder

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/joyautomation/reef/internal/api"
	"github.com/joyautomation/reef/internal/store"
)

const (
	histMax   = 1000 // stream events kept for Last-Event-ID
	ringMax   = 1000 // agent events kept per request
	subBuffer = 256  // a subscriber this far behind is cut off and reconnects
)

// hub fans stream events out to subscribers, and keeps the latest round's
// agent events per request. Its methods never block and never call the
// store: state events arrive from store.File.OnChange, under the request's
// lock.
type hub struct {
	mu    sync.Mutex
	epoch string // this process's; a Last-Event-ID from another is not replayed
	seq   uint64
	hist  []api.StreamEvent
	subs  map[*sub]bool
	rings map[string]*ring
}

type sub struct {
	c  api.Caller
	ch chan api.StreamEvent
}

type ring struct {
	round  int
	events []api.AgentEvent
}

func newHub() *hub {
	b := make([]byte, 4)
	rand.Read(b)
	return &hub{epoch: hex.EncodeToString(b), subs: map[*sub]bool{}, rings: map[string]*ring{}}
}

// publish numbers e, keeps it for replay, and offers it to every
// subscriber it is visible to. A subscriber whose buffer is full is cut
// off (its channel closed): the client reconnects with Last-Event-ID.
func (h *hub) publish(e api.StreamEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	e.Seq = h.epoch + "-" + strconv.FormatUint(h.seq, 10)
	h.hist = append(h.hist, e)
	if len(h.hist) >= 2*histMax { // trimmed in batches, so a publish is O(1) on average
		h.hist = append(h.hist[:0:0], h.hist[len(h.hist)-histMax:]...)
	}
	for s := range h.subs {
		if !api.Visible(s.c, e) {
			continue
		}
		select {
		case s.ch <- e:
		default:
			delete(h.subs, s)
			close(s.ch)
		}
	}
}

// after returns the kept events after the id last. ok is false when they
// can't all be given: an id of another process's, one never given, or one
// whose next events were dropped. The client then reloads what it shows.
func (h *hub) after(last string) (out []api.StreamEvent, ok bool) {
	ep, n, cut := strings.Cut(last, "-")
	if !cut || ep != h.epoch {
		return nil, false
	}
	seq, err := strconv.ParseUint(n, 10, 64)
	if err != nil || seq > h.seq {
		return nil, false
	}
	hist := h.hist
	if len(hist) > histMax {
		hist = hist[len(hist)-histMax:]
	}
	// Seqs are contiguous: the kept ones are h.seq-len+1 .. h.seq.
	if first := h.seq - uint64(len(hist)) + 1; seq+1 < first {
		return nil, false
	}
	for _, e := range hist {
		_, en, _ := strings.Cut(e.Seq, "-")
		if k, _ := strconv.ParseUint(en, 10, 64); k > seq {
			out = append(out, e)
		}
	}
	return out, true
}

// subscribe registers c and queues the replay after last in one step, so
// no event falls between them. A replay that can't be whole is a reset
// event instead, numbered as the latest so a reconnect resumes from now.
// The channel closes when ctx ends or the subscriber falls behind.
func (h *hub) subscribe(ctx context.Context, c api.Caller, last string) <-chan api.StreamEvent {
	h.mu.Lock()
	var replay []api.StreamEvent
	if last != "" {
		evs, ok := h.after(last)
		if !ok {
			evs = nil
			replay = append(replay, api.StreamEvent{Seq: h.epoch + "-" + strconv.FormatUint(h.seq, 10), Name: api.EventReset})
		}
		for _, e := range evs {
			if api.Visible(c, e) {
				replay = append(replay, e)
			}
		}
	}
	s := &sub{c: c, ch: make(chan api.StreamEvent, len(replay)+subBuffer)}
	for _, e := range replay {
		s.ch <- e
	}
	h.subs[s] = true
	h.mu.Unlock()
	go func() {
		<-ctx.Done()
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.subs[s] {
			delete(h.subs, s)
			close(s.ch)
		}
	}()
	return s.ch
}

// agent keeps an agent event of a request's round and publishes it. An
// event of an older round than the one kept is dropped; a newer round
// starts the ring again.
func (h *hub) agent(id string, round int, e api.AgentEvent) {
	h.mu.Lock()
	r := h.rings[id]
	switch {
	case r == nil || round > r.round:
		r = &ring{round: round}
		h.rings[id] = r
	case round < r.round:
		h.mu.Unlock()
		return
	}
	r.events = append(r.events, e)
	if len(r.events) >= 2*ringMax {
		r.events = append(r.events[:0:0], r.events[len(r.events)-ringMax:]...)
	}
	h.mu.Unlock()
	h.publish(api.StreamEvent{Name: api.EventAgent, Agent: &e})
}

// events returns a copy of the request's kept events if they are of round.
func (h *hub) events(id string, round int) []api.AgentEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := h.rings[id]
	if r == nil || r.round != round {
		return []api.AgentEvent{}
	}
	ev := r.events
	if len(ev) > ringMax {
		ev = ev[len(ev)-ringMax:]
	}
	return append([]api.AgentEvent{}, ev...)
}

// changed is store.File.OnChange: a request.state event when the state or
// the round changed, and one with the same state and round when who picked it
// up, where it is on its way through the remote, the values that a person set or how far its plan is did: the list and the card
// show those too, and read it again. A request that ended drops its kept agent
// events.
func (h *hub) changed(c store.Change) {
	n := latestN(c.New)
	if c.Old == nil || c.Old.State != c.New.State || latestN(*c.Old) != n ||
		c.Old.PickedBy != c.New.PickedBy || remoteStep(*c.Old) != remoteStep(c.New) || c.Old.ValuesVersion != c.New.ValuesVersion || !reflect.DeepEqual(c.Old.Plan, c.New.Plan) ||
		!reflect.DeepEqual(c.Old.Rollout, c.New.Rollout) {
		h.publish(api.StreamEvent{Name: api.EventState, Unit: c.New.Where.Unit,
			State: &api.StateEvent{ID: c.New.ID, State: c.New.Shown(), Round: n}})
	}
	if c.Old != nil && latestN(*c.Old) != n {
		// A round that was taken out leaves its number to the next one, and nothing it said.
		h.mu.Lock()
		if r := h.rings[c.New.ID]; r != nil && (r.round > n || r.round == n && n > latestN(*c.Old)) {
			delete(h.rings, c.New.ID)
		}
		h.mu.Unlock()
	}
	if c.New.State.Terminal() {
		h.mu.Lock()
		delete(h.rings, c.New.ID)
		h.mu.Unlock()
	}
}

// remoteStep is the part of r's remote record the card words differently.
func remoteStep(r store.Request) (s struct {
	phase   store.RemotePhase
	pushed  bool
	trouble store.Trouble
	now     bool // a person sent it onto the plant before its push
	onPlant bool // and it has been there
	again   bool // and is to go there once more
}) {
	if r.Decision != nil && r.Decision.ApplyNow != nil {
		s.now, s.onPlant = true, r.Decision.ApplyNow.AppliedAt != nil
	}
	s.again = r.AgainBy() != nil
	if r.Remote != nil {
		s.phase, s.pushed, s.trouble = r.Remote.Phase, r.Remote.MainPushed, r.Remote.Trouble
	}
	return s
}

func latestN(r store.Request) int {
	if l := r.Latest(); l != nil {
		return l.N
	}
	return 0
}
