// Package standin is a CI stand-in for tests and the demo: a
// small server that answers GitHub's check-runs call for the commits on a
// bare remote's cuttle/* branches, running one rule of its own on each. It
// is what a customer's workflow would be, with the same wire answer, so
// Cuttle's remote code is the real code and only the base URL differs.
//
// It is not part of cuttle: nothing in the cuttle binary imports it.
package standin

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Config is one stand-in.
type Config struct {
	Remote string        // the bare repo CI watches
	Repo   string        // owner/repo it answers for
	Check  string        // the check's name
	Token  string        // the bearer token it requires
	Delay  time.Duration // how long a commit is "in progress" after first asked
	// Rule reads a commit's paths and returns why it fails ("" passes).
	// The default fails any path ending in .TODO.
	Rule func(paths []string) string
	Logf func(format string, a ...any)
	Base string // the stand-in's own URL, for the check's page
}

// Handler serves GET /repos/{owner}/{repo}/commits/{sha}/check-runs.
type Handler struct {
	c     Config
	mu    sync.Mutex
	first map[string]time.Time
}

func New(c Config) *Handler {
	if c.Rule == nil {
		c.Rule = noTodo
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	return &Handler{c: c, first: map[string]time.Time{}}
}

func noTodo(paths []string) string {
	for _, p := range paths {
		if strings.HasSuffix(p, ".TODO") {
			return "a TODO file is committed: " + p
		}
	}
	return ""
}

var pathRe = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/commits/([0-9a-f]{40}|[0-9a-f]{64})/check-runs$`)

func (h *Handler) git(args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"--git-dir", h.c.Remote}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "HOME=/nonexistent"}
	out, err := cmd.Output()
	return string(out), err
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	want := "Bearer " + h.c.Token
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
		http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
		return
	}
	m := pathRe.FindStringSubmatch(r.URL.Path)
	if r.Method != http.MethodGet || m == nil || m[1] != h.c.Repo {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	sha := m[2]
	runs := []map[string]any{}
	if h.pushed(sha) {
		h.mu.Lock()
		t0, ok := h.first[sha]
		if !ok {
			t0 = time.Now()
			h.first[sha] = t0
			h.c.Logf("ci: %s: started", sha[:8])
		}
		h.mu.Unlock()
		run := map[string]any{"id": 1, "name": h.c.Check, "head_sha": sha, "html_url": h.c.Base + "/runs/" + sha[:8]}
		if time.Since(t0) < h.c.Delay {
			run["status"], run["conclusion"] = "in_progress", nil
		} else {
			run["status"] = "completed"
			why := h.verdict(sha)
			if why == "" {
				run["conclusion"] = "success"
			} else {
				run["conclusion"] = "failure"
				run["output"] = map[string]any{"title": why}
				h.c.Logf("ci: %s: FAILED: %s", sha[:8], why)
			}
		}
		runs = append(runs, run)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
}

// pushed is true if sha is the tip of a cuttle/* branch: CI runs on those.
func (h *Handler) pushed(sha string) bool {
	out, err := h.git("for-each-ref", "--format=%(objectname)", "refs/heads/cuttle/")
	if err != nil {
		return false
	}
	for _, l := range strings.Fields(out) {
		if l == sha {
			return true
		}
	}
	return false
}

func (h *Handler) verdict(sha string) string {
	out, err := h.git("ls-tree", "-r", "--name-only", sha)
	if err != nil {
		return "the commit can't be read"
	}
	return h.c.Rule(strings.Split(strings.TrimSpace(out), "\n"))
}
