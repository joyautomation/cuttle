package follow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/joyautomation/cuttle/internal/api"
)

// "Let go" from the machine itself, for when nobody can reach this instance's page: a person's command leaves a file in the
// state folder, and serve takes it as it takes a click. Whoever can write there could write backFile too.

const letGoFile = "let-go.json"

// word is who let go and when. left is the version that the hold had left, "" when the hold couldn't be read.
type word struct {
	By   string    `json:"by"`
	At   time.Time `json:"at"`
	Left string    `json:"left,omitempty"`
}

// asked is what letGoFile has.
type asked struct {
	V      int    `json:"v"`
	Joined string `json:"joined"`
	word
}

// Holds is what a person is shown before they let go.
type Holds struct {
	Instance string
	Unread   string // why nobody can say whether units are held, "" when it can be read
	By       string
	At       time.Time
	Left     string
	Units    map[string]string // and what each stays on
}

// ErrNoHold: there is nothing to let go of.
var ErrNoHold = errors.New("nobody holds the units of this instance, so there is nothing to let go of")

// Holds reads the hold that is saved here. serve may run meanwhile.
func (d *Dir) Holds() (Holds, error) {
	id, err := d.identity()
	if err != nil {
		return Holds{}, fmt.Errorf("%s isn't the state folder of an instance that joined: %w", d.path, err)
	}
	h := Holds{Instance: id.instance, Units: map[string]string{}}
	w, err := d.way(id.hash)
	if err != nil {
		h.Unread = err.Error()
		return h, nil
	}
	if w.Held == nil {
		return h, ErrNoHold
	}
	h.By, h.At, h.Left = w.Held.By, w.Held.At, w.Held.Left.Commit
	for u, s := range w.Held.Units {
		h.Units[u] = s.Commit
	}
	return h, nil
}

// maxBy is the longest name of a person here, in bytes.
const maxBy = 200

// AskLetGo has serve let go of what the person was shown, now or at its next start.
func (d *Dir) AskLetGo(h Holds, by string, at time.Time) error {
	by = strings.TrimSpace(by)
	if by == "" || len(by) > maxBy || strings.ContainsFunc(by, unicode.IsControl) {
		return errors.New("say who you are, in one short line: the name is saved")
	}
	id, err := d.identity()
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(asked{V: format, Joined: id.hash, word: word{by, at.UTC().Truncate(time.Second), h.Left}}, "", "  ")
	if err != nil {
		return err
	}
	return d.replace(letGoFile, b)
}

// AsksLetGo reports whether serve hasn't taken such a file yet.
func (d *Dir) AsksLetGo() bool {
	_, err := os.Lstat(d.file(letGoFile))
	return err == nil
}

// heedLetGo takes letGoFile up, if there is one. It is gone afterwards, whatever came of it, but for an error of the disk:
// then it is tried again.
func (f *Follower) heedLetGo(ctx context.Context) {
	b, err := readSmall(f.Dir.file(letGoFile), maxState)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	var a asked
	if err == nil {
		if err = strictJSON(b, &a); err == nil && (a.V != format || a.Joined != f.id.hash || a.By == "") {
			err = errors.New("it isn't of this instance, or of another format")
		}
		if err == nil {
			err = f.letGo(ctx, a.By, a.Left)
			if no := (*api.Error)(nil); err != nil && !errors.As(err, &no) {
				f.trouble(fmt.Errorf("letting go, as %s asked on this machine: %w", a.By, err))
				return
			}
		}
	}
	if err != nil {
		f.Logf("cuttle serve: %s is not heeded: %v", f.Dir.file(letGoFile), err)
	}
	if err := os.Remove(f.Dir.file(letGoFile)); err != nil {
		f.Logf("cuttle serve: %v", err)
	}
}
