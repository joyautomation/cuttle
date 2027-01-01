package instance

import (
	"sync"
	"testing"

	"github.com/joyautomation/reef/internal/proxy"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/twin"
)

// An instance that serves gets its twins later: they are guarded as its units are, while pages ask for the origins.
func TestTwinsComeLater(t *testing.T) {
	pool, err := serve.NewPool(21000, 21010)
	if err != nil {
		t.Fatal(err)
	}
	sup := serve.NewSupervisor(pool)
	i := &Instance{FrontOrigin: "http://127.0.0.1:8080", StateDir: t.TempDir(), Pool: pool, Sup: sup,
		Nauts: &serve.NautHost{StateDir: t.TempDir(), Sup: sup, Ctx: t.Context()},
		Guard: proxy.Guard{All: true, Logf: t.Logf}}
	stop := make(chan struct{})
	var asking sync.WaitGroup
	asked := make(chan struct{}, 1)
	asking.Go(func() {
		for {
			i.Origins()
			select {
			case asked <- struct{}{}:
			default:
			}
			select {
			case <-stop:
				return
			default:
			}
		}
	})
	<-asked
	m := &twin.Manager{}
	i.SetTwins(m)
	close(stop)
	asking.Wait()
	if i.Twins != m || !m.Guard.All || m.Guard.Logf == nil || m.Guard.Origins == nil || m.Guard.Origins().Front != i.FrontOrigin {
		t.Errorf("the twins' guard: %+v", m.Guard)
	}
	i.Close()
}

// The end of an instance can come as it gets its twins.
func TestCloseBesideTheTwins(t *testing.T) {
	pool, err := serve.NewPool(21000, 21010)
	if err != nil {
		t.Fatal(err)
	}
	sup := serve.NewSupervisor(pool)
	i := &Instance{StateDir: t.TempDir(), Pool: pool, Sup: sup, Nauts: &serve.NautHost{StateDir: t.TempDir(), Sup: sup, Ctx: t.Context()}}
	var both sync.WaitGroup
	both.Go(func() { i.SetTwins(&twin.Manager{}) })
	both.Go(i.Close)
	both.Wait()
}
