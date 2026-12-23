package main

// cuttle status --json: the instance as
// cuttle.instance/v1, from a running serve's service API with a service
// token, so it is the same call reef makes (GET
// /_cuttle/service/v1/instance), and lists that service's requests only.

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"text/tabwriter"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/runner"
)

func init() {
	register("status", "the instance's units and a service's requests (--json: cuttle.instance/v1)", func(args []string) int {
		return status(args, os.Stdout, os.Stderr, newStatusClient())
	})
}

// newStatusClient is status's own client, not http.DefaultClient: it takes
// no proxy from the environment (the bearer goes only to --server, as the
// runner's client, internal/runner/httpc.go), connects to this machine only,
// refuses every redirect, and gives up on a slow server.
func newStatusClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil,                              // never HTTP_PROXY and friends
			DialContext:           runner.LocalDialer().DialContext, // localhost is only a name
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 20 * time.Second,
			MaxIdleConns:          1,
			DisableCompression:    true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func status(args []string, stdout, stderr io.Writer, hc *http.Client) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("server", "", "the cuttle front, scheme://host:port (loopback)")
	tokenFile := fs.String("token-file", "", "a service token file from `cuttle service-token add` (ours, mode 0600)")
	asJSON := fs.Bool("json", false, "print cuttle.instance/v1")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "cuttle status: "+format+"\n", a...)
		return code
	}
	if fs.NArg() != 0 || *server == "" || *tokenFile == "" {
		return fail(2, "usage: cuttle status --server <url> --token-file <file> [--json]")
	}
	u, err := runner.CheckServer(*server)
	if err != nil {
		return fail(2, "%v", err)
	}
	tok, err := runner.ReadServiceTokenFile(*tokenFile)
	if err != nil {
		return fail(2, "%v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String()+front.ServicePrefix+"instance", nil)
	if err != nil {
		return fail(1, "%v", err)
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	// Never follow a redirect: Go re-sends the bearer to another port of
	// the same host, and a unit or twin listener's code may answer one
	// (as the runner's client refuses them, internal/runner/httpc.go).
	noFollow := *hc
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := noFollow.Do(req)
	if err != nil {
		return fail(1, "%v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fail(1, "%v", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e api.ErrorBody
		json.Unmarshal(body, &e)
		return fail(1, "%s: %s %s", resp.Status, e.Error.Code, e.Error.Message)
	}
	var doc api.InstanceV1
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil || doc.Schema != api.SchemaInstanceV1 {
		return fail(1, "the server's answer is not %s (%v)", api.SchemaInstanceV1, err)
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			return fail(1, "%v", err)
		}
		return 0
	}
	fmt.Fprintf(stdout, "instance %s\n", doc.Instance)
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "UNIT\tCOMMIT\tTREE\tAPPLY\tHEALTH")
	for _, x := range doc.Units {
		fmt.Fprintf(w, "%s\t%.12s\t%.12s\t%s\t%s\n", x.Unit, x.Commit, x.Tree, x.ApplyResult, x.Health)
	}
	fmt.Fprintln(w, "\nREQUEST\tSTATE\tMERGE\tREFS")
	for _, r := range doc.Requests {
		refs := ""
		for i, x := range r.Refs {
			if i > 0 {
				refs += " "
			}
			refs += x.String()
		}
		fmt.Fprintf(w, "%s\t%s\t%.12s\t%s\n", r.ID, r.State, r.MergeCommit, refs)
	}
	w.Flush()
	return 0
}
