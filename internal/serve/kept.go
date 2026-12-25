package serve

// The files of runs that ended with their saved values not copied. Such a file is the only
// place where those values are, so it stays in its export. A mark beside the copies names it.
//
// A failing period begins with a run that ends so. It ends when a copy is written by a run
// that did not start after such an end: the one that did may well copy its small values and
// still be the same trouble. Of a period Cuttle never removes the first file, whose values a
// person last worked with; a later one of it takes the place of the newest. A new period
// removes nothing. Where the mark can't be read or written, more stays, not less.

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

type keptRun struct {
	Export string     `json:"export"` // a directory name under exports/
	At     time.Time  `json:"at"`
	Copy   *time.Time `json:"copy,omitempty"` // of the copy that the next start loads
	Unread bool       `json:"unread,omitempty"`
}

type keptMark struct {
	Open     bool      `json:"open"`      // the period goes on
	LastKept bool      `json:"last_kept"` // the run that ended last ended so
	Closed   []keptRun `json:"closed,omitempty"`
	First    *keptRun  `json:"first,omitempty"` // of the period that is the latest
	Newest   *keptRun  `json:"newest,omitempty"`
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
		log.Printf("cuttle: WARNING: %s: the mark of its kept files can't be read, so none of them is removed: %v", unit, h.plain(err))
	}
	k := keptRun{Export: filepath.Base(export), At: time.Now().UTC()}
	if m.names(k.Export) {
		return // noted before cuttle ended, and found again
	}
	switch fi, err := os.Lstat(h.retainPath(unit)); {
	case err == nil:
		t := fi.ModTime().UTC()
		k.Copy = &t
	default:
		k.Unread = !errors.Is(err, os.ErrNotExist)
	}
	var replaced *keptRun
	if !m.Open {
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
	m.Open, m.LastKept = true, true
	if err := h.writeMark(unit, m); err != nil {
		log.Printf("cuttle: WARNING: %s: that its values are kept in %s could not be noted: %v", unit, export, h.plain(err))
		return
	}
	if replaced == nil || !exportName(replaced.Export) || m.names(replaced.Export) {
		return
	}
	if err := os.RemoveAll(filepath.Join(h.StateDir, "exports", replaced.Export)); err != nil {
		log.Printf("cuttle: %s: removing an older kept export: %v", unit, h.plain(err))
	}
}

// wasKept says that the mark names export.
func (h *NautHost) wasKept(unit, export string) bool {
	m, err := h.readMark(unit)
	return err == nil && m.names(filepath.Base(export))
}

// copyWorked ends a failing period, if the run whose values were just written did not start
// after one that was kept. It is asked before that run's own end is noted (runCopied), so
// LastKept is still of the run before it.
func (h *NautHost) copyWorked(unit string) {
	h.changeMark(unit, func(m *keptMark) bool {
		if !m.Open || m.LastKept {
			return false
		}
		m.Open = false
		return true
	})
}

// runCopied notes that the run that ended left nothing to keep.
func (h *NautHost) runCopied(unit string) {
	h.changeMark(unit, func(m *keptMark) bool {
		was := m.LastKept
		m.LastKept = false
		return was
	})
}

// changeMark writes the mark again if there is one and change says that it changed it.
func (h *NautHost) changeMark(unit string, change func(*keptMark) bool) {
	m, err := h.readMark(unit)
	if err != nil || !change(&m) {
		return
	}
	if err := h.writeMark(unit, m); err != nil {
		log.Printf("cuttle: WARNING: %s: %v", unit, h.plain(err))
	}
}

// Kept are the files of the unit's ended runs that hold values which were not copied, the
// oldest first.
func (h *NautHost) Kept(unit string) (out []contract.KeptValues) {
	m, err := h.readMark(unit)
	if err != nil {
		return nil
	}
	for _, k := range m.runs() {
		if !exportName(k.Export) {
			continue
		}
		f := keptPath(unit, k)
		fi, err := os.Lstat(filepath.Join(h.StateDir, f))
		if err != nil {
			continue
		}
		out = append(out, contract.KeptValues{File: filepath.ToSlash(f), Size: fi.Size(), At: k.At, Copy: k.Copy, Unread: k.Unread,
			Replaceable: m.Open && m.Newest != nil && k.Export == m.Newest.Export})
	}
	return out
}
