package serve

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A port that a twin had never goes to a unit, neither to its listener nor to its naut. The
// front shows a twin in a frame that may go to the twin's port, whoever has it by then: an
// open page would show a running unit in the place of a twin that has stopped. Pages outlive serve,
// so the ports are in a file.
//
// Units come first. They take a port anew at every restart, so a twin gets a port of
// its own only while enough are left, and does without otherwise. What counts is how many ports the
// units need when all of them run: one that is down for a moment wants its ports back.

// TwinPortsFile is the file's name in the state folder.
const TwinPortsFile = "twin-ports.json"

type twinPortsJSON struct {
	Ports []int `json:"ports"`
}

// RememberTwins has the pool keep the twins' ports in file, and reads those of
// earlier. Until UnitsStarted a twin gets only one of those. After an error the file stays as it is: no twin gets a port, and units get
// any port, since nobody knows which ones twins had.
func (p *Pool) RememberTwins(file string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.twinFile, p.twinErr = file, nil
	p.twins = map[int]bool{}
	b, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var j twinPortsJSON
	if err == nil {
		if err = json.Unmarshal(b, &j); err == nil && j.Ports == nil {
			err = errors.New("it has no list of ports")
		}
	}
	for _, port := range j.Ports {
		if err == nil && (port < 1 || port > 65535) {
			err = fmt.Errorf("%d is no port", port)
		}
	}
	if err != nil {
		p.twinErr = fmt.Errorf("the list of the ports that twins had, %s, can't be read: %w", file, err)
		return p.twinErr
	}
	for _, port := range j.Ports {
		p.twins[port] = true
	}
	return nil
}

// portsOfAUnit: its listener's and its naut's.
const portsOfAUnit = 2

// UnitsStarted tells the pool that this many units have been started or should run, also
// those that failed to: after the start, and after each change.
func (p *Pool) UnitsStarted(units int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.started = true
	p.need = max(p.need, units*portsOfAUnit)
}

// unitsHave is how many ports units have now: twins have none but their own.
func (p *Pool) unitsHave() int {
	n := 0
	for port := range p.used {
		if !p.twins[port] {
			n++
		}
	}
	return n
}

// twinsMost is how many ports of the range twins may have for good.
func (p *Pool) twinsMost() int { return (p.hi - p.lo + 1) / 4 }

// TooManyTwinPorts says so when twins had more of the range than they get now: the range was
// larger then. "" otherwise.
func (p *Pool) TooManyTwinPorts() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	had, size := len(p.twinsInRange()), p.hi-p.lo+1
	if had <= p.twinsMost() {
		return ""
	}
	return fmt.Sprintf("twins had %d of the %d ports %d-%d before, and a port that a twin had never goes to a unit: %d are left for units. Give more ports with --port-hi", had, size, p.lo, p.hi, size-had)
}

// AcquireTwin reserves a port for a twin: one that a twin had before, or else one that
// from now on only twins get. That is on the disk before this returns.
func (p *Pool) AcquireTwin(owner string) (*Lease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.twinErr != nil {
		return nil, fmt.Errorf("no port for a twin: %w", p.twinErr)
	}
	had := p.twinsInRange()
	for _, port := range had {
		if p.free(port) {
			return p.lease(port, owner), nil
		}
	}
	if p.twinFile != "" && !p.started {
		return nil, errors.New("no port for a twin: the units of this start come first. Try again when they have been started")
	}
	// What twins have for good is at most a quarter, and some stay beside what the units need (10 of the usual 100).
	most, spare := p.twinsMost(), min(10, (p.hi-p.lo+1)/10)
	left := -p.need
	for port := p.lo; port <= p.hi; port++ {
		if p.kept[port] == "" && !p.twins[port] {
			left++
		}
	}
	if len(had) >= most || left-1 < spare {
		return nil, fmt.Errorf("no port for a twin: a port that a twin had never goes to a unit, so of the ports %d-%d twins get at most %d, and %d stay free beside the %d that the units need. Twins have %d now, and beside those and the units' %d are left. Stop a twin, or give more ports with --port-hi",
			p.lo, p.hi, most, spare, p.need, len(had), max(left, 0))
	}
	for port := p.lo; port <= p.hi; port++ {
		if p.twins[port] || !p.free(port) {
			continue
		}
		p.twins[port] = true
		if err := p.saveTwins(); err != nil {
			delete(p.twins, port)
			return nil, fmt.Errorf("no port for a twin: writing down which ports twins had: %w", err)
		}
		return p.lease(port, owner), nil
	}
	return nil, errors.New("no port for a twin: other programs have all that are left")
}

// twinsInRange are the ports of the pool's range that twins had.
func (p *Pool) twinsInRange() []int {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(p.twins)), func(port int) bool { return port < p.lo || port > p.hi })
}

// saveTwins writes the file whole: a crash leaves the old one or the new one.
func (p *Pool) saveTwins() error {
	if p.twinFile == "" {
		return nil
	}
	b, err := json.Marshal(twinPortsJSON{Ports: slices.Sorted(maps.Keys(p.twins))})
	if err != nil {
		return err
	}
	dir := filepath.Dir(p.twinFile)
	f, err := os.CreateTemp(dir, ".twin-ports-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // gone already when all went well
	_, err = f.Write(append(b, '\n'))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), p.twinFile); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// exhausted is why a unit gets no port.
func (p *Pool) exhausted() error {
	var why []string
	var kept []string
	for _, port := range slices.Sorted(maps.Keys(p.kept)) {
		if port >= p.lo && port <= p.hi {
			kept = append(kept, fmt.Sprintf("%d for %s", port, p.kept[port]))
		}
	}
	if kept != nil {
		why = append(why, "kept free are "+strings.Join(kept, ", "))
	}
	if had := p.twinsInRange(); len(had) > 0 {
		why = append(why, "only twins get "+strings.Trim(strings.ReplaceAll(fmt.Sprint(had), " ", ", "), "[]")+", which twins had before. Give more ports with --port-hi")
	}
	if why == nil {
		return errors.New("port pool exhausted")
	}
	return fmt.Errorf("port pool exhausted: of %d-%d, %s", p.lo, p.hi, strings.Join(why, "; "))
}
