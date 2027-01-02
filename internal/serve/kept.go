package serve

// The files of runs that ended with their saved values not copied. Such a file is the only
// place where those values are, so it stays in its export. A mark beside the copies names it.
//
// A failing period begins with a run that ends so. It goes on with the next such run only
// if that one started right after it: a run's record says, from its start, which run it
// came after. A run that ends well in between, a Reef that dies between a start's record and
// its controller, a record that can't be read, a mark that can't be written: each begins a
// new period. A start that fails takes its record back (dropRecord) and begins none. Of a
// period Reef never removes the first file, whose values a person last worked with; a
// later one of it takes the place of the newest. A new period removes nothing, so where
// Reef doesn't know, more files stay, not fewer.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/joyautomation/reef/internal/contract"
)

type keptRun struct {
	Export string    `json:"export"` // a directory name under exports/
	At     time.Time `json:"at"`
	// Started: a run started right after this one, and Copy and Unread say what it loaded.
	Started bool       `json:"started,omitempty"`
	Copy    *time.Time `json:"copy,omitempty"`
	Unread  bool       `json:"unread,omitempty"`
}

// loaded is what a start loaded: the copy written at copy, none, or one that couldn't be
// looked at.
type loaded struct {
	copy   *time.Time
	unread bool
}

type keptMark struct {
	Closed []keptRun `json:"closed,omitempty"`
	First  *keptRun  `json:"first,omitempty"` // of the period that is the latest
	Newest *keptRun  `json:"newest,omitempty"`
}

// latest is the run that was kept last, nil before any.
func (m keptMark) latest() *keptRun {
	if m.Newest != nil {
		return m.Newest
	}
	return m.First
}

// runs are all that the mark names, the oldest first.
func (m keptMark) runs() (out []keptRun) {
	out = append(out, m.Closed...)
	for _, k := range []*keptRun{m.First, m.Newest} {
		if k != nil {
			out = append(out, *k)
		}
	}
	return out
}

func (m keptMark) names(export string) bool {
	return slices.ContainsFunc(m.runs(), func(k keptRun) bool { return k.Export == export })
}

func (h *NautHost) markPath(unit string) string {
	return filepath.Join(h.StateDir, "retain", unit+".kept")
}

func (h *NautHost) readMark(unit string) (m keptMark, err error) {
	b, err := readRegular(h.markPath(unit))
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	if err != nil {
		return keptMark{}, err // a mark that is half read names nothing
	}
	return m, nil
}

func (h *NautHost) writeMark(unit string, m keptMark) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return writeSynced(h.markPath(unit), b)
}

// setMarkAside keeps a mark that can't be read, under a name that no earlier one has, so
// that the names in it aren't lost when the next mark is written.
func (h *NautHost) setMarkAside(unit string, why error) {
	to := fmt.Sprintf("%s.bad-%d", h.markPath(unit), time.Now().UnixNano())
	if err := os.Rename(h.markPath(unit), to); err != nil {
		to = "where it was (" + h.plain(err).Error() + ")"
	}
	log.Printf("reef: WARNING: %s: the list of its kept files can't be read (%v). None of them is removed; the list is now %s", unit, h.plain(why), to)
}

// exportName says that name is a directory in exports/ and no way out of it.
func exportName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name
}

// keptPath is where the run k saved, from the state directory.
func keptPath(unit string, k keptRun) string {
	return filepath.Join("exports", k.Export, "units", unit, retainFile)
}

// removed says that the file of the run k is not there: a person removed it. A file that
// can't be looked at counts as there.
func (h *NautHost) removed(unit string, k keptRun) bool {
	if !exportName(k.Export) {
		return true
	}
	_, err := os.Lstat(filepath.Join(h.StateDir, keptPath(unit, k)))
	return errors.Is(err, os.ErrNotExist)
}

// markKept notes that export is kept, and removes the export that it takes the place of.
// The caller holds the unit's savedLock. Nothing is removed unless the mark is written.
func (h *NautHost) markKept(unit, export string) {
	m, err := h.readMark(unit)
	if err != nil && !os.IsNotExist(err) {
		h.setMarkAside(unit, err)
	}
	k := keptRun{Export: filepath.Base(export), At: time.Now().UTC()}
	if m.names(k.Export) {
		return // noted before reef ended, and found again
	}
	after := ""
	if r, err := readRecord(h.recordPath(unit)); err == nil && r.Export == k.Export {
		after = r.After
	}
	var replaced *keptRun
	if l := m.latest(); l == nil || l.Export != after {
		for _, o := range []*keptRun{m.First, m.Newest} {
			if o != nil && !h.removed(unit, *o) {
				m.Closed = append(m.Closed, *o)
			}
		}
		m.First, m.Newest = &k, nil
	} else {
		// A person removed the first one's file: the newest is then the earliest there is,
		// and stays.
		if m.First == nil || h.removed(unit, *m.First) {
			m.First, m.Newest = m.Newest, nil
		}
		if m.First == nil || h.removed(unit, *m.First) {
			m.First = &k
		} else {
			replaced, m.Newest = m.Newest, &k
		}
	}
	if err := h.writeMark(unit, m); err != nil {
		log.Printf("reef: WARNING: %s: that its values are kept in %s could not be noted: %v", unit, export, h.plain(err))
		return
	}
	if replaced == nil || !exportName(replaced.Export) || m.names(replaced.Export) {
		return
	}
	if err := os.RemoveAll(filepath.Join(h.StateDir, "exports", replaced.Export)); err != nil {
		log.Printf("reef: %s: removing an older kept export: %v", unit, h.plain(err))
	}
}

// takesPlace says that markKept would remove an older kept run for the one in export, which has just ended.
func (h *NautHost) takesPlace(unit, export string) bool {
	m, err := h.readMark(unit)
	if err != nil || m.names(filepath.Base(export)) || m.First == nil || m.Newest == nil || h.removed(unit, *m.First) {
		return false
	}
	r, err := readRecord(h.recordPath(unit))
	return err == nil && r.Export == filepath.Base(export) && r.After == m.Newest.Export
}

// wasKept says that the mark names export.
func (h *NautHost) wasKept(unit, export string) bool {
	m, err := h.readMark(unit)
	return err == nil && m.names(filepath.Base(export))
}

// noteStart notes what the run in export loaded, on the run before it if that one was
// kept. Only the page says it: nothing is removed or kept by it.
func (h *NautHost) noteStart(unit, export string, on loaded) {
	l := h.savedLock(unit)
	l.Lock()
	defer l.Unlock()
	m, err := h.readMark(unit)
	if err != nil {
		return
	}
	r, err := readRecord(h.recordPath(unit))
	k := m.latest()
	if err != nil || r.Export != filepath.Base(export) || k == nil || k.Export != r.After {
		return
	}
	k.Started, k.Copy, k.Unread = true, on.copy, on.unread
	if err := h.writeMark(unit, m); err != nil {
		log.Printf("reef: WARNING: %s: %v", unit, h.plain(err))
	}
}

// replaceable is the kept run whose file the next end of a kept run may remove, "" for
// none: it is the latest, and the run that goes on, or the next one, comes after it.
func (h *NautHost) replaceable(unit string, m keptMark) string {
	if m.First == nil || m.Newest == nil || h.removed(unit, *m.First) {
		return ""
	}
	h.mu.Lock()
	runs := h.roots[unit] != ""
	h.mu.Unlock()
	var after string
	if runs {
		r, _ := readRecord(h.recordPath(unit))
		after = r.After
	} else {
		after = h.nextAfter(unit)
	}
	if after != m.Newest.Export {
		return ""
	}
	return after
}

// Kept are the files of the unit's ended runs that hold values which were not copied, the
// oldest first.
func (h *NautHost) Kept(unit string) (out []contract.KeptValues) {
	m, err := h.readMark(unit)
	if err != nil {
		return nil
	}
	may := h.replaceable(unit, m)
	for _, k := range m.runs() {
		if !exportName(k.Export) {
			continue
		}
		f := keptPath(unit, k)
		fi, err := os.Lstat(filepath.Join(h.StateDir, f))
		if err != nil {
			continue
		}
		out = append(out, contract.KeptValues{File: filepath.ToSlash(f), Size: fi.Size(), At: k.At, Started: k.Started, Copy: k.Copy,
			Unread: k.Unread, Replaceable: k.Export == may})
	}
	return out
}
