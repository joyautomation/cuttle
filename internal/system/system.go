// Package system loads and validates system.yaml.
package system

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/joyautomation/reef/internal/yamlfile"
)

// Reads is the newest version of system.yaml that this Reef can read. An instance reports it,
// and no change to a newer version is merged before every instance can read that.
const Reads = 1

// System is the phase 1 schema of system.yaml. Unknown keys are refused.
type System struct {
	Version   int        `yaml:"version"`
	Instances []Instance `yaml:"instances"`
	Assign    []Assign   `yaml:"assign"`
	Roles     []Role     `yaml:"roles"`
}

type Instance struct {
	Name string `yaml:"name"`
}

type Assign struct {
	Unit string `yaml:"unit"`
	On   string `yaml:"on"`
}

type Role struct {
	Role string `yaml:"role"`
	On   string `yaml:"on"`
}

// Roles are the phase 1 roles an instance can take.
var knownRoles = map[string]bool{"builder": true}

// UnitName is whether s can be the name of a unit.
func UnitName(s string) bool { return nameRe.MatchString(s) }

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Parse decodes and validates system.yaml bytes.
func Parse(data []byte) (*System, error) {
	if err := yamlfile.Check(data); err != nil {
		return nil, fmt.Errorf("system.yaml: %w", err)
	}
	var s System
	dec, err := yamlfile.Decoder(data)
	if err != nil {
		return nil, fmt.Errorf("system.yaml: %w", err)
	}
	dec.KnownFields(true)
	if err := dec.Decode(&s); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("system.yaml: empty")
		}
		return nil, fmt.Errorf("system.yaml: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("system.yaml: more than one YAML document")
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}

// Load reads and validates the file at path.
func Load(path string) (*System, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := Parse(data)
	if err != nil {
		return nil, Refused{err}
	}
	return s, nil
}

// Refused is Load's error for a file that was read and doesn't hold up, as against one that
// couldn't be read.
type Refused struct{ Err error }

func (r Refused) Error() string { return r.Err.Error() }

// Unwrap gives what the file was refused for.
func (r Refused) Unwrap() error { return r.Err }

// Validate checks the schema: a version that this Reef reads, unique instance names, assignments
// and roles that name declared instances, each unit assigned to at most one
// instance, and unit names that are safe path components. At most one
// instance is the builder, and a system of several instances names it.
func (s *System) Validate() error { return s.validate(Reads) }

// validate is Validate for a Reef that reads the versions 1 to reads.
func (s *System) validate(reads int) error {
	if s.Version < 1 || s.Version > reads {
		most := ""
		if reads > 1 {
			most = fmt.Sprintf(" to %d", reads)
		}
		return fmt.Errorf("system.yaml: version must be 1%s, got %d", most, s.Version)
	}
	if len(s.Instances) == 0 {
		return errors.New("system.yaml: instances: at least one is required")
	}
	inst := map[string]bool{}
	for _, i := range s.Instances {
		if !nameRe.MatchString(i.Name) {
			return fmt.Errorf("system.yaml: instance name %q is not valid (lowercase letters, digits, dashes)", i.Name)
		}
		if inst[i.Name] {
			return fmt.Errorf("system.yaml: instance %q is declared twice", i.Name)
		}
		inst[i.Name] = true
	}
	seen := map[string]string{} // unit -> instance
	for _, a := range s.Assign {
		if !nameRe.MatchString(a.Unit) {
			return fmt.Errorf("system.yaml: assign: unit name %q is not valid", a.Unit)
		}
		if !inst[a.On] {
			return fmt.Errorf("system.yaml: assign: unit %q is on unknown instance %q", a.Unit, a.On)
		}
		if on, ok := seen[a.Unit]; ok {
			if on == a.On {
				return fmt.Errorf("system.yaml: assign: unit %q is assigned to %q twice", a.Unit, a.On)
			}
			return fmt.Errorf("system.yaml: assign: unit %q is assigned to %q and to %q: a unit runs on one instance", a.Unit, on, a.On)
		}
		seen[a.Unit] = a.On
	}
	for _, r := range s.Roles {
		if !knownRoles[r.Role] {
			return fmt.Errorf("system.yaml: roles: unknown role %q (phase 1 has: builder)", r.Role)
		}
		if !inst[r.On] {
			return fmt.Errorf("system.yaml: roles: %q is on unknown instance %q", r.Role, r.On)
		}
	}
	switch on := s.builders(); {
	case len(on) > 1:
		return fmt.Errorf("system.yaml: roles: the builder is on %s: only one instance can be the builder", strings.Join(on, " and "))
	case len(on) == 0 && len(s.Instances) > 1:
		return fmt.Errorf("system.yaml: roles: there are %d instances and none is the builder: add { role: builder, on: <name> }", len(s.Instances))
	}
	return nil
}

// builders are the instances that have the builder role.
func (s *System) builders() []string {
	var out []string
	for _, r := range s.Roles {
		if r.Role == "builder" && !slices.Contains(out, r.On) {
			out = append(out, r.On)
		}
	}
	return out
}

// Builder is the instance that builds: the one with the role, or the only one.
func (s *System) Builder() string {
	if on := s.builders(); len(on) > 0 {
		return on[0]
	}
	if len(s.Instances) == 1 {
		return s.Instances[0].Name
	}
	return ""
}

// Names says why reef serve can't run as the instance name, whichever one builds: no instance has that name.
func (s *System) Names(name string) error {
	_, err := s.names(name)
	return err
}

func (s *System) names(name string) (all string, err error) {
	names := make([]string, len(s.Instances))
	for i, x := range s.Instances {
		names[i] = x.Name
	}
	all = strings.Join(names, ", ")
	if all == "" {
		all = "none"
	}
	if !slices.Contains(names, name) {
		return all, fmt.Errorf("system.yaml: no instance is named %q (REEF_INSTANCE). It names: %s", name, all)
	}
	return all, nil
}

// CanServe says why reef serve can't run as the builder name, nil if it can. It goes by the role in the file: that
// counts only as long as no go-ahead is known (remote.Leader).
func (s *System) CanServe(name string) error {
	all, err := s.names(name)
	if err != nil {
		return err
	}
	if b := s.Builder(); name != b {
		return fmt.Errorf("system.yaml: instance %q (REEF_INSTANCE) is not the builder, %q is, and reef serve runs only as the builder. It names: %s", name, b, all)
	}
	return nil
}

// UnitsOn returns the units assigned to the named instance, in file order.
func (s *System) UnitsOn(instance string) []string {
	var out []string
	for _, a := range s.Assign {
		if a.On == instance {
			out = append(out, a.Unit)
		}
	}
	return out
}
