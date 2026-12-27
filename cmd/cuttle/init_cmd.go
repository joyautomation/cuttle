package main

// cuttle init --repo <dir> [--example remote-fleet]: make the system repo
// `cuttle serve --repo` wants: a bare git repo, mode 0700, with one commit on
// main holding system.yaml, AGENTS.md and, with --example, a plant.

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/example"
	"github.com/joyautomation/cuttle/internal/gitws"
)

func init() {
	register("init", "make a system repo, optionally with an example plant (--example remote-fleet)", runInit)
}

const emptySystem = "version: 1\ninstances:\n  - name: dev-1\n"

func runInit(args []string) int {
	fs_ := flag.NewFlagSet("init", flag.ContinueOnError)
	repo := fs_.String("repo", "", "where to make the system repo (a path that doesn't exist yet; .git at its end by custom)")
	ex := fs_.String("example", "", "seed it with an example plant: "+strings.Join(example.Names, ", ")+" (default: only system.yaml and AGENTS.md)")
	if err := fs_.Parse(args); err != nil {
		return 2
	}
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(os.Stderr, "cuttle init: "+format+"\n", a...)
		return code
	}
	if *repo == "" || fs_.NArg() != 0 {
		return fail(2, "usage: cuttle init --repo <dir> [--example <name>]")
	}
	files := map[string][]byte{"system.yaml": []byte(emptySystem)}
	if *ex != "" {
		ok := false
		for _, n := range example.Names {
			ok = ok || n == *ex
		}
		if !ok {
			return fail(2, "no example %q; have %s", *ex, strings.Join(example.Names, ", "))
		}
		files = map[string][]byte{}
		err := fs.WalkDir(example.Plants, *ex, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := example.Plants.ReadFile(p)
			files[strings.TrimPrefix(p, *ex+"/")] = b
			return err
		})
		if err != nil {
			return fail(1, "%v", err)
		}
	}
	if _, ok := files["AGENTS.md"]; !ok {
		b, err := example.Plants.ReadFile("remote-fleet/AGENTS.md")
		if err != nil {
			return fail(1, "%v", err)
		}
		files["AGENTS.md"] = b
	}
	ctx := context.Background()
	dir, err := filepath.Abs(*repo)
	if err != nil {
		return fail(1, "%v", err)
	}
	// Only a path that isn't there yet: init makes it 0700, and removes it if the
	// seed fails, so it never touches a directory (or a link) it didn't make.
	if _, err := os.Lstat(dir); err == nil {
		return fail(1, "%s already exists: give a path that doesn't, such as %s", dir, filepath.Join(dir, "system.git"))
	}
	if err := gitws.Init(ctx, dir); err != nil {
		return fail(1, "%v", err)
	}
	if err := seedCommit(ctx, dir, files); err != nil {
		os.RemoveAll(dir)
		return fail(1, "%v", err)
	}
	// git init syncs nothing, not even the repo's config.
	if err := syncStore(dir); err != nil {
		os.RemoveAll(dir)
		return fail(1, "%v", err)
	}
	fmt.Printf("made the system repo %s (%d files, one commit on main)\n", dir, len(files))
	return 0
}

// syncStore is a variable for tests.
var syncStore = gitws.Sync

// seedCommit writes files as one commit on main of the bare repo, with git's
// plumbing and a fixed identity: a clean machine has none configured.
func seedCommit(ctx context.Context, dir string, files map[string][]byte) error {
	idx, err := os.MkdirTemp("", "cuttle-init-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(idx)
	// A clean environment: nothing of the person's GIT_* (object directory,
	// namespace, templates) may change where this commit goes.
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + idx, "GIT_DIR=" + dir, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=cuttle init", "GIT_AUTHOR_EMAIL=init@localhost", "GIT_COMMITTER_NAME=cuttle init", "GIT_COMMITTER_EMAIL=init@localhost",
		"GIT_INDEX_FILE=" + filepath.Join(idx, "index")}
	var durable []string
	for _, d := range gitws.Durable {
		durable = append(durable, "-c", d)
	}
	git := func(in []byte, a ...string) (string, error) {
		c := exec.CommandContext(ctx, "git", slices.Concat(durable, a)...)
		c.Env = env
		c.Stdin = bytes.NewReader(in)
		var out, errb bytes.Buffer
		c.Stdout, c.Stderr = &out, &errb
		if err := c.Run(); err != nil {
			return "", fmt.Errorf("git %s: %v: %s", a[0], err, strings.TrimSpace(errb.String()))
		}
		return strings.TrimSpace(out.String()), nil
	}
	var info strings.Builder
	for p, b := range files {
		if strings.HasPrefix(path.Clean(p), "/") || strings.Contains(p, "..") {
			return fmt.Errorf("bad path %q", p)
		}
		oid, err := git(b, "hash-object", "-w", "--stdin")
		if err != nil {
			return err
		}
		fmt.Fprintf(&info, "100644 %s\t%s\n", oid, p)
	}
	if _, err := git([]byte(info.String()), "update-index", "--add", "--index-info"); err != nil {
		return err
	}
	tree, err := git(nil, "write-tree")
	if err != nil {
		return err
	}
	commit, err := git(nil, "commit-tree", tree, "-m", "cuttle init")
	if err != nil {
		return err
	}
	_, err = git(nil, "update-ref", "refs/heads/main", commit)
	return err
}
