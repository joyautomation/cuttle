package serve

// Which new initial values of a version its unit doesn't use, because it has a saved value. naut
// lets a saved value win over the project's `init` and says nothing.
//
// The new initial values come from the load before the approval: a sim-only naut starts without
// the bases of its parameters, so its first save has each one's initial value as the base. They
// are kept by what is in the unit's folder, not by commit: the merge is another commit than the
// one that was loaded. A real start's first save doesn't have them.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/contract"
)

// keepInits is how many versions of a unit have their initial values kept.
const keepInits = 20

// inits are a version's initial values by parameter, as naut's paramBases name them: a tag, or
// a member of an instance by its path.
type inits map[string]json.RawMessage

func (h *NautHost) initsDir(unit string) string {
	return filepath.Join(h.StateDir, "retain", unit+".inits")
}

// folderKey names what is in dir.
func folderKey(dir string) (string, error) {
	sum := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			to, err := os.Readlink(p)
			fmt.Fprintf(sum, "%q -> %q\n", rel, to)
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", rel)
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		of := sha256.New()
		_, err = io.Copy(of, f)
		fmt.Fprintf(sum, "%q %x\n", rel, of.Sum(nil))
		return err
	})
	return hex.EncodeToString(sum.Sum(nil)), err
}

func (h *NautHost) readInits(unit, dir string) (inits, bool) {
	key, err := folderKey(dir)
	if err != nil {
		return nil, false
	}
	b, err := readRegular(filepath.Join(h.initsDir(unit), key+".json"))
	var in inits
	if err != nil || json.Unmarshal(b, &in) != nil || in == nil {
		return nil, false
	}
	return in, true
}

// writeInits keeps in as those of the version in dir, and drops the ones unused for longest. It
// gives that folder's key, "" when it has none.
func (h *NautHost) writeInits(unit, dir string, in inits) (key string) {
	key, err := folderKey(dir)
	if err != nil {
		key = ""
	}
	var b []byte
	if err == nil {
		b, err = json.Marshal(in)
	}
	if err == nil {
		err = writeSynced(filepath.Join(h.initsDir(unit), key+".json"), b)
	}
	if err != nil {
		log.Printf("cuttle: %s: the initial values of a version could not be kept: %v", unit, err)
		return key
	}
	type kept struct {
		path string
		at   time.Time
	}
	var all []kept
	ents, _ := os.ReadDir(h.initsDir(unit))
	for _, e := range ents {
		if fi, err := e.Info(); err == nil {
			all = append(all, kept{filepath.Join(h.initsDir(unit), e.Name()), fi.ModTime()})
		}
	}
	slices.SortFunc(all, func(a, b kept) int { return b.at.Compare(a.at) })
	for _, k := range all[min(len(all), keepInits):] {
		os.Remove(k.path)
	}
	return key
}

// sameValue compares two scalars as naut does: numbers by value.
func sameValue(a, b json.RawMessage) bool {
	var x, y any
	return same(a, b) || json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// staying is what stays is worked out from: a load or a start of a version on what was saved.
type staying struct {
	before, after savedState
	gone          []LostValue // not taken over: these don't stay
	inits         inits       // the version's
}

// kept is the saved value under key if the version goes on with it, although its initial value
// is another one. moved is true when the value isn't the saved one any more: the program wrote it.
func (s staying) kept(had, has map[string]json.RawMessage, key string, isInit func(json.RawMessage) bool) (val json.RawMessage, moved, ok bool) {
	was, found := had[key]
	is, still := has[key]
	if !found || !still || isInit(was) || isInit(is) {
		return nil, false, false
	}
	return was, !sameValue(was, is), !slices.ContainsFunc(s.gone, func(v LostValue) bool {
		k := v.What + " " + v.Name
		return k == key || strings.HasPrefix(k, key+".") || strings.HasPrefix(k, key+"[")
	})
}

// plainTypes are the types of a member that has its values given. What naut saves of another (a
// TIME, a text, an enumeration) isn't what anybody wrote.
var plainTypes = map[string]bool{"BOOL": true, "SINT": true, "INT": true, "DINT": true, "LINT": true, "USINT": true, "UINT": true, "UDINT": true, "ULINT": true,
	"BYTE": true, "WORD": true, "DWORD": true, "LWORD": true, "REAL": true, "LREAL": true}

// params are the parameters that keep a saved value where the version before, with the initial
// values old, had another initial value than this one. known is false when old isn't known: then
// an earlier change can have brought the new one.
func (s staying) params(old inits, known bool) (vs []LostValue) {
	had, has, places := flat(s.before), saved(s.after), savedPlaces(s.before)
	for name, init := range s.inits {
		key := "tag " + name
		if _, ok := had[key]; !ok {
			key = "member " + name
		}
		was, moved, ok := s.kept(had, has, key, func(v json.RawMessage) bool { return sameValue(v, init) })
		if !ok {
			continue
		}
		base, based := s.before.ParamBases[name]
		if based && sameValue(base, init) {
			continue // somebody set the value, and the project didn't move
		}
		if o, ok := old[name]; known && ok && sameValue(o, init) {
			continue // an earlier change brought it
		}
		v := lostValue(contract.StaysValue, key, was)
		v.Place, v.Type = places[key].path, places[key].typ
		if known && based && sameValue(was, base) {
			v.Kind = contract.StaysInit
		}
		v.Started = init
		if t := places[key].typ; moved || t != "" && !plainTypes[strings.ToUpper(t)] {
			v = LostValue{Kind: contract.StaysOther, What: v.What, Name: v.Name}
		}
		if !known {
			v.Kind = contract.StaysUnsure
		}
		vs = append(vs, v)
	}
	return vs
}

// others are the setpoint tags that naut has no parameter for (a TIME, a text, a struct) and whose
// `init` differs between the two manifests. Their names are all that is known.
func (s staying) others(now, old map[string]any) (vs []LostValue) {
	had, has := flat(s.before), saved(s.after)
	for name, init := range now {
		if _, param := s.inits[name]; param || reflect.DeepEqual(old[name], init) {
			continue
		}
		if _, _, ok := s.kept(had, has, "tag "+name, func(v json.RawMessage) bool { return isWritten(v, init) }); ok {
			vs = append(vs, LostValue{Kind: contract.StaysOther, What: "tag", Name: name})
		}
	}
	return vs
}

// isWritten says whether v, as saved, is known to be what the manifest writes as init.
func isWritten(v json.RawMessage, init any) bool {
	var x any
	if json.Unmarshal(v, &x) != nil {
		return false
	}
	if t, ok := init.(string); ok {
		_, d, found := strings.Cut(strings.ToLower(t), "#")
		if ms, isNum := x.(float64); found && isNum { // a TIME is saved in ms
			took, err := time.ParseDuration(strings.ReplaceAll(d, "_", ""))
			return err == nil && float64(took)/float64(time.Millisecond) == ms
		}
	}
	return reflect.DeepEqual(x, init)
}

// writtenInits are the `init` of the setpoints in the manifest in dir, a unit's folder, and in its
// tag files, as JSON has them.
func writtenInits(dir string) (map[string]any, bool) {
	tags, err := readTags(dir)
	if err != nil {
		return nil, false
	}
	out := map[string]any{}
	for _, t := range tags {
		if t.Role != "setpoint" || t.Init == nil {
			continue
		}
		var v any
		if b, err := json.Marshal(t.Init); err == nil && json.Unmarshal(b, &v) == nil {
			out[t.Name] = v
		}
	}
	return out, true
}

// stays is what s keeps of the unit's saved values against new initial values. dir and before are
// the unit's folder in this version and in the one that ran before; before is "" when that can't
// be had. old gives the initial values of the one before: it is asked only if it matters, and
// known is false when it had to be and has none.
func (s staying) stays(dir, before string, old func() (inits, bool)) (vs []LostValue, known bool) {
	known = true
	if len(s.params(nil, false)) > 0 {
		var was inits
		was, known = old()
		vs = s.params(was, known)
	}
	if now, ok := writtenInits(dir); ok && before != "" {
		if was, ok := writtenInits(before); ok {
			vs = append(vs, s.others(now, was)...)
		}
	}
	slices.SortFunc(vs, byKind)
	return vs, known
}

func stayLines(vs []LostValue) (out []contract.UndoneLine) {
	for _, kind := range []string{contract.StaysInit, contract.StaysValue, contract.StaysOther, contract.StaysUnsure} {
		var names []string
		for _, v := range vs {
			if v.Kind == kind {
				names = append(names, v.Name)
			}
		}
		if len(names) > 0 {
			out = append(out, nameLine(kind, names))
		}
	}
	return out
}

// AddStays adds to a, the answer of a load of the change in exportDir, which of its new initial
// values unit won't use. load is a load of another export in the same way: of the version that
// runs, when its initial values are needed and not kept yet.
func (h *NautHost) AddStays(ctx context.Context, a *DryAnswer, unit, exportDir string, load func(exportDir string) DryAnswer) {
	if a.loaded == nil {
		return
	}
	s, dir := *a.loaded, filepath.Join(exportDir, "units", unit)
	a.Folder = h.writeInits(unit, dir, s.inits)
	_, commit, _ := h.RunOf(unit)
	before, runs := "", ""
	if commit != "" {
		if exp, err := h.export(ctx, commit); err == nil {
			defer os.RemoveAll(exp)
			before, runs = exp, filepath.Join(exp, "units", unit)
		} else if ctx.Err() == nil {
			log.Printf("cuttle: %s: what it runs couldn't be read, to say which initial values are new: %v", unit, err)
		}
	}
	a.StayValues, _ = s.stays(dir, runs, func() (inits, bool) {
		if before == "" {
			return nil, false
		}
		in, ok := h.readInits(unit, runs)
		if !ok {
			x := load(before)
			if x.loaded == nil {
				return nil, false
			}
			in = x.loaded.inits
		}
		h.writeInits(unit, runs, in) // also one that was kept: it is in use
		return in, true
	})
	a.Stays = stayLines(a.StayValues)
}

// Stays are the saved values that a unit goes on with under a version, as one load of that found
// them, and the version by its folderKey.
type Stays struct {
	Folder string
	Values []LostValue
}

// Lines are the names, as in DryAnswer.Stays.
func (s Stays) Lines() []contract.UndoneLine { return stayLines(s.Values) }

// StaysNow is s with what unit has saved now in the place of what it had at the load: the program
// and people go on writing. One that has the new initial value by now, or nothing, is left out. A
// value that is known to be behind a new initial value gets a Tick, by which a person has the unit
// start with that. When what is saved can't be read, s stays as it is, without one.
func (h *NautHost) StaysNow(unit string, s Stays) Stays {
	if len(s.Values) == 0 {
		return s
	}
	b, err := h.readSaved(unit)
	if err != nil {
		return s
	}
	file, err := openSaved(b)
	if err != nil {
		return s
	}
	out := Stays{Folder: s.Folder}
	for _, v := range s.Values {
		if v.Kind != contract.StaysInit && v.Kind != contract.StaysValue || !validPlace(v.Place) {
			out.Values = append(out.Values, v)
			continue
		}
		put := PutValue{Set: true, Name: v.Name, Place: v.Place, Type: v.Type, Was: v.Started}
		is, there := file.has(put)
		if is == nil || there || sameValue(is, v.Started) {
			continue
		}
		if !sameValue(is, v.Was) {
			v.Kind = contract.StaysValue
		}
		v.Was, put.Seen = is, is
		if typ, _ := savedMember(file.at(v.Place)); s.Folder != "" && (v.Place[0] != "members" || typ == v.Type) {
			v.put = put
			v.Tick = digest(append([]string{unit, "init", v.Type, string(compact(v.Started)), string(compact(is))}, v.Place...)...)
		}
		out.Values = append(out.Values, v)
	}
	slices.SortFunc(out.Values, byKind)
	return out
}

func byKind(a, b LostValue) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
}

// staysAfter is the same after unit's start on commit, from what earlier loads left: nil when they
// left too little. from is the commit that ran before.
func (h *NautHost) staysAfter(ctx context.Context, unit, commit, from string, s staying) []LostValue {
	if from == label("") {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, lostWait) // an apply waits for this
	defer cancel()
	var dirs [2]string
	for i, c := range []string{commit, from} {
		exp, err := h.export(ctx, c)
		if err != nil {
			log.Printf("cuttle: %s: which new initial values it doesn't use: %v", unit, err)
			return nil
		}
		defer os.RemoveAll(exp)
		dirs[i] = filepath.Join(exp, "units", unit)
	}
	var ok bool
	if s.inits, ok = h.readInits(unit, dirs[0]); !ok {
		return nil
	}
	vs, known := s.stays(dirs[0], dirs[1], func() (inits, bool) { return h.readInits(unit, dirs[1]) })
	if !known {
		return nil
	}
	return vs
}
