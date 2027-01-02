package instance

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/system"
)

// noUnits is a plant without any.
type noUnits struct{ reconcile.Host }

func (noUnits) System(string) (*system.System, error) { return &system.System{}, nil }
func (noUnits) Running() map[string]string            { return nil }

// An apply of single units doesn't say that every unit runs its commit, which is what the next start of a builder goes by.
func TestAnApplyOfSingleUnitsIsntNotedAsWhatAllRun(t *testing.T) {
	i := &Instance{Name: "a", StateDir: t.TempDir(), Nauts: &serve.NautHost{}, Sup: serve.NewSupervisor(nil), Rec: &reconcile.Reconciler{Host: noUnits{}, Instance: "a"}}
	for _, c := range []struct {
		req  contract.ApplyRequest
		want string
	}{{contract.ApplyRequest{Commit: "v1"}, "v1"}, {contract.ApplyRequest{Commit: "v2", To: map[string]string{}}, "v1"}, {contract.ApplyRequest{Commit: "v3"}, "v3"}} {
		if res, err := i.Apply(context.Background(), c.req); err != nil || !res.OK || i.Last() != c.want {
			t.Errorf("%+v: %+v %v, noted %q", c.req, res, err, i.Last())
		}
	}
}

// letsGo is one that releases.
type letsGo struct{ noUnits }

func (letsGo) Release(context.Context, string) (reconcile.Released, error) {
	return reconcile.Released{Values: "none"}, nil
}

// run.json, which other commands go by, is written anew once a unit is released, as after an apply.
func TestAReleaseIsNotedForOthers(t *testing.T) {
	i := &Instance{Name: "a", StateDir: t.TempDir(), Nauts: &serve.NautHost{}, Sup: serve.NewSupervisor(nil)}
	i.Rec = &reconcile.Reconciler{Host: letsGo{}, Instance: "a"}
	if out, err := i.Release(context.Background(), "u"); err != nil || out.Values != "none" {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(i.StateDir, "run.json")); err != nil {
		t.Error(err)
	}
}
