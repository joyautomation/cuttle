package swconf

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A short template can ask for any amount of work. Each of these ends at a count, soon and with no output.
func TestRenderIsBounded(t *testing.T) {
	// nested is templates that each call the one before twice.
	nested := func(n int, text string) string {
		var b strings.Builder
		fmt.Fprintf(&b, `{{define "t0"}}%s{{end}}`, text)
		for i := 1; i < n; i++ {
			fmt.Fprintf(&b, `{{define "t%d"}}{{template "t%d"}}{{template "t%d"}}{{end}}`, i, i-1, i-1)
		}
		return b.String() + fmt.Sprintf(`{{template "t%d"}}`, n-1)
	}
	twice := `{{$x := "0123456789"}}{{range 60}}{{$x = %s}}{{end}}`
	for name, c := range map[string]struct {
		tmpl string
		want error
	}{
		"templates in templates":    {nested(40, "x\n"), errSteps},
		"with much text":            {nested(40, strings.Repeat("x", 1000)), errOutput},
		"with no text at all":       {nested(40, ""), errSteps},
		"it calls itself":           {`{{define "a"}}{{template "a"}}{{end}}{{template "a"}}`, nil},
		"ranges in ranges":          {strings.Repeat("{{range 1000}}", 6) + strings.Repeat("{{end}}", 6), errSteps},
		"one long range":            {"{{range 1000000000000}}{{end}}", errSteps},
		"much in one action":        {"{{range 100000}}{{and" + strings.Repeat(" 1", 5000) + "}}{{end}}", errSteps},
		"much output":               {"{{range 100000}}" + strings.Repeat("x", 1000) + "{{end}}", errOutput},
		"print doubles":             {fmt.Sprintf(twice, "print $x $x"), errText},
		"println doubles":           {fmt.Sprintf(twice, "println $x $x"), errText},
		"printf doubles":            {fmt.Sprintf(twice, `printf "%s%s" $x $x`), errText},
		"printf by index":           {fmt.Sprintf(twice, `printf "%[1]s%[1]s" $x`), errText},
		"html doubles":              {fmt.Sprintf(twice, "html $x $x"), errText},
		"a wide number":             {`{{printf "%0999999d" 1}}`, errText},
		"its width is an argument":  {`{{printf "%*d" 999999 1}}`, errText},
		"a width past any number":   {`{{printf "%099999999999999999999d" 1}}`, errText},
		"many wide numbers":         {`{{printf "` + strings.Repeat("%9999d", 10000) + `" 1}}`, errText},
		"a large template":          {strings.Repeat("x", maxTemplate+1), errTemplate},
		"it can't give steps back":  {"{{step -1000}}", nil},
		"parentheses in each other": {"{{" + strings.Repeat("(", 100000) + "1" + strings.Repeat(")", 100000) + "}}", nil},
		"ifs in each other":         {strings.Repeat("{{if 1}}", 15000) + "x" + strings.Repeat("{{end}}", 15000), errSkip},
	} {
		t.Run(name, func(t *testing.T) {
			began := time.Now()
			out, err := Render(c.tmpl, Data{})
			if d := time.Since(began); d > 30*time.Second {
				t.Errorf("it took %v", d)
			}
			switch {
			case c.want == errSkip: // either way, soon
			case err == nil || c.want != nil && !errors.Is(err, c.want):
				t.Errorf("%d bytes, %.200v", len(out), err)
			}
		})
	}
}

var errSkip = errors.New("any")

// The bounds change nothing of what an ordinary template makes, and leave much room.
func TestRenderOfALargeSwitch(t *testing.T) {
	d := Data{Hostname: "sw1", Mgmt: "192.0.2.2"}
	for i := range 4094 {
		d.VLANs = append(d.VLANs, VLAN{i + 1, fmt.Sprintf("vlan-%d", i+1)})
	}
	for i := range 500 {
		d.Ports = append(d.Ports, Port{Name: fmt.Sprintf("GigabitEthernet 1/%d", i), Mode: "trunk", Allowed: "1-4094"})
	}
	const tmpl = `hostname {{.Hostname}}
{{range .VLANs}}vlan {{.ID}}
 name {{.Name}}
{{end}}{{range .Ports}}interface {{.Name}}
{{if eq .Mode "trunk"}} switchport trunk allowed vlan {{printf "%-8s|%5d" .Allowed .VLAN}}
{{else}} switchport access vlan {{.VLAN}}
{{end}}{{end}}{{define "x"}}{{print "a" 1 2}}{{end}}{{template "x"}}{{html "<"}}{{with .Mgmt}}{{.}}{{end}}
`
	out, err := Render(tmpl, d)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out, "\n"); n != 1+2*4094+2*500+1 {
		t.Errorf("%d lines", n)
	}
	for _, w := range []string{"vlan 4094\n name vlan-4094\n", "allowed vlan 1-4094  |    0\n", "a1 2&lt;192.0.2.2\n"} {
		if !strings.Contains(out, w) {
			t.Errorf("no %q", w)
		}
	}
	if _, err := Render("{{.Nope}}", d); err == nil {
		t.Error("an unknown field is no error")
	}
}
