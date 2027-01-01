package follow

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"
	"unicode"
)

// Becoming the builder while serve runs: a person's command leaves askFile in the state folder, serve takes it by a
// rename, and leaves answerFile. So of a command that gives up and a serve that takes it up only one wins. Unlike
// "let go", a file that was left is never taken up by a later start: nobody waits for what it does by then.

const (
	askFile    = "promote.json"
	takenFile  = "promote-taken.json"
	answerFile = "promote-answer.json"
	buildsFile = "builder.json"

	// AskFor is how long a person's word to make this instance the builder holds.
	AskFor = 10 * time.Minute
)

// Builds is what an instance that became the builder builds with. Files are named, and nothing in them is copied.
type Builds struct {
	By         string    `json:"by"`
	At         time.Time `json:"at"`
	SigningKey string    `json:"signing_key"`
	Remote     string    `json:"remote"`
	TokenFile  string    `json:"token_file"`
	// NoCI, or what the CI is asked for: as serve's flags --remote-no-ci and --remote-ci-*.
	NoCI   bool     `json:"no_ci,omitempty"`
	CIAPI  string   `json:"ci_api,omitempty"`
	CIRepo string   `json:"ci_repo,omitempty"`
	Checks []string `json:"ci_checks,omitempty"`
}

func (b Builds) whole() error {
	switch {
	case checkBy(b.By) != nil:
		return checkBy(b.By)
	case b.At.IsZero() || b.SigningKey == "" || b.Remote == "" || b.TokenFile == "":
		return errors.New("it isn't whole")
	case b.NoCI == (len(b.Checks) > 0) || b.NoCI && (b.CIAPI != "" || b.CIRepo != ""):
		return errors.New("it must say which checks of the CI have to pass, or that there is no CI")
	}
	return nil
}

func checkBy(by string) error {
	if by == "" || by != strings.TrimSpace(by) || len(by) > maxBy || strings.ContainsFunc(by, unicode.IsControl) {
		return errors.New("say who you are, in one short line: the name is saved")
	}
	return nil
}

// buildsSaved is buildsFile.
type buildsSaved struct {
	V      int    `json:"v"`
	Joined string `json:"joined"`
	Builds
}

// SaveBuilds keeps what this instance builds with. It makes nobody the builder: that is who signed the newest go-ahead.
func (d *Dir) SaveBuilds(b Builds) error {
	if err := b.whole(); err != nil {
		return err
	}
	id, err := d.identity()
	if err != nil {
		return err
	}
	out, err := json.MarshalIndent(buildsSaved{format, id.hash, b}, "", "  ")
	if err != nil {
		return err
	}
	return d.replace(buildsFile, out)
}

// Builds is what SaveBuilds kept. An error is for a person: it says what is wrong with the file.
func (d *Dir) Builds() (Builds, error) {
	var s buildsSaved
	id, err := d.identity()
	if err == nil {
		err = d.read(buildsFile, &s)
	}
	if err == nil && (s.V != format || s.Joined != id.hash) {
		err = errors.New("it isn't of this instance, or of another format")
	}
	if err == nil {
		err = s.whole()
	}
	if err != nil {
		return Builds{}, fmt.Errorf("%s: %w", d.file(buildsFile), err)
	}
	return s.Builds, nil
}

func (d *Dir) read(name string, into any) error {
	b, err := readSmall(d.file(name), maxState)
	if err != nil {
		return err
	}
	if strictJSON(b, into) != nil {
		return errors.New("it is damaged")
	}
	return nil
}

// Ask is a person's word that this instance becomes the builder.
type Ask struct {
	ID     string `json:"id"`
	Seen   string `json:"seen"` // the hash of the go-ahead that the person read, "" to look only: nothing is signed then
	Builds Builds `json:"builds"`
}

type askSaved struct {
	V      int    `json:"v"`
	Joined string `json:"joined"`
	Ask
}

// Answer is what came of an Ask.
type Answer struct {
	ID   string `json:"id"`
	Done bool   `json:"done"`
	Text string `json:"text"`
	Look *Look  `json:"look,omitempty"` // for an Ask that only looks, when all that the builder needs is there
}

// Look is what a person reads before they make an instance the builder.
type Look struct {
	Record json.RawMessage `json:"record"`
	Hash   string          `json:"hash"`
	Main   string          `json:"main"`   // as in Found
	Server string          `json:"server"` // the git server's main, "" for none
}

// Ask leaves a for the serve that runs, and gives its id. Another one that waits is not overwritten.
func (d *Dir) Ask(a Ask) (id string, err error) {
	if err := a.Builds.whole(); err != nil {
		return "", err
	}
	who, err := d.identity()
	if err != nil {
		return "", err
	}
	var r [8]byte
	rand.Read(r[:])
	a.ID = hex.EncodeToString(r[:])
	b, err := json.MarshalIndent(askSaved{format, who.hash, a}, "", "  ")
	if err != nil {
		return "", err
	}
	tmp := d.file(askFile + "." + a.ID)
	if err := writeNew(tmp, b); err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	if _, err := os.Lstat(d.file(takenFile)); err == nil {
		return "", errAsked
	}
	if err := os.Link(tmp, d.file(askFile)); errors.Is(err, fs.ErrExist) { // a rename would take another's place
		return "", errAsked
	} else if err != nil {
		return "", err
	}
	return a.ID, syncDir(d.path)
}

var errAsked = errors.New("somebody has asked for it already, on this machine, and that isn't answered yet")

// ErrNotTaken: serve has no such Ask. It was started again meanwhile, or the Ask was too old.
var ErrNotTaken = errors.New("reef serve didn't take it up, and won't any more")

// Answered gives the answer to the Ask id, nil while there is none yet, and removes it.
func (d *Dir) Answered(id string) (*Answer, error) {
	// Looked at in the order in which they come: what is gone from one place by then is in the next.
	for _, n := range []string{askFile, takenFile} {
		var s askSaved
		if err := d.read(n, &s); err == nil && s.ID == id {
			return nil, nil
		}
	}
	var a Answer
	if err := d.read(answerFile, &a); errors.Is(err, fs.ErrNotExist) || err == nil && a.ID != id {
		return nil, ErrNotTaken
	} else if err != nil {
		return nil, err
	}
	return &a, os.Remove(d.file(answerFile))
}

// TakeBack removes the Ask id, unless serve has taken it up.
func (d *Dir) TakeBack(id string) (gone bool) {
	var s askSaved
	if d.read(askFile, &s) != nil || s.ID != id {
		return false
	}
	return os.Remove(d.file(askFile)) == nil
}

// DropAsks removes what an earlier serve was asked and what it answered. Before this one looks for any.
func (d *Dir) DropAsks() error {
	var errs []error
	for _, n := range []string{askFile, takenFile, answerFile} {
		if err := os.Remove(d.file(n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	d.each(askFile+".", func(name string) { os.Remove(d.file(name)) })
	return errors.Join(errs...)
}

// TakeAsk takes the Ask that waits, if there is one. One that isn't right, or is too old, is gone after it and only
// logged. The caller gives its Answer.
func (d *Dir) TakeAsk(now time.Time, logf func(string, ...any)) (Ask, bool) {
	err := os.Rename(d.file(askFile), d.file(takenFile))
	if errors.Is(err, fs.ErrNotExist) {
		return Ask{}, false
	}
	var s askSaved
	var id identity
	if err == nil {
		id, err = d.identity()
	}
	if err == nil {
		err = d.read(takenFile, &s)
	}
	if err == nil && (s.V != format || s.Joined != id.hash || s.ID == "") {
		err = errors.New("it isn't of this instance, or of another format")
	}
	if err == nil {
		err = s.Builds.whole()
	}
	if age := now.Sub(s.Builds.At); err == nil && (age > AskFor || age < -AskFor) {
		err = fmt.Errorf("it is from %s, and holds for %s", s.Builds.At.Format(time.RFC3339), AskFor)
	}
	if err != nil {
		logf("reef serve: %s is not heeded: %v", d.file(askFile), err)
		if err := os.Remove(d.file(takenFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			logf("reef serve: %v", err)
		}
		return Ask{}, false
	}
	return s.Ask, true
}

// Answer ends an Ask that TakeAsk gave.
func (d *Dir) Answer(a Answer) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	if err := d.replace(answerFile, b); err != nil {
		return err
	}
	return os.Remove(d.file(takenFile))
}
