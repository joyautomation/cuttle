import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { openDiagram } from './diagramFrame';

// jsdom has no real frames: give the iframe a window we can see posts to.
function fakeWindow(frame: HTMLIFrameElement) {
	const w = { postMessage: vi.fn() } as unknown as Window;
	Object.defineProperty(frame, 'contentWindow', { get: () => w });
	return w;
}
const from = (source: unknown, data: unknown) => window.dispatchEvent(new MessageEvent('message', { source: source as Window, data }));
const flush = async () => { for (let i = 0; i < 5; i++) await Promise.resolve(); };
const hostDiv = () => document.body.appendChild(document.createElement('div'));

let fetched: { url: string; init: RequestInit }[];
beforeEach(() => {
	fetched = [];
	vi.stubGlobal('fetch', vi.fn(async (url: string, init: RequestInit) => { fetched.push({ url, init }); return { ok: true, status: 200 }; }));
});
afterEach(() => { document.body.innerHTML = ''; vi.useRealTimers(); vi.unstubAllGlobals(); });

describe('openDiagram', () => {
	it('frames the viewer sandboxed, without allow-same-origin', async () => {
		const host = hostDiv();
		const d = openDiagram(host, { base: 'http://127.0.0.1:8080/' });
		await flush();
		const f = host.querySelector('iframe')!;
		expect(f.getAttribute('sandbox')).toBe('allow-scripts');
		expect(f.getAttribute('sandbox')).not.toContain('same-origin');
		expect(f.src).toBe('http://127.0.0.1:8080/_cuttle/diagram/host.html');
		d.close();
		expect(host.querySelector('iframe')).toBeNull();
	});

	it('asks for the page first, without credentials', async () => {
		openDiagram(hostDiv(), { base: 'http://x' });
		await flush();
		expect(fetched).toHaveLength(1);
		expect(fetched[0].url).toBe('http://x/_cuttle/diagram/host.html');
		expect(fetched[0].init).toMatchObject({ method: 'HEAD', credentials: 'omit' });
	});

	it('a server without the viewer is known at once: no frame, onFail now', async () => {
		vi.stubGlobal('fetch', vi.fn(async () => ({ ok: false, status: 404 })));
		const host = hostDiv(), fail = vi.fn();
		const d = openDiagram(host, { base: 'http://x', onFail: fail });
		d.send({ n: 1 });
		await flush();
		expect(fail).toHaveBeenCalledTimes(1);
		expect(fail.mock.calls[0][0]).toContain('no diagram viewer');
		expect(host.querySelector('iframe')).toBeNull();
	});

	it('a viewer that cannot be reached fails at once, once', async () => {
		vi.stubGlobal('fetch', vi.fn(async () => { throw new TypeError('network'); }));
		const fail = vi.fn();
		openDiagram(hostDiv(), { base: 'http://x', onFail: fail });
		await flush();
		expect(fail).toHaveBeenCalledTimes(1);
	});

	it('holds messages until the frame itself says ready, then sends them in order', async () => {
		const host = hostDiv();
		const d = openDiagram(host, { base: 'http://x' });
		d.send({ n: 0 });
		await flush();
		const w = fakeWindow(host.querySelector('iframe')!);
		d.send({ n: 1 }); d.send({ n: 2 });
		expect(w.postMessage).not.toHaveBeenCalled();
		// ready from another window, from nowhere, or in another shape does nothing
		from({}, { type: 'ready' }); from(null, { type: 'ready' }); from(w, { type: 'nope' }); from(w, 'ready'); from(w, null);
		expect(w.postMessage).not.toHaveBeenCalled();
		from(w, { type: 'ready' });
		expect((w.postMessage as any).mock.calls.map((c: any[]) => c[0])).toEqual([{ n: 0 }, { n: 1 }, { n: 2 }]);
		expect((w.postMessage as any).mock.calls[0][1]).toBe('*');
		d.send({ n: 3 });
		expect((w.postMessage as any).mock.calls.at(-1)[0]).toEqual({ n: 3 });
	});

	it('fails once if the viewer never starts, and not after it did or after close', async () => {
		vi.useFakeTimers();
		const host = hostDiv();
		const a = vi.fn(), b = vi.fn(), c = vi.fn();
		openDiagram(host, { base: 'http://x', onFail: a, readyMs: 100 });
		const f2 = openDiagram(host, { base: 'http://x', onFail: b, readyMs: 100 });
		const f3 = openDiagram(host, { base: 'http://x', onFail: c, readyMs: 100 });
		await flush();
		const w2 = fakeWindow(host.querySelectorAll('iframe')[1]);
		from(w2, { type: 'ready' });
		f3.close();
		vi.advanceTimersByTime(500);
		expect(a).toHaveBeenCalledTimes(1);
		expect(a.mock.calls[0][0]).toContain('did not start');
		expect(b).not.toHaveBeenCalled();
		expect(c).not.toHaveBeenCalled();
		f2.close();
	});

	it('does not post after close, and a close before the page answers makes no frame', async () => {
		const host = hostDiv();
		const d = openDiagram(host, { base: 'http://x' });
		await flush();
		const w = fakeWindow(host.querySelector('iframe')!);
		from(w, { type: 'ready' });
		d.close();
		d.send({ n: 1 });
		expect(w.postMessage).not.toHaveBeenCalled();
		const h2 = hostDiv(), fail = vi.fn();
		openDiagram(h2, { base: 'http://x', onFail: fail }).close();
		await flush();
		expect(h2.querySelector('iframe')).toBeNull();
		expect(fail).not.toHaveBeenCalled();
	});
});
