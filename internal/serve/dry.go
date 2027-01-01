package serve

// Which saved values a change would lose, before anybody approves it. The twin's package loads
// the change once, in its sandbox, with a copy of what the unit has saved (twin/dry.go). Here is
// what goes before that and after it: the same comparison as after an apply (lost.go).
//
// The unit isn't asked, stopped or slowed: all that is read is retain/<unit>.json, which Cuttle
// copies from it every few seconds. Nothing depends on the answer.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
	"github.com/joyautomation/cuttle/internal/yamlfile"
)

// DryAnswer is what is known of one unit's saved values under a change.
type DryAnswer struct {
	Quiet  bool   // the unit has nothing saved that the change could lose: nothing to say
	Fresh  bool   // as contract.SavedCheck.Fresh
	Why    string // why it couldn't be checked, one of contract.Saved*; "" when it was
	Lines  []contract.UndoneLine
	Values []LostValue
	// Stays are the saved values that the unit goes on with although the change gives them a new
	// initial value (AddStays).
	Stays      []contract.UndoneLine
	StayValues []LostValue
	Folder     string // the folderKey of the change's version of the unit, with StayValues

	loaded *staying // nil when nothing was loaded
}

func dryFailed(why string) *DryAnswer { return &DryAnswer{Why: why} }

// RunOf names unit's present run, another one after each start, the commit that it runs and when
// it was started: "" when it doesn't run.
func (h *NautHost) RunOf(unit string) (run, commit string, began time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.roots[unit], h.units[unit], h.began[unit]
}

// SavedState names what unit has saved, as far as a check of a change goes by it: another run, or
// saved values that were set aside in the same one, and it is another. "" when the unit doesn't run.
func (h *NautHost) SavedState(unit string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.roots[unit] == "" {
		return ""
	}
	return h.roots[unit] + "#" + strconv.Itoa(h.asides[unit])
}

// ShowsValues is "" when unit shows its live values without a sign-in of its own, else
// LostSignIn or LostNoWord.
func (h *NautHost) ShowsValues(ctx context.Context, unit string) string {
	switch _, state := h.retainError(ctx, unit); state {
	case stateOpen:
		return ""
	case stateSignIn:
		return LostSignIn
	}
	return LostNoWord
}

// savedNow is what unit has saved. An answer that isn't nil holds for every change.
func (h *NautHost) savedNow(unit, root string) (b []byte, s savedState, a *DryAnswer) {
	// The copy is older than what the unit has, and no change would be applied to it.
	if n := h.NotCopied(unit); root != "" && n != nil && n.Why == contract.NotCopiedTooBig {
		return nil, s, dryFailed(contract.SavedOverCap)
	}
	b, err := readSavedFile(h.retainPath(unit))
	if errors.Is(err, os.ErrNotExist) {
		return nil, s, &DryAnswer{Quiet: true}
	}
	if err != nil || parseSaved(b, &s) != nil {
		return nil, s, dryFailed(contract.SavedUnread)
	}
	if len(flat(s)) == 0 {
		return nil, s, &DryAnswer{Quiet: true}
	}
	if root == "" { // its next start loads that file, on whatever version it is then
		return nil, s, dryFailed(contract.SavedDown)
	}
	return b, s, nil
}

// HasSaved says whether unit has something saved that a change could lose, and why no change
// could be checked with it, "" when one could.
func (h *NautHost) HasSaved(unit string) (why string, ok bool) {
	root, _, _ := h.RunOf(unit)
	if _, _, a := h.savedNow(unit, root); a != nil {
		return a.Why, !a.Quiet
	}
	return "", true
}

// DryBefore is what unit has saved, for a load of the change whose folder of the unit is dir. An
// answer that isn't nil needs no load.
func (h *NautHost) DryBefore(unit, dir string) ([]byte, *DryAnswer) {
	root, _, _ := h.RunOf(unit)
	b, before, known := h.savedNow(unit, root)
	if known != nil {
		if known.Quiet && root != "" && h.runSaves(unit) == savesNot && saves(dir) == savesSome {
			return nil, &DryAnswer{Fresh: true}
		}
		return nil, known
	}
	switch saves(dir) {
	case savesUnknown:
		return nil, dryFailed(contract.SavedTrouble)
	case savesNot:
		noStore := contract.LostNoStore
		switch h.runSaves(unit) {
		case savesNot:
			return nil, &DryAnswer{Quiet: true} // the values aren't in use now either
		case savesUnknown:
			noStore = contract.LostNoStoreUnsure
		}
		before.Subst.Entries = nil
		l, vs := allGone(before, noStore)
		return nil, &DryAnswer{Lines: l.Lines, Values: vs}
	}
	if !savesInRetainFile(dir) {
		return nil, dryFailed(contract.SavedNotLoaded)
	}
	return b, nil
}

// savesInRetainFile: the manifest names no saved file of its own. naut would load that one, which
// the change itself can bring along, and nothing would seem lost.
func savesInRetainFile(dir string) bool {
	b, err := readRegular(filepath.Join(dir, "nautilus.yaml"))
	var m struct {
		Retain struct {
			File string `yaml:"file"`
		} `yaml:"retain"`
	}
	return err == nil && yamlfile.Unmarshal(b, &m) == nil && (m.Retain.File == "" || m.Retain.File == retainFile)
}

// DryAfter holds what the unit had saved against naut's own first save after the load, and what
// naut said at it. Without naut's word that it started from that file nothing was checked. A
// sim-only naut leaves the substitutes out.
func DryAfter(saved, first, said []byte) *DryAnswer {
	var before, after savedState
	if parseSaved(saved, &before) != nil {
		return dryFailed(contract.SavedUnread)
	}
	if len(first) == 0 || parseSaved(first, &after) != nil {
		return dryFailed(contract.SavedNoSave)
	}
	s := scanLoad(bytes.NewReader(said))
	if !s.loaded || s.unread != "" {
		return dryFailed(contract.SavedNotLoaded)
	}
	if s.blind { // a line that says so can only be the change's own: nobody cut this
		return dryFailed(contract.SavedTrouble)
	}
	before.Subst.Entries = nil
	l, vs := lost(before, &after, s, "", false, time.Now())
	in := inits(after.ParamBases)
	if in == nil {
		in = inits{}
	}
	a := &DryAnswer{Values: vs, loaded: &staying{before: before, after: after, gone: vs, inits: in}}
	if l != nil {
		a.Lines = l.Lines
	}
	return a
}

// IsSaved says whether b is a whole saved file.
func IsSaved(b []byte) bool {
	var s savedState
	return len(b) > 0 && parseSaved(b, &s) == nil
}
