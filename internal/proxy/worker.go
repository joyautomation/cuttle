package proxy

import (
	"bufio"
	"bytes"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// leaveNavigations goes in front of a page's service worker. naut's worker
// answers a page load with a fetch of its own, and that fetch no longer says
// what it was for: the browser sends Sec-Fetch-Dest "empty" for a tab a person
// opened and for a frame on another page alike. The guard can't tell the two
// apart, so it refuses both, and a person who came from the front gets a 403
// on a refresh. With this, the worker leaves page loads to the browser, which
// sends them as what they are.
//
// The guard does not rely on it: a worker without it is refused as before.
//
// It is the first listener, so it runs before the worker's own. (Files the
// worker imports are not changed, and a module worker's static imports run
// before it: a listener of theirs comes earlier still.) It has no line end, so
// the script's line numbers stay.
const leaveNavigations = `self.addEventListener('fetch',(e)=>{if(e.request.mode==='navigate')e.stopImmediatePropagation()});`

// loadsWorker reports a browser loading a service worker's script. A page can
// set Service-Worker on a fetch of its own, but not Sec-Fetch-Dest. A browser
// that sends no Sec-Fetch headers needs no change to the script: without
// them the guard does not refuse its worker's page loads.
func loadsWorker(r *http.Request) bool {
	return r.Method == http.MethodGet && r.Header.Get("Service-Worker") == "script" && r.Header.Get("Sec-Fetch-Dest") == "serviceworker"
}

// wholeWorker makes naut answer with the script itself: a browser that has
// the script from before must not hear "not modified", nor get a part of it.
func wholeWorker(h http.Header) {
	for _, k := range []string{"If-None-Match", "If-Modified-Since", "If-Range", "Range"} {
		h.Del(k)
	}
}

// maxPrologue is how far into a script its directives are looked for.
const maxPrologue = 64 << 10

// changeWorker puts leaveNavigations in front of a worker's script, after its
// directives: a 'use strict' counts only before every statement.
func changeWorker(resp *http.Response) {
	if resp.StatusCode != http.StatusOK {
		return
	}
	if enc := strings.ToLower(resp.Header.Get("Content-Encoding")); enc != "" && enc != "identity" {
		log.Printf("cuttle: proxy: not changing a %q-encoded service worker", enc)
		return
	}
	body := bufio.NewReaderSize(resp.Body, maxPrologue)
	head, _ := body.Peek(maxPrologue) // an error comes again from the body
	add, n := leaveNavigations, prologue(head)
	if n > 0 {
		add = ";" + add // the last directive may have none
	}
	first := string(head[:n]) + add
	body.Discard(n)
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(strings.NewReader(first), body), resp.Body}
	if resp.ContentLength >= 0 {
		resp.ContentLength += int64(len(add))
		resp.Header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	// These are the script's as naut has it.
	resp.Header.Del("Etag")
	resp.Header.Del("Last-Modified")
	resp.Header.Add("Vary", "Service-Worker")
}

// prologue is the length of the directives a script starts with ('use
// strict'), with what comes before them: 0 if it has none. When it can't tell,
// it says none.
func prologue(js []byte) int {
	end := 0
	i, _ := skipSpace(js, 0)
	for i < len(js) && (js[i] == '\'' || js[i] == '"') {
		after := skipString(js, i)
		next, newline := skipSpace(js, after)
		switch {
		case next >= len(js):
			return end
		case js[next] == ';':
			end = next + 1
			next, _ = skipSpace(js, end)
		case newline && startsStatement(js[next:]):
			end = after
		default:
			return end // the string is part of an expression
		}
		i = next
	}
	return end
}

// skipString is the index after the string that starts at i, or len(js) if it
// does not end.
func skipString(js []byte, i int) int {
	quote := js[i]
	for i++; i < len(js); i++ {
		switch js[i] {
		case '\\':
			i++
		case quote:
			return i + 1
		}
	}
	return len(js)
}

// skipSpace is the index of the first byte from i on that is no white space
// or comment, and whether a line ended on the way.
func skipSpace(js []byte, i int) (next int, newline bool) {
	for i < len(js) {
		rest := js[i:]
		switch {
		case rest[0] == '\n' || rest[0] == '\r':
			newline = true
			i++
		case rest[0] == ' ' || rest[0] == '\t' || rest[0] == '\v' || rest[0] == '\f':
			i++
		case bytes.HasPrefix(rest, []byte("\uFEFF")):
			i += len("\uFEFF")
		case bytes.HasPrefix(rest, []byte("//")):
			n := bytes.IndexAny(rest, "\r\n")
			if n < 0 {
				return len(js), newline
			}
			i += n
		case bytes.HasPrefix(rest, []byte("/*")):
			n := bytes.Index(rest[2:], []byte("*/"))
			if n < 0 {
				return len(js), newline
			}
			newline = newline || bytes.ContainsAny(rest[:n+2], "\r\n")
			i += n + 4
		default:
			return i, newline
		}
	}
	return len(js), newline
}

// word is a name or keyword at the start of a statement.
var word = regexp.MustCompile(`^[A-Za-z_$][\w$]*`)

// startsStatement reports whether js, on the line after a string with no
// semicolon, is a new statement and does not go on with the string.
func startsStatement(js []byte) bool {
	if js[0] == '\'' || js[0] == '"' || js[0] == '{' {
		return true
	}
	w := string(word.Find(js))
	return w != "" && w != "in" && w != "instanceof"
}
