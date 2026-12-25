package main

import (
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/serve"
)

func TestTheCardIsToldThatAValueIsCut(t *testing.T) {
	long, short := []byte(`"`+strings.Repeat("7", 5000)+`"`), []byte(`"ends in …"`)
	for _, c := range []struct {
		v   serve.WasLost
		cut bool
	}{{serve.WasLost{Was: long, Now: short}, true}, {serve.WasLost{Was: short, Now: long}, true}, {serve.WasLost{Was: short, Now: short}, false}, {serve.WasLost{Was: short, NowWhy: serve.LostOldList}, false}} {
		x := revertedValue(c.v)
		if x.Cut != c.cut || x.NowWhy != c.v.NowWhy || c.cut && len([]rune(x.Was))+len([]rune(x.Now)) > 4100 {
			t.Errorf("cut %v, why %q, want %v", x.Cut, x.NowWhy, c.cut)
		}
	}
}
