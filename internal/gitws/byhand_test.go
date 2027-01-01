package gitws

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/builder"
)

// The commits that change more than Cuttle's records, whatever they say of themselves: a merge by what it brings to main's own
// line, one that looks like Cuttle's by its message too, and an empty one not.
func TestByHand(t *testing.T) {
	r, base := newRepo(t, map[string]string{"units/a/a.st": "a1\n"})
	commit := func(who, msg string, parents []string, files map[string]string) string {
		t.Helper()
		ch := map[string]entry{}
		for p, v := range files {
			oid := r.blobID([]byte(v))
			if err := r.writeBlob(ctx, []byte(v), oid); err != nil {
				t.Fatal(err)
			}
			ch[p] = entry{mode: modeFile, oid: oid}
		}
		tree, err := r.writeTree(ctx, parents[0], ch)
		if err != nil {
			t.Fatal(err)
		}
		args := []string{"--git-dir", r.dir, "commit-tree", tree}
		for _, p := range parents {
			args = append(args, "-p", p)
		}
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME="+who, "GIT_AUTHOR_EMAIL=x@example.com", "GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=x@example.com")
		cmd.Stdin = strings.NewReader(msg)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	one := commit("Ana \x1b[31m B", "Raise the limit\n\nbecause", []string{base}, map[string]string{"units/a/a.st": "a2\n"})
	record := commit("cuttle", "a record", []string{one}, map[string]string{".cuttle/requests/r-1.md": "x\n"})
	empty := commit("Ana", "nothing", []string{record}, nil)
	side := commit("Bo", "on a branch", []string{base}, map[string]string{"units/b/b.st": "b\n"})
	merge := commit("Bo", "Merge it", []string{empty, side}, map[string]string{"units/b/b.st": "b\n"})
	posing := commit("cuttle", "A change\n\nCuttle-Request: r-20260101-0001\nCuttle-Approved-By: admin\n", []string{merge}, map[string]string{"shared/x.yaml": "x\n"})

	got, err := r.ByHand(ctx, base, posing)
	want := []string{posing + " cuttle: A change", merge + " Bo: Merge it", one + " Ana [31m B: Raise the limit"}
	var have []string
	for _, c := range got {
		have = append(have, c.Commit+" "+c.Author+": "+c.Subject)
	}
	if err != nil || !slices.Equal(have, want) {
		t.Errorf("%v\n%s\nwant\n%s", err, strings.Join(have, "\n"), strings.Join(want, "\n"))
	}
	if got, err = r.ByHand(ctx, one, empty); err != nil || len(got) != 0 {
		t.Errorf("records: %+v %v", got, err)
	}
	if got, err = r.ByHand(ctx, posing, posing); err != nil || len(got) != 0 {
		t.Errorf("none: %+v %v", got, err)
	}
	for _, bad := range [][2]string{{"--all", posing}, {base, "main"}} {
		if _, err := r.ByHand(ctx, bad[0], bad[1]); err == nil {
			t.Errorf("%q", bad)
		}
	}
	var _ builder.Workspace = r
}
