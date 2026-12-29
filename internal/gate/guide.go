package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/joyautomation/cuttle/internal/sandbox"
	"github.com/joyautomation/cuttle/internal/store"
)

const (
	// guideTime is how long naut may take to write its guide. Stopping it can take
	// DefaultGrace and StopLimit more (finish).
	guideTime = 20 * time.Second
	// maxGuide is the most of a guide that is taken: the one of the pinned naut is 36 KB.
	maxGuide = 256 << 10
	// guideFile is the file that naut agents writes beside the manifest.
	guideFile = "AGENTS.md"
)

// guideFiles are the project that the guide is asked for. It has no program and no task:
// naut leaves out what a project doesn't use, and for one without any program it leaves
// out nothing.
var guideFiles = map[string]string{"nautilus.yaml": "name: guide\n"}

// Guide is what the gate's naut tells an agent about building a project (naut agents). It
// asks once, on a project of the gate's own, in the gate's sandbox. Without a guide, say
// is why.
func (g *Gate) Guide(ctx context.Context) (guide, say string) {
	guide, err := g.guide(ctx)
	if err != nil {
		return "", clip(err.Error(), 500)
	}
	return guide, ""
}

func (g *Gate) guide(ctx context.Context) (string, error) {
	dir, err := g.project(guideFiles)
	if err != nil {
		return "", err
	}
	defer removeAll(dir)
	limit := min(g.timeout(), guideTime)
	cctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	// Unlike a check, naut writes into the project here, so the project is the scratch folder.
	args := []string{"agents", "."}
	o, bad, err := g.finish(cctx, g.Runner, sandbox.Spec{
		Profile:   sandbox.Gate,
		Argv:      append([]string{"/cuttle-bin/naut"}, args...),
		Dir:       "/scratch",
		Env:       map[string]string{"HOME": "/scratch", "TMPDIR": "/scratch"},
		ReadOnly:  []sandbox.Bind{{Src: g.Naut, Dst: "/cuttle-bin/naut"}},
		ReadWrite: []sandbox.Bind{{Src: dir, Dst: "/scratch"}},
	}, "", store.StepCheck, args)
	switch {
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return "", fmt.Errorf("naut agents ran longer than %s and was stopped", limit)
	case err != nil:
		return "", err
	case bad != nil:
		return "", errors.New(bad.Diagnostics[0].Message)
	case o.code != 0:
		return "", fmt.Errorf("naut agents ended with exit %d%s", o.code, o.detail)
	}
	return readGuide(dir)
}

// readGuide reads the guide that naut left in dir, without the two lines that mark where
// it begins and ends: they tell a person to keep the file current with naut agents.
func readGuide(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	fi, err := root.Lstat(guideFile)
	if err != nil {
		return "", fmt.Errorf("naut agents left no %s", guideFile)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("the %s of naut agents is not a plain file", guideFile)
	}
	f, err := root.Open(guideFile)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxGuide+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxGuide {
		return "", fmt.Errorf("the guide of naut agents is over %d KiB", maxGuide>>10)
	}
	if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
		return "", errors.New("the guide of naut agents is not text")
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, "<!-- nautilus:begin") && !strings.HasPrefix(l, "<!-- nautilus:end") {
			lines = append(lines, l)
		}
	}
	guide := strings.TrimSpace(strings.Join(lines, "\n"))
	if guide == "" {
		return "", errors.New("the guide of naut agents is empty")
	}
	return guide + "\n", nil
}
