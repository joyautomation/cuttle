package gatebrowser

import (
	"errors"
	"testing"
	"time"
)

func TestAge(t *testing.T) {
	p := Pin{Version: "1.2.3.4", Released: Day{time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}}
	for _, c := range []struct {
		now  string
		days int
		want error
	}{
		{"2026-02-28T23:59:59Z", 0, ErrClock},
		{"2020-01-01T00:00:00Z", -2251, ErrClock},
		{"2026-03-01T00:00:00Z", 0, nil},
		{"2026-03-01T01:00:00+02:00", 0, ErrClock}, // still February in UTC
		{"2026-04-29T23:59:59Z", 59, nil},
		{"2026-04-30T00:00:00Z", 60, nil},
		{"2026-05-29T23:59:59Z", 89, nil},
		{"2026-05-30T00:00:00Z", 90, ErrTooOld},
		{"2036-01-01T00:00:00Z", 3593, ErrTooOld},
	} {
		now, err := time.Parse(time.RFC3339, c.now)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.MayRender(now); !errors.Is(err, c.want) || (err == nil) != (c.want == nil) {
			t.Errorf("%s: %v, want %v", c.now, err, c.want)
		}
		if d := p.Days(now); d != c.days {
			t.Errorf("%s: %d days, want %d", c.now, d, c.days)
		}
	}
	if WarnDays != 60 || StopDays != 90 {
		t.Errorf("%d and %d days", WarnDays, StopDays)
	}
}
