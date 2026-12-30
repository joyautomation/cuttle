package gate

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/gatebrowser"
	"github.com/joyautomation/cuttle/internal/store"
)

// The second pass over a change's units: their screens are opened in the browser.
// It comes after check, test and hmi build have passed on a unit without one, and
// can only take from that. Whatever keeps the browser from opening them, a fault of
// this machine above all, is a notice for the person who approves, and never a
// fault of the gate: the first pass has a verdict already.

// nautTime is how long naut takes at most for all pages of a unit together
// (cmd/naut/hmi.go, renderHMI).
const nautTime = 3 * time.Minute

// firstRun is what the first pass found of a unit whose screens can be opened.
type firstRun struct {
	unit, udir string
	check      int       // the place of its check among the steps
	left       []skipped // what naut check left out, as it said it
	second     bool      // the unit's second project, which the check let through
	built      string    // what naut hmi build printed
}

const (
	whyRevert = "this request takes a change out, and that isn't held up for them. The screens as they are without it were not opened either"
	whyNone   = "the gate has no browser that can open them"
	whyBroken = "the gate's browser can't be used. The log of cuttle serve says why"
)

// openAll gives one step for each unit, in their order: the units that the change
// touches come first, and the time may not last for all.
func (g *Gate) openAll(ctx context.Context, spec builder.GateSpec, units []firstRun) ([]store.GateStep, error) {
	var spent renderTime
	var steps []store.GateStep
	for _, f := range units {
		v := f.unopened(whyRevert)
		if !spec.Revert {
			var err error
			if v, err = g.open(ctx, f, spec.Changed, &spent); err != nil {
				return nil, err
			}
		}
		if v.is == renderFails {
			v.diags = slices.Concat(v.diags, f.unnamed())
		}
		steps = append(steps, v.step(f.unit))
	}
	return steps, nil
}

// unnamed is the notice of a unit that fails. Its findings don't say which other
// screens were opened, so none of those may look as if it was.
func (f firstRun) unnamed() []store.Diagnostic {
	const rest = "The unit's screens that no finding here names count as NOT checked."
	if len(f.left) == 0 {
		return notices(ScreensNotChecked, []string{rest})
	}
	return notices(ScreensNotChecked, lines(rest+" These too: ", notEither, f.known()))
}

// known are the screens that the first pass left out, and why.
func (f firstRun) known() (known []string) {
	for _, s := range f.left {
		known = append(known, leftOutWhy(s))
	}
	return known
}

// unopened passes the unit with the notice that none of its screens was opened.
func (f firstRun) unopened(why string) verdict {
	return noneOpened(why, f.known())
}

// open opens the screens of one unit. err is ctx's alone.
func (g *Gate) open(ctx context.Context, f firstRun, changed []string, spent *renderTime) (v verdict, err error) {
	if !spent.enough(g.timeout()) {
		return f.unopened(fmt.Sprintf("a unit can need %d minutes of the browser, and less than that is left of the %d that one request gets", int(g.timeout().Minutes()), int(requestTime.Minutes()))), nil
	}
	why, err := g.withBrowser(context.WithValue(ctx, spentKey{}, spent), func(ctx context.Context) error {
		v, err = g.opened(ctx, f, changed, spent)
		return err
	})
	switch {
	case err != nil:
		return verdict{}, err
	case why != nil:
		return f.unopened(g.whyNot(f.unit, whyBroken, why)), nil
	}
	return v, nil
}

// whyNot is what a card says when err kept the browser from a unit's screens. The
// log has all of it: err may name folders of this machine.
func (g *Gate) whyNot(unit, say string, err error) string {
	if errors.Is(err, gatebrowser.ErrNotInstalled) { // no fault, and serve said so at its start
		return whyNone
	}
	if g.Logf != nil {
		g.Logf("gate: unit %s: its screens were not opened: %v", unit, err)
	}
	if IsNotNow(err) { // what MayRender says, which is made for people
		return "the gate's browser can't be used now: " + cut(err.Error())
	}
	return say
}

// opened does the work, for whoever has the browser. It opens a copy, which is
// what the first pass checked: nothing writes to an export.
func (g *Gate) opened(ctx context.Context, f firstRun, changed []string, spent *renderTime) (verdict, error) {
	c, err := g.copyUnit(ctx, f.udir)
	switch {
	case ctx.Err() != nil:
		c.remove()
		return verdict{}, ctx.Err()
	case errors.As(err, &cantCopy{}):
		return f.unopened("the gate can't copy the unit for its browser: " + cut(err.Error())), nil
	case err != nil:
		return f.unopened(g.whyNot(f.unit, "the gate couldn't copy the unit for its browser. The log of cuttle serve says why", err)), nil
	}
	defer c.remove()
	dir := c.dir
	pages, hidden, err := unitPages(dir, f.built)
	if errors.As(err, &noPages{}) { // without the names nothing says that all were opened
		return fails("The unit's screens can't be checked: " + err.Error()), nil
	}
	if err != nil {
		return f.unopened(g.whyNot(f.unit, "the gate can't tell which pages the unit has", err)), nil
	}
	stock := stockPages(dir, f.built, pages)
	touched := changedPages(f.unit, f.built, changed, pages)

	// All that the verdict needs, new for each run: what was asked of the gate's
	// own page before a run says nothing about that run.
	render := func(repeat bool) (r renderRun, why, err error) {
		r, why, err = g.renderUnit(ctx, f.unit, c, spent)
		r.repeat, r.budget, r.before, r.built, r.pages, r.hidden, r.changed = repeat, nautTime, f.left, f.built, pages, hidden, touched
		r.second, r.stock = f.second, stock
		return r, why, err
	}
	r, why, err := render(false)
	for range 5 { // two runs, the gate's own page after each, and the end
		if err != nil {
			return verdict{}, err
		}
		if why != nil {
			return f.unopened(g.whyNot(f.unit, whyBroken, why)), nil
		}
		switch v := r.judge(); v.is {
		case renderPasses, renderFails:
			return v, nil
		case renderAgain:
			r, why, err = render(true)
		case askOwn:
			r.asked = true
			r.own, err = g.ownWord(ctx)
		default:
			return fails("the gate has no verdict on the screens, which is a fault in Cuttle"), nil
		}
	}
	return fails("the gate came to no verdict on the screens, which is a fault in Cuttle"), nil
}

// changedPages are the pages in whose own folder the change touches a file.
// built is as in unitPages.
func changedPages(unit, built string, changed, pages []string) map[string]bool {
	src, _, _, _ := builtLine(built)
	app, ok := strings.CutSuffix(src, "/")
	if !ok { // naut's own, which no file of the unit is a page of
		return nil
	}
	routes := path.Join("units", unit, app, "src", "routes")
	in := map[string]bool{}
	for _, p := range changed {
		if d := path.Dir(path.Clean(p)); d == routes || strings.HasPrefix(d, routes+"/") {
			in["/"+strings.TrimPrefix(strings.TrimPrefix(d, routes), "/")] = true
		}
	}
	touched := map[string]bool{}
	for _, p := range pages {
		if in[p] {
			touched[p] = true
		}
	}
	return touched
}
