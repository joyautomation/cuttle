package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/joyautomation/reef/internal/builder"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/rollout"
)

// With a signing key every push of main takes a go-ahead along: one signed record on
// goRef that says what each instance may run. Both land in one atomic push, with a lease
// on the go-ahead that this Reef knows to be there. So a builder that was replaced lands
// neither.
//
// Three things are not what they seem (tried with git 2.43):
//   - A server that hides goRef refuses it and still takes main, atomic or not, when the
//     lease says "nothing is there yet". So main never goes up with the first go-ahead.
//   - A push that failed may have landed. So its exit code decides nothing: the server is
//     asked, and the same go-ahead is pushed again.
//   - A lease forces the ref. Whether a record follows the last one is for whoever reads it.

const (
	goRef   = "refs/reef/go"
	mainRef = "refs/heads/main"

	lookTime   = 30 * time.Second
	lookBlocks = 20 << 10 // of 512 bytes: 10 MB, the largest file that a look may write

	// pushMost is what the files that git writes during a push may have in all, looked at each pushLook: what comes
	// within one look is not held. An honest push writes none: what it sends goes through a pipe.
	pushMost = 64 << 20
	pushLook = time.Second

	fetchTime   = 10 * time.Minute
	fetchBlocks = 4 << 20 // 2 GB, the largest file that a fetch of a whole version may write
	// fetchMemory is the most memory of such a fetch, in KB: some millions of objects.
	fetchMemory = 512 << 10

	maxOutput = 1 << 20  // the most bytes that are taken of what git prints: many times what any answer here needs
	maxErrors = 64 << 10 // and of its errors

	// serverSide is for a server on this machine's disk, whose side git starts by itself: the limits on
	// memory are for the side that reads. pushedSide is the same for a push. Over https git would warn of them at each
	// call: runLimited leaves them out there.
	serverSide = "--upload-pack=" + gitws.LiftMemory + "; git-upload-pack"
	pushedSide = "--receive-pack=" + gitws.LiftMemory + "; git-receive-pack"
)

// GoStore is the system repo as the go-aheads need it: gitws.Repo.
type GoStore interface {
	FilesSum(ctx context.Context, commit string) (string, error)
	InstancesAt(ctx context.Context, commit string) ([]string, error)
	// UnitsAt is who has which unit by system.yaml at commit, and Homes who had it by any version up to commit.
	UnitsAt(ctx context.Context, commit string) (map[string]map[string]bool, error)
	Homes(ctx context.Context, commit string) (map[string]map[string]bool, error)
	Parents(ctx context.Context, commit string) ([]string, error)
	GoRefs(ctx context.Context) (map[string]string, error)
	SetGoRef(ctx context.Context, name, commit string) error
	DropGoRef(ctx context.Context, name string) error
	WriteGoAhead(ctx context.Context, record, signature []byte, parents []string) (string, error)
	ReadGoAhead(ctx context.Context, commit string) (record, signature []byte, err error)
}

// signing is the state of a Remote that signs.
type signing struct {
	store GoStore
	key   *goahead.PrivateKey
	keys  *goahead.Keys
	logf  func(format string, a ...any)
	now   func() time.Time
	// others: another builder's key was given, so another builder can exist.
	others bool
	who    Who // nil: everyone (Order)

	mu sync.Mutex // one push of a go-ahead, or look at one, at a time
	// notTaken is why the server takes no go-ahead, as its last answer proved; "" when it
	// took the last one, or none was tried.
	notTaken string
	step     func(name string) // tests: called after each step
	first    func(ctx context.Context)
	holds    func(r goahead.Record) error   // called before r is saved here, as one that waits or that landed
	ordered  func() ([]goahead.Move, error) // the moves that weren't finished when the go-aheads here were last taken away
}

// Sign makes the remote sign: from now on a push of main takes a go-ahead along. others
// are the other builders' public keys. It is called before the first push.
func (r *Remote) Sign(store GoStore, key *goahead.PrivateKey, others []goahead.PublicKey, logf func(string, ...any)) error {
	keys, err := goahead.NewKeys(append([]goahead.PublicKey{key.Public()}, others...)...)
	if err != nil {
		return err
	}
	r.sign = &signing{store: store, key: key, keys: keys, logf: logf, now: time.Now, others: len(others) > 0, step: func(string) {},
		holds: func(goahead.Record) error { return nil }, ordered: func() ([]goahead.Move, error) { return nil, nil }}
	return nil
}

// BeforeFirst has f called whenever the git server was heard, and neither it nor the system repo has a go-ahead: before
// the first one is signed, with no other push or look at the server in between. Call it after Sign, before the first
// look.
func (r *Remote) BeforeFirst(f func(ctx context.Context)) {
	if r.sign != nil {
		r.sign.first = f
	}
}

// NoteMoves has held called before each go-ahead that is saved here, and an error keeps it from being saved. ordered gives
// the moves that weren't finished by the newest one that held was called with. Call it after Sign.
func (r *Remote) NoteMoves(held func(x goahead.Record) error, ordered func() ([]goahead.Move, error)) {
	if r.sign != nil {
		r.sign.holds, r.sign.ordered = held, ordered
	}
}

// several reports whether a system of these instances can have a reader of the go-aheads,
// or another builder: then main never goes up without one.
func (s *signing) several(ctx context.Context, instances []string) bool {
	return len(instances) > 1 || s.others || severalBefore(ctx, s.store)
}

// severalBefore reports whether the last go-ahead that landed names several instances: one
// that a change takes out of the system hears of it only from the next go-ahead. What can't
// be read counts as several.
func severalBefore(ctx context.Context, store GoStore) bool {
	saved, err := store.GoRefs(ctx)
	if err != nil {
		return true
	}
	if saved["go"] == "" {
		return false
	}
	data, _, err := store.ReadGoAhead(ctx, saved["go"])
	var x goahead.Record
	return err != nil || json.Unmarshal(data, &x) != nil || len(x.Instances) != 1
}

// Signs implements builder.Remote.
func (r *Remote) Signs() bool { return r.sign != nil }

// unsigned is the state of a Remote without a key, whose system repo may have go-aheads
// from a start with one.
type unsigned struct {
	store GoStore
	logf  func(format string, a ...any)
}

// WithoutKey has the remote heed what a start with a key saved in the system repo: to
// leave the key out doesn't undo a step-down. It is called before the first push.
func (r *Remote) WithoutKey(store GoStore, logf func(string, ...any)) {
	r.unsigned = &unsigned{store, logf}
}

// steppedDown refuses when another builder has taken over, as saved here. Its go-ahead
// was verified before it was saved, so no key is needed, and one that can't be read
// refuses too.
func steppedDown(ctx context.Context, store GoStore, saved map[string]string) error {
	oid := saved["replaced-by"]
	if oid == "" {
		return nil
	}
	data, _, err := store.ReadGoAhead(ctx, oid)
	var x goahead.Record
	if err == nil {
		err = json.Unmarshal(data, &x)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || x.Builder == "" {
		return takenOver{stop("another builder has taken over, and its go-ahead saved here can't be read: this Reef puts nothing on the git server any more")}
	}
	return takenOver{stop(replaced, x.Builder, x.Term)}
}

// takenOver is a refusal because another instance is the builder now.
type takenOver struct{ error }

func (e takenOver) Unwrap() error { return e.error }

// TakenOver says that another instance was made the builder, by what the last look at the go-aheads found, "" when none
// was: a standing notice, also where no request tells of it.
func (r *Remote) TakenOver() string {
	if s := r.over.Load(); s != nil {
		return *s
	}
	return ""
}

// mayUnsigned is unsigned.mayPush, and heeds it.
func (r *Remote) mayUnsigned(ctx context.Context, commit string) (signedBefore bool, err error) {
	if signedBefore, err = r.unsigned.mayPush(ctx, commit); err != nil {
		r.heed(err)
	}
	return signedBefore, err
}

// heed keeps what TakenOver says. What only couldn't be looked at changes nothing.
func (r *Remote) heed(err error) {
	var x takenOver
	if errors.As(err, &x) {
		s := x.Error()
		r.over.Store(&s)
	} else if err == nil {
		r.over.Store(nil)
	}
}

// mayPush refuses a push of main at commit without a key, when one with a key was here
// before and that push would undo what it did. signedBefore: it has put go-aheads there.
func (u *unsigned) mayPush(ctx context.Context, commit string) (signedBefore bool, err error) {
	if u == nil {
		return false, nil
	}
	saved, err := u.store.GoRefs(ctx)
	if err != nil {
		return false, err
	}
	if err := steppedDown(ctx, u.store, saved); err != nil {
		return false, err
	}
	if saved["go"] == "" {
		return false, nil
	}
	instances, err := u.store.InstancesAt(ctx, commit)
	if err != nil {
		return true, err
	}
	if len(instances) > 1 || severalBefore(ctx, u.store) {
		return true, stop("Start it with the key again (--signing-key): this Reef signed before, and with several instances, or one that is taken out, main goes to the git server only with a go-ahead")
	}
	return true, nil
}

// StartWithoutKey is StartSigning for a start without a key. The server isn't asked.
func (r *Remote) StartWithoutKey(ctx context.Context, head string) (warn string, err error) {
	before, err := r.mayUnsigned(ctx, head)
	var ref *builder.RefusedError
	switch {
	case errors.As(err, &ref):
		return noChange + ref.Why, nil
	case before: // what can't be read at head is for the start of the units to say
		return "this Reef signed go-aheads before and has no --signing-key now: other instances don't get its changes, and another builder isn't noticed", nil
	case err != nil:
		return "", err
	}
	if names, err := r.unsigned.store.InstancesAt(ctx, head); err == nil && len(names) > 1 {
		return "the system has several instances and there is no --signing-key: no other instance can follow this one", nil
	}
	return "", nil
}

const noChange = "no change goes to the git server until this is put right: "

// notTakenError is the proof that the server doesn't take go-aheads: git's own word that
// it has no atomic push, or its refusal of a go-ahead that was pushed alone.
type notTakenError struct{ why string }

func (e *notTakenError) Error() string { return "the git server doesn't take go-aheads: " + e.why }

// stop is a refusal that is Reef's own.
func stop(format string, a ...any) error {
	return &builder.RefusedError{Here: true, Why: fmt.Sprintf(format, a...)}
}

// refs are what the server's two refs name, "" for one that isn't there.
type refs struct{ main, goAhead string }

func (r *Remote) serverRefs(ctx context.Context) (refs, error) {
	out, err := r.lsRemote(ctx, mainRef, goRef)
	if err != nil {
		return refs{}, err
	}
	var s refs
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l == "" {
			continue
		}
		oid, name, _ := strings.Cut(l, "\t")
		if !oidRe.MatchString(oid) {
			return refs{}, errors.New("remote: ls-remote answered something else")
		}
		switch name {
		case mainRef:
			s.main = oid
		case goRef:
			s.goAhead = oid
		}
	}
	return s, nil
}

// known is a go-ahead with its commit. The zero value is none.
type known struct {
	oid  string
	rec  goahead.Record
	hash string
}

// names reports whether k has each of these instances run its version, and names no other.
func (k known) names(all []goahead.Instance) bool {
	return k.oid != "" && slices.EqualFunc(k.rec.Instances, all, func(a, b goahead.Instance) bool {
		return a.Name == b.Name && a.Commit == b.Commit
	})
}

// mixed reports whether k names more than one version.
func (k known) mixed() bool {
	return slices.ContainsFunc(k.rec.Instances, func(i goahead.Instance) bool { return i.Commit != k.rec.Instances[0].Commit })
}

// mine opens a go-ahead that this Reef saved.
func (s *signing) mine(ctx context.Context, oid string) (known, error) {
	rec, sig, err := s.store.ReadGoAhead(ctx, oid)
	if err != nil {
		return known{}, fmt.Errorf("remote: reading the saved go-ahead %s: %w", oid, err)
	}
	x, err := s.keys.Open(rec, sig)
	if err != nil {
		return known{}, stop("the go-ahead saved in the system repo doesn't hold with the keys given: %v", err)
	}
	if x.Key != s.key.ID() {
		return known{}, stop("the last go-ahead here is signed with another key (%s, term %d): one term belongs to one key, so start with that key", x.Key[:12], x.Term)
	}
	return known{oid, x, goahead.Hash(rec)}, nil
}

func givenUp(number uint64) string { return "given-up/" + strconv.FormatUint(number, 10) }

const replacedOverOld = "%s was made the builder (term %d) over an old go-ahead: its number is %d, and this Reef's last one is number %d. This Reef puts nothing on the git server. Look at every instance's own page first: which builder each one obeys can differ"

const replaced = "%s is the builder now (term %d): this Reef puts nothing on the git server any more. An instance can still obey this one: its own page says which builder it obeys"

// settle gives the go-ahead that the server has, which the next one follows; the zero
// value when there is none on the server and none was ever there. When the server's isn't
// one that this Reef made, or is gone, it says so as a refusal, or puts it back.
func (r *Remote) settle(ctx context.Context, srv refs, several bool) (_ known, err error) {
	defer func() { r.heed(err) }()
	s := r.sign
	saved, err := s.store.GoRefs(ctx)
	if err != nil {
		return known{}, err
	}
	if err := steppedDown(ctx, s.store, saved); err != nil {
		return known{}, err
	}
	var last known
	if oid := saved["go"]; oid != "" {
		if last, err = s.mine(ctx, oid); err != nil {
			return known{}, err
		}
	}
	if srv.goAhead == last.oid {
		if last.oid == "" && s.first != nil {
			s.first(ctx)
		}
		return last, nil
	}
	if srv.goAhead == "" {
		if several {
			return known{}, r.tell(stop("the go-ahead is gone from the git server"),
				"If no other builder has taken over since, put it back: git --git-dir %s push %s %s:%s", r.cfg.GitDir, r.cfg.URL, goRef, goRef)
		}
		s.logf("remote: the go-ahead number %d is gone from the git server: putting it there again", last.rec.Number)
		return last, r.pushAlone(ctx, last, known{}, several)
	}
	for name, oid := range saved {
		if oid != srv.goAhead || name == "go" {
			continue
		}
		// One of ours whose push had seemed to fail.
		k, err := s.mine(ctx, oid)
		if err != nil {
			return known{}, err
		}
		if k.rec.Number > last.rec.Number {
			return k, s.landed(ctx, k)
		}
	}
	_, rec, sig, err := r.fetchGoAhead(ctx)
	if err != nil {
		return known{}, err
	}
	const theirs = "the git server's go-ahead isn't this Reef's last one and isn't a newer builder's"
	x, err := s.keys.Open(rec, sig)
	if err != nil {
		return known{}, r.tell(stop(theirs+": %v", err), "It was put there by somebody else, or damaged. %s", r.putBack(last))
	}
	if x.Key == s.key.ID() {
		if x.Number <= last.rec.Number {
			return known{}, r.tell(stop(theirs+": it is an older one, number %d", x.Number), "The git server was restored from a copy, or somebody put it there. %s", r.putBack(last))
		}
		return known{}, &AheadError{r.tell(stop("the git server has the go-ahead number %d with this Reef's own key, and this Reef didn't make it", x.Number),
			"Either this machine or its system repo was restored from a copy: then "+catchUp+". "+
				"Or somebody else signs with a copy of the key: then take their access to the git server away first, and make new keys for every instance"),
			several || len(x.Instances) > 1}
	}
	if x.Term <= last.rec.Term {
		return known{}, r.tell(stop(theirs+": it is of %s, term %d", x.Builder, x.Term), "%s", r.putBack(last))
	}
	if x.Number <= last.rec.Number {
		// Not a step-down: whoever obeys this Reef's last one refuses that. No command is named here, since those
		// that obeyed the new term would refuse the old one for good if it were put back.
		return known{}, takenOver{stop(replacedOverOld, x.Builder, x.Term, x.Number, last.rec.Number)}
	}
	// A copy without its parents: they may hold commits that this repo lacks.
	oid, err := s.store.WriteGoAhead(ctx, rec, sig, nil)
	if err == nil {
		err = s.holds(x)
	}
	if err == nil {
		err = s.store.SetGoRef(ctx, "replaced-by", oid)
	}
	if err != nil {
		return known{}, err
	}
	return known{}, takenOver{stop(replaced, x.Builder, x.Term)}
}

// putBack is what a person does to have the last go-ahead on the server again.
func (r *Remote) putBack(last known) string {
	if last.oid == "" {
		return "This Reef has never put one there: find out who did"
	}
	return fmt.Sprintf("If no other builder has taken over since, put the last one back: git --git-dir %s push --force %s %s:%s", r.cfg.GitDir, r.cfg.URL, goRef, goRef)
}

// tell logs what a person can do about err, which the card has no room for.
func (r *Remote) tell(err error, format string, a ...any) error {
	r.sign.logf("%v. %s", err, fmt.Sprintf(format, a...))
	return err
}

// landed saves that the server has k.
func (s *signing) landed(ctx context.Context, k known) error {
	s.step("pushed")
	if err := s.holds(k.rec); err != nil {
		return err
	}
	if err := s.store.SetGoRef(ctx, "go", k.oid); err != nil {
		return err
	}
	s.step("saved")
	saved, err := s.store.GoRefs(ctx)
	if err != nil {
		return err
	}
	for name, oid := range saved {
		if name != "go" && oid == k.oid {
			if err := s.store.DropGoRef(ctx, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// next is the go-ahead that has all run what targets gave for commit: last itself when it says just
// that, else the one that waits already to follow it, or a new one. It is saved before it is
// returned. The server was read before (settle), so one that waits and doesn't fit hasn't
// landed; it is kept, since it still may.
func (s *signing) next(ctx context.Context, last known, commit string, all []goahead.Instance) (known, error) {
	saved, err := s.store.GoRefs(ctx)
	if err != nil {
		return known{}, err
	}
	files, err := s.store.FilesSum(ctx, commit)
	if err != nil {
		return known{}, unsignable(err)
	}
	rec := goahead.Record{Term: max(last.rec.Term, 1), Complete: true, Instances: slices.Clone(all)}
	for i := range rec.Instances {
		if rec.Instances[i].Commit == commit {
			rec.Instances[i].Files = files
		}
	}
	var before *goahead.Record
	if last.oid != "" {
		before = &last.rec
	} else if err := s.startsOver(ctx, rec); err != nil {
		return known{}, err
	}
	rec, err = rec.Follow(before, last.hash, nil, s.look(ctx))
	if no := (*goahead.Refused)(nil); errors.As(err, &no) {
		return known{}, stop("a go-ahead for this version can't be signed: %s", no.Why)
	} else if err != nil {
		return known{}, err
	}
	if s.same(last, rec) {
		return last, nil // it landed, and main didn't
	}
	highest := last.rec.Number
	for name := range saved {
		if n, ok := strings.CutPrefix(name, "given-up/"); ok {
			x, err := strconv.ParseUint(n, 10, 64)
			if err != nil {
				return known{}, err
			}
			highest = max(highest, x)
		}
	}
	if oid := saved["pending"]; oid != "" && oid != last.oid {
		p, err := s.mine(ctx, oid)
		if err != nil {
			return known{}, err
		}
		if saved[givenUp(p.rec.Number)] == "" && p.rec.Number > last.rec.Number {
			if p.rec.Prev == last.hash && s.same(p, rec) {
				return p, nil
			}
			if err := s.store.SetGoRef(ctx, givenUp(p.rec.Number), oid); err != nil {
				return known{}, err
			}
			s.step("given up")
		}
		highest = max(highest, p.rec.Number)
	}
	rec.Number, rec.Prev, rec.At = highest+1, last.hash, s.now().UTC().Format(time.RFC3339)
	data, sig, err := s.key.Sign(rec)
	if err != nil {
		return known{}, err
	}
	oid, err := s.store.WriteGoAhead(ctx, data, sig, parents(last, commit, all))
	if err != nil {
		return known{}, err
	}
	s.step("written")
	if err := s.holds(rec); err != nil { // before the server can have it
		return known{}, err
	}
	if err := s.store.SetGoRef(ctx, "pending", oid); err != nil {
		return known{}, err
	}
	s.step("pending")
	return s.mine(ctx, oid)
}

// same reports whether k says what rec would, signed now: only its number, its time and the
// record that it follows may differ. The bytes are compared, so that holds for every field.
func (s *signing) same(k known, rec goahead.Record) bool {
	if k.oid == "" {
		return false
	}
	rec.Number, rec.Prev, rec.At = k.rec.Number, k.rec.Prev, k.rec.At
	data, _, err := s.key.Sign(rec)
	return err == nil && goahead.Hash(data) == k.hash
}

func unsignable(err error) error {
	var u *gitws.UnsignableError
	if errors.As(err, &u) {
		return &unsignableError{&builder.RefusedError{Here: true, Why: "this version can't be signed for the instances: " + u.Why}}
	}
	return err
}

// unsignableError is the refusal of a version whose files can't be signed.
type unsignableError struct{ *builder.RefusedError }

func (e *unsignableError) Unwrap() error { return e.RefusedError }

// pushAlone puts k where last is on the server, and leaves main as it is.
func (r *Remote) pushAlone(ctx context.Context, k, last known, several bool) error {
	return r.pushGo(ctx, k, last, "", several)
}

// pushGo puts k where last is on the server and, with main set, the server's main on that
// commit: both or neither. nil: the server has them.
//
// k can be last, when only main is missing. Git then checks the lease against what the server
// says at the start of the push, and sends main alone: the server doesn't check the go-ahead
// once more as it moves main. Whatever comes of that, no instance obeys main.
func (r *Remote) pushGo(ctx context.Context, k, last known, main string, several bool) error {
	s := r.sign
	if !oidRe.MatchString(k.oid) || main != "" && (!oidRe.MatchString(main) || last.oid == "") {
		return errors.New("remote: bad go-ahead") // never main with a lease on nothing
	}
	args := []string{"--no-follow-tags", "--atomic",
		"--force-with-lease=" + goRef + ":" + last.oid, r.cfg.URL, k.oid + ":" + goRef}
	if main != "" {
		args = append(args, main+":"+mainRef)
	}
	_, err := r.runPush(ctx, args...)
	if err == nil {
		s.notTaken = ""
		if k.oid == last.oid {
			return r.stillOurs(ctx, k, several)
		}
		return s.landed(ctx, k)
	}
	if ctx.Err() != nil {
		return err
	}
	ge := err.(*gitErr)
	if strings.Contains(ge.text, "does not support --atomic push") {
		s.notTaken = "it has no atomic push"
		return &notTakenError{s.notTaken}
	}
	srv, lerr := r.serverRefs(ctx)
	if lerr != nil {
		return lerr
	}
	switch srv.goAhead {
	case k.oid:
		if err := s.landed(ctx, k); err != nil {
			return err
		}
		if main != "" && srv.main != main {
			return r.announced(ctx, ge, srv.main, main)
		}
		return nil
	case last.oid:
		line := goLine(ge.text)
		if main == "" && refusedForGood(line) {
			s.notTaken = oneLine(line)
			return &notTakenError{s.notTaken}
		}
		if strings.Contains(line, "stale info") {
			return ge // it moved and moved back
		}
		return refusal(ge)
	}
	if _, err := r.settle(ctx, srv, several); err != nil {
		return err
	}
	return ge // an earlier one of ours arrived: the next try follows it
}

// stillOurs is the look after a push that moved main alone, which landed: the server didn't check the go-ahead as it
// moved main, so another builder can have taken over in between. Then the change must not start on the units here.
//
// A look that the server refuses says nothing of the push, so that is no refusal: the next try looks again.
func (r *Remote) stillOurs(ctx context.Context, k known, several bool) error {
	r.sign.step("main pushed")
	srv, err := r.serverRefs(ctx)
	if err == nil && srv.goAhead != k.oid {
		k, err = r.settle(ctx, srv, several)
	}
	if ref := (*builder.RefusedError)(nil); errors.As(err, &ref) && !ref.Here { // the server's words, not settle's verdict
		return fmt.Errorf("main is on the git server, and whether this Reef is still the builder isn't known: %s", ref.Why)
	}
	if err != nil {
		return err
	}
	return r.sign.landed(ctx, k)
}

// announced is a push that left the server with the go-ahead and with another main than the
// one pushed. When that main holds commits that this one lacks, no later try gets through.
func (r *Remote) announced(ctx context.Context, ge *gitErr, theirs, main string) error {
	told := &builder.AnnouncedError{Why: oneLine(tellingFirst(ge.text))}
	if theirs == "" {
		return told
	}
	var ge2 *gitErr // 128: the system repo lacks that commit
	if below, err := r.holds(ctx, main, theirs); err == nil && !below || errors.As(err, &ge2) && ge2.code == 128 {
		told.Refused = diverged(theirs)
	}
	return told
}

// goLine is what git's porcelain says of a refused goRef, "" for nothing.
func goLine(text string) string {
	for _, l := range strings.Split(text, "\n") {
		if f := strings.Split(l, "\t"); len(f) == 3 && f[0] == "!" && strings.HasSuffix(f[1], ":"+goRef) {
			return f[2]
		}
	}
	return ""
}

// refusedForGood: the server's rules refuse the ref, as against a disk that is full or a
// lock that is held.
func refusedForGood(line string) bool {
	if !strings.HasPrefix(line, "[remote rejected]") {
		return false
	}
	for _, k := range []string{"unpacker error", "cannot lock ref", "failed to update ref", "atomic", "missing necessary objects"} {
		if strings.Contains(line, k) {
			return false
		}
	}
	return true
}

// today pushes main without a go-ahead, for a system of one instance.
func (r *Remote) today(ctx context.Context, commit, why string, logf func(string, ...any)) error {
	logf("remote: WARNING: main goes to the git server without a go-ahead: %s. No other instance could follow this one", why)
	return r.push(ctx, commit+":"+mainRef)
}

// pushSigned is PushMain with a key: nil only when the server has main at commit and a
// go-ahead that names it, or takes no go-ahead and there is one instance. Only the instances that
// may have commit (Order) are brought to it, and with them every new one; the same commit again, when more of
// them may, brings those there too. When none may, that is a refusal, also with main there already.
func (r *Remote) pushSigned(ctx context.Context, commit string) error {
	s := r.sign
	s.mu.Lock()
	defer s.mu.Unlock()
	instances, err := s.store.InstancesAt(ctx, commit)
	if err != nil {
		return err
	}
	several := s.several(ctx, instances)
	srv, err := r.serverRefs(ctx)
	if err != nil {
		return err
	}
	last, err := r.settle(ctx, srv, several)
	if err == nil {
		several = s.several(ctx, instances) // settle can have taken up another last one
		if srv.main != commit && anyAt(last.rec.Instances, commit) {
			// The change is on its way from one instance to the next, and somebody pushed main on by hand. The next
			// go-ahead goes there alone: main isn't taken back. A look that fails leaves it to the push.
			if in, err := r.mainReached(ctx, commit, srv.main); err == nil && in {
				srv.main = commit
			}
		}
		// Asked this late, a stop that was saved while the server was looked at still counts.
		to, werr := s.mayHave(ctx, commit, last)
		if werr != nil {
			return werr
		}
		all := targets(last, commit, instances, to)
		if srv.main == commit && last.names(all) {
			return nil
		}
		if err := r.takesBack(ctx, last, commit, all); err != nil {
			return err
		}
		err = r.pushBoth(ctx, &srv, last, commit, all, several)
	}
	var bad *unsignableError
	if !several && srv.main == commit && errors.As(err, &bad) {
		// main is there, and no try will change that: as ready does.
		s.logf("remote: WARNING: no go-ahead for the main that is there: %s", bad.Why)
		return nil
	}
	var no *notTakenError
	if !errors.As(err, &no) {
		return err
	}
	if several {
		return severalNeedIt(no)
	}
	if srv.main == commit {
		s.logf("remote: WARNING: %v. No other instance could follow this one", no)
		return nil
	}
	return r.today(ctx, commit, no.why, s.logf)
}

// takesBack refuses a push that would bring an instance from a newer version back to commit, which that one holds. A revert is a
// commit of its own on top, and so is another try, so only a card that is older than the last go-ahead asks for this.
func (r *Remote) takesBack(ctx context.Context, last known, commit string, all []goahead.Instance) error {
	for _, i := range last.rec.Instances {
		if i.Commit == commit || !slices.ContainsFunc(all, func(n goahead.Instance) bool { return n.Name == i.Name && n.Commit == commit }) {
			continue
		}
		if newer, err := r.holds(ctx, i.Commit, commit); err != nil {
			return err
		} else if newer {
			return stop("%s", builder.FurtherOn(i.Name, i.Commit))
		}
	}
	return nil
}

func severalNeedIt(no *notTakenError) error {
	return stop("%v, and a system of several instances, or one with a --builder-key, needs them", no)
}

// pushBoth follows last on the server with main at commit and its go-ahead. srv.main moves
// with what it did.
func (r *Remote) pushBoth(ctx context.Context, srv *refs, last known, commit string, all []goahead.Instance, several bool) error {
	s := r.sign
	if all == nil {
		return stop("no instance may have this version yet, so main doesn't go to the git server")
	}
	if last.oid == "" && srv.main != commit {
		if several {
			return r.firstByHand()
		}
		if err := r.today(ctx, commit, "the first go-ahead follows it", s.logf); err != nil {
			return err
		}
		s.step("main alone")
		srv.main = commit
	}
	k, err := s.next(ctx, last, commit, all)
	if err != nil {
		return err
	}
	if srv.main == commit {
		return r.pushAlone(ctx, k, last, several)
	}
	return r.pushGo(ctx, k, last, commit, several)
}

func (r *Remote) firstByHand() error {
	return r.tell(stop("the git server has no go-ahead yet, and its main isn't Reef's: with several instances, or a --builder-key, main doesn't go there alone. Push Reef's main there by hand once"),
		"Nothing is forced by it: git --git-dir %s push %s %s:%s", quote(r.cfg.GitDir), quote(r.cfg.URL), mainRef, mainRef)
}

var plain = regexp.MustCompile(`^[A-Za-z0-9_./+:@%,=-]+$`)

// quote has a shell take s for one word, for a line that a person copies.
func quote(s string) string {
	if plain.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Several reports whether another instance may run units of this system, by main at head and by the last go-ahead that is
// saved here. What can't be read counts as several.
func Several(ctx context.Context, store GoStore, head string) bool {
	names, err := store.InstancesAt(ctx, head)
	return err != nil || len(names) > 1 || severalBefore(ctx, store)
}

// tookOver is asked when the server's main has moved away from Reef's. It refuses when
// the go-ahead there says more than that somebody changed main by hand: another builder
// took over, or this machine was restored from a copy and the server is ahead of it. nil:
// the go-ahead is this Reef's last one and names another main, or there is none to say anything.
func (r *Remote) tookOver(ctx context.Context, head string) error {
	s := r.sign
	s.mu.Lock()
	defer s.mu.Unlock()
	instances, err := s.store.InstancesAt(ctx, head)
	if err != nil {
		return err
	}
	srv, err := r.serverRefs(ctx)
	if err != nil {
		return err
	}
	several := s.several(ctx, instances)
	if srv.goAhead == "" && !several {
		return nil // settle would put it back, which isn't for now
	}
	last, err := r.settle(ctx, srv, several)
	if err != nil {
		return err
	}
	if anyAt(last.rec.Instances, srv.main) {
		return r.mainAhead(several || len(last.rec.Instances) > 1)
	}
	return nil
}

// AheadError is the refusal of a Reef that finds what it signed itself on the git server and doesn't know it here: what it
// has is from a copy, or somebody else has the key. It is no false alarm after a crash, as a go-ahead is saved before its push.
type AheadError struct {
	error
	Several bool // more than one instance may run units
}

func (e *AheadError) Unwrap() error { return e.error }

// catchUp is what a person does about it.
const catchUp = "stop reef serve and run reef builder catch-up, which takes the git server's over (see \"Put a builder back from a copy\" in docs/Git-server.md)"

func (r *Remote) mainAhead(several bool) error {
	return &AheadError{r.tell(stop("the git server's main is newer than the one here, and this Reef signed it: it isn't a change by hand"),
		"This machine or its system repo was restored from a copy: %s", catchUp), several}
}

// hasTheirs reports whether main here, at head, holds the server's. One that isn't here is a no.
func (r *Remote) hasTheirs(ctx context.Context, head, theirs string) (bool, error) {
	if !oidRe.MatchString(head) || !oidRe.MatchString(theirs) {
		return false, errors.New("remote: bad commit")
	}
	_, err := r.run(ctx, "merge-base", "--is-ancestor", theirs, head)
	if err == nil {
		return true, nil
	}
	if ge := err.(*gitErr); ge.code == 1 || ge.code == 128 {
		return false, nil
	}
	return false, err
}

// ready looks, before a change lands on main (now at head), whether the push after it can
// work: the server's go-ahead is the last one of this Reef. One that is missing for a
// main that both have is put there.
//
// It runs at every start and before each change, so it takes nothing further that has begun: a go-ahead
// that names several versions stays as it is. Where nobody has head and the server has it as main, it goes to
// those that may have it, and to nobody else: somebody pushed main by hand, or the server took main alone from
// a push for some of them.
func (r *Remote) ready(ctx context.Context, head string) error {
	s := r.sign
	s.mu.Lock()
	defer s.mu.Unlock()
	instances, err := s.store.InstancesAt(ctx, head)
	if err != nil {
		return err
	}
	several := s.several(ctx, instances)
	srv, err := r.serverRefs(ctx)
	if err != nil {
		return err
	}
	last, err := r.settle(ctx, srv, several)
	if err != nil {
		return err
	}
	if srv.main != "" && srv.main != head && anyAt(last.rec.Instances, srv.main) {
		if in, err := r.hasTheirs(ctx, head, srv.main); err != nil {
			return err
		} else if !in {
			return r.mainAhead(several || len(last.rec.Instances) > 1)
		}
	}
	to, err := s.mayHave(ctx, head, last)
	if err != nil {
		return err
	}
	all := targets(last, head, instances, to)
	if all == nil || last.names(all) {
		return nil
	}
	if srv.main != head {
		if last.oid == "" && several {
			return r.firstByHand()
		}
		return nil
	}
	if last.mixed() {
		if !anyAt(last.rec.Instances, head) {
			s.logf("remote: the git server's main is %s, and no instance may have it yet: the go-ahead number %d stays as it is", head, last.rec.Number)
		}
		return nil
	}
	k, err := s.next(ctx, last, head, all)
	if err != nil {
		var ref *builder.RefusedError
		if !several && errors.As(err, &ref) {
			s.logf("remote: WARNING: no go-ahead for the main that is there: %s", ref.Why)
			return nil
		}
		return err
	}
	return r.pushAlone(ctx, k, last, several)
}

// Announced implements builder.Remote.
func (r *Remote) Announced(ctx context.Context, commit string) (bool, error) {
	s := r.sign
	if s == nil {
		return true, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	srv, err := r.serverRefs(ctx)
	if err != nil || srv.goAhead == "" {
		return false, err
	}
	saved, err := s.store.GoRefs(ctx)
	if err != nil || saved["go"] != srv.goAhead {
		return false, err
	}
	k, err := s.mine(ctx, srv.goAhead)
	if err != nil {
		return false, err
	}
	for _, i := range k.rec.Instances {
		if i.Commit == commit {
			continue
		}
		if _, err := r.run(ctx, "merge-base", "--is-ancestor", commit, i.Commit); err != nil {
			if ge := err.(*gitErr); ge.code == 1 || ge.code == 128 {
				return false, nil
			}
			return false, err
		}
	}
	return true, nil
}

// unseen is a look that failed with err after the server had answered. why is for the card,
// unless the time was up or Reef's own refusal says it.
func unseen(ctx context.Context, err error, why string) error {
	var ref *builder.RefusedError
	switch {
	case errors.As(err, &ref) && ref.Here:
		why = ref.Why
	case ctx.Err() != nil:
		why = "it took too long"
	}
	return &builder.LookError{Why: why, Err: err}
}

// unread is a look that failed with err as the server's refs were asked.
func unread(ctx context.Context, err error) error {
	look := &builder.LookError{Err: err}
	var ref *builder.RefusedError
	var ge *gitErr
	switch {
	case ctx.Err() != nil: // no answer in time
	case errors.As(err, &ref):
		look.Why = "the git server didn't let Reef read the repository, or it isn't there"
	case !errors.As(err, &ge) || ge.over:
		look.Why = "Reef can't read what the git server answered"
	case ge.code < 0:
		look.Why = here
	case strings.Contains(ge.text, "returned error:"):
		look.Why = "the git server answered with an error"
	}
	return look
}

const (
	here      = "something failed on this machine, and Reef's log says what"
	unsaved   = "the go-aheads saved on this machine can't be read"
	unfetched = "the git server's main has commits that aren't here, and they couldn't be fetched"
)

// Reached implements builder.Remote.
func (r *Remote) Reached(ctx context.Context, commit string) (got builder.Reached, err error) {
	if !oidRe.MatchString(commit) {
		return got, errors.New("remote: bad commit")
	}
	s := r.sign
	if s != nil {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	srv, err := r.serverRefs(ctx)
	if err != nil {
		return got, unread(ctx, err)
	}
	if got.Main, err = r.mainReached(ctx, commit, srv.main); err != nil || s == nil {
		return got, err
	}
	got.GoAhead, err = r.goReached(ctx, commit, srv.goAhead)
	return got, err
}

// mainReached reports whether main, the server's, holds commit. One that the system repo lacks
// is fetched into a repo of its own to see: it can lie on top of commit, or beside it.
func (r *Remote) mainReached(ctx context.Context, commit, main string) (bool, error) {
	if main == "" {
		return false, nil
	}
	if _, err := r.run(ctx, "cat-file", "-e", main+"^{commit}"); err == nil {
		in, err := r.holds(ctx, main, commit)
		if err != nil {
			err = unseen(ctx, err, here)
		}
		return in, err
	} else if ctx.Err() != nil {
		return false, unseen(ctx, ctx.Err(), here)
	}
	dir, err := r.scratchRepo(ctx)
	if err != nil {
		return false, unseen(ctx, err, here)
	}
	defer os.RemoveAll(dir)
	at := "--git-dir=" + dir
	if _, err := r.runLimited(ctx, r.fetch, fetchBlocks, at, "-c", "fetch.unpackLimit=1", "-c", "transfer.fsckObjects=true",
		"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", serverSide, r.cfg.URL, "+"+mainRef+":refs/look"); err != nil {
		if ctx.Err() != nil {
			return false, &builder.LookError{Why: "the git server's main has commits that aren't here, and fetching them took too long", Err: err}
		}
		return false, unseen(ctx, err, unfetched)
	}
	if _, err := r.runLimited(ctx, r.fetch, fetchBlocks, at, "cat-file", "-e", commit+"^{commit}"); err != nil {
		if ctx.Err() != nil {
			return false, unseen(ctx, ctx.Err(), here)
		}
		return false, nil // all of main is there, and commit isn't
	}
	in, err := r.holds(ctx, "refs/look", commit, at)
	if err != nil {
		err = unseen(ctx, err, here)
	}
	return in, err
}

// goReached reports whether a go-ahead that has an instance run commit, or a version after it,
// has landed. at is the server's: it can be one that this Reef doesn't know to have landed.
func (r *Remote) goReached(ctx context.Context, commit, at string) (bool, error) {
	s := r.sign
	saved, err := s.store.GoRefs(ctx)
	if err != nil {
		return false, unseen(ctx, err, unsaved)
	}
	byHash := map[string]known{}
	for name, oid := range saved {
		if name == "replaced-by" {
			continue
		}
		k, err := s.mine(ctx, oid)
		if err != nil {
			return false, unseen(ctx, err, unsaved)
		}
		byHash[k.hash] = k
		if name == "go" || oid == at {
			if in, err := r.tells(ctx, k.rec, commit); err != nil {
				return false, unseen(ctx, err, here)
			} else if in {
				return true, nil
			}
		}
	}
	if at == "" || slices.Contains(slices.Collect(maps.Values(saved)), at) {
		return false, nil
	}
	// Somebody else's, which says what it follows.
	_, rec, sig, err := r.fetchGoAhead(ctx)
	if err != nil {
		return false, unseen(ctx, err, "the git server's go-ahead isn't this Reef's last one, and it couldn't be fetched")
	}
	x, err := s.keys.Open(rec, sig)
	if err != nil {
		return false, unseen(ctx, err, "the git server's go-ahead isn't one of a builder known here: "+err.Error())
	}
	if slices.ContainsFunc(x.Instances, func(i goahead.Instance) bool { return i.Commit == commit }) {
		return true, nil
	}
	if before, ok := byHash[x.Prev]; ok {
		in, err := r.tells(ctx, before.rec, commit)
		if err != nil {
			err = unseen(ctx, err, here)
		}
		return in, err
	}
	const other = "the git server's go-ahead isn't this Reef's, and doesn't say whether one of its own was there before"
	return false, unseen(ctx, errors.New(other), other)
}

// tells reports whether rec has an instance run commit, or a version after it.
func (r *Remote) tells(ctx context.Context, rec goahead.Record, commit string) (bool, error) {
	for _, i := range rec.Instances {
		if in, err := r.holds(ctx, i.Commit, commit); in || err != nil {
			return in, err
		}
	}
	return false, nil
}

// holds reports whether commit is top or below it. Both are here.
func (r *Remote) holds(ctx context.Context, top, commit string, at ...string) (bool, error) {
	run := r.run
	if len(at) > 0 { // what a server gave
		run = func(ctx context.Context, a ...string) (string, error) {
			return r.runLimited(ctx, r.fetch, fetchBlocks, a...)
		}
	}
	_, err := run(ctx, append(at, "merge-base", "--is-ancestor", commit, top)...)
	if err == nil {
		return true, nil
	}
	if ge := err.(*gitErr); ge.code == 1 {
		return false, nil
	}
	return false, err
}

// readyOr is ready, with a server that takes no go-ahead being no error for one instance.
func (r *Remote) readyOr(ctx context.Context, head string) error {
	err := r.ready(ctx, head)
	var no *notTakenError
	if !errors.As(err, &no) {
		return err
	}
	if in, ierr := r.sign.store.InstancesAt(ctx, head); ierr != nil {
		return ierr
	} else if r.sign.several(ctx, in) {
		return severalNeedIt(no)
	}
	return nil // the push says it
}

// CanSign implements builder.Remote.
func (r *Remote) CanSign(ctx context.Context, commit string, ask bool) error {
	s := r.sign
	if s == nil {
		if !ask {
			return nil // its push can wait, a revert's way onto the plant can't
		}
		_, err := r.mayUnsigned(ctx, commit)
		return err
	}
	if !oidRe.MatchString(commit) {
		return errors.New("remote: bad commit")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	instances, err := s.store.InstancesAt(ctx, commit)
	if err != nil {
		return err
	}
	several := s.several(ctx, instances)
	if s.notTaken != "" {
		if several {
			return severalNeedIt(&notTakenError{s.notTaken})
		}
		return nil // nothing is signed there
	}
	if _, err := s.store.FilesSum(ctx, commit); err != nil {
		return unsignable(err)
	}
	if !several || !ask {
		return nil
	}
	saved, err := s.store.GoRefs(ctx)
	if err != nil {
		return err
	}
	if saved["go"] == "" {
		return r.firstByHand()
	}
	return r.atomic(ctx, saved["go"])
}

// atomic asks the server for atomic push with the go-ahead that it has. Nothing moves.
func (r *Remote) atomic(ctx context.Context, oid string) error {
	_, err := r.runPush(ctx, "--dry-run", "--atomic", "--force-with-lease="+goRef+":"+oid, r.cfg.URL, oid+":"+goRef)
	if err == nil {
		return nil
	}
	ge := err.(*gitErr)
	if strings.Contains(ge.text, "does not support --atomic push") {
		return severalNeedIt(&notTakenError{"it has no atomic push"})
	}
	return refusal(ge)
}

// StartSigning looks at the server when Reef starts, main being at head. warn is for a
// person. An error means that Reef must not start: a system of several instances whose
// server has never taken a go-ahead and doesn't take this one, or where the server shows that what is here is from a
// copy (AheadError).
func (r *Remote) StartSigning(ctx context.Context, head string) (warn string, err error) {
	s := r.sign
	saved, err := s.store.GoRefs(ctx)
	if err != nil {
		return "", err
	}
	instances, err := s.store.InstancesAt(ctx, head)
	if err != nil {
		return "", err
	}
	err = r.ready(ctx, head)
	if err == nil && s.several(ctx, instances) {
		if saved, serr := s.store.GoRefs(ctx); serr == nil && saved["go"] != "" {
			err = r.atomic(ctx, saved["go"])
		}
	}
	if err == nil {
		return "", nil
	}
	var no *notTakenError
	if errors.As(err, &no) {
		if !s.several(ctx, instances) {
			return no.Error() + ". Changes go there without one, and no other instance could follow this one", nil
		}
		if err = severalNeedIt(no); saved["go"] == "" {
			return "", err
		}
	}
	if x := (*AheadError)(nil); errors.As(err, &x) && x.Several {
		return "", err
	}
	var ref *builder.RefusedError
	if errors.As(err, &ref) {
		return noChange + ref.Why, nil
	}
	return "the git server's go-ahead can't be looked at now, so that comes with the next change: " + err.Error(), nil
}

// scratchRepo makes an empty repo for what a stranger may have put on the server. The caller
// removes it.
//
// Nothing comes into it from git's folder of templates, which can have a config. With a pin every question to the server is asked
// from such a repo, so this is also where the try of git comes first (pinTry).
func (r *Remote) scratchRepo(ctx context.Context) (dir string, err error) {
	if err := r.pins.passed(ctx, r.keepsPins); err != nil {
		return "", err
	}
	format := "sha1"
	if out, err := r.run(ctx, "rev-parse", "--show-object-format"); err != nil {
		return "", err
	} else if strings.TrimSpace(out) == "sha256" {
		format = "sha256"
	}
	if dir, err = os.MkdirTemp(r.cfg.Scratch, "look-"); err != nil {
		return "", err
	}
	if _, err := r.run(ctx, "--git-dir="+dir, "init", "--quiet", "--bare", "--template=", "--object-format="+format); err != nil {
		os.RemoveAll(dir)
		return "", err
	}
	return dir, nil
}

// fetchGoAhead reads the server's go-ahead, and nothing below it, through a repo of its
// own: what a stranger put there never enters the system repo. commit is what the server gave,
// also when it is no go-ahead.
func (r *Remote) fetchGoAhead(ctx context.Context) (commit string, record, signature []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, lookTime)
	defer cancel()
	dir, err := r.scratchRepo(ctx)
	if err != nil {
		return "", nil, nil, err
	}
	defer os.RemoveAll(dir)
	at := "--git-dir=" + dir
	// The shell's limit on a file's size holds for all that git starts, and the pack is one file.
	if _, err := r.runLimited(ctx, r.look, lookBlocks, at, "-c", "fetch.unpackLimit=1", "-c", "transfer.fsckObjects=true",
		"fetch", "--quiet", "--depth=1", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", serverSide, r.cfg.URL, "+"+goRef+":refs/look"); err != nil {
		return "", nil, nil, refusal(err.(*gitErr))
	}
	if commit, err = r.runLimited(ctx, r.look, lookBlocks, at, "rev-parse", "--verify", "refs/look"); err != nil {
		return "", nil, nil, err
	}
	commit = strings.TrimSpace(commit)
	out, err := r.runLimited(ctx, r.look, lookBlocks, at, "ls-tree", "-l", "-z", "--full-tree", "refs/look")
	if err != nil {
		return commit, nil, nil, unlessJunk(ctx, err)
	}
	// Two files and no more. Any other tree gives nothing, which no key has signed.
	var got = map[string][]byte{}
	ents := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(ents) != 2 {
		return commit, nil, nil, nil
	}
	for _, e := range ents {
		meta, name, _ := strings.Cut(e, "\t")
		f := strings.Fields(meta) // mode, type, id, size
		most := map[string]int{goahead.RecordFile: goahead.MaxRecord, goahead.SignatureFile: goahead.MaxSignature}[name]
		if len(f) != 4 || f[0] != "100644" || !oidRe.MatchString(f[2]) {
			return commit, nil, nil, nil
		}
		if n, err := strconv.Atoi(f[3]); err != nil || n > most {
			return commit, nil, nil, nil
		}
		data, err := r.runLimited(ctx, r.look, lookBlocks, at, "cat-file", "blob", f[2])
		if err != nil {
			return commit, nil, nil, unlessJunk(ctx, err)
		}
		got[name] = []byte(data)
	}
	return commit, got[goahead.RecordFile], got[goahead.SignatureFile], nil
}

// unlessJunk is nil when git itself said no to reading what was fetched, or had more to say of it than is taken: it is no
// go-ahead at all, and trying again changes nothing. A git that was ended says nothing.
func unlessJunk(ctx context.Context, err error) error {
	var ge *gitErr
	if ctx.Err() == nil && errors.As(err, &ge) && (ge.code > 0 || ge.over) {
		return nil
	}
	return err
}

// runLimited is run under limits on the memory of git, in KB, and on the size of any file that it writes, in blocks
// of 512 bytes (gitws.Limits). Git takes one thread to unpack: it would start more on a machine with more cores, and
// the room for the stack of each counts.
func (r *Remote) runLimited(ctx context.Context, memory, blocks int, a ...string) (string, error) {
	sh, before, err := gitws.Limits(r.git, memory, blocks)
	if err != nil {
		return "", &gitErr{text: err.Error(), code: -1}
	}
	if r.scheme != "file" {
		a = slices.DeleteFunc(slices.Clone(a), func(s string) bool { return s == serverSide || s == pushedSide })
	}
	limited := *r
	limited.git, limited.before, limited.memory = sh, before, memory
	return limited.run(ctx, append([]string{"-c", "pack.threads=1", "-c", "pack.windowMemory=64m", "-c", "pack.deltaCacheSize=32m"}, a...)...)
}

// runPush is git push, whose git first reads all the refs that the server names: under the limit on memory of a fetch,
// which leaves room to pack a version. Git reads the system repo and never writes to it: what it writes goes to a folder
// that is removed after the push, no file of it is larger than one of a look, and all have pushMost at most. A server on this machine's disk would
// be held to that size too, so there it isn't set.
func (r *Remote) runPush(ctx context.Context, a ...string) (string, error) {
	dir, err := os.MkdirTemp(r.cfg.Scratch, "push-")
	if err != nil {
		return "", &gitErr{text: err.Error(), code: -1, none: true}
	}
	defer os.RemoveAll(dir)
	if err := os.Mkdir(filepath.Join(dir, "pack"), 0o700); err != nil { // git takes it for granted
		return "", &gitErr{text: err.Error(), code: -1, none: true}
	}
	apart, blocks := *r, lookBlocks
	apart.objects = dir
	if r.scheme == "file" {
		blocks = 0
	}
	pushing, end := context.WithCancel(ctx)
	defer end()
	tooMuch := make(chan bool, 1)
	go func() { tooMuch <- fills(pushing, end, dir, r.pushLook) }()
	out, err := apart.runLimited(pushing, r.fetch, blocks, append([]string{"push", "--porcelain", "--no-verify", pushedSide}, a...)...)
	end()
	if <-tooMuch && err != nil {
		// The server may have taken the push by then. Nothing that it said is passed on, as no answer may be read in it.
		return "", &gitErr{text: fmt.Sprintf("Reef ended this push: git may write %d MB in all for what a git server sends, and this server sent more", pushMost>>20), code: -1, own: true}
	}
	return out, err
}

// fills looks at what the files in dir have in all until ctx ends. Above pushMost it calls end, and says so.
func fills(ctx context.Context, end func(), dir string, each time.Duration) bool {
	t := time.NewTicker(each)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			if size(dir, pushMost) > pushMost {
				end()
				return true
			}
		}
	}
}

// size is the room that the files and folders below dir take, each at least a block of the disk. It stops counting
// above most. What is gone meanwhile counts for nothing.
func size(dir string, most int64) (sum int64) {
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error { //nolint:errcheck // the walk gives none
		if err != nil {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			sum += max(fi.Size(), 4<<10)
		}
		if sum > most {
			return filepath.SkipAll
		}
		return nil
	})
	return sum
}

// LimitsHold reports whether this machine holds git to a limit on its memory (gitws.LimitsHold).
func (r *Remote) LimitsHold(ctx context.Context) bool { return gitws.LimitsHold(ctx, r.git) }

// KeyPlace refuses a key's file that is in one of the dirs, or in a folder that leads
// there through a link.
func KeyPlace(file string, dirs []string) error {
	dir, err := filepath.EvalSymlinks(filepath.Dir(file))
	if err != nil {
		return err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	for _, d := range dirs {
		if d, err = filepath.Abs(d); err != nil { // Rel knows nothing of the current folder
			return err
		}
		for _, d := range slices.Compact([]string{d, realPath(d)}) {
			if rel, err := filepath.Rel(d, filepath.Join(dir, filepath.Base(file))); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
				return fmt.Errorf("the key file %s is in %s, which code that agents wrote can come near: keep it elsewhere", file, d)
			}
		}
	}
	return nil
}

func realPath(p string) string {
	if q, err := filepath.EvalSymlinks(p); err == nil {
		return q
	}
	return p
}

// ErrNoGoAhead: the git server took none yet.
var ErrNoGoAhead = errors.New("remote: no go-ahead yet")

// Landed gives the go-ahead that the git server took last, as it is saved here. It asks no
// server, and waits for no push. ErrNoGoAhead when there is none, and an error when this Reef signs nothing.
func (r *Remote) Landed(ctx context.Context) (goahead.Record, error) {
	s := r.sign
	if s == nil {
		return goahead.Record{}, errors.New("remote: nothing is signed here")
	}
	refs, err := s.store.GoRefs(ctx)
	if err != nil {
		return goahead.Record{}, err
	}
	if refs["go"] == "" {
		return goahead.Record{}, ErrNoGoAhead
	}
	k, err := s.mine(ctx, refs["go"])
	return k.rec, err
}

// LandedFor is Landed for a change that goes from one instance to the next, the zero value for none.
func (r *Remote) LandedFor(ctx context.Context) (rollout.Landed, error) {
	s := r.sign
	if s == nil {
		return rollout.Landed{}, errors.New("remote: nothing is signed here")
	}
	refs, err := s.store.GoRefs(ctx)
	if err != nil || refs["go"] == "" {
		return rollout.Landed{}, err
	}
	k, err := s.mine(ctx, refs["go"])
	if err != nil {
		return rollout.Landed{}, err
	}
	return k.landed(), nil
}
