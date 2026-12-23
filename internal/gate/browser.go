package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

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
	// Look is the whole check of the browser, with CheckBrowser in it. The gate
	// asks for it again from time to time, so that a repair is noticed.
	Look func(ctx context.Context) error
	// Now is the clock, time.Now when nil.
	Now func() time.Time

	once   sync.Once
	busy   chan struct{} // full while someone has the browser, who alone may use the rest
	looked time.Time     // when Look last gave an answer
	found  error         // and which
}

// render runs naut check with the browser on the project in dir. Every render
// goes through here, so none starts without asking MayRender. wrap may put
// another command around naut's.
func (g *Gate) render(ctx context.Context, unit, dir string, wrap func(...string) []string) (*outcome, *store.GateStep, error) {
	if g.Browser == nil || g.Browser.Runner == nil || g.Browser.MayRender == nil {
		return nil, nil, errors.New("gate: there is no browser")
	}
	ctx, release, err := g.Browser.turn(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	if err := g.Browser.MayRender(); err != nil {
		return nil, nil, NotNow(err)
	}
	argv := append([]string{sandbox.ToolsDir + "/naut"}, checkArgs...)
	if wrap != nil {
		argv = wrap(argv...)
	}
	return g.finish(ctx, g.Browser.Runner, sandbox.Spec{Profile: sandbox.Render, Argv: argv, Dir: "/work",
		ReadOnly: []sandbox.Bind{{Src: dir, Dst: "/work"}}}, unit, store.StepCheck, checkArgs)
}

// ErrOldNaut: this naut doesn't notice a page that throws in a folder whose name
// has a space, or doesn't say what it opened, or not which rules a unit has switched
// off, or lets one page's service worker answer for the next, or misses an error
// that a page hides from the browser, or calls a page broken that got no WebGL. One
// that tells a hidden error also fails a page with a file at its address: both came
// with the same commit.
var ErrOldNaut = errors.New("this naut is too old: it can call a screen fine that it never opened")

// CheckBrowser opens the gate's own two pages in the browser and looks at
// Chrome's processes meanwhile: nil when one was opened without an error, the
// other one's error was found, and Chrome has all the walls of its own that it
// must have.
//
// A busy machine can spoil a run, so one that gave no answer, found no browser
// or didn't see every kind of process gets a second try, and first is what was
// wrong with it. So does one that saw a process without its walls: on a busy
// machine that can be one of Chrome's in the middle of its start. The second try
// counts alone and must be right in all. Anything else is final at once.
func (g *Gate) CheckBrowser(ctx context.Context) (first, err error) {
	spoiled, err := g.checkBrowser(ctx)
	if err != nil && spoiled && ctx.Err() == nil {
		first = err
		_, err = g.checkBrowser(ctx)
	}
	return first, err
}

func (g *Gate) checkBrowser(ctx context.Context) (spoiled bool, err error) {
	dir, err := g.project(startFiles)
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
		return true, fmt.Errorf("Chrome doesn't have its own sandbox as it must: %w", walls)
	}
	res := &checkOut{}
	if json.Unmarshal([]byte(said), res) != nil || o.code != 0 && o.code != 1 {
		return true, fmt.Errorf("naut gave no answer (exit %d) on the gate's own page%s", o.code, o.detail)
	}
	thrown, noGL, others := 0, 0, 0
	for _, d := range *orNone(res.Diagnostics) {
		route, _, text, ok := screenText(d)
		switch {
		case d.Severity != "error":
		case ok && d.ID == renderError && route == "/a b" && strings.HasPrefix(text, "throws:") && strings.Contains(text, startThrows):
			thrown++
		case ok && d.ID == renderNoGL && route == "/a b":
			noGL++
		case ok && d.ID == renderError && route == "/a b" && strings.HasPrefix(text, "throws:") && strings.Contains(text, startNoGL): // an older naut's word for that
		case ok && d.ID == renderError && route == "/a b" && strings.HasPrefix(text, "the page is blank"): // since it threw
		default:
			others++
		}
	}
	switch {
	case res.Render == nil, res.Silenced == nil:
		return false, ErrOldNaut
	case *res.Render != "done":
		why := ""
		if i := slices.IndexFunc(*orNone(res.Diagnostics), func(d diag) bool { return d.ID == notRendered }); i >= 0 {
			why = ": " + clip((*res.Diagnostics)[i].Message, 300)
		}
		return *res.Render == "no-browser", fmt.Errorf("naut says %q about the gate's own page%s", clip(*res.Render, 50), why)
	case others > 0:
		return false, errors.New("the gate's own page has an error in it")
	case thrown == 0, noGL == 0:
		return false, ErrOldNaut
	case o.code != 1:
		return true, fmt.Errorf("naut found an error and ended with exit %d on the gate's own page%s", o.code, o.detail)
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
