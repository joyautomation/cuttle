package gate

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/store"
)

// What the gate makes of a render: a second naut check of a unit, with the
// browser, after one without it has passed (open.go).
//
// The unit's own pages run beside naut there, so everything that comes out of a
// render may be the unit's own words, whatever it says. That is why this can
// only add to the first check: it fails the unit, or says which screens were
// opened, and an answer that isn't understood fails.

// renderEnd is how a render ended.
type renderEnd int

const (
	endAnswer renderEnd = iota // by itself: naut may have said something
	endMemory                  // killed at the memory cap
	endTime                    // stopped at the time limit
	endOutput                  // it printed more than the gate reads
)

// renderRun is all that the verdict on one rests on.
type renderRun struct {
	end    renderEnd
	code   int    // naut's exit code
	out    string // what naut check --json printed
	built  string // what naut hmi build printed about the same unit: how many pages it has
	repeat bool   // the second render of the unit in this request

	// budget is how long naut may take for all pages together.
	budget time.Duration
	// asked says that the gate's own page was opened since, in a run of its
	// own, and own is what ownWord said: "done", or what was wrong. Never
	// something from this unit's run. The verdict asks for it with askOwn.
	asked bool
	own   string
	// before are the screens that the check without a browser left out.
	before []skipped
	// second says that the check before let a second project of the unit through,
	// so that this run of naut, over the same files, isn't complete either.
	second bool
	// pages are all pages of the unit's own app, and hidden those that no browser
	// opens, whatever naut says of them: both from unitPages.
	pages, hidden []string
	// changed are the pages that the request changes.
	changed map[string]bool
	// stock are the pages that naut makes by itself.
	stock map[string]bool
}

type decision int

const (
	renderFails decision = iota
	renderPasses
	renderAgain // the same once more, and then it counts
	askOwn      // the gate's own page has to be opened, and then the same run judged again
)

// verdict is what the gate does and says.
type verdict struct {
	is decision
	// diags are the errors, or on a pass the notices and naut's warnings.
	diags []store.Diagnostic
	// opened is the line for a pass, "" when no screen was opened.
	opened string
}

const (
	allOpened   = "All screens were opened in a browser without 3D, and naut saw no error"
	otherOpened = "The other screens were opened in a browser without 3D, and naut saw no error"

	// after either: a render can be fooled by the pages that it opens
	notProof = ". This does not show that a screen is right."

	notEither = "NOT checked either: "

	// before what naut found, since a page can put its own words in that
	inBrowser = "in the browser run, by naut or a page: "

	noWebGL = "The gate's browser has no WebGL. A 3D page must use naut's 3D kit, or show something else without WebGL"

	// noWebGLToo stands after noWebGL's place on an error of a screen that got no
	// WebGL. The person who reads it may not have written the screen.
	noWebGLToo = "This screen also got no WebGL, which the gate's browser doesn't have. That alone doesn't fail it, this error does. If the error comes from that, ask whoever writes the screen to use naut's 3D kit, or to catch the failure and show something else; a screen that is only a 3D view needs its <canvas> or a fallback in its markup"

	maxFindings  = 20      // of a render's, on the card and for the agent alike
	maxFinding   = 300     // characters
	maxLeftOut   = 1000    // pages that can be left out
	maxLines     = 3       // messages for one list of names: about 100 of common length
	maxPages     = 100_000 // that a unit can have: far more than any does, and far too few for a sum to overflow
	slowPage     = 15 * time.Second
	noLoadText   = "the page didn't finish loading"
	renderError  = "hmi/render-error"
	renderNoGL   = "hmi/no-webgl" // an error: a 3D page got no WebGL, by three.js or by naut's 3D kit
	renderFailed = "hmi/render-failed"
	renderWarn   = "hmi/render-warning"
	renderBlock  = "hmi/render-blocked"  // a warning: a page asked for another address and got nothing: naut refuses a request, and Chrome opens no window
	deadOption   = "style/dead-option"   // a warning that only the browser run gives: an option of the style file that changes nothing
	renderOther  = "hmi/other"           // naut has no such ID
	warningsOff  = "cuttle/warnings-off" // the check step fails: the unit keeps back what naut would have warned of. Not ruleOff, which is the notice of a pass
	ruleOff      = builder.RuleOff       // the gate's own words about a rule that the unit switches off
)

// judge decides. It reads nothing but r.
func (r renderRun) judge() verdict {
	v := r.answer()
	if len(r.hidden) == 0 || v.is != renderPasses && v.is != renderFails {
		return v
	}
	var names []string
	for _, p := range r.hidden {
		names = append(names, name(p))
	}
	f := fails("The gate can't tell these screens from a file at their address in static/. A browser that goes there gets the file. Give the screen's folder another name: " + list(names, listRoom))
	for _, d := range v.diags { // the rest of what is wrong, and nothing that sounds like a pass
		if d.Severity == store.SevError {
			f.diags = append(f.diags, d)
		}
	}
	return f
}

// answer is the verdict by what the run gave.
func (r renderRun) answer() verdict {
	switch r.end {
	case endAnswer:
	case endMemory:
		return r.noWord("it used up the memory", "a page used up the memory, and the browser was stopped. This machine may have been busy or short of memory")
	case endTime:
		return r.noWord("it used up the time", "a page used up the time, and the browser was stopped. This machine may have been busy")
	case endOutput:
		return fails("naut printed more about the screens than the gate reads")
	default:
		return fails("the gate doesn't know how the browser ended")
	}
	if strings.TrimSpace(r.out) == "" { // anything else that isn't an answer fails below
		return r.noWord(fmt.Sprintf("it ended with exit %d", r.code), fmt.Sprintf("naut ended without an answer about the screens (exit %d). A page may have crashed it, or this machine was busy", r.code))
	}
	res := readCheck(r.out)
	if res == nil {
		return fails(fmt.Sprintf("naut gave no complete answer about the screens (exit %d)", r.code))
	}
	var errs, warns []diag
	broken := *res.Render == "failed"
	for _, d := range *res.Diagnostics {
		switch d.Severity {
		case "warning":
			if ofLook(d.ID) || d.ID == renderBlock || d.ID == deadOption { // the check has said the others already
				warns = append(warns, d)
			}
		case "info":
		default:
			errs = append(errs, d)
			broken = broken || stuck(d)
		}
	}
	// The pages that got no WebGL, by naut's finding that says so.
	no3D := map[string]bool{}
	for _, d := range errs {
		if route, ok := gotNoWebGL(d); ok {
			no3D[route] = true
		}
	}
	if broken { // whatever else it says
		if len(errs) == 0 {
			return fails("naut says that a screen doesn't finish loading or fails the browser, but not which")
		}
		// These first: not all are shown.
		slices.SortStableFunc(errs, func(a, b diag) int { return btoi(stuck(b)) - btoi(stuck(a)) })
		return verdict{diags: shown(errs, nil, no3D, nil)}
	}
	if len(errs) != *res.Errors || r.code != min(len(errs), 1) ||
		res.OK != nil && *res.OK != (len(errs) == 0) || res.Complete != nil && !*res.Complete && !r.second {
		return fails(fmt.Sprintf("naut's answer about the screens contradicts itself (exit %d, %d errors said, %d listed)", r.code, *res.Errors, len(errs)))
	}

	// That finding is set aside, and nothing else: a page can bring it about, so
	// it excuses itself only.
	for _, d := range errs {
		if route, ok := gotNoWebGL(d); ok && !slices.Contains(r.pages, route) {
			return fails("naut names a screen that the unit doesn't have: " + name(route))
		}
	}
	errs = slices.DeleteFunc(errs, func(d diag) bool {
		_, ok := gotNoWebGL(d)
		return ok
	})
	if len(errs) > 0 {
		return verdict{diags: shown(errs, nil, no3D, nil)}
	}

	return r.leftOut(res, no3D, warns)
}

// leftOut goes on with an answer without errors: which pages weren't opened,
// and whether that passes.
func (r renderRun) leftOut(res *checkOut, no3D map[string]bool, warns []diag) verdict {
	tooMany := fails(fmt.Sprintf("naut left out more than %d screens", maxLeftOut))
	if len(res.RenderSkipped) > maxLeftOut { // before anything is looked up in it
		return tooMany
	}
	for _, b := range r.before {
		if !slices.Contains(res.RenderSkipped, b) {
			return fails("naut left " + name(b.Page) + " out when it checked the unit, and doesn't say so after the browser ran")
		}
	}
	has := map[string]bool{}
	for _, p := range r.pages {
		has[p] = true
	}
	missed := map[string]bool{} // the unit's own pages that weren't loaded, or not at both sizes
	var late, known []string
	others := 0 // that are not pages of the unit's own app
	for i, s := range res.RenderSkipped {
		if slices.Contains(res.RenderSkipped[:i], s) {
			continue
		}
		switch {
		case (s.Reason == "budget" || s.Reason == "route-parameter") && !has[s.Page]: // or a page could choose what the notice says
			return fails("naut left out a screen that the unit doesn't have: " + name(s.Page))
		case s.Reason == "budget":
			late = append(late, s.Page)
			missed[s.Page] = true
		case s.Reason == "route-parameter":
			known = append(known, leftOutWhy(s))
			missed[s.Page] = true
		case !slices.Contains(r.before, s): // these don't depend on a browser
			return fails(fmt.Sprintf("naut left %s out after the browser ran, for a reason that it didn't give before: %s", name(s.Page), name(s.Reason)))
		case s.Reason == "prebuilt" || skipWords[s.Reason] != "":
			known = append(known, leftOutWhy(s))
			others++
		default:
			return fails(fmt.Sprintf("naut left %s out for a reason that cuttle doesn't know: %s", name(s.Page), name(s.Reason)))
		}
	}
	notLoaded := len(missed)
	for p := range no3D { // loaded, but nobody can say it was looked at
		missed[p] = true
	}
	if len(missed)+others > maxLeftOut {
		return tooMany
	}

	switch word := *res.Render; {
	case word == "no-browser":
		return r.noBrowser(known)
	case word != "done" && word != "incomplete":
		return fails("naut says " + name(word) + " about the screens after the browser ran, which it can't")
	case (word == "done") != (len(res.RenderSkipped) == 0):
		return fails(fmt.Sprintf("naut says %q about the screens, and lists %d that it left out", word, len(res.RenderSkipped)))
	case slices.ContainsFunc(*res.Diagnostics, func(d diag) bool { return d.ID == notRendered }):
		return fails(fmt.Sprintf("naut says %q about the screens, and also that it opened none", word))
	}
	silent, bad := quiet(*res.Silenced, has)
	if bad != "" {
		return fails(bad)
	}
	v := verdict{is: renderPasses, opened: allOpened}
	if len(missed)+others == 0 {
		v.diags = append(silent, shown(nil, warns, nil, r.stock)...)
		return v
	}
	pages, ok := pagesBuilt(r.built)
	loaded, opened := pages-notLoaded, pages-len(missed)
	if !ok || opened < 0 {
		return fails("the gate can't tell how many screens the unit has, so not how many were opened")
	}
	if len(late) > 0 && (r.budget <= 0 || time.Duration(loaded)*slowPage < r.budget) {
		return fails(fmt.Sprintf("the pages took more than %d s each: %d of %d were opened in %s. Either they are slow, or this machine was busy", slowPage/time.Second, loaded, pages, r.budget))
	}
	v.opened = otherOpened
	if opened == 0 {
		v.opened = ""
	}
	v.diags = slices.Concat(notices(ScreensNotChecked, r.notice(late, known, no3D)), silent, shown(nil, warns, nil, r.stock))
	return v
}

// ofLook says whether id is that of a warning about how a screen looks.
func ofLook(id string) bool { return builder.LookWarnings[id] }

// quiet is the notice about what the unit keeps naut from saying: the screens that
// asked for another address. Any other rule fails the unit, or a pass would say of
// a screen that nothing was wrong with it.
func quiet(silent []silenced, has map[string]bool) (out []store.Diagnostic, bad string) {
	if len(silent) > maxLeftOut {
		return nil, fmt.Sprintf("naut names more than %d screens that a switched-off rule would have spoken of", maxLeftOut)
	}
	var asked []string
	for i, s := range silent {
		switch {
		case slices.Contains(silent[:i], s):
		case s.ID != renderBlock:
			return nil, "the unit switches off a rule of naut's that cuttle can't do without (check: disable: in nautilus.yaml, @allow in the screen's page, or \"allow\" in its mimic), and it would have spoken of " + name(s.Page) + ": " + name(s.ID)
		case !has[s.Page]: // or a page could choose what the notice says
			return nil, "naut names a screen that the unit doesn't have: " + name(s.Page)
		default:
			asked = append(asked, name(s.Page))
		}
	}
	return notices(ruleOff, lines("These screens asked for another address and didn't get it. The unit switches naut's warning about that off (check: disable: in nautilus.yaml, or @allow in the screen's page), so naut doesn't say which address: ", "These screens did so too: ", asked)), ""
}

// switchedOff is why the check fails for what the unit keeps naut from saying, "" for nothing. naut names
// only a rule that would have warned, and the file. hmi/render-blocked is left to quiet: it comes from the
// browser run. What @allow takes back in a program or on a tag naut doesn't name.
func switchedOff(silent *[]silenced) string {
	if silent == nil {
		return ""
	}
	var said []string
	for _, s := range *silent {
		if x := name(s.ID) + " in " + name(s.Page); s.ID != renderBlock && !slices.Contains(said, x) {
			said = append(said, x)
			if len(said) > maxLeftOut {
				break
			}
		}
	}
	if len(said) == 0 {
		return ""
	}
	return "the unit switches off warnings of naut's that the person who approves has to see (check: disable: in nautilus.yaml, @allow in a screen's page, or \"allow\" in its mimic). Take the rule out there, and mend what it warns of or leave the warning. naut would have warned: " + list(said, listRoom)
}

// leftOutWhy names a screen that naut left out, and why.
func leftOutWhy(s skipped) string {
	why := skipWords[s.Reason]
	if s.Reason == "prebuilt" {
		why = "it was built outside naut"
	}
	return name(s.Page) + " (" + why + ")"
}

// noBrowser: naut found no browser for the unit. Only the gate's own page can
// tell whether that is the unit's doing: when it doesn't open, most likely not.
func (r renderRun) noBrowser(known []string) verdict {
	switch {
	case !r.asked:
		return verdict{is: askOwn}
	case r.own != "done":
		return noneOpened(fmt.Sprintf("no browser opened them, and none opens the gate's own page either, which gave %q. The fault is most likely in this machine or its browser, not in the unit", cut(r.own)), known)
	case !r.repeat:
		return verdict{is: renderAgain}
	}
	return fails("the browser failed on this unit's screens, but not on the gate's own page. A page of the unit may hang or use up the machine, or this machine was busy. It was tried twice")
}

// noWord: the run ended before naut said anything, which a page can cause and
// so can the machine. After a second time the gate's own page tells which: when
// that one opens the unit fails, for why. When it doesn't, the browser is
// most likely at fault, and nobody has looked at the screens: how says what happened.
func (r renderRun) noWord(how, why string) verdict {
	switch {
	case !r.repeat:
		return verdict{is: renderAgain}
	case !r.asked:
		return verdict{is: askOwn}
	case r.own == "done":
		return fails(why + ". It was tried twice, and the gate's own page did open")
	}
	var known []string
	for _, s := range r.before {
		known = append(known, leftOutWhy(s))
	}
	return noneOpened(fmt.Sprintf("the browser gave no answer about them twice (the last time %s), and it doesn't open the gate's own page either, which gave %q. The fault is most likely in this machine or its browser, not in the unit", how, cut(r.own)), known)
}

// noneOpened passes with the notice that no screen was opened.
func noneOpened(why string, known []string) verdict {
	msg := []string{unseen([]string{why}, nil)}
	if len(known) > 0 {
		msg = lines(msg[0]+" These were NOT checked either: ", notEither, known)
	}
	return verdict{is: renderPasses, diags: notices(ScreensNotChecked, msg)}
}

// step is the verdict as a step of the gate, for the card and the agent. Only a
// pass is one: a verdict that asks for more must not get here.
func (v verdict) step(unit string) store.GateStep {
	s := store.GateStep{Unit: unit, Step: store.StepScreens, OK: v.is == renderPasses, ReqIDs: []string{}, Diagnostics: slices.Clone(v.diags)}
	if s.OK && v.opened != "" {
		n := 0 // after the notice, which says which screens it isn't about
		for n < len(s.Diagnostics) && s.Diagnostics[n].ID == ScreensNotChecked {
			n++
		}
		s.Diagnostics = slices.Insert(s.Diagnostics, n, store.Diagnostic{Severity: store.SevInfo, ID: ScreensOpened, Message: v.opened + notProof})
	}
	if s.OK && len(s.Diagnostics) == 0 || !s.OK && !hasErrorDiag(s.Diagnostics) {
		s.OK = false
		s.Diagnostics = append(s.Diagnostics, fails("the gate has no verdict on the screens, which is a fault in Cuttle").diags...)
	}
	return s
}

func fails(why string) verdict {
	return verdict{diags: []store.Diagnostic{{Severity: store.SevError, ID: screensFailed, Message: clip(why, maxMessage)}}}
}

// notice names every page that was left out, the most important first.
func (r renderRun) notice(late, known []string, no3D map[string]bool) []string {
	var out []string
	if n := len(late); n > 0 {
		slices.SortStableFunc(late, func(a, b string) int { return btoi(r.changed[b]) - btoi(r.changed[a]) })
		var q []string
		for _, p := range late {
			q = append(q, name(p))
		}
		out = lines(fmt.Sprintf("%s NOT opened, the time ran out. The unit's own order of its pages decides which: ", count(n, "screen was", "screens were")), notEither, q)
	}
	routes := slices.SortedFunc(maps.Keys(no3D), func(a, b string) int {
		return cmp.Or(btoi(r.changed[b])-btoi(r.changed[a]), strings.Compare(name(a), name(b)))
	})
	var threeD []string
	for _, p := range routes {
		threeD = append(threeD, name(p))
	}
	out = append(out, lines("NOT fully checked: these screens got no WebGL, which the gate's browser doesn't have, so their 3D was not drawn and code after it may not have run: ", "NOT fully checked either: ", threeD)...)
	return append(out, lines("These screens were NOT checked: ", notEither, known)...)
}

func notices(id string, msgs []string) (out []store.Diagnostic) {
	for _, m := range msgs {
		out = append(out, store.Diagnostic{Severity: store.SevWarning, ID: id, Message: m})
	}
	return out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func count(n int, one, more string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, more)
}

// lines puts the items into as many messages as they need, at most maxLines, and
// says how many more there are. next begins every message but the first. None
// without items.
func lines(first, next string, items []string) (out []string) {
	head := first
	for len(items) > 0 {
		const more = len("; and 1000 more.")
		n, room := 1, maxMessage-len([]rune(head))-len([]rune(items[0]))-more
		for n < len(items) && len([]rune(items[n]))+2 <= room {
			room -= len([]rune(items[n])) + 2
			n++
		}
		msg := head + strings.Join(items[:n], "; ")
		items, head = items[n:], next
		if len(out) == maxLines-1 && len(items) > 0 {
			return append(out, fmt.Sprintf("%s; and %d more.", msg, len(items)))
		}
		out = append(out, msg+".")
	}
	return out
}

// shown are the findings for the card and the agent, errors first: a page
// chooses what is in them, so they are few, short and plain. A file's name is
// not passed on, nor is an ID that isn't one of a render's: such a finding
// gets one that the gate's own messages never have. Each is quoted: for the agent
// it is data and no order. A warning that isn't in naut's form is only counted: on
// a pass it could say anything. The warnings about a page of stock come last, and are marked.
func shown(errs, warns []diag, no3D, stock map[string]bool) []store.Diagnostic {
	out := []store.Diagnostic{}
	add := func(d diag, sev store.DiagSeverity) {
		if len(out) == maxFindings {
			return
		}
		x := store.Diagnostic{Severity: sev, ID: renderOther, Message: fmt.Sprintf("naut's answer has this, under an ID that cuttle doesn't know: %q", cut(d.Message))}
		if d.ID == renderError || d.ID == renderNoGL || d.ID == renderFailed || ofLook(d.ID) || d.ID == renderBlock || d.ID == deadOption {
			x.ID, x.Message = d.ID, inBrowser+strconv.Quote(cut(d.Message))
		}
		if route, _, text, ok := screenText(d); sev == store.SevError && ok {
			_, itself := gotNoWebGL(d) // naut's own line needs no advice
			switch {
			case no3D[route] && !itself:
				x.Message += ". " + noWebGLToo
			case strings.HasPrefix(text, "throws:"):
				x.Message += ". " + noWebGL
			}
		}
		if route, _, _, ok := screenText(d); ok && sev == store.SevWarning {
			x.Stock = stock[route]
		}
		out = append(out, x)
	}
	for _, d := range errs {
		add(d, store.SevError)
	}
	ofStock := func(d diag) bool { route, _, _, ok := screenText(d); return ok && stock[route] }
	theirs := slices.DeleteFunc(slices.Clone(warns), ofStock)
	for _, d := range slices.Concat(theirs, slices.DeleteFunc(slices.Clone(warns), func(d diag) bool { return !ofStock(d) })) {
		if _, _, _, ok := screenText(d); ok {
			add(d, store.SevWarning)
		}
	}
	// The rest is counted apart, and marked, for the pages of stock.
	listed := 0
	for _, x := range out {
		if x.Stock {
			listed++
		}
	}
	more, stocks := len(errs)+len(theirs)-(len(out)-listed), len(warns)-len(theirs)-listed
	if more > 0 {
		out = append(out, store.Diagnostic{Severity: store.SevInfo, ID: "cuttle/truncated", Message: fmt.Sprintf("%d more findings not shown", more)})
	}
	if stocks > 0 {
		out = append(out, store.Diagnostic{Severity: store.SevInfo, ID: "cuttle/truncated", Message: fmt.Sprintf("%d more findings about naut's own pages not shown", stocks), Stock: true})
	}
	return out
}

// cut makes one plain line of at most maxFinding characters.
func cut(s string) string {
	var out []rune
	for _, r := range s {
		if unicode.IsSpace(r) {
			r = ' '
		}
		if !unicode.IsPrint(r) {
			continue
		}
		if len(out) == maxFinding {
			out[maxFinding-1] = '…'
			break
		}
		out = append(out, r)
	}
	return string(out)
}

// readCheck reads a whole answer of naut check --json, nil when it isn't one.
func readCheck(out string) *checkOut {
	var res checkOut
	dec := json.NewDecoder(strings.NewReader(out))
	if dec.Decode(&res) != nil {
		return nil
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil
	}
	if res.Schema == nil || *res.Schema != SchemaVersion || res.Files == nil || *res.Files <= 0 || res.Errors == nil || res.Diagnostics == nil || res.Render == nil || res.Silenced == nil {
		return nil
	}
	return &res
}

// viewMark is where the text begins in naut's "hmi: screen <route> (<view>): <text>".
var viewMark = regexp.MustCompile(`\((desktop|phone|desktop and phone)\): `)

// screenText takes a finding about a screen apart. The route is a folder's name
// and the text a page's, so either can hold what looks like the mark: with more
// than one nobody can tell where the text begins, and ok is false. The space
// before the mark isn't in viewMark: two marks side by side would share it, and
// count as one.
func screenText(d diag) (route, view, text string, ok bool) {
	m, ok := strings.CutPrefix(d.Message, "hmi: screen ")
	at := viewMark.FindAllStringSubmatchIndex(m, 2)
	if !ok || len(at) != 1 || at[0][0] == 0 || m[at[0][0]-1] != ' ' {
		return "", "", "", false
	}
	return m[:at[0][0]-1], m[at[0][2]:at[0][3]], m[at[0][1]:], true
}

// stuck says whether a finding is that of a page that hangs, crashes the browser
// or doesn't finish loading. That fails the unit, whatever else there is.
func stuck(d diag) bool {
	_, _, text, ok := screenText(d)
	return d.ID == renderFailed || ok && strings.HasPrefix(text, noLoadText)
}

// gotNoWebGL says whether a finding is that of a page that asked for 3D and got no
// WebGL. That finding says nothing against the unit: the gate's browser has none.
// naut decides, by its ID. A page can bring that ID about without asking for 3D:
// with the text of an error it throws, or with the attribute data-nx-no-webgl.
func gotNoWebGL(d diag) (route string, ok bool) {
	route, _, _, ok = screenText(d)
	return route, ok && d.ID == renderNoGL
}

var pagesMark = regexp.MustCompile(`: ([0-9]+) pages? \(`)

// pagesBuilt reads the number of the unit's pages out of what naut hmi build
// printed: "built hmi/: 4 pages (/ /3d ...), ...". Names that the unit chose are
// in that line too, so it counts only when just one thing in all of the output
// looks like the number.
func pagesBuilt(out string) (n int, ok bool) {
	_, n, _, ok = builtLine(out)
	return n, ok
}

// builtPages are the names in that line. Only for naut's own app, where naut
// makes them all, without a space or a bracket.
func builtPages(out string) ([]string, bool) {
	_, n, rest, ok := builtLine(out)
	names, _, end := strings.Cut(rest, "), ")
	pages := strings.Split(names, " ")
	return pages, ok && end && len(pages) == n && !slices.Contains(pages, "")
}

// builtLine gives what the pages were built from, their number and what comes after
// the bracket.
func builtLine(out string) (src string, n int, rest string, ok bool) {
	m := pagesMark.FindAllStringSubmatchIndex(out, 2)
	if len(m) != 1 {
		return "", 0, "", false
	}
	src, ok = strings.CutPrefix(out[strings.LastIndex(out[:m[0][0]], "\n")+1:m[0][0]], "built ")
	if !ok {
		return "", 0, "", false
	}
	n, err := strconv.Atoi(out[m[0][2]:m[0][3]])
	return src, n, out[m[0][1]:], err == nil && n > 0 && n <= maxPages
}
