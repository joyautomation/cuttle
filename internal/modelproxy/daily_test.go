package modelproxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/joyautomation/cuttle/internal/budget"
)

func dayLedger(t *testing.T, capUSD float64) *budget.Ledger {
	t.Helper()
	l, err := budget.Open(filepath.Join(t.TempDir(), "ledger.json"), capUSD, nil)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

const turn = `{"model":"claude-opus-5-5","stream":true,"max_tokens":50000}`

// Rounds running at once draw from one day: four sessions, each with a
// round budget of $100, can't spend more than the day's $3 together.
func TestDailyConcurrentRoundsCantOvershoot(t *testing.T) {
	// A turn reserves about $1 and costs $0.80.
	// The stub stops at max_tokens, as the API does.
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Max int `json:"max_tokens"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &req)
		jsonReply(fmt.Sprintf(`{"input_tokens":0,"output_tokens":%d}`, min(40000, req.Max)))(w, r)
	})
	px := u.proxy(t)
	led := dayLedger(t, 3)
	var wg sync.WaitGroup
	var sessions []*Session
	for i := 0; i < 4; i++ {
		s, err := px.Open(Options{BudgetUSD: 100, Ledger: led})
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, s)
		wg.Add(1)
		go func() {
			defer wg.Done()
			c := client(s.Socket)
			for j := 0; j < 4; j++ {
				post(t, c, "/v1/messages", turn, nil)
			}
		}()
	}
	wg.Wait()
	var sum int64
	for _, s := range sessions {
		s.Close()
		sum += s.SpentMicro()
	}
	st := led.Status()
	if st.SpentUSD > 3 || float64(sum)/1e6 > 3 {
		t.Errorf("the day overshot: ledger %v, sessions %v of 3", st.SpentUSD, float64(sum)/1e6)
	}
	if sum == 0 || led.InFlight() != 0 {
		t.Errorf("nothing ran (%d) or holds leaked (%d)", sum, led.InFlight())
	}
	if want := float64(sum) / 1e6; !near(st.SpentUSD, want) {
		t.Errorf("ledger says %v, sessions %v", st.SpentUSD, want)
	}
}

// A day with nothing left refuses the turn before it goes upstream, and
// the round counts as over budget.
func TestDailyExhaustedRefuses(t *testing.T) {
	u := newUpstream(t, jsonReply(`{"input_tokens":0,"output_tokens":10}`))
	led := dayLedger(t, 0.05) // under MinOutputTokens of Opus output
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100, Ledger: led})
	defer s.Close()
	code, body := post(t, client(s.Socket), "/v1/messages", turn, nil)
	if code != http.StatusBadRequest || u.hits.Load() != 0 || !s.OverBudget() {
		t.Errorf("%d %s hits %d over %v", code, body, u.hits.Load(), s.OverBudget())
	}
}

// A turn is clamped to what the day leaves, not to the round's budget.
func TestDailyClampsToWhatTheDayLeaves(t *testing.T) {
	u := newUpstream(t, jsonReply(`{"input_tokens":0,"output_tokens":100}`))
	led := dayLedger(t, 0.5) // about 25K output tokens of Opus
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100, Ledger: led})
	defer s.Close()
	code, body := post(t, client(s.Socket), "/v1/messages", turn, nil)
	u.mu.Lock()
	sent := string(u.body)
	u.mu.Unlock()
	if code != 200 || !contains(sent, `"max_tokens":249`) {
		t.Errorf("%d %s sent %s", code, body, sent)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// A request that fails upstream releases its reservation, once: the day
// is back to the cap exactly, not above it.
func TestDailyReleaseOnce(t *testing.T) {
	u := newUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"type":"error","error":{"type":"api_error","message":"x"}}`, http.StatusInternalServerError)
	})
	led := dayLedger(t, 5)
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100, Ledger: led})
	post(t, client(s.Socket), "/v1/messages", turn, nil)
	s.Close()
	if u.hits.Load() != 1 {
		t.Fatalf("hits %d", u.hits.Load())
	}
	if led.Free() != 5_000_000 || led.InFlight() != 0 || led.Status().SpentUSD != 0 {
		t.Errorf("free %d held %d spent %v", led.Free(), led.InFlight(), led.Status().SpentUSD)
	}
	// The session-level release is idempotent too.
	if err := led.Hold(1_000_000); err != nil {
		t.Fatal(err)
	}
	c := &charge{s: &Session{opt: Options{Ledger: led}, settled: make(chan struct{}), held: 1_000_000}, held: 1_000_000}
	c.release()
	c.release()
	if led.Free() != 5_000_000 {
		t.Errorf("a double release credited %d", led.Free())
	}
}

// A ledger that is broken refuses every turn.
func TestDailyBrokenLedgerRefuses(t *testing.T) {
	u := newUpstream(t, jsonReply(`{"input_tokens":0,"output_tokens":10}`))
	p := filepath.Join(t.TempDir(), "ledger.json")
	writeFile(t, p, "{broken")
	led, _ := budget.Open(p, 50, nil)
	s, _ := u.proxy(t).Open(Options{BudgetUSD: 100, Ledger: led})
	defer s.Close()
	code, _ := post(t, client(s.Socket), "/v1/messages", turn, nil)
	if code != http.StatusBadRequest || u.hits.Load() != 0 || !s.OverBudget() {
		t.Errorf("%d hits %d", code, u.hits.Load())
	}
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}
