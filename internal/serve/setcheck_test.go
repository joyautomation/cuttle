package serve

import (
	"context"
	"os"
	"sync/atomic"
	"testing"

	"github.com/joyautomation/reef/internal/links"
)

// What looks at the fields can change while units run and looks are under way: the next look is by the new one.
func TestTheLookAtFieldsChangesWhileUnitsRun(t *testing.T) {
	h, _, ctx := plantHost(t, plant{"c1": {"own": {has: "S P"}}})
	if err := os.WriteFile(h.Naut, []byte("#!/bin/sh\necho '{\"diagnostics\":[]}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	of := ownerRun{"c1", "", nautRun{h.Naut, h.nautSum(h.Naut)}}
	look := func() {
		if _, err := h.lookAtFields(ctx, "own", of, []links.Wanted{{Tag: "S", Type: links.Type{Name: "P", Fields: []links.Field{{Name: "Run", Type: "BOOL"}}}}}); err != nil {
			t.Error(err)
		}
	}
	look()
	first, set := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(set)
		<-first
		h.SetCheckFields(nil)
	}()
	var byNew atomic.Int32
	close(first)
	look() // beside the setter
	<-set
	h.SetCheckFields(func(context.Context, string, string, string) ([]byte, int, error) {
		byNew.Add(1)
		return []byte(`{"diagnostics":[]}`), 0, nil
	})
	look()
	if n := byNew.Load(); n != 1 {
		t.Errorf("the new one looked %d times, want once", n)
	}
}
