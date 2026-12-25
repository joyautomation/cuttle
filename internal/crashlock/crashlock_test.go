package crashlock

import (
	"path/filepath"
	"testing"
	"time"
)

func TestASecondHolderWaits(t *testing.T) {
	path = filepath.Join(t.TempDir(), "lock")
	first, err := Hold()
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		second, err := Hold()
		if err == nil {
			second()
		}
		got <- err
	}()
	select {
	case err := <-got:
		t.Fatalf("taken twice: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	first()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("not taken after the release")
	}
}
