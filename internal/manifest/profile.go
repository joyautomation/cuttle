package manifest

import ()

// Profile is the slice of a nautilus chassis profile the manifest checker
// needs: which part ids and port names exist, so a link end can be held to
// the chassis it names. The renderer reads the same file in full.
type Profile struct {
	Profile  string            `json:"profile"`
	Name     string            `json:"name"`
	Kind     string            `json:"kind,omitempty"`
	Size     []float64         `json:"size"` // [width, height, depth] mm
	Bindings map[string]string `json:"bindings"`
	Parts    []ProfilePart     `json:"parts"`
	Sensors  []ProfileSensor   `json:"sensors,omitempty"`
}

type ProfilePart struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Slot string `json:"slot"`
	Port string `json:"port,omitempty"`
	Bus  string `json:"bus,omitempty"`
	Form string `json:"form,omitempty"`
	// IPMI is the BMC's sensor name for this position (FAN1, PS1 Status,
	// CPU Temp), when the profile knows it.
	IPMI string `json:"ipmi,omitempty"`
	// Static is what the profile knows is fitted with no driver to say so.
	Static map[string]any `json:"static,omitempty"`
}

type ProfileSensor struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Tag  string `json:"tag"`
	IPMI string `json:"ipmi,omitempty"`
}

// Port resolves a link end's port name the way hmi-3d's portPart does: the
// part id first, then its `port` field (xe-1), then the slot (ifName).
func (p *Profile) Port(name string) (ProfilePart, bool) {
	for _, q := range p.Parts {
		if q.ID == name {
			return q, true
		}
	}
	for _, q := range p.Parts {
		if q.Port == name || q.Slot == name {
			return q, true
		}
	}
	return ProfilePart{}, false
}
