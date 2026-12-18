package gitws_test

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/joyautomation/cuttle/internal/adapter"
	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/treetar"
)

const e2eBearer = "cuttle_rt_" + "e2eAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// e2eRunner plays a runner against a builder in Run over real HTTP: the
// builder behind front.Runner on an httptest server, and a client that
// takes, fetches the context, runs the adapter, packs (regular files;
// symlinks in unsent, as treetar.Pack does) and uploads. It serves one
// lease at a time until ctx ends.
func e2eRunner(ctx context.Context, b *builder.Builder, a adapter.Adapter, dir string, logf func(string, ...any)) {
	c := runnerapi.Caller{TokenID: "rt-e2e", Name: "e2e", Owner: "admin", Auth: runnerapi.AuthAPIKey}
	srv := httptest.NewServer((&front.Runner{Server: b, Logf: logf, Lookup: func(bearer string) (runnerapi.Caller, error) {
		if bearer != e2eBearer {
			return runnerapi.Caller{}, fmt.Errorf("unknown")
		}
		return c, nil
	}}).Handler())
	defer srv.Close()
	h := &e2eHTTP{base: srv.URL}
	info := runnerapi.Runner{Version: "test", Agent: a.Name(), AgentVersion: "1", Auth: c.Auth, Model: "test", NautVersion: b.NautVersion}
	wait := 1
	for ctx.Err() == nil {
		var l runnerapi.Lease
		code, err := h.call(ctx, "POST", runnerapi.TakePath(), "application/json",
			runnerapi.TakeBody{WaitS: &wait, Process: "0123456789abcdef0123456789abcdef", Runner: info}, &l)
		if err != nil || code != 200 {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if err := e2eRound(ctx, h, c, a, &l, filepath.Join(dir, l.Lease)); err != nil {
			logf("e2e runner: %v", err)
		}
	}
}

// e2eHTTP is the runner's side of the wire. bearer "" is e2eBearer.
type e2eHTTP struct{ base, bearer string }

// call sends a request; body is JSON unless it is an io.Reader. A 2xx
// answer is decoded into out (when given); any other is an error.
func (h *e2eHTTP) call(ctx context.Context, method, path, ctype string, body, out any) (int, error) {
	var r io.Reader
	switch x := body.(type) {
	case nil:
	case io.Reader:
		r = x
	default:
		b, _ := json.Marshal(x)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, h.base+path, r)
	bearer := h.bearer
	if bearer == "" {
		bearer = e2eBearer
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, data)
	}
	if out != nil {
		if w, ok := out.(*[]byte); ok {
			*w = data
		} else if len(data) > 0 {
			return resp.StatusCode, json.Unmarshal(data, out)
		}
	}
	return resp.StatusCode, nil
}

func e2eRound(ctx context.Context, h *e2eHTTP, c runnerapi.Caller, a adapter.Adapter, l *runnerapi.Lease, work string) error {
	var ctar []byte
	if _, err := h.call(ctx, "GET", runnerapi.ContextPath(l.Lease, l.Round), "", nil, &ctar); err != nil {
		return err
	}
	t := tar.NewReader(bytes.NewReader(ctar))
	for {
		h, err := t.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		p := filepath.Join(work, filepath.FromSlash(h.Name))
		os.MkdirAll(filepath.Dir(p), 0o700)
		data, _ := io.ReadAll(t)
		os.WriteFile(p, data, os.FileMode(h.Mode)|0o600)
	}
	brief, _ := os.ReadFile(filepath.Join(work, "brief.md"))
	tree := filepath.Join(work, "tree")
	os.MkdirAll(tree, 0o700)
	events := make(chan adapter.Event, 256)
	go func() {
		for range events {
		}
	}()
	res, aerr := a.Run(ctx, adapter.Job{Dir: tree, Context: filepath.Join(work, "cuttle"), Brief: string(brief), Model: "test",
		BudgetUSD: l.BudgetLeftUSD, Timeout: time.Duration(l.TimeoutS) * time.Second}, events)
	close(events)
	result := runnerapi.Result{Agent: a.Name(), AgentVersion: "1", Model: "test", Auth: c.Auth, ExitCode: res.ExitCode,
		CostUSD: res.CostUSD, Final: res.Final, Unsent: []runnerapi.Unsent{}, Notes: []string{}}
	if aerr != nil {
		result.Error = aerr.Error()
	}
	var out bytes.Buffer
	tw := tar.NewWriter(&out)
	type file struct {
		rel  string
		data []byte
	}
	var files []file
	filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == tree || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(tree, p)
		rel = filepath.ToSlash(rel)
		if treetar.Skip(rel) {
			return nil
		}
		if !d.Type().IsRegular() {
			result.Unsent = append(result.Unsent, runnerapi.Unsent{Path: rel, Why: runnerapi.WhySymlink})
			return nil
		}
		data, _ := os.ReadFile(p)
		files = append(files, file{rel, data})
		result.Bytes += int64(len(data))
		return nil
	})
	result.Files = len(files)
	rb, _ := json.Marshal(result)
	tw.WriteHeader(&tar.Header{Name: treetar.ResultName, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(rb))})
	tw.Write(rb)
	for _, f := range files {
		tw.WriteHeader(&tar.Header{Name: treetar.TreeDir + "/" + f.rel, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(f.data))})
		tw.Write(f.data)
	}
	tw.Close()
	var ans runnerapi.UploadAnswer
	if _, err := h.call(ctx, "PUT", runnerapi.UploadPath(l.Lease, l.Round), "application/x-tar", &out, &ans); err != nil {
		return err
	}
	if ans.Status != runnerapi.UploadAccepted {
		return fmt.Errorf("upload: %+v", ans)
	}
	return nil
}
