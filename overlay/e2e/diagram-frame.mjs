// The diagram viewer in a real browser, for internal/front's
// TestDiagramFrameInBrowser: it loads the built viewer from the real front's
// handler into a sandboxed iframe (no allow-same-origin, so an opaque
// origin), and checks what the card relies on. Usage: node diagram-frame.mjs
// <base url> <model.json>. Exits 1 and prints the failures.
import { chromium } from '@playwright/test';
import { readFileSync } from 'node:fs';

const [base, modelFile] = process.argv.slice(2);
const model = JSON.parse(readFileSync(modelFile, 'utf8'));
const bad = [];
const check = (ok, what) => { if (!ok) bad.push(what); };

const browser = await chromium.launch({ channel: process.env.CI ? undefined : 'chrome' });
try {
	const page = await browser.newPage();
	const requests = [], consoles = [];
	page.on('request', (r) => requests.push(r.url()));
	page.on('console', (m) => consoles.push(m.text()));
	page.on('pageerror', (e) => consoles.push('pageerror ' + e.message));
	await page.goto(base + '/_test/parent');
	await page.evaluate((m) => { window.MODEL = m; window.go(); }, { type: 'model', model, title: 'real-title', readOnly: true });
	const frame = () => page.frames().find((f) => f.url().includes('/_cuttle/diagram/host.html'));
	await page.waitForFunction(() => window.readies >= 1, null, { timeout: 15000 });
	check(true, '');
	const f = frame();
	check(!!f, 'the viewer frame exists');
	await f.waitForSelector('text=real-title', { timeout: 15000 }).catch(() => bad.push('the model sent by the card was not drawn'));

	// The page's origin is opaque, and its own APIs are the sandbox's.
	const inside = await f.evaluate(async () => {
		const r = { origin: window.origin };
		try { localStorage.getItem('x'); r.storage = 'allowed'; } catch { r.storage = 'blocked'; }
		try { await fetch('/_cuttle/api/instance', { credentials: 'include' }); r.fetch = 'allowed'; } catch { r.fetch = 'blocked'; }
		try { await fetch('http://127.0.0.1:1/'); r.fetchOther = 'allowed'; } catch { r.fetchOther = 'blocked'; }
		return r;
	});
	check(inside.origin === 'null', 'the viewer page has an opaque origin, got ' + inside.origin);
	check(inside.storage === 'blocked', 'storage is blocked in the viewer page');
	check(inside.fetch === 'blocked' && inside.fetchOther === 'blocked', 'the CSP lets the viewer page fetch: ' + JSON.stringify(inside));

	// A message from any other window, even a sibling frame of the card, is
	// dropped before the viewer sees it (event.source).
	await page.evaluate(() => window.attack());
	await page.waitForTimeout(800);
	check((await f.content()).includes('real-title'), 'the real model was replaced');
	check(!(await f.content()).includes('EVIL-TITLE'), 'a message from a sibling frame was drawn');
	// ... and the card can still replace it.
	await page.evaluate(() => window.go2());
	await f.waitForSelector('text=second-title', { timeout: 5000 }).catch(() => bad.push('the card could not send a second model'));

	// Opened on its own (no card above it) the page draws nothing it is sent,
	// not even from itself: host.js's `card === window` half. It is sandboxed
	// by its own CSP there too.
	const alone = await browser.newPage();
	await alone.goto(base + '/_cuttle/diagram/host.html');
	check((await alone.evaluate(() => window.origin)) === 'null', 'the page opened alone is not sandboxed by its CSP');
	await alone.evaluate((m) => window.postMessage({ ...m, title: 'SELF-TITLE' }, '*'), { type: 'model', model, readOnly: true });
	await alone.waitForTimeout(800);
	check(!(await alone.content()).includes('SELF-TITLE'), 'the page opened alone drew a message it sent itself');
	await alone.close();

	check(!consoles.some((c) => /Content Security Policy|Refused|blocked by CORS|CORP|ERR_BLOCKED/i.test(c) && !/fetch|connect-src/i.test(c)),
		'a load was blocked: ' + consoles.filter((c) => /Content Security Policy|Refused|CORS|CORP|ERR_BLOCKED/i.test(c)).join(' | '));
	check(requests.every((u) => u.startsWith(base)), 'the page asked for another origin: ' + requests.filter((u) => !u.startsWith(base)).join(' '));
	const files = requests.filter((u) => u.includes('/_cuttle/diagram/')).map((u) => u.slice(base.length)).sort();
	check(files.join() === '/_cuttle/diagram/fbd-flow.css,/_cuttle/diagram/fbd-flow.js,/_cuttle/diagram/host.html,/_cuttle/diagram/host.js', 'files loaded: ' + files);
} finally {
	await browser.close();
}
if (bad.filter(Boolean).length) { console.error(bad.filter(Boolean).join('\n')); process.exit(1); }
console.log('ok');
