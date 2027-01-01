package links

import (
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"
)

// What Probe finds.
const (
	Answers = "answers"
	Silent  = "silent" // it takes connections and doesn't answer
	Down    = "down"   // nothing listens there, or it isn't a broker that lets us in
)

// Probe asks the broker whether it is there, as an MQTT client that connects and leaves again.
func Probe(ctx context.Context, broker string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := new(net.Dialer).DialContext(ctx, "tcp", strings.TrimPrefix(broker, "tcp://"))
	if err != nil {
		if ctx.Err() != nil {
			return Silent
		}
		return Down
	}
	defer c.Close()
	end, _ := ctx.Deadline()
	c.SetDeadline(end)
	// A broker throws out the older of two sessions with one id. naut's are "cuttle-<unit>" and
	// "nautilus-host-cuttle-<unit>", and no unit's name has a _ in it.
	id := fmt.Sprintf("cuttle_look_%d", time.Now().UnixNano()%1e9)
	body := append([]byte{0, 4, 'M', 'Q', 'T', 'T', 4, 2, 0, 10, 0, byte(len(id))}, id...)
	if _, err = c.Write(append([]byte{0x10, byte(len(body))}, body...)); err == nil {
		ack := make([]byte, 4)
		if _, err = io.ReadFull(c, ack); err == nil {
			if ack[0] != 0x20 || ack[3] != 0 {
				return Down
			}
			c.Write([]byte{0xe0, 0})
			return Answers
		}
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return Silent
	}
	return Down
}

// Watch keeps the last answer of a broker, one for all who want to know, and has it asked again,
// one look at a time.
type Watch struct {
	Broker string

	mu   sync.Mutex
	last string
	at   time.Time
	asks bool
}

// State is what the last look found, "" while there is none or it is old: a new one is under way
// then. It waits for nothing.
func (w *Watch) State() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.asks && time.Since(w.at) > 5*time.Second {
		w.asks = true
		go func() {
			s := Probe(context.Background(), w.Broker)
			w.mu.Lock()
			w.last, w.at, w.asks = s, time.Now(), false
			w.mu.Unlock()
		}()
	}
	if time.Since(w.at) > 30*time.Second {
		return ""
	}
	return w.last
}
