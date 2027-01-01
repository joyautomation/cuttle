package builder

import (
	"context"
	"testing"

	"github.com/joyautomation/reef/internal/olddata"
	"github.com/joyautomation/reef/internal/store"
)

type nothingDeclared struct{ Workspace }

func (nothingDeclared) Declared(context.Context, string) (Declared, error) { return Declared{}, nil }

// Reef's own records are no control. A file in the old one's folder is none of them: it is judged as any other.
func TestOldFolderCanBeControl(t *testing.T) {
	b := &Builder{WS: nothingDeclared{}}
	for p, want := range map[string]string{".reef/x.st": "", olddata.Dir + "/x.st": store.MovesUnsure} {
		if got, err := b.movesIn(t.Context(), "a", "b", []string{p}); got != want || err != nil {
			t.Errorf("%s: %q %v, want %q", p, got, err, want)
		}
	}
}
