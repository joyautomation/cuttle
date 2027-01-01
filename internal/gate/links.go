package gate

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/links"
	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
	"github.com/joyautomation/cuttle/internal/system"
	"github.com/joyautomation/cuttle/internal/unitread"
)

// What only naut can say of the tag links: that the files made from a links.yaml are what naut
// makes of it, and that each tag has the type at its owner that the reader says. naut takes a tag
// of another type, or a field that isn't there, without a word: a level of 20.0 is TRUE then.

const (
	typesPort  = 18080 // in a network of its own
	typesStart = 30 * time.Second
)

// linker does it for one run of the gate.
type linker struct {
	g     *Gate
	types map[string]ownerTags // by the owner's folder
	said  map[string]string    // by the owner's folder: why there are none
	dark  map[string]bool      // by the owner's folder: there is a finding that says so
	fits  map[string]string    // by folder, tag and structure: what is wrong with it
	out   []store.Diagnostic
	// revert: what it brings is a warning, for the person to accept (system.IDLinksCut).
	revert bool
}

// linksOf gives the findings for the units that spec touches, and for those that they read or are
// read by. An error is a fault of this machine.
func (g *Gate) linksOf(ctx context.Context, spec builder.GateSpec) ([]store.Diagnostic, error) {
	now, err := system.LinksOf(spec.Dir)
	if err != nil {
		return nil, err
	}
	was := spec.Links
	if spec.Revert { // as for the other rules about before and after: what is taken out can't wait
		was = nil
	}
	l := &linker{g: g, revert: spec.Revert, types: map[string]ownerTags{}, said: map[string]string{}, dark: map[string]bool{}, fits: map[string]string{}}
	touched := map[string]bool{}
	for _, u := range spec.Units {
		touched[u] = validUnit(u)
	}
	for _, u := range readers(now) {
		if touched[u] {
			if err := l.made(ctx, spec, u, now.Files[u]); err != nil {
				return nil, err
			}
		}
	}
	told := map[string]bool{} // reader, owner and tag of what has a finding
	// each calls f for the tags that a reader of b reads and that the owner has, when either is touched.
	each := func(b *system.LinksBefore, f func(u, owner string, t links.Tag, of links.File) error) error {
		if b == nil {
			return nil
		}
		for _, u := range readers(b) {
			for _, r := range b.Files[u].Reads {
				if !touched[u] && !touched[r.From] {
					continue
				}
				for _, t := range r.Tags {
					if told[u+"/"+r.From+"/"+t.Tag] || !slices.Contains(now.Tags[r.From], t.Tag) {
						continue // a finding of its own (internal/system/links.go)
					}
					if err := f(u, r.From, t, b.Files[u]); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	say := func(u, owner, tag, id, at, file, format string, a ...any) {
		told[u+"/"+owner+"/"+tag] = true
		l.add(id, at, file, format, a...)
		if d := &l.out[len(l.out)-1]; d.Severity == store.SevWarning {
			d.Link = &store.LinkPair{Reader: u, Owner: owner}
		}
	}
	// before says that main has the same broken link: not this change's to mend, nor a revert's to ask about.
	before := func(u, owner string, t links.Tag, now string) (bool, error) {
		if spec.Base == "" || !spec.Links.Reads(u, owner, t.Tag) || !slices.ContainsFunc(spec.Links.Files[u].Reads, func(r links.Read) bool {
			return r.From == owner && slices.ContainsFunc(r.Tags, func(x links.Tag) bool { return x.Tag == t.Tag && x.Type == t.Type })
		}) {
			return false, nil
		}
		wrong, err := l.wrong(ctx, spec.Base, owner, t, spec.Links.Files[u])
		return wrong == now, err
	}
	// The reader as it was, with the owner as it will be: until the reader starts again, or when
	// it is rolled back.
	err = each(was, func(u, owner string, t links.Tag, of links.File) error {
		if !touched[owner] {
			return nil
		}
		wrong, err := l.wrong(ctx, spec.Dir, owner, t, of)
		if wrong != "" && err == nil {
			had, err := before(u, owner, t, wrong)
			if had || err != nil {
				return err // as it is now comes below
			}
			say(u, owner, t.Tag, system.IDLinksLater, owner, "units/"+owner, "the unit %s reads %s of %s as %s, and with this change %s. First a request that takes it out of units/%s/%s, and once that one is applied, another one that changes it",
				u, t.Tag, owner, t.Type, wrong, u, links.Name)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	err = each(now, func(u, owner string, t links.Tag, of links.File) error {
		file := "units/" + u + "/" + links.Name
		wrong, err := l.wrong(ctx, spec.Dir, owner, t, of)
		if wrong != "" && err == nil {
			id := system.IDLinks
			had, err := before(u, owner, t, wrong)
			if err != nil {
				return err
			}
			if had {
				id = system.IDLinksBroken
			}
			say(u, owner, t.Tag, id, u, file, "it reads %s of %s as %s, and there %s", t.Tag, owner, t.Type, wrong)
		}
		if err != nil || wrong != "" || !touched[owner] || spec.Base == "" || was == nil || was.Reads(u, owner, t.Tag) || !slices.Contains(was.Tags[owner], t.Tag) {
			return err
		}
		// The owner as it was, with a new read of it.
		if wrong, err = l.wrong(ctx, spec.Base, owner, t, of); wrong != "" {
			say(u, owner, t.Tag, system.IDLinksLater, u, file, "it reads %s of %s as %s, which it becomes only with this change: before it %s. First a request that changes it in %s, and once that one is applied, another one that reads it",
				t.Tag, owner, t.Type, wrong, owner)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return l.out, nil
}

func readers(b *system.LinksBefore) (out []string) {
	for u := range b.Files {
		out = append(out, u)
	}
	slices.Sort(out)
	return out
}

func (l *linker) add(id, unit, file, format string, a ...any) {
	msg, sev := fmt.Sprintf(format, a...), store.SevError
	if l.revert && id != system.IDLinksBroken {
		id = system.IDLinksCut
	}
	if id == system.IDLinksCut || id == system.IDLinksBroken {
		msg, sev = system.CutText(unit, msg), store.SevWarning
	}
	l.out = append(l.out, store.Diagnostic{Severity: sev, ID: id, File: clip(file, 500), Message: clip(msg, maxMessage)})
}

// made holds the files in the unit's folder against what naut makes of its links.yaml.
func (l *linker) made(ctx context.Context, spec builder.GateSpec, u string, f links.File) error {
	dir, err := l.g.scratch()
	if err != nil {
		return err
	}
	defer removeAll(dir)
	var fault error
	made, err := f.Make(dir, func() error {
		o, bad, err := l.g.finish(ctx, l.g.Runner, sandbox.Spec{
			Profile: sandbox.Gate, Argv: append([]string{"/cuttle-bin/naut"}, links.ImportArgs...), Dir: "/scratch",
			Env:       map[string]string{"HOME": "/scratch", "TMPDIR": "/scratch"},
			ReadOnly:  []sandbox.Bind{{Src: l.g.Naut, Dst: "/cuttle-bin/naut"}},
			ReadWrite: []sandbox.Bind{{Src: dir, Dst: "/scratch"}},
		}, u, store.StepCuttleCheck, links.ImportArgs)
		switch {
		case err != nil:
			fault = err
			return err
		case bad != nil:
			return errors.New(bad.Diagnostics[0].Message)
		case o.code != 0:
			return fmt.Errorf("naut sparkplug import ended with %d%s", o.code, o.detail)
		}
		return nil
	})
	if fault != nil {
		return fault
	}
	var stale []string
	if err == nil {
		stale, err = links.Stale(filepath.Join(spec.Dir, "units", u), made)
	}
	id := system.IDLinks
	if spec.Base != "" && links.Same(filepath.Join(spec.Dir, "units", u), filepath.Join(spec.Base, "units", u)) {
		id = system.IDLinksBroken
	}
	switch file := "units/" + u + "/" + links.Name; {
	case err != nil:
		l.add(id, u, file, "the files for it can't be made: %v", err)
	case len(stale) > 0:
		l.add(id, u, file, "%s in units/%s: not what `cuttle links` makes of %s. Run it, and don't edit what it makes", strings.Join(stale, ", "), u, links.Name)
	}
	return nil
}

func (g *Gate) scratch() (string, error) {
	if err := os.MkdirAll(g.Scratch, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(g.Scratch, runPrefix)
}

// wrong says how the owner's tag, in the repo at tree, isn't the t that a reader with the file of
// has, "" when it is.
func (l *linker) wrong(ctx context.Context, tree, owner string, t links.Tag, of links.File) (string, error) {
	udir := filepath.Join(tree, "units", owner)
	if _, ok := l.types[udir]; !ok {
		types, why, err := l.g.typesOf(ctx, owner, udir)
		if err != nil {
			return "", err
		}
		l.types[udir], l.said[udir] = types, why
	}
	if why := l.said[udir]; why != "" {
		if !l.dark[udir] {
			l.dark[udir] = true
			l.add(system.IDLinks, owner, "units/"+owner, "other units read tags of %s, and whether those have the types that the readers say can't be found out: %s", owner, why)
		}
		return "", nil
	}
	is := l.types[udir].types[t.Tag]
	if is != t.Type {
		return "it is " + cmp.Or(clip(is, 100), "of no type: give it one with type: in nautilus.yaml"), nil
	}
	i := slices.IndexFunc(of.Types, func(x links.Type) bool { return x.Name == t.Type })
	if i < 0 {
		return "", nil
	}
	key := fmt.Sprint(udir, "\x00", t.Tag, "\x00", of.Types[i])
	if _, ok := l.fits[key]; !ok {
		has, ok := l.types[udir].fields[t.Tag]
		wrong := "its fields can't be compared: naut doesn't say their names"
		if ok {
			wrong = links.OtherNames(of.Types[i], has)
		}
		if wrong == "" {
			var err error
			if wrong, err = l.g.fieldsOf(ctx, owner, udir, t.Tag, of.Types[i]); err != nil {
				return "", err
			}
		}
		l.fits[key] = wrong
	}
	return l.fits[key], nil
}

// bare is a copy of the unit for naut to run, without its server: section, whose sign-in would
// keep Cuttle out, and whose screens would be built.
func (g *Gate) bare(ctx context.Context, udir string) (unitCopy, string, error) {
	c, err := g.copyUnit(ctx, udir)
	switch {
	case ctx.Err() != nil:
		c.remove()
		return unitCopy{}, "", ctx.Err()
	case errors.As(err, &cantCopy{}):
		return unitCopy{}, "the unit can't be copied: " + cut(err.Error()), nil
	case err != nil:
		return unitCopy{}, "", fmt.Errorf("gate: copy a unit for its types: %w", err)
	}
	if err := links.Bare(c.dir); err != nil {
		c.remove()
		return unitCopy{}, cut(err.Error()), nil
	}
	return c, "", nil
}

// ownerTags is what a unit that runs says of its tags.
type ownerTags struct {
	types  map[string]string          // tag -> type
	fields map[string]map[string]bool // tag that is a structure -> the names of its fields, as it sends them
}

// typesOf starts the unit in udir with nothing real in reach, and asks it for the types of its
// tags. why says why it has none to give.
func (g *Gate) typesOf(ctx context.Context, unit, udir string) (tags ownerTags, why string, err error) {
	c, why, err := g.bare(ctx, udir)
	if err != nil || why != "" {
		return tags, why, err
	}
	defer c.remove()
	scratch, err := g.scratch()
	if err != nil {
		return tags, "", err
	}
	defer removeAll(scratch)
	socks, err := os.MkdirTemp("", "cuttle-gate-") // short, and never in the sandbox
	if err != nil {
		return tags, "", err
	}
	defer os.RemoveAll(socks)
	sock := filepath.Join(socks, "t.sock")
	errb := limited{max: 64 << 10}
	limit, cancel := context.WithTimeout(ctx, min(typesStart, g.timeout()))
	defer cancel()
	h, err := g.Runner.Start(limit, sandbox.Spec{
		// The gate's profile has no sockets. A twin's is for this: naut run on what nobody has
		// approved, in a network of its own that leads nowhere.
		Profile:   sandbox.Twin,
		Argv:      []string{"/cuttle-bin/naut", "run", "--sim-only", "--sim-drivers=offline", "--state-dir", "/scratch/state", "-m", "nautilus.yaml", "."},
		Dir:       "/work",
		Env:       map[string]string{"HOME": "/scratch", "TMPDIR": "/scratch", "NAUTILUS_ADDR": fmt.Sprintf("127.0.0.1:%d", typesPort)},
		ReadOnly:  []sandbox.Bind{{Src: g.Naut, Dst: "/cuttle-bin/naut"}, {Src: c.dir, Dst: "/work"}},
		ReadWrite: []sandbox.Bind{{Src: scratch, Dst: "/scratch"}},
		Forwards:  []sandbox.Forward{{Dir: sandbox.In, Port: typesPort, Socket: sock}},
		Stdout:    io.Discard, Stderr: &errb,
	})
	if err != nil {
		if ctx.Err() != nil {
			return tags, "", ctx.Err()
		}
		return tags, "", fmt.Errorf("gate: start naut run: %w", err)
	}
	ended := make(chan struct{})
	go func() { h.Wait(); close(ended) }()
	defer func() {
		left, _ := sandbox.End(h, 0, sandbox.StopLimit)
		g.Keep(left, "naut run")
	}()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	for {
		if tags, ok := askTags(limit, client); ok {
			return tags, "", nil
		}
		select {
		case <-ended:
			why := "naut doesn't run it"
			if said := lastWord(errb.buf.String()); said != "" { // nothing writes it any more
				why += ": " + clip(said, 300)
				if g.Logf != nil {
					g.Logf("gate: unit %s: naut run ended when it was asked for its types: %s", unit, clip(errb.buf.String(), 4000))
				}
			}
			return tags, why, ctx.Err()
		case <-limit.Done():
			return tags, "naut didn't get it to run in time", ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// lastWord is the line of naut's output that says why it ended: the last one, or a panic's first.
func lastWord(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, l := range lines {
		if strings.HasPrefix(l, "panic: ") || strings.HasPrefix(l, "fatal error: ") {
			return l
		}
	}
	return lines[len(lines)-1]
}

// askTags is not ok until naut answers.
func askTags(ctx context.Context, c *http.Client) (tags ownerTags, ok bool) {
	var m unitread.Meta
	var s struct {
		Tags map[string]json.RawMessage `json:"tags"`
	}
	if !askNaut(ctx, c, "/api/meta", &m) || !askNaut(ctx, c, "/api/state", &s) {
		return tags, false
	}
	tags = ownerTags{map[string]string{}, links.FieldNames(s.Tags)}
	for n, t := range m.Tags {
		tags.types[n] = t.Type
	}
	return tags, true
}

func askNaut(ctx context.Context, c *http.Client, path string, into any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d%s", typesPort, path), nil)
	if err != nil {
		return false
	}
	resp, err := c.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(into) == nil
}

// fieldsOf says how the structure of the unit's tag isn't want: a field isn't there, or is of another type.
// More fields do no harm. naut says it of a program that puts each field into a variable of the type that
// want has, and back: so another width is refused too, which a link by itself takes (TestRealLinkNarrowField).
func (g *Gate) fieldsOf(ctx context.Context, unit, udir, tag string, want links.Type) (string, error) {
	c, why, err := g.bare(ctx, udir)
	if err != nil || why != "" {
		return why, err
	}
	defer c.remove()
	all := []links.Wanted{{Tag: tag, Type: want}}
	if err := links.PutFields(c.dir, all); err != nil {
		return "", err
	}
	o, bad, err := g.exec(ctx, unit, c.dir, store.StepCuttleCheck, links.FieldsArgs...)
	if err != nil {
		return "", err
	}
	const cant = "its fields can't be compared: "
	if bad != nil {
		return cant + bad.Diagnostics[0].Message, nil
	}
	fit := links.FieldsSay(unit, all, []byte(o.out), o.code)[0]
	if fit.Cant != "" {
		return cant + fit.Cant + o.detail, nil
	}
	return fit.Wrong, nil
}

// CheckFields runs naut, which has to be the gate's, with links.FieldsArgs on the unit in dir, a private copy, for a unit that is to run
// (serve.NautHost.CheckFields). It can run before Sweep, so nothing of it is where that removes.
func (g *Gate) CheckFields(ctx context.Context, naut, unit, dir string) ([]byte, int, error) {
	if naut != g.Naut {
		return nil, 0, fmt.Errorf("the unit was started from %s, and the checks run another naut: restart cuttle serve", naut)
	}
	scratch, err := os.MkdirTemp("", "cuttle-fields-run-")
	if err != nil {
		return nil, 0, err
	}
	defer removeAll(scratch)
	apart := &Gate{Naut: g.Naut, Runner: g.Runner, Scratch: scratch, Timeout: g.Timeout}
	o, bad, err := apart.exec(ctx, unit, dir, store.StepCuttleCheck, links.FieldsArgs...)
	switch {
	case err != nil:
		return nil, 0, err
	case bad != nil:
		return nil, 0, errors.New(bad.Diagnostics[0].Message)
	}
	return []byte(o.out), o.code, nil
}
