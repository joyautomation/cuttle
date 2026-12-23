package main

// serve --fake-agent's development runner: the real runner code,
// in-process, against serve's own front over loopback HTTP, so every round
// crosses the real routes. Its token lives only in memory, and its state
// is a subdir of serve's: <state>/dev-runner, never the state dir itself.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/joyautomation/cuttle/internal/runner"
)

func init() { startDevRunner = runDevRunner }

// runDevRunner runs the development runner until ctx ends. serve calls it
// in a goroutine once the front listens.
func runDevRunner(ctx context.Context, d devRunner) error {
	if d.Script == "" {
		return errors.New("dev runner: no fake agent script")
	}
	if d.State == "" || filepath.Base(d.State) != "dev-runner" {
		return fmt.Errorf("dev runner: state %q isn't <state>/dev-runner", d.State)
	}
	u, err := runner.CheckServer(d.BaseURL)
	if err != nil {
		return fmt.Errorf("dev runner: %w", err)
	}
	r, err := newRunner(ctx, runnerOpts{
		State: d.State, Naut: d.NautPath, NautVersion: d.NautVersion, Script: d.Script,
		DailyBudgetUSD: 50, Log: log.New(os.Stderr, "dev-runner: ", log.LstdFlags),
		// serve's state dir (the store, every attachment): no sandbox root
		// may be it or contain it.
		Refuse: []string{filepath.Dir(d.State)},
	})
	if err != nil {
		return fmt.Errorf("dev runner: %w", err)
	}
	r.Client = runner.NewClient(u, d.Token, nil)
	return r.Run(ctx)
}
