package follow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/api"
)

// What is run between two rounds can end the loop: no unit is touched after it, also when a new version waits.
func TestBetweenEndsTheLoop(t *testing.T) {
	t.Parallel()
	b, f, _, v2 := changed(t)
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	over := make(chan struct{})
	go func() { f.Run(c); close(over) }()

	no := errors.New("the key can't be read")
	if err := f.Between(c, func(context.Context) (bool, error) { return false, no }); err != no {
		t.Fatalf("%v", err)
	}
	if err := f.Between(c, func(context.Context) (bool, error) { return false, nil }); err != nil {
		t.Fatalf("the loop doesn't go on after a failure: %v", err)
	}
	var reqs int
	if err := f.Between(c, func(context.Context) (bool, error) {
		b.version(map[string]string{"units/pump/main.st": "(* after the end *)\n"})
		b.sign(nil)
		f.applied = false // as when one that it obeys still waits for the units
		reqs = len(b.plant.reqs)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-over:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop goes on")
	}
	if len(b.plant.reqs) != reqs {
		t.Errorf("the units were asked for more after the end: %+v", b.plant.reqs[reqs:])
	}
	b.runs("pump="+v2, "tank="+v2)
	for name, click := range map[string]func() error{
		"go back": func() error { return f.GoBack(c, "ann", v2) },
		"let go":  func() error { return f.LetGo(c, "ann", v2) },
		"again": func() error {
			return f.Between(c, func(context.Context) (bool, error) { t.Error("it ran"); return true, nil })
		},
	} {
		var e *api.Error
		if err := click(); !errors.As(err, &e) || e.Code != api.CodeWrongState {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The one who asks can go away: what the loop took is done all the same.
func TestBetweenOutlivesTheAsker(t *testing.T) {
	t.Parallel()
	_, f, _, _ := changed(t)
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	over := make(chan struct{})
	go func() { f.Run(c); close(over) }()
	mine, gone := context.WithCancel(c)
	got := make(chan error, 1)
	err := f.Between(mine, func(loops context.Context) (bool, error) {
		gone()
		time.Sleep(20 * time.Millisecond)
		got <- loops.Err()
		return true, nil
	})
	<-over
	if in := <-got; in != nil || err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("in the loop %v, to the asker %v", in, err)
	}
}

// An error after the point of no return ends the loop all the same.
func TestBetweenEndsWithAnErrorToo(t *testing.T) {
	t.Parallel()
	_, f, _, _ := changed(t)
	over := make(chan struct{})
	go func() { f.Run(ctx); close(over) }()
	no := errors.New("it signed, and can't build")
	if err := f.Between(ctx, func(context.Context) (bool, error) { return true, no }); err != no {
		t.Errorf("%v", err)
	}
	select {
	case <-over:
	case <-time.After(5 * time.Second):
		t.Fatal("the loop goes on")
	}
}

// What is asked while the units are on their way to a version waits until they are there.
func TestBetweenWaitsForAnApply(t *testing.T) {
	t.Parallel()
	b, f, _, _ := changed(t)
	v3 := b.version(map[string]string{"units/tank/nautilus.yaml": tankTwo + "# three\n"})
	b.sign(nil)
	began, goOn := make(chan struct{}), make(chan struct{})
	real, first := b.plant.export, true
	b.plant.export = func(ctx context.Context, commit, dst string) error {
		if first {
			first = false
			close(began)
			<-goOn
		}
		return real(ctx, commit, dst)
	}
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	over := make(chan struct{})
	go func() { f.Run(c); close(over) }()
	<-began
	ran, ended := make(chan map[string]string, 1), make(chan error, 1)
	go func() {
		ended <- f.Between(c, func(context.Context) (bool, error) { ran <- b.plant.Running(); return true, nil })
	}()
	select {
	case <-ran:
		t.Error("it ran beside an apply")
	case <-time.After(200 * time.Millisecond):
	}
	close(goOn)
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	if r := <-ran; r["tank"] != v3 || r["pump"] != v3 {
		t.Errorf("it ran before the units were there: %v", r)
	}
	<-over
}
