package gap

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// JSON renders the report as indented JSON. Map keys are sorted by encoding/json and struct
// fields keep declaration order, so the output is byte-stable. Control characters are escaped.
func (r *Report) JSON() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return nil, err
	}
	return escapeJSON(b.Bytes()), nil
}

// Text renders the human report: header, counts, then open findings grouped by layer and entity.
func (r *Report) Text() string {
	var b bytes.Buffer
	fmt.Fprintf(&b, "reef gap report\nat:     %s\ndesign: %s\n", r.At, r.Design)
	fmt.Fprintf(&b, "findings: %d, open: %d\n", r.Summary.Total, r.Summary.Open)
	b.WriteString("status:")
	for _, s := range Statuses {
		if n := r.Summary.Status[s]; n > 0 {
			fmt.Fprintf(&b, " %s=%d", s, n)
		}
	}
	b.WriteString("\nfreshness:")
	for _, f := range Freshnesses {
		fmt.Fprintf(&b, " %s=%d", f, r.Summary.Freshness[f])
	}
	b.WriteString("\n")
	if r.Summary.Open == 0 {
		b.WriteString("\nno open findings\n")
		return b.String()
	}
	layer, entity := "", ""
	for _, f := range r.Findings {
		if !f.Open {
			continue
		}
		if f.Layer != layer {
			layer, entity = f.Layer, ""
			fmt.Fprintf(&b, "\n[%s]\n", layer)
		}
		if f.Entity != entity {
			entity = f.Entity
			fmt.Fprintf(&b, "  %s\n", Printable(entity))
		}
		fmt.Fprintf(&b, "    %s  %s  expected=%q observed=%q  %s  closer=%s\n",
			f.ID, f.Status, f.Expected, f.Observed, f.Freshness, f.Closer)
	}
	return b.String()
}
