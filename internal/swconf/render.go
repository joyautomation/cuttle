package swconf

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
)

// A template is part of a design, which may be a stranger's, and a short one can ask for any amount of work:
// templates that call each other twice, ranges in ranges, a text joined to itself. So each part of it that is
// executed is counted, and what it makes is bounded. The bounds are counts, not times: a design loads on every
// machine or on none. Real templates are some kilobytes, and so are the configurations that they make.
const (
	maxTemplate = 256 << 10 // the template itself
	maxOutput   = 4 << 20   // what it makes
	maxSteps    = 1000000   // what is executed, a repeated part each time
	maxText     = 16 << 10  // what one print, printf, println, html, js or urlquery makes
)

var (
	errTemplate = fmt.Errorf("the template is larger than %d KiB", maxTemplate>>10)
	errOutput   = fmt.Errorf("the template makes more than %d MiB", maxOutput>>20)
	errSteps    = fmt.Errorf("the template takes more than %d steps, as templates or ranges within each other do", maxSteps)
	errText     = fmt.Errorf("the template makes a text of more than %d KiB in one action", maxText>>10)
)

// Render executes a template. An unknown field is an error, never an empty string, and so is a template that
// asks for far more work than any real one.
func Render(tmpl string, d Data) (string, error) {
	if len(tmpl) > maxTemplate {
		return "", errTemplate
	}
	left := maxSteps
	spend := func(n int) error {
		if left -= n; left < 0 {
			return errSteps
		}
		return nil
	}
	tm, err := template.New("switch").Option("missingkey=error").Funcs(textFuncs(spend)).Parse(tmpl)
	if err != nil {
		return "", err
	}
	// Only now, so that the template itself can't name it: a function that isn't there is an error of Parse.
	tm.Funcs(template.FuncMap{"step": func(n int) (string, error) { return "", spend(n) }})
	for _, t := range tm.Templates() {
		if t.Tree != nil {
			if err := count(t.Root); err != nil {
				return "", err
			}
		}
	}
	out := bounded{left: maxOutput}
	if err := tm.Execute(&out, d); err != nil {
		for _, e := range []error{errOutput, errSteps, errText} {
			if errors.Is(err, e) {
				return "", e // without the place, which can be that of a step
			}
		}
		return "", err
	}
	return out.b.String(), nil
}

// count puts an action before the nodes of l, and of each list within, that spends what they take once.
func count(l *parse.ListNode) error {
	if l == nil {
		return nil
	}
	steps := 1
	for _, n := range l.Nodes {
		steps++
		var b *parse.BranchNode
		switch n := n.(type) {
		case *parse.IfNode:
			b = &n.BranchNode
		case *parse.RangeNode:
			b = &n.BranchNode
		case *parse.WithNode:
			b = &n.BranchNode
		case *parse.TextNode:
			continue
		default:
			steps += len(n.String()) / 16
			continue
		}
		steps += len(b.Pipe.String()) / 16
		for _, in := range []*parse.ListNode{b.List, b.ElseList} {
			if err := count(in); err != nil {
				return err
			}
		}
	}
	t, err := template.New("step").Funcs(template.FuncMap{"step": func(int) string { return "" }}).Parse("{{step " + strconv.Itoa(steps) + "}}")
	if err != nil {
		return err
	}
	l.Nodes = append([]parse.Node{t.Root.Nodes[0]}, l.Nodes...)
	return nil
}

// bounded is a text that takes only so much.
type bounded struct {
	b    bytes.Buffer
	left int
}

func (w *bounded) Write(p []byte) (int, error) {
	if w.left -= len(p); w.left < 0 {
		return 0, errOutput
	}
	return w.b.Write(p)
}

// verb is the start of a verb of a format, with its width and precision.
var verb = regexp.MustCompile(`%[^a-zA-Z%]*`)

// textFuncs are the template functions that make a text, each bounded. Without that a text joined to itself some
// times is larger than any memory, and none of it need be in the output.
func textFuncs(spend func(int) error) template.FuncMap {
	length := func(a any) int {
		if s, ok := a.(string); ok {
			return len(s)
		}
		return len(fmt.Sprint(a))
	}
	total := func(args []any) (n int) {
		for _, a := range args {
			n += length(a) + 1
		}
		return n
	}
	made := func(takes int, make func() string) (string, error) {
		if takes > 64*maxText {
			return "", errText
		}
		if err := spend(takes / 64); err != nil {
			return "", err
		}
		s := make()
		if len(s) > maxText {
			return "", errText
		}
		return s, nil
	}
	joined := func(f func(...any) string) func(...any) (string, error) {
		return func(args ...any) (string, error) { return made(total(args), func() string { return f(args...) }) }
	}
	return template.FuncMap{
		"print": joined(fmt.Sprint), "println": joined(fmt.Sprintln),
		"html": joined(template.HTMLEscaper), "js": joined(template.JSEscaper), "urlquery": joined(template.URLQueryEscaper),
		"printf": func(format string, args ...any) (string, error) {
			longest, widest := 0, 0
			for _, a := range args {
				longest = max(longest, length(a))
			}
			verbs := verb.FindAllString(format, -1)
			for _, v := range verbs {
				if strings.Contains(v, "*") {
					return "", errText // its width is an argument
				}
				for _, n := range strings.FieldsFunc(v, func(r rune) bool { return r < '0' || r > '9' }) {
					w, err := strconv.Atoi(n)
					if err != nil || w > maxText {
						return "", errText
					}
					widest = max(widest, w)
				}
			}
			// %#v and %q write some characters for one.
			return made(len(format)+len(verbs)*(10*longest+widest+16), func() string { return fmt.Sprintf(format, args...) })
		},
	}
}
