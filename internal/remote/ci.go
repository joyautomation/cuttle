package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/joyautomation/cuttle/internal/builder"
)

// ciClient reads GitHub's check runs for one commit. The token goes to the
// configured host only: no redirect is followed, and only https is used
// (plain http on a loopback address, for tests and the demo).
type ciClient struct {
	base      *url.URL
	repo      string
	checks    []string
	tokenFile string
	hc        *http.Client
}

func newCI(apiBase, repo string, checks []string, tokenFile string) (*ciClient, error) {
	if apiBase == "" {
		apiBase = "https://api.github.com"
	}
	u, err := url.Parse(apiBase)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("remote: --remote-ci-api must be a plain URL")
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if ip == nil || !ip.IsLoopback() {
			return nil, errors.New("remote: --remote-ci-api may be plain http only on a loopback address")
		}
	default:
		return nil, errors.New("remote: --remote-ci-api must be https")
	}
	return &ciClient{base: u, repo: repo, checks: checks, tokenFile: tokenFile, hc: &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

type checkRuns struct {
	CheckRuns []struct {
		ID         int64  `json:"id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
		HeadSHA    string `json:"head_sha"`
		HTMLURL    string `json:"html_url"`
		Output     struct {
			Title string `json:"title"`
		} `json:"output"`
	} `json:"check_runs"`
}

func (c *ciClient) read(ctx context.Context, sha string) (builder.CIResult, error) {
	tok, err := readToken(c.tokenFile)
	if err != nil {
		return builder.CIResult{}, err
	}
	u := *c.base
	u.Path = strings.TrimSuffix(u.Path, "/") + "/repos/" + c.repo + "/commits/" + sha + "/check-runs"
	u.RawQuery = "per_page=100"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return builder.CIResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := c.hc.Do(req)
	if err != nil {
		return builder.CIResult{}, errors.New(scrub(err.Error(), tok))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return builder.CIResult{}, errors.New(scrub(err.Error(), tok))
	}
	switch {
	case resp.StatusCode == 200:
	case resp.StatusCode == 401 || resp.StatusCode == 404 ||
		resp.StatusCode == 403 && resp.Header.Get("X-RateLimit-Remaining") != "0":
		return builder.CIResult{}, &builder.RefusedError{Why: fmt.Sprintf("the CI API answered %d: is the token right, with Checks: read on %s?", resp.StatusCode, c.repo)}
	default:
		// Includes a redirect (never followed), a rate limit and a 5xx.
		return builder.CIResult{}, fmt.Errorf("the CI API answered %d", resp.StatusCode)
	}
	var cr checkRuns
	if err := json.Unmarshal(body, &cr); err != nil {
		return builder.CIResult{}, errors.New("the CI API's answer is not check runs")
	}
	return judge(cr, sha, c.checks, tok), nil
}

// judge turns check runs into a verdict. A run for another commit is
// ignored. Pass needs every required check present and completed with
// success; a required check that failed is a fail whatever the rest say.
func judge(cr checkRuns, sha string, required []string, tok string) builder.CIResult {
	type run struct {
		id                                 int64
		status, conclusion, htmlURL, title string
	}
	latest := map[string]run{}
	for _, x := range cr.CheckRuns {
		if x.HeadSHA != sha {
			continue
		}
		if p, ok := latest[x.Name]; !ok || x.ID > p.id {
			latest[x.Name] = run{x.ID, x.Status, x.Conclusion, x.HTMLURL, x.Output.Title}
		}
	}
	res := builder.CIResult{State: builder.CIPending, Seen: true}
	allOK := true
	var waiting []string
	for _, name := range required {
		x, ok := latest[name]
		if !ok {
			res.Seen = false
			allOK = false
			waiting = append(waiting, name+": not started")
			continue
		}
		if x.status != "completed" {
			allOK = false
			waiting = append(waiting, name+": "+x.status)
			if res.URL == "" {
				res.URL = x.htmlURL
			}
			continue
		}
		switch x.conclusion {
		case "success":
		default:
			return builder.CIResult{State: builder.CIFail, Seen: true, URL: x.htmlURL,
				Detail: scrub(strings.TrimSuffix(name+": "+x.conclusion+" - "+x.title, " - "), tok)}
		}
	}
	if allOK {
		res.State = builder.CIPass
		res.Detail = "all required checks passed"
		return res
	}
	res.Detail = scrub(strings.Join(waiting, "; "), tok)
	return res
}
