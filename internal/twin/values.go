package twin

// The values that a person sets on a change, in its twin. A twin is started with them in its own copy of the unit's
// files. One that runs takes a setpoint's over the socket that only that twin has.
//
// Nothing here knows a running unit: Set finds its twin in Manager.twins by the request, and the socket is in the
// folder that startUnit made for that twin. With no such twin it is an error, and never another place to try.

import (
	"bytes"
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
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/unitvalue"
	"github.com/joyautomation/reef/internal/yamlfile"
)

const (
	// DefaultMost is how many requests have a twin at once.
	DefaultMost = 4
	// spareMemory stays free beside what the units of a twin may take: a twin must never cost a running unit its memory.
	spareMemory = 1 << 30

	defaultSet  = 10 * time.Second
	maxManifest = 4 << 20 // bytes; a larger one counts as asking who somebody is
	maxAnswer   = 1 << 20 // bytes of an answer of naut's
	maxName     = 200     // bytes of a setpoint's name; a longer one is dropped
	maxHeld     = 60000   // values kept of one: three for each row that unitvalue reads
)

// Place implements contract.Twins. Nothing is ended for spec. A request that has a twin has its place.
func (m *Manager) Place(spec contract.TwinSpec) error {
	m.mu.Lock()
	_, has := m.twins[spec.RequestID]
	var others []string
	var run []*unit
	for id, t := range m.twins {
		others = append(others, id)
		if !t.stopping() {
			run = append(run, t.units...)
		}
	}
	m.mu.Unlock()
	if has {
		return nil
	}
	slices.Sort(others)
	no := func(wait, why string) error {
		return &contract.TwinRefused{Unit: strings.Join(spec.Units, ", "), Why: why, Wait: wait}
	}
	which := "No twin runs now."
	if len(others) > 0 {
		which = "These requests have one: " + strings.Join(others, ", ") + "."
	}
	if most := cmp.Or(m.Most, DefaultMost); len(others) >= most {
		return no(contract.WaitPlace, fmt.Sprintf("at most %d requests have a twin at once. %s", most, which))
	}
	if m.FreeMemory == nil {
		return nil
	}
	free, err := m.FreeMemory()
	need, more := int64(len(spec.Units))*sandbox.TwinMemory()+spareMemory, mayTake(run)
	if err == nil && free < need+more {
		beside := ""
		if more > 0 {
			beside = fmt.Sprintf(" beside the %d that the running twins may still take", more>>20)
		}
		return no(contract.WaitMemory, fmt.Sprintf("there are %d MiB of memory left, and a twin of this change needs %d%s, so that the running units keep theirs. %s", free>>20, need>>20, beside, which))
	}
	return nil
}

// mayTake is the memory that these units' limits still allow them: one that started a moment ago uses little of its own.
func mayTake(units []*unit) (n int64) {
	for _, u := range units {
		select {
		case <-u.exited:
		default:
			n += max(0, sandbox.TwinMemory()-sandbox.MemoryUsed(u.h))
		}
	}
	return n
}

// writeValues puts vs into the files of dir, the twin's own copy of the unit. left says why one isn't in them, by ID.
func writeValues(dir string, vs []contract.TwinValue) (left map[string]string, err error) {
	if len(vs) == 0 {
		return nil, nil
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	list := unitvalue.Read(func(name string, most int64) ([]byte, error) { return readUpTo(root, name, most) })
	to, left := map[string]string{}, map[string]string{}
	for _, v := range vs {
		to[v.ID] = v.Value
	}
	_, no := list.Check(to)
	for id, why := range no {
		left[id] = why.Error()
		delete(to, id)
	}
	files, err := list.Set(to)
	if err != nil {
		for id := range to {
			left[id] = err.Error()
		}
		return left, nil
	}
	for name, data := range files {
		f, err := root.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_TRUNC, 0) // it is there: it was read
		if err != nil {
			return nil, fmt.Errorf("writing the values: %w", err)
		}
		_, err = f.Write(data)
		if err = errors.Join(err, f.Close()); err != nil {
			return nil, fmt.Errorf("writing the values: %w", err)
		}
	}
	return left, nil
}

func readUpTo(root *os.Root, name string, most int64) ([]byte, error) {
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, most+1))
	if err == nil && int64(len(data)) > most {
		err = fmt.Errorf("%s is larger than %d bytes", name, most)
	}
	return data, err
}

// asksWho says whether the unit's manifest has an auth: block, also when that can't be told.
func asksWho(dir string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return true
	}
	defer root.Close()
	data, err := readUpTo(root, unitvalue.Manifest, maxManifest)
	if err != nil {
		return true
	}
	var m map[string]yaml.Node
	if yamlfile.Unmarshal(data, &m) != nil {
		return true
	}
	_, ok := m["auth"]
	return ok
}

var errSignIn = errors.New("the unit asks for a sign-in, so its twin takes values by a new start only")

// Set implements contract.Twins.
func (m *Manager) Set(ctx context.Context, set contract.TwinSet) (contract.TwinRan, error) {
	t, u, err := m.runs(set)
	if err != nil {
		return contract.TwinRan{}, err
	}
	defer t.use()() // a person's value: they look at the twin
	if u.signIn {
		return contract.TwinRan{}, errSignIn
	}
	to := map[string]any{}
	for _, v := range set.Values {
		x, err := typed(v)
		if err != nil {
			return contract.TwinRan{}, err
		}
		to[v.Tag] = x
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(m.setLimit, defaultSet))
	defer cancel()
	select {
	case u.setting <- struct{}{}:
		defer func() { <-u.setting }()
	case <-ctx.Done():
		return contract.TwinRan{}, ctx.Err()
	}
	c := u.talk()
	defer c.CloseIdleConnections()
	// The header first, on the connection that the values go over.
	if _, err := parameters(ctx, c); err != nil {
		return contract.TwinRan{}, m.orGone(set, err)
	}
	if len(to) > 0 {
		if err := importSet(ctx, c, to); err != nil {
			return contract.TwinRan{}, m.orGone(set, err)
		}
	}
	held, err := parameters(ctx, c)
	if err != nil {
		return contract.TwinRan{}, m.orGone(set, err)
	}
	return contract.TwinRan{Values: held}, nil
}

// runs is the twin and the unit of it that set is for. The error is ErrNoTwin or ErrUnitEnded.
func (m *Manager) runs(set contract.TwinSet) (*twin, *unit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.twins[set.RequestID]
	if t == nil || t.stopping() || t.commit != set.Commit || t.run != set.Run {
		return nil, nil, contract.ErrNoTwin
	}
	for _, u := range t.units {
		if u.name != set.Unit {
			continue
		}
		select {
		case <-u.exited:
			return nil, nil, contract.ErrUnitEnded
		default:
			return t, u, nil
		}
	}
	return nil, nil, contract.ErrNoTwin
}

// orGone is err, or that of runs when the twin or the unit ended meanwhile, which is why then.
func (m *Manager) orGone(set contract.TwinSet, err error) error {
	if _, _, gone := m.runs(set); gone != nil {
		return gone
	}
	return err
}

// typed is v as naut's import takes it.
func typed(v contract.TwinValue) (any, error) {
	if v.Tag == "" {
		return nil, fmt.Errorf("%q is no setpoint's value, so a running twin can't take it", v.ID)
	}
	switch unitvalue.Type(v.Type) {
	case unitvalue.Switch:
		return strconv.ParseBool(v.Value)
	case unitvalue.Integer:
		return strconv.ParseInt(v.Value, 10, 64)
	case unitvalue.Number:
		return strconv.ParseFloat(v.Value, 64)
	}
	return nil, fmt.Errorf("a running twin takes no value of type %q", v.Type)
}

// holds is what u's setpoints have, as its naut says.
func (m *Manager) holds(ctx context.Context, u *unit) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(m.setLimit, defaultSet))
	defer cancel()
	c := u.talk()
	defer c.CloseIdleConnections()
	return parameters(ctx, c)
}

// talk is a client for u's own socket with one connection, which it never makes anew: what was asked on it is asked
// of the same naut.
func (u *unit) talk() *http.Client {
	sock, dialed := filepath.Join(u.sockDir, sockName), make(chan struct{}, 1)
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			select {
			case dialed <- struct{}{}:
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			default:
				return nil, errors.New("the twin closed the connection")
			}
		}},
	}
}

// ask makes one call and gives its answer, which has to come from a naut that says it runs sim-only.
func ask(ctx context.Context, c *http.Client, method, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, fmt.Sprintf("http://127.0.0.1:%d%s", innerPort, path), bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	if resp.Header.Get(simHeader) != "1" {
		return 0, nil, errors.New("the twin answered without saying that it runs sim-only")
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err == nil && len(data) > maxAnswer {
		err = errors.New("the twin's answer is too long")
	}
	return resp.StatusCode, data, err
}

func parameters(ctx context.Context, c *http.Client) (map[string]string, error) {
	code, data, err := ask(ctx, c, http.MethodGet, "/api/parameters", nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("the twin's setpoints can't be read: naut answered %d", code)
	}
	var said struct {
		Parameters []struct {
			Name            string
			Value, Min, Max json.RawMessage
		}
	}
	if err := json.Unmarshal(data, &said); err != nil {
		return nil, fmt.Errorf("the twin's setpoints can't be read: %w", err)
	}
	out := map[string]string{}
	for _, p := range said.Parameters {
		if len(out) >= maxHeld {
			break
		}
		if len(p.Name) > maxName {
			continue
		}
		for key, v := range map[string]json.RawMessage{"init": p.Value, "min": p.Min, "max": p.Max} {
			if t, ok := plain(v); ok {
				out[p.Name+"/"+key] = t
			}
		}
	}
	return out, nil
}

// plain is a number, true or false as text. Anything else is no value that a person can set.
func plain(v json.RawMessage) (string, bool) {
	s := string(bytes.TrimSpace(v))
	if s == "true" || s == "false" {
		return s, true
	}
	if len(s) > 40 {
		return "", false
	}
	_, err := strconv.ParseFloat(s, 64)
	return s, err == nil
}

// importSet has naut take all of to, or none.
func importSet(ctx context.Context, c *http.Client, to map[string]any) error {
	body, err := json.Marshal(map[string]any{"version": 1, "parameters": to})
	if err != nil {
		return err
	}
	code, data, err := ask(ctx, c, http.MethodPost, "/api/parameters/import", body)
	if err != nil {
		return err
	}
	if code == http.StatusOK {
		return nil
	}
	var said struct {
		Error   string
		Results []struct{ Name, Reason string }
	}
	json.Unmarshal(data, &said) //nolint:errcheck // what it can't be read as isn't told
	why := said.Error
	for _, r := range said.Results {
		if r.Reason != "" && why == "" {
			why = r.Name + ": " + r.Reason
		}
	}
	return fmt.Errorf("the twin didn't take the values: naut answered %d: %s", code, clip(why))
}
