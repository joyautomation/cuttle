// Package system loads and validates system.yaml.
package system

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"

	"gopkg.in/yaml.v3"
)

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

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// Parse decodes and validates system.yaml bytes.
func Parse(data []byte) (*System, error) {
	var s System
	dec := yaml.NewDecoder(bytes.NewReader(data))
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
	return Parse(data)
}

// Validate checks the schema: version 1, unique instance names, assignments
// and roles that name declared instances, each unit assigned at most once
// per instance, and unit names that are safe path components.
func (s *System) Validate() error {
	if s.Version != 1 {
		return fmt.Errorf("system.yaml: version must be 1, got %d", s.Version)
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
	seen := map[[2]string]bool{}
	for _, a := range s.Assign {
		if !nameRe.MatchString(a.Unit) {
			return fmt.Errorf("system.yaml: assign: unit name %q is not valid", a.Unit)
		}
		if !inst[a.On] {
			return fmt.Errorf("system.yaml: assign: unit %q is on unknown instance %q", a.Unit, a.On)
		}
		k := [2]string{a.Unit, a.On}
		if seen[k] {
			return fmt.Errorf("system.yaml: assign: unit %q is assigned to %q twice", a.Unit, a.On)
		}
		seen[k] = true
	}
	for _, r := range s.Roles {
		if !knownRoles[r.Role] {
			return fmt.Errorf("system.yaml: roles: unknown role %q (phase 1 has: builder)", r.Role)
		}
		if !inst[r.On] {
			return fmt.Errorf("system.yaml: roles: %q is on unknown instance %q", r.Role, r.On)
		}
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
