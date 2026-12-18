// The card's side of the diagram viewer (Nautilus's webview-ui, built from a
// pinned commit and served at /_cuttle/diagram/host.html, see diagram/).
//
// The viewer is not ours, so it runs in an iframe with sandbox="allow-scripts"
// and no allow-same-origin: an opaque origin, no cookies, no storage, no
// reach into this page, and a CSP that forbids every request. What it draws
// is what we post to it as parsed data. Its only way back is a 'ready'
// handshake; we accept that from the frame's own window alone (event.source)
// and ignore everything else, whatever it says.

export interface DiagramFrame {
	/** Posts a message to the viewer; held until the viewer says ready. */
	send(msg: unknown): void;
	/** Removes the frame and stops listening. */
	close(): void;
}

export interface DiagramFrameOpts {
	/** The front's origin, where /_cuttle/diagram/ is served. */
	base: string;
	/** Called once if the server has no viewer or it did not say ready in time. */
	onFail?: (why: string) => void;
	/** Called when Escape was pressed inside the viewer (the frame's own window says so). */
	onEscape?: () => void;
	/** How long to wait for ready; default 10 s. */
	readyMs?: number;
	title?: string;
}

export function openDiagram(host: HTMLElement, o: DiagramFrameOpts): DiagramFrame {
	const url = o.base.replace(/\/+$/, '') + '/_cuttle/diagram/host.html';
	let closed = false, failed = false;
	let frame: Frame | null = null;
	const queue: unknown[] = [];
	const fail = (why: string) => { if (!closed && !failed) { failed = true; o.onFail?.(why); } };
	// An iframe never says that its page was a 404, so ask first: a server
	// built without the viewer is known at once, not after the ready wait. The
	// viewer's files are public and send CORS *, so this works from a unit's
	// origin too, with no credentials.
	fetch(url, { method: 'HEAD', credentials: 'omit', cache: 'no-store' }).then(
		(r) => {
			if (closed) return;
			if (!r.ok) return fail('this server has no diagram viewer');
			frame = mount(host, url, o, fail);
			for (const m of queue.splice(0)) frame.send(m);
		},
		() => fail('the diagram viewer could not be reached'),
	);
	return {
		send(msg) {
			if (closed) return;
			if (frame) frame.send(msg); else queue.push(msg);
		},
		close() {
			closed = true;
			queue.length = 0;
			frame?.close();
		},
	};
}

interface Frame { send(msg: unknown): void; close(): void }

function mount(host: HTMLElement, url: string, o: DiagramFrameOpts, fail: (why: string) => void): Frame {
	const frame = document.createElement('iframe');
	frame.setAttribute('sandbox', 'allow-scripts'); // never allow-same-origin
	frame.setAttribute('referrerpolicy', 'no-referrer');
	frame.setAttribute('title', o.title ?? 'Diagram');
	frame.src = url;
	frame.style.cssText = 'border:0;width:100%;height:100%;min-height:240px;background:transparent';
	let ready = false, closed = false;
	const queue: unknown[] = [];
	const onMessage = (ev: MessageEvent) => {
		if (ev.source === null || ev.source !== frame.contentWindow) return;
		const d = ev.data as { type?: unknown } | null;
		if (d && typeof d === 'object' && d.type === 'escape') { o.onEscape?.(); return; }
		// The viewer threw: one fixed line, whatever the frame says.
		if (d && typeof d === 'object' && d.type === 'error') { fail('the diagram viewer could not draw this model'); return; }
		if (!d || typeof d !== 'object' || d.type !== 'ready' || ready) return;
		ready = true;
		clearTimeout(timer);
		for (const m of queue.splice(0)) frame.contentWindow?.postMessage(m, '*');
	};
	window.addEventListener('message', onMessage);
	const timer = setTimeout(() => { if (!ready && !closed) fail('the diagram viewer did not start'); }, o.readyMs ?? 10000);
	host.appendChild(frame);
	return {
		send(msg) {
			if (closed) return;
			// '*': the viewer's origin is opaque, so no target origin can name it.
			if (ready) frame.contentWindow?.postMessage(msg, '*');
			else queue.push(msg);
		},
		close() {
			closed = true;
			clearTimeout(timer);
			window.removeEventListener('message', onMessage);
			frame.remove();
		},
	};
}
