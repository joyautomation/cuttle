package manifest

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// sceneParts are the parts a scene document places, and the kind a part's
// role must be: "" takes no role.
var sceneParts = map[string]string{
	// Bound to a role's point, drawn from its kind and clicked for its
	// controls.
	"pump":     "motor",  // a vertical turbine pump down a well
	"meter":    "analog", // a flanged flowmeter in a pipe along x
	"analyser": "analog", // a wall-mount analyser enclosure
	"tank":     "analog", // a translucent tank filled to its level
	// Scenery: shown always, or only while `if` names a role the device has.
	"pipe":     "", // a pipe along a path, flowing while `flowing` reads so
	"well":     "", // a cased shaft into the ground, with its water
	"building": "", // a brick building
	"fence":    "", // a chain-link fence along its corners
	"box":      "", // a pad, a support, a panel
	"cylinder": "", // a post, a flange
	"label":    "", // a pinned name over something not on the device
}

// sceneDoc is what the check reads of a scene document.
type sceneDoc struct {
	Camera *struct {
		At     []float64 `json:"at"`
		Target []float64 `json:"target"`
	} `json:"camera"`
	Ground *struct {
		X []float64 `json:"x"`
		Z []float64 `json:"z"`
	} `json:"ground"`
	Parts []struct {
		Part         string      `json:"part"`
		At           []float64   `json:"at"`
		Role         string      `json:"role"`
		If           anyOf       `json:"if"`
		Flowing      string      `json:"flowing"`
		Text         string      `json:"text"`
		Caption      string      `json:"caption"`
		CaptionStrip string      `json:"captionStrip"`
		Path         [][]float64 `json:"path"`
		Corners      [][]float64 `json:"corners"`
		Size         []float64   `json:"size"`
		Radius       float64     `json:"radius"`
		Height       float64     `json:"height"`
		Axis         string      `json:"axis"`
	} `json:"parts"`
}

// anyOf is a part's `if`: one role, or a list of which any will do.
type anyOf []string

func (a *anyOf) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		if one != "" {
			*a = anyOf{one}
		}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return fmt.Errorf("if: a role or a list of roles")
	}
	*a = many
	return nil
}

var roleRef = regexp.MustCompile(`^[A-Za-z][\w-]*(?:\[\d+\])?$`)

func (c *checker) scene3d(path string, s Screen, roles map[string]bool) {
	p := c.m.Process
	at := path + ".scene"
	if s.SceneDoc == nil {
		c.fs.add(Error, at, "%s: not read, or not JSON", s.Scene)
		return
	}
	var doc sceneDoc
	if err := json.Unmarshal(s.SceneDoc, &doc); err != nil {
		c.fs.add(Error, at, "%s: not a scene document (camera, ground, parts): %v", s.Scene, err)
		return
	}
	if len(doc.Parts) == 0 {
		c.fs.add(Error, at, "%s: no parts", s.Scene)
	}
	if doc.Camera != nil && (len(doc.Camera.At) != 3 || len(doc.Camera.Target) != 3) {
		c.fs.add(Error, at, "%s: camera: at and target are [x, y, z]", s.Scene)
	}
	if doc.Ground != nil && (len(doc.Ground.X) != 2 || len(doc.Ground.Z) != 2) {
		c.fs.add(Error, at, "%s: ground: x and z are [from, to]", s.Scene)
	}
	kindOf := func(r string) string {
		e, ok := s.Equipment[indexed.ReplaceAllString(r, "")]
		if !ok {
			return ""
		}
		return p.Types[e.Type].Kind
	}
	role := func(where, r string) bool {
		if !roleRef.MatchString(r) || !roles[indexed.ReplaceAllString(r, "")] {
			c.fs.add(Error, at, "%s: %s names %q, not in this screen's equipment", s.Scene, where, r)
			return false
		}
		return true
	}
	xyz := func(v []float64) bool { return len(v) == 3 }
	for i, pt := range doc.Parts {
		where := fmt.Sprintf("parts[%d] (%s)", i, pt.Part)
		want, known := sceneParts[pt.Part]
		if !known {
			c.fs.add(Error, at, "%s: parts[%d]: part %q (%s)", s.Scene, i, pt.Part, strings.Join(sortedKeys(sceneParts), ", "))
			continue
		}
		switch {
		case want != "" && pt.Role == "":
			c.fs.add(Error, at, "%s: %s: a %s shows a role's point: role", s.Scene, where, pt.Part)
		case want != "" && role(where, pt.Role):
			if k := kindOf(pt.Role); k != "" && k != want {
				c.fs.add(Error, at, "%s: %s: %s is a %s, not the %s a %s shows", s.Scene, where, pt.Role, k, want, pt.Part)
			}
		case want == "" && pt.Role != "":
			c.fs.add(Error, at, "%s: %s: scenery takes no role (if: shows it only with one)", s.Scene, where)
		}
		for _, r := range pt.If {
			role(where+" if", r)
		}
		if pt.Flowing != "" && role(where+" flowing", pt.Flowing) {
			if k := kindOf(pt.Flowing); k != "" && k != "motor" && k != "analog" {
				c.fs.add(Error, at, "%s: %s: flowing reads a motor's running or an analog's flow, not a %s", s.Scene, where, k)
			}
		}
		if pt.At != nil && !xyz(pt.At) {
			c.fs.add(Error, at, "%s: %s: at is [x, y, z]", s.Scene, where)
		}
		switch pt.Part {
		case "pipe":
			if len(pt.Path) < 2 {
				c.fs.add(Error, at, "%s: %s: a path of two or more [x, y, z]", s.Scene, where)
			}
			if pt.Radius <= 0 {
				c.fs.add(Error, at, "%s: %s: a radius", s.Scene, where)
			}
		case "fence":
			if len(pt.Corners) < 2 {
				c.fs.add(Error, at, "%s: %s: two or more corners", s.Scene, where)
			}
		case "box", "building":
			if !xyz(pt.Size) {
				c.fs.add(Error, at, "%s: %s: size is [x, y, z]", s.Scene, where)
			}
		case "cylinder":
			if pt.Radius <= 0 || pt.Height <= 0 {
				c.fs.add(Error, at, "%s: %s: a radius and a height", s.Scene, where)
			}
			if pt.Axis != "" && pt.Axis != "x" && pt.Axis != "y" && pt.Axis != "z" {
				c.fs.add(Error, at, "%s: %s: axis is x, y or z", s.Scene, where)
			}
		case "label":
			if pt.Text == "" {
				c.fs.add(Error, at, "%s: %s: its text", s.Scene, where)
			}
		}
		for _, path := range append(pt.Path, pt.Corners...) {
			if !xyz(path) {
				c.fs.add(Error, at, "%s: %s: every point is [x, y, z]", s.Scene, where)
				break
			}
		}
		if pt.CaptionStrip != "" {
			if _, err := regexp.Compile(pt.CaptionStrip); err != nil {
				c.fs.add(Error, at, "%s: %s: captionStrip: %v", s.Scene, where, err)
			}
		}
		c.placeholders(at+": "+s.Scene+": "+where, pt.Text+" "+pt.Caption, roles)
	}
}
