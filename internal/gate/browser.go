package gate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

// Browser is what the gate opens screens in.
type Browser struct {
	// Runner has the browser, for the profile Render. It is not the gate's
	// other Runner: a fault in the browser's folder must not stop the checks.
	Runner sandbox.Runner
	// MayRender is asked before every render: an error says why there is none
	// now, such as a browser that is too old.
	MayRender func() error
}

// render runs naut check with the browser on the project in dir. Every render
// goes through here, so none starts without asking MayRender. wrap may put
// another command around naut's.
func (g *Gate) render(ctx context.Context, unit, dir string, wrap func(...string) []string) (*outcome, *store.GateStep, error) {
	if g.Browser == nil || g.Browser.Runner == nil || g.Browser.MayRender == nil {
		return nil, nil, errors.New("gate: there is no browser")
	}
	if err := g.Browser.MayRender(); err != nil {
		return nil, nil, err
	}
	argv := append([]string{sandbox.ToolsDir + "/naut"}, checkArgs...)
	if wrap != nil {
		argv = wrap(argv...)
	}
	return g.finish(ctx, g.Browser.Runner, sandbox.Spec{Profile: sandbox.Render, Argv: argv, Dir: "/work",
		ReadOnly: []sandbox.Bind{{Src: dir, Dst: "/work"}}}, unit, store.StepCheck, checkArgs)
}

// CheckBrowser opens the gate's own page in the browser and looks at Chrome's
// processes meanwhile: nil when the page was opened without an error and Chrome
// has all the walls of its own that it must have.
//
// A busy machine can spoil a run, so one that gave no answer, found no browser
// or didn't see every kind of process gets a second try, and first is what was
// wrong with it. Anything else was seen, and is final: above all a process
// without its walls.
func (g *Gate) CheckBrowser(ctx context.Context) (first, err error) {
	spoiled, err := g.checkBrowser(ctx)
	if err != nil && spoiled && ctx.Err() == nil {
		first = err
		_, err = g.checkBrowser(ctx)
	}
	return first, err
}

func (g *Gate) checkBrowser(ctx context.Context) (spoiled bool, err error) {
	dir, err := g.project(probeFiles)
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	o, bad, err := g.render(ctx, "", dir, sandbox.WatchRender)
	if err != nil {
		return false, err
	}
	if bad != nil {
		return true, errors.New(bad.Diagnostics[0].Message)
	}
	said, err := sandbox.ReadWalls(o.out)
	var walls *sandbox.WallsError
	if errors.As(err, &walls) && len(walls.Wrong) > 0 { // whatever naut says
		return false, fmt.Errorf("Chrome doesn't have its own sandbox as it must: %w", walls)
	}
	res, say, _ := answer(o.code, said)
	switch {
	case res == nil:
		return true, fmt.Errorf("naut gave %s on the gate's own page%s", say, o.detail)
	case res.Render == nil:
		return false, errors.New("this naut doesn't say whether it opened the gate's own page")
	case *res.Render != "done":
		why := ""
		if i := slices.IndexFunc(*orNone(res.Diagnostics), func(d diag) bool { return d.ID == notRendered }); i >= 0 {
			why = ": " + clip((*res.Diagnostics)[i].Message, 300)
		}
		return *res.Render == "no-browser", fmt.Errorf("naut says %q about the gate's own page%s", clip(*res.Render, 50), why)
	case hasErrors(res):
		return false, errors.New("the gate's own page has an error in it")
	case err != nil:
		return true, fmt.Errorf("Chrome doesn't have its own sandbox as it must: %w", err)
	}
	return false, nil
}

func orNone(ds *[]diag) *[]diag {
	if ds == nil {
		return &[]diag{}
	}
	return ds
}

func hasErrors(res *checkOut) bool {
	return slices.ContainsFunc(*orNone(res.Diagnostics), func(d diag) bool { return d.Severity == "error" })
}
