package store

import (
	"encoding/json"
	"testing"
)

// A request stored before results named units elsewhere reads as it did.
func TestShown(t *testing.T) {
	for name, c := range map[string]struct {
		stored string
		want   State
	}{
		"applied, no list":    {`{"state":"applied","apply":{"commit":"c","ok":true,"units":[]}}`, Applied},
		"applied, no result":  {`{"state":"applied"}`, Applied},
		"some elsewhere":      {`{"state":"applied","apply":{"ok":true,"elsewhere":[{"unit":"u","on":"b"}]}}`, AppliedHere},
		"all elsewhere":       {`{"state":"applied","apply":{"ok":true,"none_here":true,"elsewhere":[{"unit":"u","on":"b"}]}}`, Unconfirmed},
		"nothing runs it":     {`{"state":"applied","apply":{"ok":true,"none_here":true,"unassigned":["u"]}}`, Merged},
		"and one here too":    {`{"state":"applied","apply":{"ok":true,"unassigned":["u"]}}`, Applied},
		"and one elsewhere":   {`{"state":"applied","apply":{"ok":true,"none_here":true,"unassigned":["u"],"elsewhere":[{"unit":"v","on":"b"}]}}`, Unconfirmed},
		"nothing, and failed": {`{"state":"apply-failed","apply":{"ok":false,"none_here":true,"unassigned":["u"]}}`, ApplyFailed},
		"failed stays failed": {`{"state":"apply-failed","apply":{"ok":false,"elsewhere":[{"unit":"u","on":"b"}]}}`, ApplyFailed},
		"told, not pushed":    {`{"state":"apply-failed","remote":{"announced":true},"apply":{"ok":false,"units":[],"elsewhere":[{"unit":"u","on":"b"}]}}`, Unconfirmed},
		"told, tried here":    {`{"state":"apply-failed","remote":{"announced":true},"apply":{"ok":false,"units":[{"unit":"v"}],"elsewhere":[{"unit":"u","on":"b"}]}}`, ApplyFailed},
		"told, a failed try":  {`{"state":"apply-failed","remote":{"announced":true},"apply":{"ok":false,"units":[],"error":"x","elsewhere":[{"unit":"u","on":"b"}]}}`, ApplyFailed},
		"told, none there":    {`{"state":"apply-failed","remote":{"announced":true},"apply":{"ok":false,"units":[]}}`, ApplyFailed},
		"not known":           {`{"state":"apply-failed","remote":{"not_known":true},"apply":{"ok":false,"units":[],"elsewhere":[{"unit":"u","on":"b"}]}}`, Unconfirmed},
		"known not to be":     {`{"state":"apply-failed","remote":{},"apply":{"ok":false,"units":[],"elsewhere":[{"unit":"u","on":"b"}]}}`, ApplyFailed},
		"on its way":          {`{"state":"applying","apply":{"ok":true,"elsewhere":[{"unit":"u","on":"b"}]}}`, Applying},
	} {
		var r Request
		if err := json.Unmarshal([]byte(c.stored), &r); err != nil {
			t.Fatal(err)
		}
		if got := r.Shown(); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
		if c.want == Merged { // a service that waits for "applied" doesn't wait for ever
			c.want = Applied
		}
		if got := r.ShownV1(); got != c.want {
			t.Errorf("%s: a service is told %s, want %s", name, got, c.want)
		}
	}
}
