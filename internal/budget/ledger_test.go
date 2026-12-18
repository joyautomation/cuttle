package budget

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type clock struct{ t atomic.Int64 }

func newClock(s string) *clock {
	c := &clock{}
	c.set(s)
	return c
}
func (c *clock) set(s string) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	c.t.Store(t.UnixNano())
}
func (c *clock) now() time.Time { return time.Unix(0, c.t.Load()) }

func open(t *testing.T, capUSD float64, c *clock) (*Ledger, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ledger.json")
	var now func() time.Time
	if c != nil {
		now = c.now
	}
	l, err := Open(p, capUSD, now)
	if err != nil {
		t.Fatal(err)
	}
	return l, p
}

// 0 (and below, and NaN) is refused, never unlimited.
func TestZeroRefused(t *testing.T) {
	for _, v := range []float64{0, -1, nan()} {
		if _, err := Open(filepath.Join(t.TempDir(), "l"), v, nil); err == nil {
			t.Errorf("cap %v accepted", v)
		}
	}
}

func nan() float64 { var z float64; return z / z }

// Many rounds at once can't hold more than the day has: exactly cap/n of
// them win, however they race.
func TestConcurrentHoldsCantOvershoot(t *testing.T) {
	l, _ := open(t, 10, nil) // $10
	var won atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if l.Hold(200_000) == nil { // $0.20
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	if won.Load() != 50 {
		t.Errorf("%d holds fit, want 50", won.Load())
	}
	if l.Free() != 0 || l.InFlight() != 10_000_000 {
		t.Errorf("free %d held %d", l.Free(), l.InFlight())
	}
}

// Spend survives a restart; so does a hold in flight at a crash (it
// counts at its whole reservation).
func TestRestartKeepsSpend(t *testing.T) {
	c := newClock("2026-12-12T10:00:00Z")
	l, p := open(t, 50, c)
	if err := l.Hold(3_000_000); err != nil {
		t.Fatal(err)
	}
	l.Charge(3_000_000, 2_500_000) // spent 2.5, the rest of the hold credited below
	l.Release(0)
	if err := l.Hold(1_000_000); err != nil { // in flight at the "crash"
		t.Fatal(err)
	}
	l2, err := Open(p, 50, c.now)
	if err != nil {
		t.Fatal(err)
	}
	if st := l2.Status(); st.SpentUSD != 3.5 || l2.Err() != nil {
		t.Errorf("after restart: %+v", st)
	}
	if l2.InFlight() != 0 {
		t.Error("a hold was reloaded as in flight")
	}
}

// At 00:00 UTC the day starts again; a file from yesterday isn't spent.
func TestUTCRollover(t *testing.T) {
	c := newClock("2026-12-12T23:59:59Z")
	l, _ := open(t, 50, c)
	l.Hold(1_000_000)
	l.Charge(1_000_000, 1_000_000)
	if st := l.Status(); st.SpentUSD != 1 || st.Day != "2026-12-12" || st.ResetsAt != "2026-12-13T00:00:00Z" {
		t.Fatalf("%+v", st)
	}
	c.set("2026-12-13T00:00:00Z")
	if st := l.Status(); st.SpentUSD != 0 || st.Day != "2026-12-13" || st.RemainingUSD != 50 {
		t.Errorf("after midnight: %+v", st)
	}
	// A restart on the new day reads yesterday's file as nothing spent.
	c4 := newClock("2026-12-12T23:59:59Z")
	l5, p5 := open(t, 50, c4)
	l5.Charge(0, 1_000_000)
	c4.set("2026-12-13T08:00:00Z")
	l3, _ := Open(p5, 50, c4.now)
	if st := l3.Status(); st.SpentUSD != 0 || l3.Err() != nil {
		t.Errorf("yesterday's file counted: %+v", st)
	}
	// A zone other than UTC doesn't move the day.
	loc := time.FixedZone("x", -8*3600)
	l4, _ := Open(filepath.Join(t.TempDir(), "l"), 50, func() time.Time { return time.Date(2026, 12, 12, 17, 0, 0, 0, loc) })
	if l4.Status().Day != "2026-12-13" {
		t.Errorf("day %s", l4.Status().Day)
	}
}

// A file that doesn't parse, or can't be read, fails closed.
func TestCorruptFailsClosed(t *testing.T) {
	for name, content := range map[string]string{
		"garbage":  "{not json",
		"empty":    "",
		"negative": `{"day":"2026-12-12","spent_micro_usd":-5}`,
		"baddate":  `{"day":"yesterday","spent_micro_usd":1}`,
		"extra":    `{"day":"2026-12-12","spent_micro_usd":1,"x":1}`,
		"trailing": `{"day":"2026-12-12","spent_micro_usd":1} {}`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newClock("2026-12-12T10:00:00Z")
			p := filepath.Join(t.TempDir(), "ledger.json")
			os.WriteFile(p, []byte(content), 0o600)
			l, err := Open(p, 50, c.now)
			if err != nil {
				t.Fatal(err)
			}
			if l.Err() == nil || !strings.Contains(l.Err().Error(), "no new rounds") {
				t.Fatalf("err %v", l.Err())
			}
			if err := l.Hold(1); err == nil {
				t.Error("a hold was granted")
			}
			if _, err := l.Start(); err == nil || errors.Is(err, ErrExhausted) {
				t.Errorf("start: %v", err)
			}
			if l.Free() != 0 || !l.Status().Exhausted || l.Status().Error == "" {
				t.Errorf("%+v", l.Status())
			}
			if b, _ := os.ReadFile(p); string(b) != content {
				t.Errorf("the file was overwritten: %q", b)
			}
		})
	}
	// Unreadable: a directory where the file should be.
	p := filepath.Join(t.TempDir(), "ledger.json")
	os.Mkdir(p, 0o700)
	l, _ := Open(p, 50, nil)
	if l.Err() == nil || l.Hold(1) == nil {
		t.Error("an unreadable ledger granted a hold")
	}
}

// A write that fails grants nothing: the hold is undone, the error comes
// back, and the ledger stays closed. The state dir can't be written at
// Open either: it opens closed.
func TestWriteFailureFailsClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	l, p := open(t, 50, nil)
	os.Chmod(filepath.Dir(p), 0o500)
	defer os.Chmod(filepath.Dir(p), 0o700)
	if err := l.Hold(5_000_000); err == nil {
		t.Fatal("a hold was granted that couldn't be saved")
	}
	if l.InFlight() != 0 || l.Err() == nil || l.Hold(1) == nil {
		t.Errorf("held %d err %v", l.InFlight(), l.Err())
	}
	st := l.Status()
	if !st.Exhausted || st.Error == "" || strings.Contains(st.Error, filepath.Dir(p)) || strings.Contains(st.Error, "permission") {
		t.Errorf("the status leaks detail or isn't closed: %+v", st)
	}
	// Opening in a dir that can't be written fails closed at once.
	l2, err := Open(filepath.Join(filepath.Dir(p), "other.json"), 50, nil)
	if err != nil {
		t.Fatal(err)
	}
	if l2.Err() == nil || l2.Hold(1) == nil {
		t.Error("a ledger that can't be written opened healthy")
	}
}

// A hold across midnight: the new day carries it, in the file too, and
// settling it charges the new day. A restart in between doesn't forget it.
func TestHoldAcrossMidnight(t *testing.T) {
	c := newClock("2026-12-12T23:59:00Z")
	l, p := open(t, 50, c)
	l.Hold(40_000_000)
	l.Charge(40_000_000, 40_000_000)
	l.Hold(9_000_000)
	c.set("2026-12-13T00:00:01Z")
	if l.Free() != 41_000_000 { // rolls; the 9 in flight still count
		t.Fatalf("free %d", l.Free())
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), `"2026-12-13"`) || !strings.Contains(string(b), "9000000") {
		t.Errorf("the file didn't follow the roll: %s", b)
	}
	l2, _ := Open(p, 50, c.now)
	if l2.Free() != 41_000_000 {
		t.Errorf("a restart after midnight has %d free", l2.Free())
	}
	l.Charge(9_000_000, 9_000_000)
	if st := l.Status(); st.SpentUSD != 9 || st.RemainingUSD != 41 || l.InFlight() != 0 {
		t.Errorf("%+v held %d", st, l.InFlight())
	}
	// A release that comes first after midnight rolls too.
	c2 := newClock("2026-12-12T23:59:00Z")
	l3, p3 := open(t, 50, c2)
	l3.Hold(5_000_000)
	c2.set("2026-12-13T00:00:01Z")
	l3.Release(5_000_000)
	if b, _ := os.ReadFile(p3); !strings.Contains(string(b), `"2026-12-13"`) || !strings.Contains(string(b), `:0}`) {
		t.Errorf("release didn't roll: %s", b)
	}
}

// A file whose day is after the clock's fails closed: never read as $0,
// never written over; and a clock stepped back later keeps today's spend.
func TestClockBehindFailsClosed(t *testing.T) {
	c := newClock("2026-12-12T10:00:00Z")
	p := filepath.Join(t.TempDir(), "ledger.json")
	content := `{"day":"2026-12-13","spent_micro_usd":100000000}`
	os.WriteFile(p, []byte(content), 0o600)
	l, _ := Open(p, 200, c.now)
	if l.Err() == nil || !strings.Contains(l.Err().Error(), "clock is behind") || l.Hold(1) == nil {
		t.Fatalf("err %v", l.Err())
	}
	l.Charge(0, 5)
	l.Release(1)
	if b, _ := os.ReadFile(p); string(b) != content {
		t.Errorf("written over: %s", b)
	}
	// Running: the clock steps back a day; the spend stays today's.
	c2 := newClock("2026-12-13T10:00:00Z")
	l2, _ := open(t, 50, c2)
	l2.Hold(3_000_000)
	l2.Charge(3_000_000, 3_000_000)
	c2.set("2026-12-12T10:00:00Z")
	if st := l2.Status(); st.SpentUSD != 3 || st.Day != "2026-12-13" {
		t.Errorf("rolled backwards: %+v", st)
	}
}

// A ledger that opened corrupt never writes, from Charge or Release either;
// Open clears temp files a crash left; the status has no path.
func TestCorruptNeverWritesAndTempsCleared(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "ledger.json")
	os.WriteFile(p, []byte("{bad"), 0o600)
	stale := filepath.Join(dir, ".ledger-123")
	os.WriteFile(stale, []byte("x"), 0o600)
	l, _ := Open(p, 50, nil)
	l.Charge(0, 1_000_000)
	l.Release(1)
	if b, _ := os.ReadFile(p); string(b) != "{bad" {
		t.Errorf("written over: %q", b)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("a stale temp file stayed")
	}
	if e := l.Status().Error; e == "" || strings.Contains(e, dir) || strings.Contains(e, "invalid character") {
		t.Errorf("status error %q", e)
	}
	if got := Reason(l.Err()); got != l.Status().Error {
		t.Errorf("Reason %q", got)
	}
}

// A release credits back exactly what was held, once.
func TestReleaseCreditsBack(t *testing.T) {
	l, _ := open(t, 10, nil)
	l.Hold(4_000_000)
	if l.Free() != 6_000_000 {
		t.Fatal(l.Free())
	}
	l.Release(4_000_000)
	if l.Free() != 10_000_000 || l.InFlight() != 0 {
		t.Errorf("free %d held %d", l.Free(), l.InFlight())
	}
	l.Hold(4_000_000)
	l.Settle(4_000_000, 1_000_000) // used 1, 3 credited back
	if st := l.Status(); st.SpentUSD != 1 || st.RemainingUSD != 9 {
		t.Errorf("%+v", st)
	}
}

// The used-up day says so in plain words, and a round can't start.
func TestExhaustedMessage(t *testing.T) {
	c := newClock("2026-12-12T10:00:00Z")
	l, _ := open(t, 50, c)
	if f, err := l.Start(); err != nil || f != 50_000_000 {
		t.Fatalf("%d %v", f, err)
	}
	l.Hold(49_700_000) // $0.30 left: under the least a round can use
	l.Charge(49_700_000, 49_700_000)
	_, err := l.Start()
	if !errors.Is(err, ErrExhausted) || err.Error() != "daily budget of $50 used; resets at 00:00 UTC" {
		t.Errorf("%v", err)
	}
	if !l.Status().Exhausted {
		t.Error("status not exhausted")
	}
	// Midnight gives it back.
	c.set("2026-12-13T00:00:01Z")
	if _, err := l.Start(); err != nil {
		t.Errorf("after reset: %v", err)
	}
}

func TestChangedWakes(t *testing.T) {
	l, _ := open(t, 10, nil)
	ch := l.Changed()
	l.Hold(1)
	select {
	case <-ch:
		t.Fatal("a hold woke the waiters (only settling frees room)")
	default:
	}
	l.Release(1)
	select {
	case <-ch:
	default:
		t.Error("a release didn't wake the waiters")
	}
}

// A ledger file that can't be read fails closed, and is never written over
// (as $0 spent, or at all).
func TestUnreadableFailsClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	c := newClock("2026-12-13T10:00:00Z")
	p := filepath.Join(t.TempDir(), "ledger.json")
	want := `{"day":"2026-12-13","spent_micro_usd":7000000}` + "\n"
	if err := os.WriteFile(p, []byte(want), 0o000); err != nil {
		t.Fatal(err)
	}
	l, err := Open(p, 50, c.now)
	if err != nil {
		t.Fatal(err)
	}
	if l.Err() == nil || l.Hold(1) == nil || !l.Status().Exhausted {
		t.Fatalf("an unreadable ledger opened healthy: %v %+v", l.Err(), l.Status())
	}
	l.Charge(0, 1_000_000) // a charge on a broken ledger: still no write
	os.Chmod(p, 0o600)
	if b, _ := os.ReadFile(p); string(b) != want {
		t.Errorf("the unreadable ledger was written over: %q", b)
	}
}

// Each write syncs the temp file before the rename and the directory
// after it; a failed sync is a failed write, and the ledger fails closed.
func TestWriteSyncsFileAndDir(t *testing.T) {
	var order []string
	defer func(f, d func(*os.File) error) { syncFile, syncDir = f, d }(syncFile, syncDir)
	syncFile = func(f *os.File) error {
		if _, err := os.Stat(f.Name()); err != nil {
			t.Errorf("file sync of a gone temp file: %v", err)
		}
		order = append(order, "file:"+filepath.Base(f.Name())[:8])
		return f.Sync()
	}
	syncDir = func(d *os.File) error { order = append(order, "dir"); return d.Sync() }
	l, p := open(t, 50, nil)
	if err := l.Hold(1_000_000); err != nil {
		t.Fatal(err)
	}
	// Open's test write and the hold: each a file sync, then a dir sync.
	want := []string{"file:.ledger-", "dir", "file:.ledger-", "dir"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Errorf("syncs: %v, want %v", order, want)
	}
	if b, _ := os.ReadFile(p); !strings.Contains(string(b), `"spent_micro_usd":1000000`) {
		t.Errorf("ledger: %s", b)
	}

	syncFile = func(*os.File) error { return errors.New("EIO") }
	if err := l.Hold(1_000_000); err == nil {
		t.Fatal("a hold was granted whose write didn't sync")
	}
	if l.Err() == nil {
		t.Error("a failed sync left the ledger healthy")
	}
	if stale, _ := filepath.Glob(filepath.Join(filepath.Dir(p), ".ledger-*")); len(stale) != 0 {
		t.Errorf("temp files left: %v", stale)
	}
}

// A ledger that failed a write stays broken when the cause goes away: a
// person looks and restarts (it may have lost a charge in between).
func TestNoSelfRecoveryAfterWriteFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	l, p := open(t, 50, nil)
	os.Chmod(filepath.Dir(p), 0o500)
	if err := l.Hold(1_000_000); err == nil {
		os.Chmod(filepath.Dir(p), 0o700)
		t.Fatal("a hold was granted that couldn't be saved")
	}
	os.Chmod(filepath.Dir(p), 0o700)
	if l.Hold(1) == nil || l.Err() == nil || !l.Status().Exhausted {
		t.Errorf("the ledger recovered by itself: %v %+v", l.Err(), l.Status())
	}
}
