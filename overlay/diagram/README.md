# Diagram viewer (stopgap)

Nautilus's `tools/vscode-iec/webview-ui` draws LD, FBD and SFC (and their diffs).
Until Nautilus ships it as a package, Cuttle builds it from
one pinned commit, `NAUTILUS_PIN`. Nothing is forked or patched.

    npm run build            # the overlay; empties dist/
    npm run build:diagram    # then this: dist/diagram/ (host.html, host.js, fbd-flow.js/.css)

`build.mjs` fetches the commit from the public Nautilus repo (no token), or uses
`git archive` from `$NAUTILUS_SRC` if set, unpacks only what webview-ui imports
(`tools/vscode-iec/{webview-ui,src}`, `hmi`, `hmi-3d`), runs `npm ci --ignore-scripts`
and `vite build`. The result sits in `.diagram-cache/<commit>/` and `dist/`, both
ignored: no built file is committed. A binary built without this step serves no
`/_cuttle/diagram/`, and the card shows the text diff.

At run time the page is `/_cuttle/diagram/host.html`, framed by the card
(`src/diagramFrame.ts`) with `sandbox="allow-scripts"` and no `allow-same-origin`.
`host.js` runs before the viewer: it hands the viewer a stand-in for VS Code's
API whose only output is the `ready` handshake (edits are dropped), and drops
every message whose `event.source` is not the framing card. The server adds a CSP
that forbids every request and itself sandboxes the page, and CORP/CORS headers
that let an opaque origin load the files (`internal/front` `diagramHeaders`).

To change the pin: edit `NAUTILUS_PIN`, run both builds, run
`internal/nautdocs/renew.sh` (the pages of naut's documentation that an agent
gets), and run `CUTTLE_TEST_BROWSER=1 go test ./internal/front -run Diagram`.
