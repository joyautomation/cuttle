package serve

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// twinPool is a pool over n free ports that keeps the twins' ports in a file.
func twinPool(t *testing.T, n int) (p *Pool, lo int, file string) {
	t.Helper()
	lo, file = freeRange(t, n), filepath.Join(t.TempDir(), TwinPortsFile)
	return again(t, lo, n, file), lo, file
}

func again(t *testing.T, lo, n int, file string) *Pool {
	t.Helper()
	p, err := NewPool(lo, lo+n-1)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.RememberTwins(file); err != nil {
		t.Fatal(err)
	}
	p.UnitsStarted(0)
	return p
}

func must(t *testing.T, get func(string) (*Lease, error)) *Lease {
	t.Helper()
	l, err := get("x")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// all takes every port that get gives.
func all(get func(string) (*Lease, error)) (ports []int, err error) {
	for {
		l, err := get("x")
		if err != nil {
			return ports, err
		}
		ports = append(ports, l.Port)
	}
}

func TestAPortThatATwinHadGoesToNoUnit(t *testing.T) {
	p, lo, file := twinPool(t, 20)
	tw := must(t, p.AcquireTwin)
	if tw.Port != lo {
		t.Fatalf("the twin has %d, want the first free, %d", tw.Port, lo)
	}
	if b, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(b)) != fmt.Sprintf(`{"ports":[%d]}`, lo) {
		t.Errorf("on the disk while the twin has its port: %q %v", b, err)
	}
	tw.Release()
	for name, p := range map[string]*Pool{"the same serve": p, "the next one": again(t, lo, 20, file)} {
		got, err := all(p.Acquire)
		if len(got) != 19 || slices.Contains(got, lo) {
			t.Errorf("%s: units got %v", name, got)
		}
		want := fmt.Sprintf("port pool exhausted: of %d-%d, only twins get %d, which twins had before. Give more ports with --port-hi", lo, lo+19, lo)
		if err.Error() != want {
			t.Errorf("%s: %q, want %q", name, err, want)
		}
		// The next twin takes it, although no other is free.
		if l := must(t, p.AcquireTwin); l.Port != lo {
			t.Errorf("%s: the next twin has %d, want %d", name, l.Port, lo)
		}
	}
}

// Twins do without before units do.
func TestTwinsLeavePortsForUnits(t *testing.T) {
	p, lo, _ := twinPool(t, 40)
	got, err := all(p.AcquireTwin)
	if len(got) != 10 || !strings.Contains(err.Error(), fmt.Sprintf("of the ports %d-%d twins get at most 10, and 4 stay free beside the 0 that the units need. Twins have 10 now, and beside those and the units' 30 are left.", lo, lo+39)) {
		t.Errorf("twins got %v, then %v", got, err)
	}
	if got, _ := all(p.Acquire); len(got) != 30 {
		t.Errorf("units got %d ports, want 30", len(got))
	}

	p, _, _ = twinPool(t, 40)
	for range 35 {
		must(t, p.Acquire)
	}
	if got, err := all(p.AcquireTwin); len(got) != 1 || !strings.Contains(err.Error(), "4 stay free beside the 35 that the units need. Twins have 1 now, and beside those and the units' 4 are left.") {
		t.Errorf("with 5 ports left, twins got %v, then %v", got, err)
	}
	if got, _ := all(p.Acquire); len(got) != 4 {
		t.Errorf("units got %d of the 4 that stay for them", len(got))
	}

	p, _ = NewPool(18100, 18199)
	p.need = 89
	if _, err := p.AcquireTwin("x"); err != nil && !strings.Contains(err.Error(), "other programs") {
		t.Errorf("11 of the usual ports free: %v", err)
	}
	p, _ = NewPool(18100, 18199)
	p.need = 90
	if _, err := p.AcquireTwin("x"); err == nil || !strings.Contains(err.Error(), "10 stay free beside the 90") {
		t.Errorf("10 of the usual ports free: %v", err)
	}
}

func TestNoTwinWithoutItsPortOnTheDisk(t *testing.T) {
	p, lo, file := twinPool(t, 20)
	if err := os.Remove(filepath.Dir(file)); err != nil {
		t.Fatal(err)
	}
	if l, err := p.AcquireTwin("x"); err == nil {
		t.Errorf("a twin has port %d, and nothing is written", l.Port)
	}
	if l := must(t, p.Acquire); l.Port != lo {
		t.Errorf("no twin had %d, and a unit gets %d", lo, l.Port)
	}
}

func TestAListOfTwinPortsThatCantBeRead(t *testing.T) {
	lo := freeRange(t, 20)
	for _, bad := range []string{"", "{", "{}", "[]", `{"ports":["x"]}`, `{"ports":[0]}`, `{"ports":[70000]}`} {
		file := filepath.Join(t.TempDir(), TwinPortsFile)
		if err := os.WriteFile(file, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		p, _ := NewPool(lo, lo+19)
		if err := p.RememberTwins(file); err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("%q: %v", bad, err)
		}
		if _, err := p.AcquireTwin("x"); err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("%q: a twin's port: %v", bad, err)
		}
		if got, _ := all(p.Acquire); len(got) != 20 {
			t.Errorf("%q: units got %d ports, want all 20", bad, len(got))
		}
		if b, _ := os.ReadFile(file); string(b) != bad {
			t.Errorf("%q was overwritten with %q", bad, b)
		}
	}
}

// A unit's naut takes a port anew at each restart: never one of the twins', also when a
// twin has just left it and it is the first that is free.
func TestAUnitsRestartPassesOverTwinPorts(t *testing.T) {
	p, lo, _ := twinPool(t, 20)
	a, b := must(t, p.AcquireTwin), must(t, p.AcquireTwin)
	a.Release()
	s := NewSupervisor(p)
	seen := make(chan int, 100)
	s.Start(context.Background(), Spec{Name: "u", Port: true, MinBackoff: 5 * time.Millisecond,
		Cmd: func(ctx context.Context, port int) *exec.Cmd {
			seen <- port
			return sh("true")(ctx, port)
		}})
	defer s.StopAll()
	for i := range 4 {
		select {
		case port := <-seen:
			if port != lo+2 {
				t.Errorf("start %d: port %d, want %d", i+1, port, lo+2)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no start")
		}
		b.Release()
	}
}

// A unit that is down for a moment gets its ports back, however many twins start meanwhile.
func TestTwinsTakeNoPortOfAUnitThatIsDown(t *testing.T) {
	p, _, _ := twinPool(t, 100)
	var units []*Lease
	for range 95 {
		units = append(units, must(t, p.Acquire))
	}
	for _, l := range units[:15] {
		l.Release()
	}
	must(t, p.Acquire) // the first is back
	if got, err := all(p.AcquireTwin); len(got) != 0 || !strings.Contains(err.Error(), "the 95 that the units need") {
		t.Errorf("with 14 of 95 down, twins got %v, then %v", got, err)
	}
	for i := range 14 {
		if _, err := p.Acquire("u"); err != nil {
			t.Fatalf("%d of the 14 came back, then: %v", i, err)
		}
	}
}

// Before the units of a start have their ports nobody knows how many they need. And one that failed to
// start has none, and needs them once it is mended.
func TestTwinsWaitForTheUnitsOfAStart(t *testing.T) {
	lo, file := freeRange(t, 40), filepath.Join(t.TempDir(), TwinPortsFile)
	p, _ := NewPool(lo, lo+39)
	if err := p.RememberTwins(file); err != nil {
		t.Fatal(err)
	}
	if _, err := p.AcquireTwin("x"); err == nil || !strings.Contains(err.Error(), "the units of this start come first") {
		t.Errorf("before the units were started: %v", err)
	}
	p.UnitsStarted(17)
	p.UnitsStarted(3) // fewer later: the most counts
	if got, _ := all(p.AcquireTwin); len(got) != 2 {
		t.Errorf("with 17 units to run twins got %v, want 40 - 34 - 4 ports", got)
	}
	// What twins had before they get at once.
	p, _ = NewPool(lo, lo+39)
	if err := p.RememberTwins(file); err != nil {
		t.Fatal(err)
	}
	if l := must(t, p.AcquireTwin); l.Port != lo {
		t.Errorf("the next start: %d, want %d", l.Port, lo)
	}
}

// With a smaller range than before, twins can have had more of it than they get now.
func TestTwinPortsOfALargerRange(t *testing.T) {
	p, lo, file := twinPool(t, 80)
	if got, _ := all(p.AcquireTwin); len(got) != 20 {
		t.Fatalf("twins got %v", got)
	}
	if many := p.TooManyTwinPorts(); many != "" {
		t.Errorf("a quarter: %q", many)
	}
	small := again(t, lo, 25, file)
	want := fmt.Sprintf("twins had 20 of the 25 ports %d-%d before, and a port that a twin had never goes to a unit: 5 are left for units. Give more ports with --port-hi", lo, lo+24)
	if many := small.TooManyTwinPorts(); many != want {
		t.Errorf("%q, want %q", many, want)
	}
	if got, _ := all(small.Acquire); len(got) != 5 {
		t.Errorf("units got %v", got)
	}
}
