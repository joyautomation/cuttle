package front

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
)

// The page the card stands in for: it frames the viewer the way the overlay
// does (sandbox="allow-scripts", no allow-same-origin), answers its ready
// handshake with a model, and has a second sandboxed frame that tries to
// send the viewer a model of its own.
const parentPage = `<!doctype html><meta charset=utf-8><title>card</title>
<iframe id=viewer sandbox="allow-scripts" src="/_cuttle/diagram/host.html" style="width:600px;height:400px"></iframe>
<iframe id=evil sandbox="allow-scripts" style="width:10px;height:10px" srcdoc="<script>addEventListener('message',function(e){if(e.source===parent&&e.data==='fire')parent.frames[0].postMessage({type:'model',model:{name:'EVIL',nodes:[],edges:[]},title:'EVIL-TITLE'},'*')})</script>"></iframe>
<script>
var v=document.getElementById('viewer'), e=document.getElementById('evil');
window.readies=0; window.foreign=0;
function send(m){ v.contentWindow.postMessage(m,'*'); }
addEventListener('message',function(ev){
  if(ev.source===v.contentWindow && ev.data && ev.data.type==='ready'){ window.readies++; if(window.MODEL) send(window.MODEL); }
  else window.foreign++;
});
window.go=function(){ if(window.readies) send(window.MODEL); };
window.go2=function(){ send({type:'model',model:window.MODEL.model,title:'second-title',readOnly:true}); };
window.attack=function(){ e.contentWindow.postMessage('fire','*'); };
</script>`

// TestDiagramFrameInBrowser loads the real viewer build into a sandboxed
// iframe in Chrome, through the real front handler: the CORP, CORS and CSP
// headers must let an opaque origin load it, the page may make no request,
// and a message from any window but the card is dropped. It needs the
// viewer built (npm run build:diagram in overlay/) and Playwright; without
// them it skips, unless CUTTLE_TEST_BROWSER=1, when it fails.
func TestDiagramFrameInBrowser(t *testing.T) {
	need := func(format string, a ...any) {
		t.Helper()
		if os.Getenv("CUTTLE_TEST_BROWSER") == "1" {
			t.Fatalf(format, a...)
		}
		t.Skipf(format, a...)
	}
	root, _ := filepath.Abs("../../overlay")
	dist := filepath.Join(root, "dist")
	if _, err := os.Stat(filepath.Join(dist, "diagram", "fbd-flow.js")); err != nil {
		need("the viewer is not built: run npm run build:diagram in overlay/")
	}
	if _, err := os.Stat(filepath.Join(root, "node_modules", "@playwright")); err != nil {
		need("overlay/node_modules has no Playwright")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		need("no node")
	}
	models, _ := filepath.Glob(filepath.Join(root, ".diagram-cache", "*", "tree", "tools", "vscode-iec", "webview-ui", "gesture-harness", "layout-fixtures", "lift-station__level.fbd.json"))
	if len(models) == 0 {
		need("the pinned source has no FBD fixture")
	}

	var origin atomic.Value // the server's own URL, known once it listens
	f := &Front{Service: &fakeSvc{events: make(chan api.StreamEvent, 1)}, Token: "tok-0123456789abcdef", User: "dana",
		Origins: func() authz.Origins {
			o, _ := origin.Load().(string)
			return authz.Origins{Front: o}
		},
		Instance: func(context.Context) api.InstanceStatus { return api.InstanceStatus{} },
		SpoolDir: t.TempDir(), Assets: AssetHandler(os.DirFS(dist))}
	mux := http.NewServeMux()
	mux.HandleFunc("/_test/parent", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(parentPage))
	})
	mux.Handle("/", f.Handler())
	s := httptest.NewServer(mux)
	defer s.Close()
	origin.Store(s.URL)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, filepath.Join(root, "e2e", "diagram-frame.mjs"), s.URL, models[0])
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("browser check failed: %v\n%s", err, out)
	}
}
