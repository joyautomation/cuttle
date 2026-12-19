package proxy

import (
	"io"
	"log"
	"net/http"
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
// It is the first listener, so it runs before the worker's own (one that an
// imported module of a module worker adds comes earlier still). It has no
// line end, so the script's line numbers stay.
const leaveNavigations = `self.addEventListener('fetch',(e)=>{if(e.request.mode==='navigate')e.stopImmediatePropagation()});`

// loadsWorker reports a browser loading a service worker's script. It sends
// this header for that and nothing else.
func loadsWorker(r *http.Request) bool {
	return r.Method == http.MethodGet && r.Header.Get("Service-Worker") == "script"
}

// wholeWorker makes naut answer with the script itself: a browser that has
// the script from before must not hear "not modified", nor get a part of it.
func wholeWorker(h http.Header) {
	for _, k := range []string{"If-None-Match", "If-Modified-Since", "If-Range", "Range"} {
		h.Del(k)
	}
}

// changeWorker puts leaveNavigations in front of a worker's script.
func changeWorker(resp *http.Response) {
	if resp.StatusCode != http.StatusOK {
		return
	}
	if enc := strings.ToLower(resp.Header.Get("Content-Encoding")); enc != "" && enc != "identity" {
		log.Printf("cuttle: proxy: not changing a %q-encoded service worker", enc)
		return
	}
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(strings.NewReader(leaveNavigations), resp.Body), resp.Body}
	if resp.ContentLength >= 0 {
		resp.ContentLength += int64(len(leaveNavigations))
		resp.Header.Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	// These are the script's as naut has it.
	resp.Header.Del("Etag")
	resp.Header.Del("Last-Modified")
	resp.Header.Add("Vary", "Service-Worker")
}
