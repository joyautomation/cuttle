package gate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

// What naut agents can do, and what becomes of it: a guide without naut's marks, or why
// there is none. Nothing is left behind either way.
func TestGuide(t *testing.T) {
	const marked = "<!-- nautilus:begin (naut 1): keep it current -->\n# Guide\n\n<!-- a comment -->\nRules.\n<!-- nautilus:end -->\n"
	for name, c := range map[string]struct {
		naut  string // what naut agents does, in the project
		fault bool
		guide string
		say   string
	}{
		"guide":      {naut: "cat >AGENTS.md <<'E'\n" + marked + "E\necho '@AGENTS.md' >CLAUDE.md", guide: "# Guide\n\n<!-- a comment -->\nRules.\n"},
		"no marks":   {naut: "echo Rules. >AGENTS.md", guide: "Rules.\n"},
		"no command": {naut: "echo 'unknown command agents' >&2; exit 2", say: "naut agents ended with exit 2; stderr: unknown command agents"},
		"fails late": {naut: "echo Rules. >AGENTS.md; exit 1", say: "exit 1"},
		"hangs":      {naut: "echo Rules. >AGENTS.md; sleep 30", say: "ran longer than 1s and was stopped"},
		"no file":    {naut: ":", say: "left no AGENTS.md"},
		"a link":     {naut: "echo x >y; ln -s y AGENTS.md", say: "not a plain file"},
		"a pipe":     {naut: "mkfifo AGENTS.md", say: "not a plain file"},
		"marks only": {naut: "printf '<!-- nautilus:begin -->\\n\\n<!-- nautilus:end -->\\n' >AGENTS.md", say: "is empty"},
		"no text":    {naut: "printf '\\377\\376' >AGENTS.md", say: "is not text"},
		"NUL bytes":  {naut: "head -c 1000 /dev/zero >AGENTS.md", say: "is not text"},
		"too big":    {naut: "head -c 300000 /dev/zero | tr '\\0' x >AGENTS.md", say: "is over 256 KiB"},
		"no process": {naut: ":", fault: true, say: "no process"},
	} {
		t.Run(name, func(t *testing.T) {
			g, _ := setup(t, nil)
			script := "#!/bin/sh\n[ \"$*\" = 'agents .' ] && [ -f nautilus.yaml ] || { echo \"bad call: $*\" >&2; exit 64; }\n" + c.naut + "\n"
			if err := os.WriteFile(g.Naut, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			if name == "hangs" {
				g.Timeout = time.Second
			}
			if c.fault {
				g.Runner = &failingRunner{Runner: g.Runner, at: 1}
			}
			guide, say := g.Guide(context.Background())
			if guide != c.guide || (say == "") != (c.say == "") || !strings.Contains(say, c.say) {
				t.Errorf("guide %.200q, say %q; want %q, %q", guide, say, c.guide, c.say)
			}
			if left, _ := os.ReadDir(g.Scratch); len(left) != 0 {
				t.Errorf("left in the scratch directory: %v", left)
			}
		})
	}
}

// naut gets guideTime for its guide, however long a check may take.
func TestGuideTime(t *testing.T) {
	g, _ := setup(t, nil)
	g.Timeout = time.Hour
	r := &deadlineRunner{}
	g.Runner = r
	guide, say := g.Guide(context.Background())
	if r.left <= 0 || r.left > guideTime {
		t.Errorf("naut has %s for its guide, want at most %s", r.left, guideTime)
	}
	if want := "ran longer than " + guideTime.String(); guide != "" || !strings.Contains(say, want) {
		t.Errorf("guide %q, say %q; want none, %q", guide, say, want)
	}
}

// deadlineRunner notes how long a run may take, and ends as one that took longer.
type deadlineRunner struct {
	sandbox.Runner
	left time.Duration
}

func (r *deadlineRunner) Start(ctx context.Context, _ sandbox.Spec) (sandbox.Handle, error) {
	if d, ok := ctx.Deadline(); ok {
		r.left = time.Until(d)
	}
	return nil, context.DeadlineExceeded
}

// The pinned naut in the gate's real sandbox gives the whole guide for the gate's stub, with
// the rules that the brief contradicts by name (guideRules in internal/builder). When those
// words are gone, the brief must be looked at again.
func TestRealNautGuide(t *testing.T) {
	naut, _ := realNaut(t)
	if err := exec.Command("bwrap", "--version").Run(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("no bubblewrap in CI")
		}
		t.Skip("no bubblewrap")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	g := &Gate{Naut: naut, Runner: &sandbox.Bwrap{Roots: []string{root}, Tools: map[string]string{"naut": naut}, Scope: true}, Scratch: filepath.Join(root, "scratch")}
	guide, say := g.Guide(context.Background())
	if say != "" {
		t.Fatalf("no guide: %s", say)
	}
	for _, s := range []string{"## Project layout", "\n## Structured Text", "\n## Ladder", "\n## Function Block Diagram", "\n## Sequential Function Chart",
		"\n## Operator screens", "\n## Requirements", "\n## Tests", "do not stop", "`QUESTIONS.md` at the project root", "Assumed: "} {
		if !strings.Contains(guide, s) {
			t.Errorf("the guide lacks %q", s)
		}
	}
	for _, s := range []string{"nautilus:begin", "nautilus:end", "not used in this project yet"} {
		if strings.Contains(guide, s) {
			t.Errorf("the guide has %q", s)
		}
	}
	if left, _ := os.ReadDir(g.Scratch); len(left) != 0 {
		t.Errorf("left in the scratch directory: %v", left)
	}
}
