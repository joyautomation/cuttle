// Command cuttle-mcp lets a program that starts its MCP servers itself, such
// as Claude Desktop, reach Cuttle's: it takes MCP messages
// on stdin, sends each to `cuttle serve` with the person's token, and writes
// the answer to stdout. It holds no tool, limit or rule of its own: those are
// the server's.
//
// It runs on the person's own machine, so it must build for Mac and Windows,
// and imports nothing of Cuttle's.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	agentPath = "/_cuttle/mcp"   // front.AgentPath
	patPrefix = "cuttle_pat_"    // runnertoken.PATPrefix
	callWait  = 60 * time.Second // serve ends a tool call after 30 s
)

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, in io.Reader, out, stderr io.Writer) int {
	// net/http logs here what a server sends unasked, word for word.
	log.SetOutput(io.Discard)
	// Before anything reads them: the error of a wrong option, or of a file
	// that isn't there, repeats it.
	if slices.ContainsFunc(args, func(a string) bool { return strings.Contains(a, patPrefix) }) {
		fmt.Fprintf(stderr, "cuttle-mcp: an option holds a token, or a name with %s in it: give --token-file the path of the file that holds the token, not the token\n", patPrefix)
		return 2
	}
	fs := flag.NewFlagSet("cuttle-mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	server := fs.String("url", "", "Cuttle's address, such as https://cuttle.example.ts.net; plain http only on this machine or to a tailnet IP address")
	tokenFile := fs.String("token-file", "", "the file that `cuttle pat add` wrote, which only you can read")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *server == "" || *tokenFile == "" || fs.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: cuttle-mcp --url <Cuttle's address> --token-file <file>")
		return 2
	}
	u, err := endpoint(*server)
	if err != nil {
		fmt.Fprintln(stderr, "cuttle-mcp: --url:", err)
		return 2
	}
	// Read again for each message; here, so that a wrong path shows at once.
	if _, err := readToken(*tokenFile); err != nil {
		fmt.Fprintln(stderr, "cuttle-mcp: --token-file:", err)
		return 2
	}
	b := &bridge{url: u.String(), client: client(u), token: func() (string, error) { return readToken(*tokenFile) }, out: out, log: stderr}
	if err := b.run(context.Background(), in); err != nil {
		fmt.Fprintln(stderr, "cuttle-mcp:", err)
		return 1
	}
	return 0
}

// tailnet are the ranges Tailscale gives its nodes, as in serve's mcpAddr.
var tailnet = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

// plainTo says whether plain http may go to a: this machine or the tailnet.
func plainTo(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || slices.ContainsFunc(tailnet, func(p netip.Prefix) bool { return p.Contains(a) })
}

// endpoint is the MCP server's URL at s, an origin. The token goes there, so
// it is https, or plain http where nothing crosses a network unencrypted: on
// this machine, or to an IP address in the tailnet's ranges. A name could
// lead anywhere, so for plain http only localhost will do.
func endpoint(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil {
		return nil, errors.New("not a URL") // its error quotes s, which could hold a password
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("give only Cuttle's address, such as https://cuttle.example.ts.net")
	}
	if p := strings.TrimSuffix(u.Path, "/"); p != "" && p != agentPath {
		return nil, fmt.Errorf("the path must be empty or %s", agentPath)
	}
	switch u.Scheme {
	case "https":
	case "http":
		a, err := netip.ParseAddr(u.Hostname())
		if !strings.EqualFold(u.Hostname(), "localhost") && (err != nil || !plainTo(a)) {
			return nil, errors.New("plain http is only for this machine or a tailnet IP address (100.64.0.0/10, fd7a:115c:a1e0::/48): use https")
		}
	default:
		return nil, errors.New("it must start with https:// or http://")
	}
	return &url.URL{Scheme: u.Scheme, Host: u.Host, Path: agentPath}, nil
}

// errElsewhere is a plain http connection that would have left this machine and
// the tailnet.
var errElsewhere = errors.New("plain http to another network")

// client follows no redirect, so the token goes to the one address it was
// given for. Plain http takes no proxy from the environment: the token would
// cross the way to it unencrypted. And it looks at each address it is about to
// connect to: localhost is only a name, and goes where the hosts file or a
// DNS server says.
func client(u *url.URL) *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if u.Scheme == "http" {
		t.Proxy = nil
		d := net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, // as http.DefaultTransport's
			Control: func(_, addr string, _ syscall.RawConn) error {
				if a, err := netip.ParseAddrPort(addr); err != nil || !plainTo(a.Addr()) {
					return errElsewhere
				}
				return nil
			}}
		t.DialContext = d.DialContext
	}
	return &http.Client{Transport: t, Timeout: callWait,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// readToken reads a personal access token from path. No error quotes what the
// file holds.
func readToken(path string) (string, error) {
	// First, since to open a pipe waits for whoever writes to it.
	if fi, err := os.Stat(path); err == nil && !fi.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	// Windows has no such bits: there the guide says where to keep it.
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("others can read %s: run chmod 600 on it", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 300))
	if err != nil {
		return "", err
	}
	if strings.ContainsRune(string(b), 0) {
		// Windows' own tools write it when a token is pasted by hand.
		return "", fmt.Errorf("%s is not plain text, perhaps UTF-16: copy the file that `cuttle pat add` wrote, or save it as UTF-8", path)
	}
	tok := strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff")) // a UTF-8 file can start with a mark
	if !strings.HasPrefix(tok, patPrefix) || len(tok) > 256 || strings.ContainsFunc(tok, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", fmt.Errorf("%s holds no personal access token (`cuttle pat add` makes one)", path)
	}
	return tok, nil
}
